// Package cache is the webserver's in-memory view of the published dataset:
// the asset list, the bleve search index, the tag universe, and the
// exchange-rate snapshot they were built with. It is the one place that
// knows how to load that data from internal/storage, keep it fresh as the
// dataservice republishes, and answer a search or a plain browse against
// whichever copy is currently loaded (see search.go's Find).
package cache

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/analysis"
	"github.com/blevesearch/bleve/v2/mapping"
	"github.com/blevesearch/bleve/v2/search/query"
)

// ErrNotReady is returned by Find when no data/index has ever been
// successfully loaded yet (e.g. the server just started and the initial load is
// still retrying in the background).
var ErrNotReady = errors.New("cache: not ready")

// ErrClosed is returned by RefreshDataCache once Close has been called. A
// closed Cache never opens an index again.
var ErrClosed = errors.New("cache: closed")

// ErrBackedOff is wrapped by the error RefreshDataCache returns when it did not
// try at all: the published files are the ones the last attempt failed on, and
// the wait before trying them again has not passed. The failure was already
// logged by the attempt that found it.
var ErrBackedOff = errors.New("cache: refresh failed on these files and is backing off")

// refreshBackoffBase and refreshBackoffMax bound how long a refresh that failed
// on a set of files waits before trying the same, unchanged, files again. The
// wait doubles from the base up to the maximum, and a change to any of the files
// ends it at once (see refreshKey).
const (
	refreshBackoffBase = 5 * time.Second
	refreshBackoffMax  = time.Minute
)

// openIndex opens the published index. A variable so a test can stand in a
// corrupt one: bbolt asserts rather than returns an error on some damage.
var openIndex = bleve.OpenUsing

// expiryCheckTTL is the minimum interval between live storage.GetAssetsUpdateTime
// checks in IsCacheExpired. The underlying data only changes when the
// dataservice finishes a scrape (weekly, per CRAWL_INTERVAL), so checking on every
// single HTTP request is wasted work.
//
// It used to be 60s, when the check was a GCS round-trip. Against a local
// directory it is an os.Stat, so the throttle exists only to keep the syscall
// off the hot path - and a shorter one means a freshly published index is
// picked up in seconds instead of up to a minute.
const expiryCheckTTL = 5 * time.Second

// dataset is one published dataset as loaded: the asset list, the bleve search
// index, and the metadata (tag universe, exchange rates, coverage stats) they
// were published alongside. It is built whole by doRefresh and never changed
// afterwards, so any number of requests read it at once without a lock, and a
// request that has taken a view of it (see Cache.view) keeps seeing exactly this
// dataset however many refreshes land meanwhile. The hit cache is the one part
// that fills in, and it locks itself.
type dataset struct {
	// dataMap indexes GameId to its position in data, rather than duplicating
	// each asset, so the ~97k assets in data are held in memory exactly once.
	dataMap map[string]int
	data    []models.Asset
	index   bleve.Index

	// eng answers requests with no text query from memory (see engine). Built
	// from data on every refresh, so the two are always the same dataset.
	eng *engine

	// docs maps the index's document numbers onto data, so that a text search
	// takes its matches from the index and everything else from eng (see docMap).
	docs *docMap

	// vis is the default view without the explicit listings, worked out at load;
	// nil when no listing is explicit (see visible).
	vis *visible

	// hits remembers the answers to recent searches (see hitCache) so that paging
	// through one costs a slice, not another pass over the data. It belongs to
	// this dataset, so an answer can never outlive the data it was computed from.
	hits *hitCache

	// sims keeps the similarity lists built for this dataset (see similar.go), in
	// a cache of their own so that a crawl of many different sources cannot push
	// out the answers of the searches in hits.
	sims *hitCache

	// users counts the views still using this dataset's index. A dataset that
	// reuses its predecessor's index shares the count with it, so the index is
	// closed only when every dataset it served is out of use. Views are added only
	// to the current dataset, under the read lock, so nothing is added once a swap
	// to another index has begun waiting.
	users *sync.WaitGroup

	// indexInfo is the stat of the directory index was opened from, kept to
	// recognize a refresh that points at the same directory (see doRefresh).
	indexInfo os.FileInfo

	// tagCounts is how many assets carry each tag, across the whole dataset.
	// Computed once per refresh rather than faceted per request: the unfiltered
	// browse is the most-requested view there is and its facet never varies, so
	// asking bleve to count 4,200 terms over 127,000 documents on every homepage
	// load would be paying repeatedly for a constant.
	tagCounts []models.Tag

	// tagCatalog is the same histogram without the cap: every tag's count over
	// the whole dataset. A narrowed search ranks its sidebar by how
	// over-represented each tag is against it (see liftTags), which needs the
	// niche tags that tagCounts leaves out. Built once per refresh, read-only
	// afterwards, and its size is the length of data.
	tagCatalog map[string]int64

	// kindCatalog is tagCatalog per catalog: how many assets, and how many
	// games, carry each tag. A tab's sidebar is ranked against its own
	// catalog, not the mix: games now carry their genres as tags, and measured
	// against the mix an assets tab would find "action" and "puzzle" far less
	// over-represented than they are among assets.
	kindCatalog map[string]map[string]int64

	// gameTotals is itch.io's own total for each tag of its games catalog, from
	// the tag universe. Only ever used to rank the Games tab's tags: the
	// crawler reads about the same few hundred games per tag, so our counts
	// cannot say which tags are the big ones, and these totals are not ours to
	// show as counts.
	gameTotals map[string]int64

	// rates is the exchange-rate snapshot the published index was built with.
	// Loaded from storage rather than fetched, so the dollar values baked into
	// the documents and the rates used to display converted prices are the same
	// numbers from the same day.
	rates money.Rates

	// hasRecency records whether the loaded dataset carries newest-view ranks
	// at all. An index built before the crawl started collecting them has none,
	// and a "recently added" control over that data would order by nothing.
	hasRecency bool

	// stats is how much of itch.io's catalog the loaded dataset covers, as
	// measured by the crawl that produced it. Zero when unrecorded.
	stats models.Stats

	// tagUniverse is the site-wide tag vocabulary the dataservice crawl
	// discovered (storage.GetTags/tags.json), not just the ones the current
	// publish happens to have an asset for. tagCounts above is capped to
	// maxFacetTags and only reflects this publish's assets - the sidebar's
	// job. /tag/{slug} validation and the sitemap need the fuller,
	// independently-bounded list instead, so a tag with no matching asset in
	// today's index still gets a page rather than a 404.
	tagUniverse []models.Tag

	// hasPriceBands records whether the loaded index carries PriceUSD. Unlike
	// hasRecency this cannot be read off the asset list, because the converted
	// dollar value exists only in the index - so it is probed at load time by
	// asking the index the same question the filter will ask.
	hasPriceBands bool

	// hasKind records whether the loaded index carries the Kind field. A
	// pre-games dataset has none: a games filter against it is an honest zero,
	// and an assets filter degrades to no filter, because every asset in such
	// a dataset is an asset. Probed the same way as hasPriceBands.
	hasKind bool

	// hasGames records whether any loaded entry is a game. The catalog tabs
	// depend on this, not on hasKind: an index can carry the field and hold
	// assets only (a games phase that collected nothing), and a games tab over
	// it would be a link to an empty page.
	hasGames bool

	// the time the data was last updated on the server.
	// if we check if the current time is greater than this time, we know the
	// cache is expired
	dataUpdatedTime time.Time

	// crawledTime is when the loaded assets were crawled (storage.GetAssetsCrawled),
	// which a republish of the same data does not move. The pages show it as the
	// age of the index; dataUpdatedTime stays the validator.
	crawledTime time.Time
}

