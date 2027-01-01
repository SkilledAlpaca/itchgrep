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
	"itchgrep/internal/listings"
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
	"sync/atomic"
	"time"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/analysis"
	"github.com/blevesearch/bleve/v2/mapping"
	"github.com/blevesearch/bleve/v2/search/query"
	bolt "go.etcd.io/bbolt"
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
	// src is where the listings are: all of them in memory, or ids in memory and
	// the text on disk (see listSource). A listing's position in it is its number
	// in everything else the dataset keeps.
	src   listSource
	index bleve.Index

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

	// damaged is set once a page of this dataset has left a damaged listing out,
	// and detailsFault when details.dat was there and could not be used. While
	// either is set the answers are short of what the data should give, so
	// nothing that shows them may be cached (Cache.Uncacheable). Both end with
	// the next dataset, which is what the repair publishes.
	damaged      atomic.Bool
	detailsFault bool
	// indexFault is set when a search of the index faulted (see indexSearch).
	indexFault atomic.Bool
	// damageOwner names the dataset a damaged listing read from this dataset's
	// listings file is charged to, which is this one; a dataset that keeps the
	// file of the one before takes it over.
	damageOwner *atomic.Pointer[dataset]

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

	// lastSkip is when a page last left a damaged listing out, as Unix
	// nanoseconds, zero if none has (see NoStore).
	lastSkip atomic.Int64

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

	// statusMu guards refused, why the newest data is not being served.
	statusMu sync.Mutex
	refused  string

	// damageMu guards the rate limit of the damaged-listing log.
	damageMu      sync.Mutex
	damageLogged  time.Time
	damageSkipped int

	// poisoned are the bolt files an open panicked on. The panic leaves a
	// descriptor nobody can close, which still holds its lock on the file. A
	// second read-only open would share that lock and read the same damage again,
	// and the dataservice's read-write open would wait out its lock timeout, so
	// the file is not opened again. Only touched by doRefresh.
	poisoned []os.FileInfo
	// markWarned is set once a stale-index marker could not be written, so the
	// failure is logged once and not for each file that panics.
	markWarned bool
	// listingsMarks counts the markers markListingsFault has asked for, and
	// marksMu guards it: a request that meets a damaged listing asks too.
	marksMu       sync.Mutex
	listingsMarks int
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
		users: new(sync.WaitGroup),
		hits:  newHitCache(hitCacheSize),
		sims:  newHitCache(simCacheSize),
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
	// owner is the Cache the view was taken from, so that a request that meets a
	// damaged index can ask for its repair.
	owner *Cache
}