// Cache is the webserver's loaded copy of the published data. It is safe for
// concurrent use. RefreshDataCache builds a whole new dataset beside the live
// one and swaps the pointer, so a request in flight never sees a mix of old and
// new data: it takes a view of the dataset that is current when it starts and
// answers from that one alone.
type Cache struct {
	cacheLock sync.RWMutex
	// cur is the loaded dataset, never nil (an empty one before the first load).
	// Replaced whole under the write lock; read it through current or view.
	cur *dataset

	// slots bounds how many searches run in the index at once; see searchSlots.
	slots *searchSlots
	// simSlots bounds how many similarity lists are built at once; see
	// simSlotCount.
	simSlots *searchSlots

	// retiring tracks the replaced datasets whose index is still waiting for its
	// last view to finish, so Close can wait for them.
	retiring sync.WaitGroup

	// expiryCheckMu guards lastExpiryCheck. It is a dedicated mutex (rather
	// than reusing cacheLock) so IsCacheExpired can record the time of its
	// last live check while only holding cacheLock.RLock() — upgrading an
	// RLock to a Lock is not supported by sync.RWMutex and would deadlock.
	expiryCheckMu sync.Mutex
	// lastExpiryCheck is the time of the last real storage.GetAssetsUpdateTime
	// check performed by IsCacheExpired. Calls within expiryCheckTTL of this
	// time short-circuit to false without hitting storage.
	lastExpiryCheck time.Time

	// the cache can be retrieved as chunks/pages
	pageSize int64

	// single-flight bookkeeping for RefreshDataCache: collapses concurrent
	// refresh attempts into a single in-flight operation whose result is
	// shared with every caller that arrived while it was running.
	refreshMu   sync.Mutex
	refreshing  bool
	refreshDone chan struct{}
	refreshErr  error
	// closed is set by Close, under refreshMu, so that no refresh can start
	// after it and reopen the index.
	closed bool

	// failKey, failErr, failAt and failDelay remember the last refresh that
	// failed: the fingerprint of the files it failed on (refreshKey), its error,
	// when, and how long to leave those same files alone. Guarded by refreshMu.
	failKey   string
	failErr   error
	failAt    time.Time
	failDelay time.Duration

	// warned is the last error logged for each metadata file that could not be
	// read, so a file that stays broken is reported once rather than at every
	// refresh. Only touched by doRefresh, which runs one at a time.
	warned map[string]string

	// poisoned are the bolt files an open panicked on. The panic leaves a
	// descriptor nobody can close, which still holds its lock on the file. A
	// second read-only open would share that lock and read the same damage again,
	// and the dataservice's read-write open would wait out its lock timeout, so
	// the file is not opened again. Only touched by doRefresh.
	poisoned []os.FileInfo
	// markWarned is set once a stale-index marker could not be written, so the
	// failure is logged once and not for each file that panics.
	markWarned bool
}

// NewCache builds an empty Cache with no data loaded yet - callers must call
// RefreshDataCache (directly, or via Find/IsCacheExpired) before it can serve
// anything. pageSize is how many assets one page of results holds; it is
// fixed for the life of the Cache rather than reloaded from storage, since
// changing it mid-run would change what "page 2" means for a URL already
// shared.
func NewCache(pageSize int64) *Cache {
	return &Cache{
		cur:      emptyDataset(),
		pageSize: pageSize,
		slots:    newSearchSlots(defaultSearchSlots(), searchSlotWait),
		simSlots: newSearchSlots(simSlotCount, searchSlotWait),
	}
}

// emptyDataset is what a Cache holds before its first load and after Close.
func emptyDataset() *dataset {
	return &dataset{
		dataMap: make(map[string]int),
		users:   new(sync.WaitGroup),
		hits:    newHitCache(hitCacheSize),
		sims:    newHitCache(simCacheSize),
		// Seeded with the built-in table so that a cache which has not loaded
		// yet, or one whose data directory holds no rates file, still has a
		// dated snapshot to convert with rather than a nil map.
		rates: money.Fallback(),
	}
}

// current is the loaded dataset. Its fields never change, so they can be read
// without a lock once it is returned; what it must not be used for is searching
// its index, which may be closed once a refresh has replaced it (see view).
func (c *Cache) current() *dataset {
	c.cacheLock.RLock()
	defer c.cacheLock.RUnlock()
	return c.cur
}

// view is the loaded dataset as one request sees it, taken under the read lock
// and used without it: a request that waits for a search slot or runs a search
// holds no lock, so a refresh swapping the next dataset in never waits for it
// and it never waits for the refresh. Everything the request reads comes from
// this one dataset. The caller must call done when it has finished, on every
// path (defer it): the replaced dataset's index is closed only after the last
// view of it is done.
type view struct {
	*dataset
	slots    *searchSlots
	simSlots *searchSlots
	pageSize int64
}

func (c *Cache) view() (v *view, done func()) {
	c.cacheLock.RLock()
	defer c.cacheLock.RUnlock()
	d := c.cur
	d.users.Add(1)
	return &view{dataset: d, slots: c.slots, simSlots: c.simSlots, pageSize: c.pageSize}, d.users.Done
}

// Rates is the exchange-rate snapshot prices are converted with. Handlers pass
// it to the templates, which show its date and source beside every converted
// figure.
func (c *Cache) Rates() money.Rates {
	return c.current().rates
}

// HasRecency reports whether the loaded dataset can be ordered by recency. The
// sort control is hidden entirely when it cannot, rather than offering an
// ordering that would silently degrade to popularity.
func (c *Cache) HasRecency() bool {
	return c.current().hasRecency
}

// Stats is how complete the served dataset is. The zero value means the crawl
// that built it did not record the figure, and nothing should be claimed.
func (c *Cache) Stats() models.Stats {
	return c.current().stats
}

// HasRecencyFor is HasRecency for one view of the dataset. Games carry no
// newest-view rank - mixing the page numbers of two catalogs would make
// "recently added" misleading - so a games-only view cannot be ordered by
// recency even when the assets in the same dataset can. Over everything, games
// simply sort after the dated assets.
func (c *Cache) HasRecencyFor(kind string) bool {
	return recencyFor(c.current().hasRecency, kind)
}

// recencyFor reports whether recency can order a view restricted to kind.
func recencyFor(hasRecency bool, kind string) bool {
	return hasRecency && kind != models.KindGames
}

// HasPriceBands reports whether the loaded index carries the converted dollar
// value that "under $5" and "under $20" are ranges over.
//
// Same rule as HasRecency, and it exists for the same reason: an index built
// before PriceUSD was introduced has no such field, a numeric range over a field
// no document has matches nothing, and the two buttons then sit there returning
// an empty page. Hidden is honest; present-but-always-empty reads as "there are
// no cheap assets", which is a claim about itch.io rather than about the index.
func (c *Cache) HasPriceBands() bool {
	return c.current().hasPriceBands
}

// HasKind reports whether the loaded index carries the catalog field that
// ?kind= filters on.
//
// Same rule as HasPriceBands: an index built before games were indexed has no
// such field, and a filter over a field no document has matches nothing. The
// difference is what the site does with the answer - the games control stays
// hidden, while the assets control degrades to the unfiltered browse inside
// Find, because every entry of a pre-games dataset is an asset.
func (c *Cache) HasKind() bool {
	return c.current().hasKind
}