func (c *Cache) view() (v *view, done func()) {
	c.cacheLock.RLock()
	defer c.cacheLock.RUnlock()
	d := c.cur
	d.users.Add(1)
	return &view{dataset: d, slots: c.slots, simSlots: c.simSlots, pageSize: c.pageSize, owner: c}, d.users.Done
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
	return hasRecency && kind != models.KindGames && !models.IsMoreKind(kind)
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

// Dataset is what the loaded dataset offers: its details, categories, and
// capabilities, for the pages that describe the controls the data can honor.
func (c *Cache) Dataset() DatasetInfo {
	return c.current().info()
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
	for _, p := range []string{filepath.Join(storage.Dir(), storage.DataFileName), storage.IndexPath(), filepath.Join(storage.IndexPath(), "store", "root.bolt"), filepath.Join(storage.IndexPath(), listings.FileName)} {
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
	closeSource(old.src)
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
	return d.index != nil && d.loaded()
}

// refreshGCPercent is the GC percentage in force while a refresh builds a
// dataset: a collection every time the heap has grown by this share of what
// survived the last one, against the default 100.
const refreshGCPercent = 20

// doRefresh performs the actual reload. The multi-MB download and
// bleve.Open happen without holding cacheLock; the write lock is taken only
// to swap the pointers in. On any failure the previously-loaded index/data
// remain untouched and keep serving.
func (c *Cache) doRefresh() error {
	// While the new dataset is built the old one is still live, so the heap is
	// about to double. At the default setting the runtime lets it grow to twice
	// its live size before it collects, and that slack - garbage nobody needs
	// but nobody has collected - is what took a swap to the container's limit.
	// Collecting more often for the length of a refresh trades some background
	// CPU, during the one minute in a week the heap is changing, for a lower
	// peak. Put back as the refresh ends, however it ends.
	defer debug.SetGCPercent(debug.SetGCPercent(refreshGCPercent))
	if err := refreshStartHook(); err != nil {
		return err
	}

	// The dataservice publishes by renaming a new directory over the old one, so
	// a publish that lands while the index and its listings.dat are being opened
	// can leave one of them from the old directory and one from the new. That is
	// noticed after both are open (errReplaced) and the refresh begins again, on
	// the directory that is there now. A few tries: publishes are minutes apart.
	for try := 0; ; try++ {
		err := c.refreshOnce()
		if errors.Is(err, errReplaced) && try+1 < maxReplacedTries {
			logging.Info("The index was replaced while it was being opened; starting over")
			continue
		}
		return err
	}
}

// refreshStartHook runs at the start of every refresh, with the lowered GC
// percentage already in force. A variable so that a test can look at the
// percentage, fail the refresh or make it panic.
var refreshStartHook = func() error { return nil }

// mapDocuments is buildDocMap, a variable so that a test can make the mapping fail.
var mapDocuments = buildDocMap

// betweenOpensHook runs after listings.dat is opened and before the index is. A
// variable so that a test can publish at that moment.
var betweenOpensHook = func() {}

// maxReplacedTries is how many times a refresh starts over for a replaced index.
const maxReplacedTries = 3

// errReplaced is what refreshOnce returns when the index directory was replaced
// between opening its two halves.
var errReplaced = errors.New("cache: the index directory was replaced while it was being opened")

// ErrFallbackRefused is returned by a refresh that did not load a new dataset
// because it could only do so from assets.json, which at this size would need
// more memory than the dataset being served and the new one can share.
var ErrFallbackRefused = errors.New("cache: not loading a large assets.json beside the dataset being served")

// largeFallbackBytes is the size of assets.json above which a refresh does not
// read it into memory while another dataset is being served. Read whole, it takes
// roughly five times its size (the decoded listings with their strings), and
// beside the dataset in use that is what took a swap at 2.2 million listings
// (about 1.2 GB of assets.json) over a 3 GB limit. 300 MB is 500 thousand
// listings, where the two together still fit comfortably. With nothing served
// there is nothing to protect and any size loads.
//
// A variable so that a test can lower it.
var largeFallbackBytes int64 = 300 << 20

// refreshOnce is one try at doRefresh's work.
func (c *Cache) refreshOnce() error {
	// we fetch this here already, since we can just stop if we fail to fetch even this
	newServerUpdateTime, err := storage.GetAssetsUpdateTime()
	if err != nil {
		return fmt.Errorf("storage.GetAssetsUpdateTime: %w", err)
	}

	// Open the published index in place. There is no copy: the dataservice
	// publishes by renaming a new directory over the old one, so this open
	// resolves to the new inode while the currently-live index below keeps
	// serving from the old one, which stays valid until we close it.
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

	// The listings come from listings.dat in the index directory when there is a
	// usable one, and from assets.json when there is not (an index published by
	// an older build, or a file that is damaged: see openListings). A dataset
	// that already holds listings.dat of the index being kept has them still:
	// listings.dat was published with that index, and assets.json is only
	// rewritten around it for tags it already carries.
	liveFile, _ := live.src.(*listings.File)
	keepListings := reuse && liveFile != nil
	var (
		file    *listings.File
		cols    *listings.Columns
		newData []models.Asset
		// owner is the dataset this refresh builds, once it exists; a listing found
		// damaged is charged to it and not to whatever is live by then.
		owner = new(atomic.Pointer[dataset])
	)
	if !keepListings {
		file, cols = c.openListings(indexPath)
		if file != nil {
			file.OnDamage = func(pos int, err error) { c.onDamage(owner.Load(), pos, err) }
		}
	}
	// What a refresh that stops here must put back: the listings it opened.
	closeFile := func() {
		if file != nil {
			_ = file.Close()
		}
	}

	betweenOpensHook()
	preFetchTime := time.Now()
	newIndex := liveIndex
	if reuse {
		logging.Info("Index %s is the one already open; keeping it", indexPath)
	} else {
		newIndex, err = c.openGuarded(indexPath)
		if err != nil {
			closeFile()
			return fmt.Errorf("bleve.OpenUsing %s: %w", indexPath, err)
		}
		logging.Info("Opened index %s in %v", indexPath, time.Since(preFetchTime))
	}
	closeIndex := func() {
		if !reuse {
			_ = newIndex.Close()
		}
	}
	// A publish that replaced the directory between the two opens leaves the
	// listings from one build and the index from another. Looked at again here,
	// with both open, so that the refresh can start over on what is there now.
	if !reuse {
		if again, err := os.Stat(indexPath); err != nil || !os.SameFile(info, again) {
			closeFile()
			closeIndex()
			return errReplaced
		}
	}
	// The file has to be this index's: the same build, and so the same number
	// of entries. Anything else, a file restored from a backup or left by another
	// build, is not read, however well formed it is.
	if file != nil {
		if why := listingsMismatch(newIndex, file); why != "" {
			c.warnOnce(listings.FileName+" match", why, func() {
				logging.Warning("%s in %s is not this index's: %s; reading assets.json instead", listings.FileName, indexPath, why)
			})
			c.markListingsFault(indexPath, "listings.dat is not this index's: "+why)
			closeFile()
			file, cols = nil, nil
		} else {
			delete(c.warned, listings.FileName+" match")
		}
	}
	if file == nil && !keepListings {
		if err := c.allowFallback(live); err != nil {
			closeIndex()
			return err
		}
		var err error
		if newData, err = loadAssets(); err != nil {
			closeIndex()
			return err
		}
	}
	if file == nil && !keepListings {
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
	}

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

	// Derived from the listings and the same rates the index was priced with,
	// outside the write lock like the rest of the per-refresh work.
	var (
		newSrc               listSource
		newEngine            *engine
		newDocs              *docMap
		newVis               *visible
		newTagCatalog        map[string]int64
		newKindCatalog       map[string]map[string]int64
		hasRecency, hasGames bool
	)
	if keepListings {
		newSrc, newEngine, newDocs = live.src, live.eng, live.docs
		newTagCatalog, newKindCatalog = live.tagCatalog, live.kindCatalog
		newVis = live.vis
		hasRecency, hasGames = live.hasRecency, live.hasGames
	} else {
		if file != nil {
			newSrc = file
		} else {
			newSrc = newMemList(newData)
			cols = listings.Compute(len(newData), func(i int) *models.Asset { return &newData[i] }, newRates)
		}
		newEngine = engineFromColumns(cols)
		var err error
		newDocs, err = mapDocuments(newIndex, newSrc, cols.Pop, newEngine, hasPriceBands, indexHasFirstSeen(newIndex))
		if err != nil {
			// A dataset the cache cannot trust is not served. What is loaded keeps
			// serving, and the index just opened is not kept either.
			closeFile()
			if !reuse {
				_ = newIndex.Close()
			}
			return err
		}
		// Counted here with the other per-refresh work, outside the write lock.
		if file != nil {
			newTagCatalog, newKindCatalog = newEngine.tagHistogram(), newEngine.kindHistograms()
		} else {
			newTagCatalog, newKindCatalog = tagHistogram(newData), kindHistograms(newData)
		}
		newVis = buildVisible(newEngine)
		hasRecency, hasGames = newEngine.ranked, newEngine.games > 0
		// What the engine did not keep (popularity, recency, titles) goes now,
		// not when the swap finishes: this is the moment two datasets are
		// loaded at once.
		cols = nil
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
		src:             newSrc,
		index:           newIndex,
		eng:             newEngine,
		docs:            newDocs,
		vis:             newVis,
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
		hasGames:        hasGames,
		dataUpdatedTime: newServerUpdateTime,
		crawledTime:     newCrawledTime,
	}
	if keepListings {
		next.detailsFault = live.detailsFault
		next.damaged.Store(live.damaged.Load())
		next.indexFault.Store(live.indexFault.Load())
		// The file is the live dataset's, read through its owner pointer, which
		// now names the dataset that keeps it.
		if live.damageOwner != nil {
			owner = live.damageOwner
		}
	} else if file != nil {
		next.detailsFault = file.DetailsProblem != nil
	}
	next.damageOwner = owner
	owner.Store(next)
	c.cacheLock.Lock()
	old := c.cur
	c.cur = next
	c.cacheLock.Unlock()
	c.setRefused("")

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

// loadAssets reads the published assets.json, the whole of it into memory.
func loadAssets() ([]models.Asset, error) {
	start := time.Now()
	data, err := storage.GetAssets()
	if err != nil {
		return nil, fmt.Errorf("storage.GetAssets: %w", err)
	}
	if data == nil {
		return nil, errors.New("cache: storage.GetAssets returned no data")
	}
	logging.Info("Fetched %d assets in %v", len(data), time.Since(start))
	return data, nil
}

// openListings opens the listings.dat published inside the index directory, and
// returns it with the columns it holds. It returns nothing, and the refresh
// reads assets.json as it always did, when there is none (an index published
// before listings.dat existed), when it is damaged or cut short, or when it is
// of a newer format than this build reads. The first is routine and logged
// quietly; the others are logged once for as long as the same file stays that
// way, as the metadata files are, since each means the dataservice should
// publish again.
func (c *Cache) openListings(indexPath string) (*listings.File, *listings.Columns) {
	start := time.Now()
	f, cols, err := listings.Open(filepath.Join(indexPath, listings.FileName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			logging.Info("No %s in %s; reading assets.json", listings.FileName, indexPath)
			delete(c.warned, listings.FileName)
			return nil, nil
		}
		if c.warned == nil {
			c.warned = map[string]string{}
		}
		if c.warned[listings.FileName] != err.Error() {
			c.warned[listings.FileName] = err.Error()
			logging.Warning("%s in %s cannot be used, reading assets.json instead: %v", listings.FileName, indexPath, err)
		}
		if !errors.Is(err, listings.ErrNewerVersion) {
			c.markListingsFault(indexPath, "listings.dat cannot be used: "+err.Error())
		}
		return nil, nil
	}
	delete(c.warned, listings.FileName)
	if f.DetailsProblem != nil {
		if c.warned == nil {
			c.warned = map[string]string{}
		}
		if c.warned[listings.DetailsFileName] != f.DetailsProblem.Error() {
			c.warned[listings.DetailsFileName] = f.DetailsProblem.Error()
			logging.Warning("%s in %s cannot be used, so the page details are off until the next publish: %v", listings.DetailsFileName, indexPath, f.DetailsProblem)
		}
		// Not left to the dataservice's next look, hours away: the repair that
		// rebuilds the index writes the details file again.
		c.markListingsFault(indexPath, listings.DetailsFileName+" cannot be used: "+f.DetailsProblem.Error())
	} else {
		delete(c.warned, listings.DetailsFileName)
	}
	logging.Info("Read %d listings from %s in %v", f.Len(), listings.FileName, time.Since(start))
	return f, cols
}

// closeSource closes a dataset's listings once nothing is reading them.
func closeSource(src listSource) {
	if src == nil {
		return
	}
	if err := src.Close(); err != nil {
		logging.Error("Failed to close the listings: %v", err)
	}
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
		closeSource(d.src)
		// Nothing refers to the old listings now, but the runtime keeps their
		// memory for the next collection and hands it back to the system
		// only gradually. Left alone, each swap starts from a higher
		// footprint than the last, and the next one is the one that reaches
		// the container's limit. Dropped here, after the index is closed, so
		// that one pass returns the listings and the index's memory together.
		d = nil
		debug.FreeOSMemory()
	}()
}

// openGuarded opens the index at path, refusing at once a bolt file an earlier
// open panicked on, and turning a panic into an error that marks the file.
func (c *Cache) openGuarded(path string) (idx bleve.Index, err error) {
	boltFile := filepath.Join(path, "store", "root.bolt")
	fi, statErr := os.Stat(boltFile)
	if statErr == nil {
		for _, p := range c.poisoned {
			if os.SameFile(p, fi) {
				return nil, fmt.Errorf("index file %s is still locked by an open that panicked; a new publish, or a restart if it was repaired in place, is needed", boltFile)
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
	idx, err = openIndex(path, map[string]interface{}{"bolt_timeout": indexOpenTimeout, "read_only": true})
	// An index that fails to open, a cut-short segment for one, is not seen as
	// broken by the dataservice, whose own open finds the bolt file locked (by
	// this process, which keeps it after a failed open) and takes it for an index
	// in use. The marker is what tells it to rebuild. A lock held by another
	// process (the dataservice itself, a moment) and a missing file are not damage;
	// and the marker names the bolt file, so a publish that replaces it outdates
	// the marker, and at most maxListingsMarks are left by this process.
	if err != nil && statErr == nil && !errors.Is(err, bolt.ErrTimeout) && !errors.Is(err, fs.ErrNotExist) {
		c.markListingsFault(path, fmt.Sprintf("the webserver could not open the index at %s: %v", path, err))
	}
	return idx, err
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

// markListingsFault leaves the stale-index marker for the dataservice when the
// published listings.dat is not usable with its index, so that it rebuilds the
// pair without waiting for its next look. The case it is for is a listings.dat
// and listings.build restored together over a newer index: both agree with each
// other, so the dataservice sees nothing wrong, and only this side can tell. The
// webserver mounts the data directory read-write (docker-compose.yml), and a
// failure to write is logged once, as for an index that cannot be opened. A
// marker names the index file, so a publish that replaces the index outdates it,
// and a process leaves at most maxListingsMarks of them, so a pair that stays
// wrong after a rebuild cannot keep the dataservice rebuilding.
func (c *Cache) markListingsFault(indexPath, why string) {
	c.marksMu.Lock()
	defer c.marksMu.Unlock()
	if c.listingsMarks >= maxListingsMarks {
		return
	}
	c.listingsMarks++
	fi, err := os.Stat(filepath.Join(indexPath, "store", "root.bolt"))
	if err != nil {
		fi = nil
	}
	if err := markIndexUnopenable(why, fi); err != nil {
		if !c.markWarned {
			c.markWarned = true
			logging.Error("Could not leave the %s marker asking the dataservice to rebuild the index: %v", storage.IndexStaleFileName, err)
		}
		return
	}
	logging.Warning("Left the %s marker; the dataservice rebuilds the index and listings.dat from assets.json", storage.IndexStaleFileName)
}

// maxListingsMarks is how many times one process asks for a rebuild because of
// its listings.dat.
const maxListingsMarks = 3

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

// listingsMismatch says why f is not the listings of idx, or "" when it is. The
// build id both carry is what ties them; the count is checked as well, since a
// file that matches in id and not in count is damaged.
func listingsMismatch(idx bleve.Index, f *listings.File) string {
	raw, err := idx.GetInternal(storage.BuildIDKey)
	if err != nil {
		return fmt.Sprintf("the index's build id cannot be read: %v", err)
	}
	id, ok := listings.ParseBuildID(string(raw))
	if !ok {
		return "the index carries no build id (it was built before listings.dat, or by a build that did not write one)"
	}
	if id != f.Build() {
		return "it is from another build than the index"
	}
	if docs, err := idx.DocCount(); err != nil || docs != uint64(f.Len()) {
		return fmt.Sprintf("it holds %d listings and the index %d documents (%v)", f.Len(), docs, err)
	}
	return ""
}

// warnOnce runs log unless the last problem noted under name was this very one,
// so a file that stays wrong is reported once rather than at every refresh.
func (c *Cache) warnOnce(name, problem string, log func()) {
	if c.warned == nil {
		c.warned = map[string]string{}
	}
	if c.warned[name] != problem {
		c.warned[name] = problem
		log()
	}
}

// allowFallback says whether a refresh may read assets.json into memory, as it
// has to when there is no usable listings.dat. It may when nothing is being
// served, at any size, and when the file is small. With a dataset being served
// and a large assets.json it may not (see largeFallbackBytes): the refresh stops,
// what is served stays served, and the refusal is logged at ERROR once and shown
// by Cache.Status. It is tried again when the files change (see refreshKey), and
// then also when the dataservice publishes a listings.dat that works.
func (c *Cache) allowFallback(live *dataset) error {
	if !live.loaded() {
		return nil
	}
	fi, err := os.Stat(filepath.Join(storage.Dir(), storage.DataFileName))
	if err != nil || fi.Size() <= largeFallbackBytes {
		return nil
	}
	why := fmt.Sprintf("the published index has no usable %s and assets.json is %d MB, too large to read into memory beside the data being served (the limit is %d MB); still serving the previous data. Run rebuild-index in the data service", listings.FileName, fi.Size()>>20, largeFallbackBytes>>20)
	if _, _, err := storage.ReadListingsBuild(storage.IndexPath()); errors.Is(err, storage.ErrListingsUnsupported) {
		// The data service published it that way on purpose, so running it again
		// gives the same answer.
		why = fmt.Sprintf("the published list has ids that %s cannot hold (an id that is not a plain number, or one listed twice) and assets.json is %d MB, too large to read into memory beside the data being served (the limit is %d MB); still serving the previous data. rebuild-index does not help: the ids in the data have to be fixed", listings.FileName, fi.Size()>>20, largeFallbackBytes>>20)
	}
	c.warnOnce("fallback refused", why+fmt.Sprint(fi.ModTime().UnixNano()), func() { logging.Error("Not loading the new data: %s", why) })
	c.setRefused(why)
	return fmt.Errorf("%w: %s", ErrFallbackRefused, why)
}

// Status is how the cache loaded what it serves, for the readiness page.
type Status struct {
	// Source is "file" when the listings are read from listings.dat as pages ask,
	// "memory" when they were loaded from assets.json, and "" when nothing is
	// loaded.
	Source string
	// Refused is why the newest published data is not being served, or "".
	Refused string
}

// Status reports the load mode and whether an update was refused.
func (c *Cache) Status() Status {
	var s Status
	switch c.current().src.(type) {
	case *listings.File:
		s.Source = "file"
	case *memList:
		s.Source = "memory"
	}
	c.statusMu.Lock()
	s.Refused = c.refused
	c.statusMu.Unlock()
	return s
}

func (c *Cache) setRefused(why string) {
	c.statusMu.Lock()
	c.refused = why
	c.statusMu.Unlock()
}

// damageLogEvery is how often a damaged listing is logged however many are met.
var damageLogEvery = time.Minute

// DamageWindow is how long after a page leaves a damaged listing out a response
// still counts as one that may have done so (see NoStore).
var DamageWindow = 5 * time.Second

// onDamage is told by the listings file of a record it left out of a page. One
// bad record can be on many pages, so the log is limited to one line a minute
// with the number left out since the last.
func (c *Cache) onDamage(d *dataset, pos int, err error) {
	c.lastSkip.Store(time.Now().UnixNano())
	// The first damaged listing of a dataset asks the dataservice to rebuild
	// listings.dat now, and not at its next scheduled look, hours away. Once: the
	// dataset stays marked until a new one replaces it, and a process asks at
	// most maxListingsMarks times in all. It is the dataset whose file was read,
	// which a refresh may already have replaced as the live one.
	if d != nil && !d.damaged.Swap(true) {
		c.markListingsFault(storage.IndexPath(), fmt.Sprintf("listings.dat has a damaged listing at position %d: %v", pos, err))
	}
	c.damageMu.Lock()
	c.damageSkipped++
	if time.Since(c.damageLogged) < damageLogEvery {
		c.damageMu.Unlock()
		return
	}
	n := c.damageSkipped
	c.damageSkipped, c.damageLogged = 0, time.Now()
	c.damageMu.Unlock()
	logging.Error("Left a damaged listing out of a page (%d since the last report, this one at position %d): %v. The data service has been asked to rebuild listings.dat", n, pos, err)
}

// Uncacheable reports whether the loaded data is giving answers short of what it
// should: a page has left a damaged listing out, or the page details are off
// because details.dat could not be used. A response that shows such an answer
// must not be kept long by a browser or an edge cache, or the gap would outlast
// the repair; NoStore says which of them must not be kept at all.
func (c *Cache) Uncacheable() bool {
	return c.current().damaged.Load() || c.DetailsOff()
}

// NoStore reports whether a response made now must not be kept at all: the page
// details are off, or a record was left out of some response within DamageWindow
// (this one, or one running beside it). Any other response made while
// Uncacheable is whole and may be kept briefly.
func (c *Cache) NoStore() bool {
	if c.DetailsOff() {
		return true
	}
	last := c.lastSkip.Load()
	return last != 0 && time.Since(time.Unix(0, last)) < DamageWindow
}

// DetailsOff reports whether details.dat was published but could not be used, so
// every filter or sort that needs the page details answers with nothing.
func (c *Cache) DetailsOff() bool {
	return c.current().detailsFault
}