// HasGames reports whether the loaded dataset holds at least one game.
func (c *Cache) HasGames() bool {
	return c.current().hasGames
}

func anyGames(assets []models.Asset) bool {
	for i := range assets {
		if assets[i].KindOrAsset() == models.KindGames {
			return true
		}
	}
	return false
}

// PageSize is how many assets one page of results holds. Handlers need it to
// work out whether a further page exists.
func (c *Cache) PageSize() int64 { return c.pageSize }

// TagSlugs is every slug in the discovered tag universe, alphabetized so the
// sitemap it feeds is stable across requests rather than following whatever
// order tags.json happened to store. See tagUniverse for why this is not
// tagCounts.
func (c *Cache) TagSlugs() []string {
	d := c.current()
	// A slug in both vocabularies ("horror" tags assets and games) is one entry:
	// the sitemap lists /tag/{slug} once, whichever catalog the count came from.
	seen := make(map[string]struct{}, len(d.tagUniverse))
	slugs := make([]string, 0, len(d.tagUniverse))
	for _, t := range d.tagUniverse {
		if _, dup := seen[t.Slug]; dup {
			continue
		}
		seen[t.Slug] = struct{}{}
		slugs = append(slugs, t.Slug)
	}
	sort.Strings(slugs)
	return slugs
}

// HasTag reports whether slug names a tag in the discovered universe or one the
// loaded listings carry. It is how /tag/{slug} tells a real tag - possibly one
// with nothing matching it in today's publish - from a typo or a probe, which
// get a 404 instead of a page. The listings count too because a game's own page
// can list a tag the discovery never reached (the universe is a bounded walk),
// and the site links every tag a listing shows: a link it shows never 404s.
func (c *Cache) HasTag(slug string) bool {
	d := c.current()
	for _, t := range d.tagUniverse {
		if t.Slug == slug {
			return true
		}
	}
	return d.tagCatalog[slug] > 0
}

// DataUpdatedTime is when the currently-loaded dataset was published. Handlers
// use it as Last-Modified so a shared cache can revalidate rather than refetch,
// and so a newly published index invalidates what the edge is holding.
func (c *Cache) DataUpdatedTime() time.Time {
	return c.current().dataUpdatedTime
}

// CrawledTime is when the loaded assets were crawled, for the dates the pages
// show ("Last index", "Updated", "Next update"). It does not move when the same
// data is published again (the games, a tag rebuild), unlike DataUpdatedTime,
// which is the validator for Last-Modified and cache revalidation. Zero while
// nothing has loaded.
func (c *Cache) CrawledTime() time.Time {
	return c.current().crawledTime
}

// IsCacheExpired reports whether the loaded dataset is older than what
// storage now holds, throttling the underlying check to at most once per
// expiryCheckTTL so it costs nothing on the hot request path. A cache that
// has never loaded anything is always expired.
func (c *Cache) IsCacheExpired() bool {
	dataUpdatedTime := c.current().dataUpdatedTime

	// if we never updated the cache, it is expired. This must stay first,
	// ahead of the TTL throttle below, so a cold cache is never throttled
	// into looking valid.
	if dataUpdatedTime.IsZero() {
		return true
	}

	// Throttle the live storage.GetAssetsUpdateTime roundtrip: the
	// underlying data only changes when a crawl publishes (weekly), so we only need to
	// actually check at most once every expiryCheckTTL. expiryCheckMu is a
	// dedicated mutex (not cacheLock) so this bookkeeping never needs to
	// upgrade an RLock to a Lock (which would deadlock) and so the network
	// call below never happens while holding cacheLock.
	c.expiryCheckMu.Lock()
	now := time.Now()
	if now.Sub(c.lastExpiryCheck) < expiryCheckTTL {
		c.expiryCheckMu.Unlock()
		return false
	}
	c.lastExpiryCheck = now
	c.expiryCheckMu.Unlock()

	// otherwise, we check if the data on the server is newer than the data in the cache
	storageUpdateTime, err := storage.GetAssetsUpdateTime()
	if err != nil {
		logging.Error("Failed to get assets update time: %v", err)
		return false
	}
	// Different, not newer: a file stamped in the future would otherwise pin the
	// cache to it, and no later publish would ever be loaded. A time that goes
	// backward loads once and then matches, so it cannot loop.
	return !dataUpdatedTime.Equal(storageUpdateTime)
}

// RefreshDataCache reloads the asset data and search index from storage and
// atomically swaps them into place. Concurrent callers collapse into a
// single in-flight refresh and all observe its result (single-flight).
func (c *Cache) RefreshDataCache() error {
	c.refreshMu.Lock()
	if c.closed {
		c.refreshMu.Unlock()
		return ErrClosed
	}
	if c.refreshing {
		done := c.refreshDone
		c.refreshMu.Unlock()
		<-done
		c.refreshMu.Lock()
		err := c.refreshErr
		c.refreshMu.Unlock()
		return err
	}

	c.refreshing = true
	done := make(chan struct{})
	c.refreshDone = done
	c.refreshMu.Unlock()

	// Cleared in a defer so that no way out of the refresh leaves the flag set. A
	// stuck flag makes every later caller wait on a channel nobody will close.
	var err error
	defer func() {
		c.refreshMu.Lock()
		c.refreshErr = err
		c.refreshing = false
		c.refreshMu.Unlock()
		close(done)
	}()

	key := refreshKey()
	c.refreshMu.Lock()
	if c.failKey == key && c.failErr != nil && time.Since(c.failAt) < c.failDelay {
		err = fmt.Errorf("%w for %v more: %v", ErrBackedOff, (c.failDelay - time.Since(c.failAt)).Round(time.Second), c.failErr)
		c.refreshMu.Unlock()
		return err
	}
	c.refreshMu.Unlock()

	err = c.safeRefresh()

	c.refreshMu.Lock()
	switch {
	case err == nil:
		c.failKey, c.failErr = "", nil
	case c.failKey == key:
		c.failDelay = min(c.failDelay*2, refreshBackoffMax)
		c.failErr, c.failAt = err, time.Now()
	default:
		c.failKey, c.failErr, c.failAt, c.failDelay = key, err, time.Now(), refreshBackoffBase
	}
	c.refreshMu.Unlock()
	return err
}

// safeRefresh is doRefresh with a panic turned into an error. bbolt asserts
// rather than returns an error on some structural damage, and a panic here would
// take the whole process down at start-up or fail the request that triggered it.
// The previously loaded dataset is untouched either way.
//
// Damage can also send bbolt to an address outside the file it has mapped. Go
// ends the process on such a fault, whatever recovers above it, unless the
// goroutine has asked for a panic instead.
func (c *Cache) safeRefresh() (err error) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("cache: refresh panicked: %v", r)
			logging.Error("Refresh panicked, keeping what is loaded: %v\n%s", r, debug.Stack())
		}
	}()
	return c.doRefresh()
}

// refreshKey fingerprints the published files a refresh reads in a way that
// matters to whether it can succeed: assets.json, the index directory and the
// bolt file inside it. Two refreshes with the same key would fail the same way.
func refreshKey() string {
	var b strings.Builder
	for _, p := range []string{filepath.Join(storage.Dir(), storage.DataFileName), storage.IndexPath(), filepath.Join(storage.IndexPath(), "store", "root.bolt")} {
		fi, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(&b, "%s:missing;", p)
			continue
		}
		fmt.Fprintf(&b, "%s:%d:%d;", p, fi.Size(), fi.ModTime().UnixNano())
	}
	return b.String()
}

// Close releases the currently open index and stops the Cache from opening
// another: it waits for any in-flight refresh to finish, then closes the
// index once the requests still using it are done, and every later
// RefreshDataCache returns ErrClosed. Afterwards Ready reports false, Find
// returns ErrNotReady, and the cache holds no dataset at all.
//
// It is safe to call more than once and on a Cache that never loaded (both
// return nil, the repeat call doing nothing). Only the first call reports an
// error from closing the index.
//
// The production webserver does not call Close today: the process exits on
// shutdown and the operating system releases the index. It exists so tests
// that build a Cache over a temporary directory can close the index before
// the directory is removed; bleve's background persister and merger can still
// be writing into it otherwise, which makes the directory's removal fail with
// "directory not empty".
func (c *Cache) Close() error {
	c.refreshMu.Lock()
	c.closed = true
	var done chan struct{}
	if c.refreshing {
		done = c.refreshDone
	}
	c.refreshMu.Unlock()
	// Waited on without refreshMu, which the refresh's own exit path takes.
	// It cannot have reopened the index after this point being observed:
	// closed was set first, so any refresh still running was started before it
	// and has finished once done is closed.
	if done != nil {
		<-done
	}

	c.cacheLock.Lock()
	old := c.cur
	c.cur = emptyDataset()
	c.cacheLock.Unlock()

	// A replaced dataset may still be sharing this index (see doRefresh), and a
	// request may still be using it: it is closed once nobody is.
	c.retiring.Wait()
	old.users.Wait()
	if old.index == nil {
		return nil
	}
	return old.index.Close()
}

// indexOpenTimeout bounds how long opening an index waits for its bolt file
// lock. bleve's default waits forever, so a lock that is never released would
// hang the refresh - and with it every search that triggered one. Same bound
// the dataservice's self-heal uses.
const indexOpenTimeout = "5s"

// Ready reports whether the cache can serve searches right now: an index and
// the asset list it answers about are both loaded. It is what /readyz reports.
func (c *Cache) Ready() bool {
	d := c.current()
	return d.index != nil && d.data != nil
}

// doRefresh performs the actual reload. The multi-MB download and
// bleve.Open happen without holding cacheLock; the write lock is taken only
// to swap the pointers in. On any failure the previously-loaded index/data
// remain untouched and keep serving.
func (c *Cache) doRefresh() error {
	// we fetch this here already, since we can just stop if we fail to fetch even this
	newServerUpdateTime, err := storage.GetAssetsUpdateTime()
	if err != nil {
		return fmt.Errorf("storage.GetAssetsUpdateTime: %w", err)
	}

	// fetch asset data
	preFetchTime := time.Now()
	newData, err := storage.GetAssets()
	if err != nil {
		return fmt.Errorf("storage.GetAssets: %w", err)
	}
	if newData == nil {
		return errors.New("cache: storage.GetAssets returned no data")
	}
	fetchTime := time.Since(preFetchTime)
	logging.Info("Fetched %d assets in %v", len(newData), fetchTime)

	// Open the published index in place. There is no copy: the dataservice
	// publishes by renaming a new directory over the old one, so this open
	// resolves to the new inode while the currently-live index below keeps
	// serving from the old one, which stays valid until we close it.
	preFetchTime = time.Now()
	//
	// Unless it is the directory already open. An assets.json rewritten
	// without a new index directory would open the same files a second time,
	// for nothing: the live index is already the right one, and the document
	// numbers the dataset maps are only good for the handle they were read from,
	// so keep it.
	indexPath := storage.IndexPath()
	info, err := os.Stat(indexPath)
	if err != nil {
		return fmt.Errorf("stat index %s: %w", indexPath, err)
	}
	live := c.current()
	liveIndex, liveInfo := live.index, live.indexInfo
	reuse := liveIndex != nil && liveInfo != nil && os.SameFile(liveInfo, info) && liveInfo.ModTime().Equal(info.ModTime())
	newIndex := liveIndex
	if reuse {
		logging.Info("Index %s is the one already open; keeping it", indexPath)
	} else {
		newIndex, err = c.openGuarded(indexPath)
		if err != nil {
			return fmt.Errorf("bleve.OpenUsing %s: %w", indexPath, err)
		}
		fetchTime = time.Since(preFetchTime)
		logging.Info("Opened index %s in %v", indexPath, fetchTime)
	}

	// sort newData by popularity (smaller numbers first). cmp.Compare rather
	// than a subtraction cast to int: the difference of two int64s does not fit
	// an int on a 32-bit build, where it would wrap and scramble the order.
	//
	// Stable, so assets with the same InvPopularity (they share a page number)
	// keep the order assets.json lists them in, which is the order they were
	// indexed in and so the order bleve breaks the same tie in.
	slices.SortStableFunc(newData, func(i, j models.Asset) int {
		return cmp.Compare(i.InvPopularity, j.InvPopularity)
	})

	// newDataMap indexes GameId to its position in newData, so a lookup is
	// c.data[c.dataMap[id]] instead of duplicating every asset into the map.
	newDataMap := make(map[string]int, len(newData))
	hasRecency := false
	for i, asset := range newData {
		newDataMap[asset.GameId] = i
		if asset.InvRecency > 0 {
			hasRecency = true
		}
	}

	// Counted here with the other per-refresh work, outside the write lock.
	newTagCatalog := tagHistogram(newData)
	newKindCatalog := kindHistograms(newData)

	// Probed before the swap, and outside the write lock, because it is a search
	// against the index rather than a field read.
	hasPriceBands := indexHasPriceUSD(newIndex)
	if !hasPriceBands {
		logging.Info("Index carries no PriceUSD; the under-$5 and under-$20 filters will be hidden")
	}
	hasKind := indexHasKind(newIndex)
	if !hasKind {
		logging.Info("Index carries no Kind; ?kind=games will be empty and ?kind=assets the whole dataset")
	}

	// A missing rates file is normal on an index published before rates were
	// collected, and is not worth failing a refresh over: the built-in snapshot
	// is stale but dated, and says so wherever it is used.
	keepRates, keepStats, keepTags := live.rates, live.stats, live.tagUniverse

	// A file that is there but unreadable (a bad write, a permission change) is
	// not the same as one that is gone: the values loaded from it last time are
	// better than none, so they are kept and the fault is logged once. Only a
	// file that no longer exists clears what it fed.
	newRates, err := storage.GetRates()
	if err != nil {
		if c.keepOnFault(storage.RatesFileName, err) {
			newRates = keepRates
		} else {
			logging.Info("No stored exchange rates (%v); using the built-in snapshot from %s", err, money.Fallback().Date)
			newRates = money.Fallback()
		}
	} else {
		c.clearFault(storage.RatesFileName)
	}

	// Absent on an index published before crawls recorded their completeness.
	// The zero value renders no coverage at all, which is the honest reading:
	// this build does not know what fraction it holds.
	newStats, err := storage.GetStats()
	if err != nil {
		if c.keepOnFault(storage.StatsFileName, err) {
			newStats = keepStats
		} else {
			logging.Info("No stored crawl stats (%v); coverage will not be shown", err)
			newStats = models.Stats{}
		}
	} else {
		c.clearFault(storage.StatsFileName)
	}

	// Absent on an index published before discovery ever ran, or if tags.json
	// failed to write. Not fatal, for the same reason a missing rates file
	// isn't: /tag/{slug} and the sitemap just have nothing beyond the fixed
	// pages to enumerate until a crawl produces one.
	newTagUniverse, _, err := storage.GetTags()
	if err != nil {
		if c.keepOnFault(storage.TagsFileName, err) {
			newTagUniverse = keepTags
		} else {
			logging.Info("No cached tag universe (%v); /tag pages and the sitemap will list none", err)
			newTagUniverse = nil
		}
	} else {
		c.clearFault(storage.TagsFileName)
	}

	newCrawledTime, err := storage.GetAssetsCrawled()
	if err != nil {
		newCrawledTime = newServerUpdateTime
	}

	// Derived from the sorted list and the same rates the index was priced
	// with, outside the write lock like the rest of the per-refresh work.
	newEngine := buildEngine(newData, newRates)
	newDocs, err := buildDocMap(newIndex, newData, newDataMap, newEngine, hasPriceBands, indexHasFirstSeen(newIndex))
	if err != nil {
		// A dataset the cache cannot trust is not served. What is loaded keeps
		// serving, and the index just opened is not kept either.
		if !reuse {
			_ = newIndex.Close()
		}
		return err
	}

	// swap the new dataset in, holding the write lock only for the swap itself.
	// The old index is intentionally not closed yet: if anything above failed we
	// must keep serving it, and requests that took their view of it before the
	// swap are still reading it.
	users := new(sync.WaitGroup)
	if reuse {
		users = live.users
	}
	next := &dataset{
		users:           users,
		dataMap:         newDataMap,
		data:            newData,
		index:           newIndex,
		eng:             newEngine,
		docs:            newDocs,
		vis:             buildVisible(newData, newEngine),
		hits:            newHitCache(hitCacheSize),
		sims:            newHitCache(simCacheSize),
		indexInfo:       info,
		tagCounts:       topTags(newTagCatalog),
		tagCatalog:      newTagCatalog,
		kindCatalog:     newKindCatalog,
		gameTotals:      gameTotalsOf(newTagUniverse),
		rates:           newRates,
		hasRecency:      hasRecency,
		stats:           newStats,
		tagUniverse:     newTagUniverse,
		hasPriceBands:   hasPriceBands,
		hasKind:         hasKind,
		hasGames:        anyGames(newData),
		dataUpdatedTime: newServerUpdateTime,
		crawledTime:     newCrawledTime,
	}
	c.cacheLock.Lock()
	old := c.cur
	c.cur = next
	c.cacheLock.Unlock()

	// The old dataset is torn down once its last request is done. Closing the
	// index also releases the last reference to the directory the dataservice
	// already unlinked, which is what actually frees the disk space. In the
	// background, so a long search on the old dataset never holds up the refresh
	// (and with it the next one). A reused index belongs to the new dataset too,
	// and so does the count of its users: whoever closes it waits for both.
	if !reuse {
		c.retire(old)
	}

	return nil
}

// retire waits for the last request still using the index of the replaced
// dataset d and then closes it. Close waits for it.
func (c *Cache) retire(d *dataset) {
	c.retiring.Add(1)
	go func() {
		defer c.retiring.Done()
		d.users.Wait()
		if d.index != nil {
			if err := d.index.Close(); err != nil {
				logging.Error("Failed to close previous index: %v", err)
			}
		}
	}()
}

// openGuarded opens the index at path, refusing at once a bolt file an earlier
// open panicked on, and turning a panic into an error that marks the file.
func (c *Cache) openGuarded(path string) (idx bleve.Index, err error) {
	bolt := filepath.Join(path, "store", "root.bolt")
	fi, statErr := os.Stat(bolt)
	if statErr == nil {
		for _, p := range c.poisoned {
			if os.SameFile(p, fi) {
				return nil, fmt.Errorf("index file %s is still locked by an open that panicked; a new publish, or a restart if it was repaired in place, is needed", bolt)
			}
		}
	}
	defer func() {
		if r := recover(); r != nil {
			if statErr == nil {
				c.poisoned = append(c.poisoned, fi)
			}
			idx, err = nil, fmt.Errorf("opening index %s panicked: %v", path, r)
			logging.Error("Opening index %s panicked, keeping what is loaded: %v\n%s", path, r, debug.Stack())
			c.markUnopenable(path, fi, statErr == nil, r)
		}
	}()
	return openIndex(path, map[string]interface{}{"bolt_timeout": indexOpenTimeout, "read_only": true})
}

// markIndexUnopenable is storage.MarkIndexUnopenable, a variable so a test can
// make the write fail.
var markIndexUnopenable = storage.MarkIndexUnopenable

// markUnopenable leaves the stale-index marker for the dataservice after an open
// panicked. The panic leaves the bolt file locked by this process, so the
// dataservice's own check of the index times out on it and takes that for an
// index in use; the marker is what tells it to rebuild. A failure to write it is
// logged once, however many files panic: the webserver may be running with a
// read-only data folder, and the repair then waits for the next publish.
func (c *Cache) markUnopenable(path string, fi os.FileInfo, haveFile bool, cause any) {
	if !haveFile {
		fi = nil
	}
	reason := fmt.Sprintf("the webserver could not open the index at %s: %v", path, cause)
	if err := markIndexUnopenable(reason, fi); err != nil {
		if !c.markWarned {
			c.markWarned = true
			logging.Error("Could not leave the %s marker asking the dataservice to rebuild the index: %v", storage.IndexStaleFileName, err)
		}
		return
	}
	logging.Warning("Left the %s marker; the dataservice rebuilds the index from assets.json and republishes it", storage.IndexStaleFileName)
}

// keepOnFault reports whether the previously loaded value of a metadata file
// should stand in for one that could not be read: true unless the file is gone.
// The first time a file fails with a given error it is logged; the same error at
// the next refresh is not.
func (c *Cache) keepOnFault(name string, err error) bool {
	if errors.Is(err, fs.ErrNotExist) {
		delete(c.warned, name)
		return false
	}
	if c.warned == nil {
		c.warned = map[string]string{}
	}
	if c.warned[name] != err.Error() {
		c.warned[name] = err.Error()
		logging.Error("%s could not be read; keeping the last good copy: %v", name, err)
	}
	return true
}

func (c *Cache) clearFault(name string) { delete(c.warned, name) }

// Field weights shared by every text query textQuery
// and phraseQuery (search.go) build. Tags outweigh the rest because they are
// curated classification rather than prose - a hit there is a stronger
// signal than one in a description that merely mentions the word - and
// title beats description beats author because, in that order, that is how
// specific a match tends to be to what someone actually typed.
const (
	titleBoost       = 3
	descriptionBoost = 2
	authorBoost      = 1
	tagBoost         = 4
)

// fuzzyPrefixLen is the number of leading characters of a term that must match
// exactly before a typo is tolerated.
const fuzzyPrefixLen = 2

// queryAnalyzer is the analyzer the index applies to the text fields (bleve's
// default, "standard"). textQuery runs terms through it to find the ones the
// index drops entirely, such as stop words.
var queryAnalyzer = func() analysis.Analyzer {
	im := mapping.NewIndexMapping()
	a := im.AnalyzerNamed(im.DefaultAnalyzer)
	if a == nil {
		panic("cache: default analyzer not found")
	}
	return a
}()

// queryTerms returns the distinct terms the analyzer makes of s, in order.
// Splitting by analyzer rather than by whitespace keeps the query in step with
// the index: "pixel-art" is two terms, like "pixel art"; stop words such as
// "of" or "the" vanish, since the index holds no token for them; and a script
// without spaces, such as Chinese, yields the per-token terms it was indexed
// under. Repeats collapse to one.
func queryTerms(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, tok := range queryAnalyzer.Analyze([]byte(s)) {
		term := string(tok.Term)
		if !seen[term] {
			seen[term] = true
			out = append(out, term)
		}
	}
	return out
}

// textQuery requires every term of s to match in at least one text field: a
// conjunction over terms, each term a disjunction of an exact match and a
// light-typo match over the four fields. With anyWord set it is a disjunction
// over terms instead (the fallback for a query nothing satisfies as a whole),
// with the same per-term clauses and boosts. If s has no terms the query
// matches nothing, as a lone stop word always has.
func textQuery(s string, anyWord bool) query.Query {
	var terms []query.Query
	for _, word := range queryTerms(s) {
		exact := buildFieldQuery(word, 0, 0)
		exact.SetBoost(10)
		fuzzy := buildFieldQuery(word, 1, fuzzyPrefixLen)
		fuzzy.SetBoost(2)
		terms = append(terms, bleve.NewDisjunctionQuery(exact, fuzzy))
	}
	switch len(terms) {
	case 0:
		return bleve.NewMatchNoneQuery()
	case 1:
		return terms[0]
	}
	if anyWord {
		return bleve.NewDisjunctionQuery(terms...)
	}
	return bleve.NewConjunctionQuery(terms...)
}

// buildFieldQuery builds a disjunction over Title, Description, Author and
// Tags for one term. fuzzyness is the edit distance bleve's MatchQuery allows
// (0 for an exact match) and prefixLen is how many leading characters must
// match exactly before fuzziness applies. Slugs in Tags are hyphenated
// ("pixel-art"), which the standard analyzer splits, so tags match by word.
func buildFieldQuery(term string, fuzzyness int, prefixLen int) *query.DisjunctionQuery {
	field := func(name string, boost float64) query.Query {
		q := bleve.NewMatchQuery(term)
		q.SetField(name)
		q.SetBoost(boost)
		if fuzzyness > 0 {
			q.SetPrefix(prefixLen)
			q.SetFuzziness(fuzzyness)
		}
		return q
	}
	return bleve.NewDisjunctionQuery(
		field("Title", titleBoost),
		field("Description", descriptionBoost),
		field("Author", authorBoost),
		// Tags are curated classification rather than prose, so a hit here
		// is a stronger signal than one in a description.
		field("Tags", tagBoost),
	)
}

// Both entry points this file used to expose - QueryCache and Page - are now
// one Find in search.go, because tags, price and ordering apply equally to a
// search and to a browse.
