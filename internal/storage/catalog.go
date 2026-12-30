package storage

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	bolt "go.etcd.io/bbolt"
)

// The full catalog scan (ADR 0017) keeps its state in one bbolt file,
// catalog.db: every game link the sitemap lists, the queue of pages still to be
// read, and what each read found. It is a file of its own, not part of the
// published dataset: the scan can run for a week, a publish only reads it, and
// a missing file means there is no catalog and every publish works as it did
// before.
//
// bbolt locks its file for as long as it is open, so the scan opens it only to
// plan a batch or to save one and closes it in between. A publish that opens it
// during a scan waits for the current save, which takes a moment, not for the
// scan.

const (
	// CatalogFileName is the catalog's file in the data directory.
	CatalogFileName = "catalog.db"

	catalogScanLockFileName = "catalog-scan.lock"

	// catalogFormat is the layout version kept in the meta bucket. A file with a
	// higher number was written by a newer build and is not touched.
	catalogFormat = 1

	// CatalogMaxFails is how many failed attempts a page gets before it stops
	// being retried and keeps its last failure as its outcome.
	CatalogMaxFails = 3
)

// CatalogOpenTimeout is how long an open waits for another process's lock on
// the file. A save is a fraction of a second, so this is generous; a variable so
// a test can shorten it.
var CatalogOpenTimeout = 30 * time.Second

// What a read of one listing page found, as stored. Only CatalogOK is ever
// published.
const (
	CatalogOK         = "ok"
	CatalogGone       = "gone"       // 404 or 410
	CatalogRestricted = "restricted" // a page with an id but no info panel, such as a content warning
	CatalogNoIndex    = "noindex"    // the page asks not to be indexed
	CatalogNoPanel    = "nopanel"    // a 200 with no id: a challenge page or changed markup
	CatalogFailed     = "failed"     // an error or an unexpected status
	CatalogRejected   = "rejected"   // the link or a redirect was not allowed

	// CatalogRefused is a page the site refused or could not serve every time the
	// scan asked in one run. It is final, never published, and "-retry" accepts it.
	CatalogRefused = "refused"
)

// Where a record came from.
const (
	CatalogSourcePage   = "page"   // the listing's own page was read
	CatalogSourceBrowse = "browse" // copied from the published dataset; the page was never read
)

// CatalogCategoryGames is the category of a listing with no Category row.
const CatalogCategoryGames = "games"

var (
	bucketLinks = []byte("links")
	bucketTodo  = []byte("todo")
	bucketPages = []byte("pages")
	bucketMeta  = []byte("meta")
	keyMeta     = []byte("state")
)

// CatalogRecord is what is known about one listing. The link is the key it is
// stored under and is not repeated in the value. The field names are short
// because a full catalog holds about 2.2 million of them.
type CatalogRecord struct {
	Link           string `json:"-"`
	ID             string `json:"i"`
	Title          string `json:"t"`
	Author         string `json:"a,omitempty"`
	Description    string `json:"d,omitempty"`
	Thumb          string `json:"h,omitempty"`
	Price          string `json:"p,omitempty"`
	PayWhatYouWant bool   `json:"w,omitempty"`
	Category       string `json:"c,omitempty"`
	Genre          string `json:"g,omitempty"`
	Slugs          string `json:"s,omitempty"` // tag and genre slugs, sorted, space separated
	Ratings        int    `json:"r,omitempty"`
	At             int64  `json:"u,omitempty"` // unix seconds of the last read
	Outcome        string `json:"o"`
	Fails          int    `json:"f,omitempty"` // failed attempts so far
	Source         string `json:"x,omitempty"` // CatalogSourcePage when empty

	// Recheck marks a record that "-retry" put back in the queue. The old answer
	// stays, so an opt-out (noindex, gone) is not forgotten while the page waits
	// for another read; copying the published listings never replaces it, and only
	// a completed read, which saves a new record, clears the mark.
	Recheck bool `json:"k,omitempty"`

	// Found is when, in unix seconds, a daily or weekly browse read of the newest
	// views first found the listing (ADR 0018). It is zero for a copy of the
	// published dataset and for a listing the full scan read, so it tells a
	// listing that was seen on the site's browse pages from one that was seeded or
	// scanned. An older build ignores it.
	Found int64 `json:"n,omitempty"`

	// Sighted is when, in unix seconds, a browse read last saw a listing that has
	// Found set. It stays set after ClearFound, which tells a listing found before
	// from one that was only ever copied, and it says which of two found records
	// that share an id was seen last. It is zero for everything else, and an older
	// build ignores it.
	Sighted int64 `json:"y,omitempty"`

	// Details is the version of the page details the record holds (ADR 0020): zero
	// for a record whose page was read before they were saved, or never read, and
	// CatalogDetailsVersion for a page read by this build. The fields below are
	// omitted when the page did not say, and an older build ignores all of them.
	Details       int    `json:"v,omitempty"`
	Score         int    `json:"q,omitempty"`  // the average rating in tenths, 1 to 50; zero when unknown
	Status        string `json:"e,omitempty"`  // as the page shows it
	Platforms     string `json:"l,omitempty"`  // comma separated names
	Engine        string `json:"m,omitempty"`  // the Made with row, comma separated
	License       string `json:"z,omitempty"`  // asset and code license, joined with "; "
	Session       string `json:"j,omitempty"`  // the average session, as the page shows it
	Languages     string `json:"lg,omitempty"` // comma separated names
	Inputs        string `json:"in,omitempty"`
	Accessibility string `json:"ac,omitempty"`
	Published     int64  `json:"dp,omitempty"` // unix seconds
	Updated       int64  `json:"du,omitempty"`
	Released      int64  `json:"dr,omitempty"`

	// Reread marks a page that "-details" put back in the queue to read again for
	// its details. The old answer stays and is still published, and only a
	// completed read, which saves a new record, clears the mark. Unlike Recheck it
	// leaves the record in the published data.
	Reread bool `json:"rd,omitempty"`
}

// CatalogDetailsVersion is the Details number of a page read with the details of
// ADR 0020.
const CatalogDetailsVersion = 1

// carryDetails copies the page details and the Reread mark of old into r, for a
// record that replaces one without discarding them.
func (r *CatalogRecord) carryDetails(old CatalogRecord) {
	r.Details, r.Score, r.Status, r.Platforms, r.Engine = old.Details, old.Score, old.Status, old.Platforms, old.Engine
	r.License, r.Session, r.Languages, r.Inputs, r.Accessibility = old.License, old.Session, old.Languages, old.Inputs, old.Accessibility
	r.Published, r.Updated, r.Released, r.Reread = old.Published, old.Updated, old.Released, old.Reread
}

// HasDetails reports whether the record's page was read with the details.
func (r CatalogRecord) HasDetails() bool { return r.Details >= CatalogDetailsVersion }

// FoundCountsAsListed says whether a found record that the sitemap does not list
// counts as listed anyway, so a listing the site shows today is not dropped while
// the sitemap, which lags by days, catches up. hasLink says the catalog holds a link
// entry for it.
//
//   - No link entry: it counts. Age alone never drops it, because that could remove
//     live games the sitemap misses.
//   - A link entry before the first complete read: it counts, as LinkStates does,
//     because nothing can yet say the link dropped out.
//   - A link entry after that: the sitemap listed it and dropped it, so it does not.
func (m CatalogMeta) FoundCountsAsListed(rec CatalogRecord, hasLink bool) bool {
	if !rec.IsFound() {
		return false
	}
	if hasLink {
		return m.Gen == 0
	}
	return true
}

// ClearFound clears the Found mark of the records under the given links, for the
// listings a run removed from the published data, so they are not added again
// until a browse read sights them again. The records stay, and a cleared one that
// still waited in the queue for a page read leaves it. It returns how many it cleared.
func (c *Catalog) ClearFound(links []string) (cleared int, err error) {
	err = c.update(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		for _, raw := range links {
			link, ok := NormalizeLink(raw)
			if !ok {
				continue
			}
			key := []byte(link)
			stored := bk.pages.Get(key)
			if stored == nil {
				continue
			}
			var rec CatalogRecord
			if json.Unmarshal(stored, &rec) != nil || !rec.IsFound() {
				continue
			}
			if rec.Sighted == 0 {
				rec.Sighted = rec.Found
			}
			rec.Found = 0
			out, err := json.Marshal(rec)
			if err != nil {
				return err
			}
			if err := bk.pages.Put(key, out); err != nil {
				return err
			}
			cleared++
			if rec.IsBrowse() && !rec.Reread {
				if v := bk.links.Get(key); v != nil {
					if seq, _, ok := decodeLinkValue(v); ok {
						removed, err := todoDequeue(bk.todo, seq)
						if err != nil {
							return err
						}
						meta.Todo -= removed
					}
				}
			}
		}
		return writeMeta(tx, meta)
	})
	return cleared, err
}

// IsBrowse reports whether the record was copied from the published dataset.
func (r CatalogRecord) IsBrowse() bool { return r.Source == CatalogSourceBrowse }

// IsFound reports whether a daily or weekly browse read found the listing.
func (r CatalogRecord) IsFound() bool { return r.Found > 0 }

// retryable reports whether an attempt with this outcome may be tried again.
func catalogRetryable(outcome string) bool {
	return outcome == CatalogFailed || outcome == CatalogNoPanel
}

// final reports whether a record needs no further read.
func (r CatalogRecord) final() bool {
	if r.Recheck || r.Reread {
		return false
	}
	if r.IsBrowse() && r.IsFound() {
		// A browse read found it and nothing has read its page: a scan still reads
		// it, until the attempts a page gets are spent.
		return r.Fails >= CatalogMaxFails
	}
	if catalogRetryable(r.Outcome) {
		return r.Fails >= CatalogMaxFails
	}
	return true
}

// CatalogMeta is the catalog's own bookkeeping.
type CatalogMeta struct {
	Format int `json:"format"`

	// Gen is the number of the last complete sitemap generation, zero before the
	// first one. GenLinks is how many links it held. SitemapAt is when it was
	// read, in unix seconds.
	Gen       int   `json:"gen"`
	GenLinks  int   `json:"genLinks"`
	SitemapAt int64 `json:"sitemapAt"`

	// SitemapTriedAt is when the last sitemap read ended, complete or not, in
	// unix seconds. A read that failed is not tried again at once.
	SitemapTriedAt int64 `json:"sitemapTriedAt,omitempty"`

	// SitemapFailed names the files that failed in the read that started the
	// first generation, which is accepted with up to two of them. While it is
	// set, the scan reads the sitemap again every six hours; a complete read
	// clears it.
	SitemapFailed []string `json:"sitemapFailed,omitempty"`

	// NextSeq is the sequence number the next new link gets.
	NextSeq uint64 `json:"nextSeq"`

	// Links, Todo and Pages count the entries of the three buckets.
	Links int `json:"links"`
	Todo  int `json:"todo"`
	Pages int `json:"pages"`
}

// CatalogPath is where the catalog lives.
func CatalogPath() string { return pathTo(CatalogFileName) }

// CatalogExists reports whether a catalog file is there.
func CatalogExists() bool {
	_, err := os.Stat(CatalogPath())
	return err == nil
}

// Catalog is an open catalog file. Close it as soon as the work is done: it
// holds the file's lock.
type Catalog struct {
	db *bolt.DB
}

// guard runs fn and turns a panic into an error. bbolt asserts rather than
// returns on some structural damage, and a truncated or zeroed file makes it
// read outside what it has mapped, which ends the process unless the goroutine
// asks for a panic instead (the same care openIndexRecovering takes with the
// index). A catalog that is damaged this way is an error for the caller to
// handle, never a crash of the dataservice.
func guard(what string, fn func() error) (err error) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s panicked, the catalog file is damaged: %v", what, r)
		}
	}()
	return fn()
}

func (c *Catalog) view(fn func(tx *bolt.Tx) error) error {
	return guard("reading the catalog", func() error { return c.db.View(fn) })
}

func (c *Catalog) update(fn func(tx *bolt.Tx) error) error {
	return guard("writing the catalog", func() error { return c.db.Update(fn) })
}

// catalogBuckets holds the four buckets of an open transaction, or an error
// when the file has none of them: a valid bbolt file that is not a catalog.
type catalogBuckets struct{ links, todo, pages, meta *bolt.Bucket }

func bucketsOf(tx *bolt.Tx) (catalogBuckets, error) {
	b := catalogBuckets{tx.Bucket(bucketLinks), tx.Bucket(bucketTodo), tx.Bucket(bucketPages), tx.Bucket(bucketMeta)}
	if b.links == nil || b.todo == nil || b.pages == nil || b.meta == nil {
		return b, errors.New("the catalog file is missing its buckets")
	}
	return b, nil
}

// OpenCatalog opens the catalog for reading and writing, creating it when it is
// missing. It fails when another process keeps the file open for longer than
// CatalogOpenTimeout, and on a file written by a newer format or damaged.
func OpenCatalog() (c *Catalog, err error) {
	return OpenCatalogWithin(CatalogOpenTimeout)
}

// OpenCatalogWithin is OpenCatalog with its own wait for the file's lock, for a
// caller that has a deadline, such as the last save after a signal.
func OpenCatalogWithin(timeout time.Duration) (c *Catalog, err error) {
	if err := os.MkdirAll(Dir(), 0o755); err != nil {
		return nil, fmt.Errorf("os.MkdirAll: %w", err)
	}
	err = guard("opening the catalog", func() error {
		db, err := bolt.Open(CatalogPath(), 0o644, &bolt.Options{Timeout: timeout})
		if err != nil {
			return fmt.Errorf("opening %s: %w", CatalogPath(), err)
		}
		c = &Catalog{db: db}
		if err := c.init(); err != nil {
			c.Close()
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// OpenCatalogReadOnly opens an existing catalog for reading. A missing file is
// an error that satisfies errors.Is(err, os.ErrNotExist), which a publish takes
// to mean there is no catalog. It never creates or changes the file, and a file
// that is damaged or is not a catalog is an error.
func OpenCatalogReadOnly() (c *Catalog, err error) {
	if _, err := os.Stat(CatalogPath()); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	err = guard("opening the catalog", func() error {
		db, err := bolt.Open(CatalogPath(), 0o644, &bolt.Options{Timeout: CatalogOpenTimeout, ReadOnly: true})
		if err != nil {
			return fmt.Errorf("opening %s: %w", CatalogPath(), err)
		}
		c = &Catalog{db: db}
		var meta CatalogMeta
		err = c.view(func(tx *bolt.Tx) error {
			if _, err := bucketsOf(tx); err != nil {
				return err
			}
			m, err := readMeta(tx)
			meta = m
			return err
		})
		if err == nil && meta.Format > catalogFormat {
			err = fmt.Errorf("%s has format %d, newer than this build's %d", CatalogPath(), meta.Format, catalogFormat)
		}
		if err != nil {
			c.Close()
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Close releases the file.
func (c *Catalog) Close() error {
	return guard("closing the catalog", func() error { return c.db.Close() })
}

// WithCatalog opens the catalog, runs fn and closes it again, so a long job can
// hold the file only while it works.
func WithCatalog(fn func(*Catalog) error) error {
	c, err := OpenCatalog()
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(c)
}

// WithCatalogWithin is WithCatalog that waits at most timeout for the file's lock.
func WithCatalogWithin(timeout time.Duration, fn func(*Catalog) error) error {
	c, err := OpenCatalogWithin(timeout)
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(c)
}

func (c *Catalog) init() error {
	return c.update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bucketLinks, bucketTodo, bucketPages, bucketMeta} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return fmt.Errorf("creating bucket %s: %w", name, err)
			}
		}
		m, err := readMeta(tx)
		if err != nil {
			return err
		}
		if m.Format > catalogFormat {
			return fmt.Errorf("%s has format %d, newer than this build's %d; not touching it", CatalogPath(), m.Format, catalogFormat)
		}
		if m.Format == 0 {
			m.Format = catalogFormat
			return writeMeta(tx, m)
		}
		return nil
	})
}

func readMeta(tx *bolt.Tx) (CatalogMeta, error) {
	var m CatalogMeta
	b := tx.Bucket(bucketMeta)
	if b == nil {
		return m, nil
	}
	raw := b.Get(keyMeta)
	if raw == nil {
		return m, nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, fmt.Errorf("the catalog's meta record does not parse: %w", err)
	}
	return m, nil
}

func writeMeta(tx *bolt.Tx, m CatalogMeta) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return tx.Bucket(bucketMeta).Put(keyMeta, raw)
}

// Meta returns the catalog's bookkeeping.
func (c *Catalog) Meta() (CatalogMeta, error) {
	var m CatalogMeta
	err := c.view(func(tx *bolt.Tx) error {
		var err error
		m, err = readMeta(tx)
		return err
	})
	return m, err
}

// NormalizeLink is the form every link is stored in: the host in lower case, no
// query, no fragment and no trailing slash. The path keeps its case, which
// itch.io reads as it is written.
func NormalizeLink(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", false
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
	u.User = nil
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = strings.TrimRight(u.RawPath, "/")
	return u.String(), true
}

// A link's value is its sequence number and the sitemap generation it was last
// seen in.
func encodeLinkValue(seq uint64, gen int) []byte {
	v := make([]byte, 12)
	binary.BigEndian.PutUint64(v, seq)
	binary.BigEndian.PutUint32(v[8:], uint32(gen))
	return v
}

func decodeLinkValue(v []byte) (seq uint64, gen int, ok bool) {
	if len(v) != 12 {
		return 0, 0, false
	}
	return binary.BigEndian.Uint64(v), int(binary.BigEndian.Uint32(v[8:])), true
}

// todoKey inverts the sequence number so a cursor reads the newest links first:
// the sitemap lists listings oldest first, and a recent listing is the one most
// likely to be missing from everything else.
func todoKey(seq uint64) []byte {
	k := make([]byte, 8)
	binary.BigEndian.PutUint64(k, ^seq)
	return k
}

// todoDetailsKey is the queue key of a page that "-details" put back (ADR 0020):
// eight bytes of 0xFF, which no todoKey is longer than, then the todoKey. Keys
// sort bytewise, so a longer key with the same eight bytes first sorts after the
// largest todoKey there can be, and every page never read is handed out before
// any of these. Among themselves they keep the newest-first order. An older
// build reads them like any other entry, since the value is the link.
func todoDetailsKey(seq uint64) []byte {
	k := make([]byte, 16)
	for i := 0; i < 8; i++ {
		k[i] = 0xFF
	}
	binary.BigEndian.PutUint64(k[8:], ^seq)
	return k
}

// todoQueued reports whether the link with this sequence number waits in the
// queue under either key.
func todoQueued(tb *bolt.Bucket, seq uint64) bool {
	return tb.Get(todoKey(seq)) != nil || tb.Get(todoDetailsKey(seq)) != nil
}

// todoDequeue takes the link out of the queue under either key and returns how
// many entries it removed.
func todoDequeue(tb *bolt.Bucket, seq uint64) (removed int, err error) {
	for _, k := range [][]byte{todoKey(seq), todoDetailsKey(seq)} {
		if tb.Get(k) != nil {
			if err := tb.Delete(k); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}

// SitemapGeneration is the number a read that is in progress stamps on the
// links it sees: the generation after the last complete one.
func (m CatalogMeta) SitemapGeneration() int { return m.Gen + 1 }

// InSitemap reports whether a link last seen in generation seen still counts as
// listed: it was in the last complete generation or the one before it. A link
// missing from two complete generations in a row is treated as removed without
// reading its page. Before the first complete generation nothing counts.
func (m CatalogMeta) InSitemap(seen int) bool {
	return m.Gen > 0 && seen+1 >= m.Gen
}

// AddLinks records the links a sitemap read has seen, stamping each with gen.
// A link that is new gets the next sequence numbers, in the order given, and a
// place in the queue unless a record already says its page needs no read. It
// returns how many links were new.
func (c *Catalog) AddLinks(links []string, gen int) (added int, err error) {
	return c.addLinks(links, gen, false)
}

// addLinks is AddLinks; normalized says the links are in the form NormalizeLink
// gives already, which the sorted sitemap read has done when it collected them.
func (c *Catalog) addLinks(links []string, gen int, normalized bool) (added int, err error) {
	type entry struct {
		link string
		seq  uint64
	}
	err = c.update(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		lb, tb, pb := bk.links, bk.todo, bk.pages

		seen := make(map[string]struct{}, len(links))
		var fresh []entry
		var restamp []string
		for _, raw := range links {
			link, ok := raw, true
			if !normalized {
				link, ok = NormalizeLink(raw)
			}
			if !ok {
				continue
			}
			if _, dup := seen[link]; dup {
				continue
			}
			seen[link] = struct{}{}
			if lb.Get([]byte(link)) != nil {
				restamp = append(restamp, link)
				continue
			}
			fresh = append(fresh, entry{link: link, seq: meta.NextSeq})
			meta.NextSeq++
		}

		sort.Strings(restamp)
		for _, link := range restamp {
			old := lb.Get([]byte(link))
			seq, oldGen, ok := decodeLinkValue(old)
			if !ok {
				return fmt.Errorf("the catalog holds an unreadable entry for %s", link)
			}
			if oldGen == gen {
				continue
			}
			if err := lb.Put([]byte(link), encodeLinkValue(seq, gen)); err != nil {
				return err
			}
		}

		sort.Slice(fresh, func(i, j int) bool { return fresh[i].link < fresh[j].link })
		var queue []entry
		for _, e := range fresh {
			if err := lb.Put([]byte(e.link), encodeLinkValue(e.seq, gen)); err != nil {
				return err
			}
			meta.Links++
			added++
			if raw := pb.Get([]byte(e.link)); raw != nil {
				var rec CatalogRecord
				if json.Unmarshal(raw, &rec) == nil && rec.final() {
					continue
				}
			}
			queue = append(queue, e)
		}
		sort.Slice(queue, func(i, j int) bool { return queue[i].seq > queue[j].seq })
		for _, e := range queue {
			if err := tb.Put(todoKey(e.seq), []byte(e.link)); err != nil {
				return err
			}
			meta.Todo++
		}
		return writeMeta(tx, meta)
	})
	return added, err
}

// FinishSitemap closes a sitemap read that stamped its links with gen. total is
// how many links the read saw and complete says every file was read. The read
// becomes the new generation only when it is complete and holds at least 90% of
// the links the last one did; otherwise the links it found stay and the
// generation is left alone, so a partial read can neither start a generation
// nor make a listing look removed. The first generation also needs at least
// CatalogMinFirstGenLinks links, so a sitemap that is mostly empty on the very
// first read can't become the baseline. The time of the attempt is kept either
// way. It reports whether a new generation started.
func (c *Catalog) FinishSitemap(gen, total int, complete bool, at time.Time) (started bool, err error) {
	return c.FinishSitemapFailed(gen, total, complete, 0, at)
}

// CatalogFirstGenMaxFailedFiles is how many sitemap files may fail in the very
// first read for it to still become generation one, when it holds at least
// CatalogMinFirstGenLinks links. With about 27 files and a minimum of a million
// links, one or two missing files can't make the baseline wrong; waiting for a
// read where every file works could take weeks. Later generations need every file.
const CatalogFirstGenMaxFailedFiles = 2

// FinishSitemapFailed is FinishSitemap for a read in which failedFiles files
// failed: complete is false then. The first generation accepts up to
// CatalogFirstGenMaxFailedFiles failed files when the total passes the minimum.
func (c *Catalog) FinishSitemapFailed(gen, total int, complete bool, failedFiles int, at time.Time) (started bool, err error) {
	names := make([]string, failedFiles)
	for i := range names {
		names[i] = fmt.Sprintf("file %d", i+1)
	}
	return c.FinishSitemapNamed(gen, total, complete, names, at)
}

// FinishSitemapNamed is FinishSitemapFailed with the names of the files that
// failed. When the first generation starts with failed files, their names are
// kept in the meta record: the scan reads the sitemap again after six hours, and
// goes on doing so until a read is complete, which clears them.
func (c *Catalog) FinishSitemapNamed(gen, total int, complete bool, failed []string, at time.Time) (started bool, err error) {
	failedFiles := len(failed)
	err = c.update(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		meta.SitemapTriedAt = at.Unix()
		tooSmall := meta.Gen == 0 && total < CatalogMinFirstGenLinks
		wasComplete := complete
		if !complete && meta.Gen == 0 && failedFiles > 0 && failedFiles <= CatalogFirstGenMaxFailedFiles {
			complete = true
		}
		if complete && gen == meta.Gen+1 && !tooSmall && int64(total)*10 >= int64(meta.GenLinks)*9 {
			meta.Gen, meta.GenLinks, meta.SitemapAt = gen, total, at.Unix()
			started = true
			meta.SitemapFailed = nil
			if !wasComplete {
				meta.SitemapFailed = slices.Clone(failed)
			}
		}
		if wasComplete {
			// Every file was read, so there is nothing left to retry.
			meta.SitemapFailed = nil
		}
		return writeMeta(tx, meta)
	})
	return started, err
}

// CatalogMinFirstGenLinks is how many links the first complete sitemap read
// must hold to become generation one. About 2.6 million are listed; this guards
// against a read that is complete but nearly empty. A variable so a test can
// lower it.
var CatalogMinFirstGenLinks = 1_000_000

// MarkSitemapAttempt records that a sitemap read was tried at the given time,
// for a read that failed before it could finish.
func (c *Catalog) MarkSitemapAttempt(at time.Time) error {
	return c.update(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		meta.SitemapTriedAt = at.Unix()
		return writeMeta(tx, meta)
	})
}

// RequeueOutcomes puts the pages that were read and ended with one of the given
// outcomes back in the queue, with their failure count reset, so the next scan
// reads them again. Only records of pages that were read count (source page),
// and "ok" is refused: that would drop a game's content until it was read
// again. The old record stays, marked Recheck with its failure count reset, so an
// opt-out (noindex, gone) is not forgotten while the page waits: copying the
// published listings never replaces it or takes it out of the queue, and only a
// completed read, which saves a new record, clears the mark. It returns how
// many pages went back.
func (c *Catalog) RequeueOutcomes(outcomes []string) (n int, err error) {
	want := map[string]bool{}
	for _, o := range outcomes {
		o = strings.TrimSpace(o)
		if o == CatalogOK {
			return 0, errors.New(`retrying "ok" pages is refused: it would drop their content until they are read again`)
		}
		want[o] = true
	}
	err = c.update(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		type marked struct {
			key []byte
			rec CatalogRecord
		}
		var found []marked
		if err := bk.pages.ForEach(func(k, v []byte) error {
			var rec CatalogRecord
			if json.Unmarshal(v, &rec) == nil && !rec.IsBrowse() && !rec.Recheck && want[rec.Outcome] {
				found = append(found, marked{append([]byte(nil), k...), rec})
			}
			return nil
		}); err != nil {
			return err
		}
		for _, f := range found {
			k := f.key
			f.rec.Recheck, f.rec.Fails = true, 0
			raw, err := json.Marshal(f.rec)
			if err != nil {
				return err
			}
			if err := bk.pages.Put(k, raw); err != nil {
				return err
			}
			if v := bk.links.Get(k); v != nil {
				if seq, _, ok := decodeLinkValue(v); ok && bk.todo.Get(todoKey(seq)) == nil {
					if err := bk.todo.Put(todoKey(seq), k); err != nil {
						return err
					}
					meta.Todo++
				}
			}
			n++
		}
		return writeMeta(tx, meta)
	})
	return n, err
}

// DetailsRated and DetailsAll are the choices of "-details" (ADR 0020).
const (
	DetailsRated = "rated"
	DetailsAll   = "all"
)

// detailsRequeueBatch is how many pages one transaction of RequeueDetails marks,
// and detailsExamineBatch how many records it looks at before it commits, so
// neither the memory nor the time of a transaction grows with the catalog.
var (
	detailsRequeueBatch = 5000
	detailsExamineBatch = 200_000
)

// DetailsCounts is what the catalog holds about page details, and what "-details"
// would queue.
type DetailsCounts struct {
	WithDetails int // records whose page was read with details
	WithScore   int // records that hold a score
	Rated       int // pages "-details rated" would queue
	All         int // pages "-details all" would queue
}

// detailsEligible says whether "-details" may queue the record under key k, and
// whether "rated" takes it. A record qualifies when its page was read in full or
// copied from the published data, it holds no details, it is not waiting in the
// queue already (a page read again, or a find with no page reading), and the
// sitemap still lists its link: a link with no entry cannot be queued, and one
// the sitemap dropped is not worth a request. A copied listing has no known
// rating count, so "rated" takes it.
func detailsEligible(bk catalogBuckets, meta CatalogMeta, k []byte, rec CatalogRecord) (seq uint64, rated, ok bool) {
	if rec.Outcome != CatalogOK || rec.HasDetails() || rec.Reread || rec.Recheck || (rec.IsBrowse() && rec.IsFound()) {
		return 0, false, false
	}
	v := bk.links.Get(k)
	if v == nil {
		return 0, false, false
	}
	seq, gen, valid := decodeLinkValue(v)
	if !valid || !(meta.Gen == 0 || meta.InSitemap(gen)) || todoQueued(bk.todo, seq) {
		return 0, false, false
	}
	return seq, rec.IsBrowse() || rec.Ratings > 0, true
}

// CountDetails counts the records with details and with a score, and the pages
// each choice of "-details" would queue. It changes nothing.
func (c *Catalog) CountDetails() (counts DetailsCounts, err error) {
	err = c.view(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		return bk.pages.ForEach(func(k, v []byte) error {
			var rec CatalogRecord
			if json.Unmarshal(v, &rec) != nil {
				return nil
			}
			if rec.HasDetails() {
				counts.WithDetails++
			}
			if rec.Score > 0 {
				counts.WithScore++
			}
			if _, rated, ok := detailsEligible(bk, meta, k, rec); ok {
				counts.All++
				if rated {
					counts.Rated++
				}
			}
			return nil
		})
	})
	return counts, err
}

// RequeueDetails puts pages that hold no details back in the queue so the scan
// reads them again (ADR 0020): with mode DetailsRated the pages with ratings and
// the copies of published listings, with DetailsAll every page that qualifies
// (detailsEligible). It returns how many went back.
//
// The old record stays, marked Reread, so it is still published and is replaced
// only by a completed read; a scan that stops midway loses nothing. A page goes
// in the queue under todoDetailsKey, behind every page never read. A page that is
// queued already, or marked, is skipped, so a repeat run, or a run of the other
// choice, queues only what is left. The records are walked in link order and
// marked in transactions of detailsRequeueBatch pages, so the memory used does
// not depend on the size of the catalog.
func (c *Catalog) RequeueDetails(mode string) (n int, err error) {
	if mode != DetailsRated && mode != DetailsAll {
		return 0, fmt.Errorf("details mode %q is not %s or %s", mode, DetailsRated, DetailsAll)
	}
	var after []byte
	for finished := false; !finished; {
		err = c.update(func(tx *bolt.Tx) error {
			meta, err := readMeta(tx)
			if err != nil {
				return err
			}
			bk, err := bucketsOf(tx)
			if err != nil {
				return err
			}
			type marked struct {
				key []byte
				seq uint64
				rec CatalogRecord
			}
			var found []marked
			var last []byte
			cur := bk.pages.Cursor()
			var k, v []byte
			if after == nil {
				k, v = cur.First()
			} else {
				k, v = cur.Seek(after)
				if k != nil && bytes.Equal(k, after) {
					k, v = cur.Next()
				}
			}
			for examined := 0; k != nil && len(found) < detailsRequeueBatch && examined < detailsExamineBatch; k, v = cur.Next() {
				examined++
				last = append(last[:0], k...)
				var rec CatalogRecord
				if json.Unmarshal(v, &rec) != nil {
					continue
				}
				seq, rated, ok := detailsEligible(bk, meta, k, rec)
				if !ok || (mode == DetailsRated && !rated) {
					continue
				}
				found = append(found, marked{key: slices.Clone(k), seq: seq, rec: rec})
			}
			finished = k == nil
			for _, f := range found {
				f.rec.Reread, f.rec.Fails = true, 0
				raw, err := json.Marshal(f.rec)
				if err != nil {
					return err
				}
				if err := bk.pages.Put(f.key, raw); err != nil {
					return err
				}
				if err := bk.todo.Put(todoDetailsKey(f.seq), f.key); err != nil {
					return err
				}
				meta.Todo++
			}
			if len(found) > 0 {
				if err := writeMeta(tx, meta); err != nil {
					return err
				}
			}
			n += len(found)
			after = slices.Clone(last)
			return nil
		})
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// PlanItem is one page the scan means to read.
type PlanItem struct {
	Link  string
	Fails int
}

// NextTodo returns up to n pages from the queue, the newest links first,
// starting after the key that an earlier call returned (nil for the start). It
// skips entries whose page needs no read, and returns the key to continue from,
// or nil when the queue ended.
func (c *Catalog) NextTodo(after []byte, n int) (items []PlanItem, next []byte, err error) {
	err = c.view(func(tx *bolt.Tx) error {
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		cur := bk.todo.Cursor()
		pb := bk.pages
		var k, v []byte
		if after == nil {
			k, v = cur.First()
		} else {
			k, v = cur.Seek(after)
			if k != nil && bytes.Equal(k, after) {
				k, v = cur.Next()
			}
		}
		for ; k != nil; k, v = cur.Next() {
			next = append(next[:0], k...)
			item := PlanItem{Link: string(v)}
			if raw := pb.Get(v); raw != nil {
				var rec CatalogRecord
				if json.Unmarshal(raw, &rec) == nil {
					if rec.final() {
						continue
					}
					item.Fails = rec.Fails
				}
			}
			items = append(items, item)
			if len(items) >= n {
				return nil
			}
		}
		next = nil
		return nil
	})
	return items, next, err
}

// SampleTodo returns up to n queued pages picked at random from the whole queue
// and not the newest. It picks through the sequence numbers: a random number, then
// the first queued entry at or after it, so the queue is never loaded; when the
// picks keep landing on pages already chosen, or the queue is smaller than n, it
// fills up from the start of the queue. The pages stay queued until a result for
// them is saved.
func (c *Catalog) SampleTodo(n int) (items []PlanItem, err error) {
	err = c.view(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		chosen := map[string]bool{}
		take := func(k, v []byte) {
			if chosen[string(k)] {
				return
			}
			item := PlanItem{Link: string(v)}
			if raw := bk.pages.Get(v); raw != nil {
				var rec CatalogRecord
				if json.Unmarshal(raw, &rec) == nil {
					if rec.final() {
						return
					}
					item.Fails = rec.Fails
				}
			}
			chosen[string(k)] = true
			items = append(items, item)
		}
		cur := bk.todo.Cursor()
		if meta.NextSeq > 0 && int64(n) < int64(meta.Todo) {
			for tries := 0; len(items) < n && tries < 20*n+1000; tries++ {
				k, v := cur.Seek(todoKey(rand.Uint64N(meta.NextSeq)))
				if k == nil {
					k, v = cur.First()
				}
				if k != nil {
					take(k, v)
				}
			}
		}
		for k, v := cur.First(); k != nil && len(items) < n; k, v = cur.Next() {
			take(k, v)
		}
		return nil
	})
	return items, err
}

// SampleOKPages returns the links of up to n pages that were read in full (source
// page, outcome ok) picked at random, for a scan to use as pages that are known to
// be good when nothing is published yet. It seeks to random keys in the pages
// bucket and takes the next matching record, so the pages are never loaded.
func (c *Catalog) SampleOKPages(n int) (links []string, err error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	err = c.view(func(tx *bolt.Tx) error {
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		chosen := map[string]bool{}
		cur := bk.pages.Cursor()
		for tries := 0; len(links) < n && tries < 20*n+100; tries++ {
			start := []byte("https://")
			for i, k := 0, 1+rand.IntN(3); i < k; i++ {
				start = append(start, alphabet[rand.IntN(len(alphabet))])
			}
			k, v := cur.Seek(start)
			for scanned := 0; k != nil && scanned < 500; k, v = cur.Next() {
				scanned++
				var rec CatalogRecord
				if json.Unmarshal(v, &rec) != nil || rec.Outcome != CatalogOK || rec.IsBrowse() || rec.Recheck || chosen[string(k)] {
					continue
				}
				chosen[string(k)] = true
				links = append(links, string(k))
				break
			}
		}
		return nil
	})
	return links, err
}

// CatalogResult is the outcome of one attempt to read a page.
type CatalogResult struct {
	Link string
	Rec  CatalogRecord
}

// SaveResults stores a batch of attempts in one transaction. A record that
// needs no further read leaves the queue. A failed or panel-less attempt adds
// one to the page's failure count, and the page stays queued until it has
// failed CatalogMaxFails times. A failed attempt never replaces a record that
// holds a page's content, so a listing read once and then answered with an error
// keeps what it had.
func (c *Catalog) SaveResults(results []CatalogResult) error {
	return c.update(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		lb, tb, pb := bk.links, bk.todo, bk.pages
		for _, r := range results {
			link, ok := NormalizeLink(r.Link)
			if !ok {
				continue
			}
			key := []byte(link)
			rec := r.Rec
			var old CatalogRecord
			hadOld := false
			if raw := pb.Get(key); raw != nil {
				if err := json.Unmarshal(raw, &old); err == nil {
					hadOld = true
				}
			}
			if hadOld {
				// What a browse read found stays with the page's own reading.
				rec.Found, rec.Sighted = old.Found, old.Sighted
			}
			// A refusal says nothing about a page that was read, but a find has no page
			// reading, and one the site keeps refusing would wait in the queue for ever
			// if the refusals did not count.
			refusedFind := rec.Outcome == CatalogRefused && hadOld && old.IsBrowse() && old.IsFound() && !old.Recheck && !old.Reread
			if catalogRetryable(rec.Outcome) || refusedFind {
				if hadOld && !catalogRetryable(old.Outcome) {
					if old.Reread {
						// A page read again for its details keeps its old answer, and a
						// failed attempt counts. After CatalogMaxFails the mark goes, so
						// the page stops waiting; a later "-details" may queue it again.
						old.Fails++
						if old.Fails >= CatalogMaxFails {
							old.Reread, old.Fails = false, 0
							if old.IsBrowse() && old.IsFound() {
								old.Fails = CatalogMaxFails
							}
						}
						kept, err := json.Marshal(old)
						if err != nil {
							return err
						}
						if err := pb.Put(key, kept); err != nil {
							return err
						}
						if old.final() {
							if v := lb.Get(key); v != nil {
								if seq, _, ok := decodeLinkValue(v); ok {
									removed, err := todoDequeue(tb, seq)
									if err != nil {
										return err
									}
									meta.Todo -= removed
								}
							}
						}
					} else if old.IsBrowse() && old.IsFound() && !old.Recheck {
						// A find with no page reading: the attempt counts, and the find
						// stays until the page has had all its attempts.
						old.Fails++
						kept, err := json.Marshal(old)
						if err != nil {
							return err
						}
						if err := pb.Put(key, kept); err != nil {
							return err
						}
						if old.final() {
							if v := lb.Get(key); v != nil {
								if seq, _, ok := decodeLinkValue(v); ok {
									removed, err := todoDequeue(tb, seq)
									if err != nil {
										return err
									}
									meta.Todo -= removed
								}
							}
						}
					}
					continue
				}
				rec.Fails = old.Fails + 1
			}
			// A refusal says nothing about the page: it never replaces a record
			// that holds content or one waiting for another read.
			if rec.Outcome == CatalogRefused && hadOld && (old.Outcome == CatalogOK || old.Recheck) {
				continue
			}
			if rec.Source == "" {
				rec.Source = CatalogSourcePage
			}
			raw, err := json.Marshal(rec)
			if err != nil {
				return err
			}
			if err := pb.Put(key, raw); err != nil {
				return err
			}
			if !hadOld {
				meta.Pages++
			}
			if rec.final() {
				if v := lb.Get(key); v != nil {
					if seq, _, ok := decodeLinkValue(v); ok {
						removed, err := todoDequeue(tb, seq)
						if err != nil {
							return err
						}
						meta.Todo -= removed
					}
				}
			}
		}
		return writeMeta(tx, meta)
	})
}

// PutBrowse copies records of the published dataset into the catalog. A record
// that holds a page that was read is never replaced, and one that is already
// there with the same content is left alone, so a repeat copy writes nothing. A
// copied listing needs no page read, so it leaves the queue. It returns how
// many records it wrote.
func (c *Catalog) PutBrowse(recs []CatalogRecord, now time.Time) (written int, err error) {
	_, written, err = c.putBrowse(recs, now, false)
	return written, err
}

// PutSighted is PutBrowse for the listings a daily or weekly browse read of the
// newest views found (ADR 0018). A listing that is new to the catalog is marked
// as found (CatalogRecord.Found) so the weekly update can tell it from one that
// was seeded from the published dataset or read by the full scan. The tags of a
// listing it already holds are united with the new ones, and an empty tag list
// never erases stored tags: the newest views of the whole catalog show none. It
// returns how many records were new and how many it wrote.
func (c *Catalog) PutSighted(recs []CatalogRecord, now time.Time) (added, written int, err error) {
	return c.putBrowse(recs, now, true)
}

// sightedStaleRecord says a record's last sighting is a day old or older.
func sightedStaleRecord(r CatalogRecord, now time.Time) bool {
	return r.Sighted == 0 || now.Unix()-r.Sighted >= int64(24*time.Hour/time.Second)
}

// unionSlugs is the sorted union of two space separated slug lists.
func unionSlugs(a, b string) string {
	switch {
	case b == "":
		return a
	case a == "":
		return b
	}
	set := map[string]struct{}{}
	for _, s := range strings.Fields(a) {
		set[s] = struct{}{}
	}
	for _, s := range strings.Fields(b) {
		set[s] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func (c *Catalog) putBrowse(recs []CatalogRecord, now time.Time, sighted bool) (added, written int, err error) {
	err = c.update(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		lb, tb, pb := bk.links, bk.todo, bk.pages
		stamp := func(r *CatalogRecord) { r.Sighted = now.Unix() }
		for _, rec := range recs {
			link, ok := NormalizeLink(rec.Link)
			if !ok {
				continue
			}
			key := []byte(link)
			rec.Source, rec.Outcome, rec.Fails = CatalogSourceBrowse, CatalogOK, 0
			rec.At = now.Unix()
			rec.Found, rec.Sighted = 0, 0
			isNew, write, replacing := true, true, false
			if raw := pb.Get(key); raw != nil {
				var old CatalogRecord
				if json.Unmarshal(raw, &old) == nil {
					isNew = false
					if !old.IsBrowse() {
						if !sighted {
							continue
						}
						switch {
						case old.Outcome == CatalogOK:
							// A page that was read keeps everything it holds; the sighting
							// only sets the mark, and a scan never needs to read it again.
							if old.Found == 0 || sightedStaleRecord(old, now) {
								if old.Found == 0 {
									old.Found = now.Unix()
								}
								stamp(&old)
								out, err := json.Marshal(old)
								if err != nil {
									return err
								}
								if err := pb.Put(key, out); err != nil {
									return err
								}
								written++
							}
							continue
						case (old.Outcome == CatalogFailed || old.Outcome == CatalogRefused) && !old.Recheck:
							// The page never answered, and the browse read has: it is stored
							// as a find, and the link waits for a page read.
							replacing = true
						default:
							// Gone, noindex and the rest are the page's own word.
							continue
						}
					} else {
						rec.Found, rec.Sighted, rec.Fails = old.Found, old.Sighted, old.Fails
						rec.carryDetails(old)
						if sighted && old.Found == 0 && old.Sighted > 0 {
							// It was found once and cleared when the run removed it; a browse
							// read that shows it again finds it again.
							rec.Found = now.Unix()
						}
						if sighted || old.Found > 0 {
							rec.Slugs = unionSlugs(old.Slugs, rec.Slugs)
						}
						if sighted && rec.Found > 0 && sightedStaleRecord(old, now) {
							stamp(&rec)
						}
						// The time is part of the stored bytes; compare without it.
						rec.At = old.At
						same, _ := json.Marshal(rec)
						write = !bytes.Equal(same, raw)
						rec.At = now.Unix()
					}
				}
			}
			if sighted && (isNew || replacing) {
				rec.Found = now.Unix()
				stamp(&rec)
			}
			if write {
				raw, err := json.Marshal(rec)
				if err != nil {
					return err
				}
				if err := pb.Put(key, raw); err != nil {
					return err
				}
				written++
				if isNew {
					meta.Pages++
					added++
				}
			}
			if v := lb.Get(key); v != nil {
				if seq, _, ok := decodeLinkValue(v); ok {
					inQueue := todoQueued(tb, seq)
					// A find has no page reading yet, so it waits in the queue; a copy of
					// the published data needs none, unless "-details" queued it to be
					// read again.
					wantQueued := (rec.IsFound() && !rec.final()) || rec.Reread
					switch {
					case wantQueued && !inQueue:
						qk := todoKey(seq)
						if rec.Reread {
							qk = todoDetailsKey(seq)
						}
						if err := tb.Put(qk, key); err != nil {
							return err
						}
						meta.Todo++
					case !wantQueued && inQueue:
						removed, err := todoDequeue(tb, seq)
						if err != nil {
							return err
						}
						meta.Todo -= removed
					}
				}
			}
		}
		return writeMeta(tx, meta)
	})
	return added, written, err
}

// EachRecord calls fn for every stored record, in link order, until fn returns
// an error or the records end. inSitemap says whether the record's link still
// counts as listed (CatalogMeta.InSitemap); a record with no link entry, such
// as a copy of a published game the sitemap does not list, is not.
func (c *Catalog) EachRecord(fn func(rec CatalogRecord, inSitemap bool) error) error {
	return c.EachRecordLinked(func(rec CatalogRecord, inSitemap, _ bool) error { return fn(rec, inSitemap) })
}

// EachRecordLinked is EachRecord that also says whether the catalog holds a link
// entry for the record at all, that is, whether any sitemap read ever listed it.
// A listing found by a browse read that the sitemap has not caught up with has
// none, and one the sitemap listed and then dropped has an entry that is out of date.
func (c *Catalog) EachRecordLinked(fn func(rec CatalogRecord, inSitemap, hasLink bool) error) error {
	return c.view(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		lb := bk.links
		return bk.pages.ForEach(func(k, v []byte) error {
			var rec CatalogRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			rec.Link = string(k)
			listed, hasLink := false, false
			if lv := lb.Get(k); lv != nil {
				hasLink = true
				if _, gen, ok := decodeLinkValue(lv); ok {
					listed = meta.InSitemap(gen)
				}
			}
			return fn(rec, listed, hasLink)
		})
	})
}

// SitemapGaps counts the listings the sitemap still lists that the site shows no
// sign of: the links with no page record that no scan has queued, and the pages
// read in full (outcome ok) that are not published and not queued. isPublished
// says whether an id is in the published dataset. The counts are per category of
// the record, and "unknown" for a link nothing has read. A page that was read and
// answered gone, noindex or the like is not a gap: it is not meant to be published.
// It reads the links bucket once, so it is for a weekly check and not a page load.
func (c *Catalog) SitemapGaps(isPublished func(id uint64) bool) (map[string]int, error) {
	gaps := map[string]int{}
	err := c.view(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		return bk.links.ForEach(func(k, v []byte) error {
			seq, gen, ok := decodeLinkValue(v)
			if !ok || !meta.InSitemap(gen) || bk.todo.Get(todoKey(seq)) != nil {
				return nil
			}
			raw := bk.pages.Get(k)
			if raw == nil {
				gaps["unknown"]++
				return nil
			}
			var rec CatalogRecord
			if json.Unmarshal(raw, &rec) != nil || rec.Outcome != CatalogOK || rec.Recheck {
				return nil
			}
			if id, err := strconv.ParseUint(rec.ID, 10, 64); err == nil && isPublished(id) {
				return nil
			}
			category := rec.Category
			if category == "" {
				category = CatalogCategoryGames
			}
			gaps[category]++
			return nil
		})
	})
	return gaps, err
}

// LinkState is what the sitemap says about one link.
type LinkState int

const (
	// LinkNever is a link the catalog has not seen in any sitemap read.
	LinkNever LinkState = iota
	// LinkListed is a link the last sitemap reads still list. Before the first
	// complete read (generation 0) every link the catalog holds counts, because
	// nothing can yet say that one has dropped out.
	LinkListed
	// LinkDropped is a link that was listed once and is missing from the last two
	// complete reads, so the site no longer lists it (CatalogMeta.InSitemap).
	LinkDropped
)

// LinkStates reports the state of each link, in the order given. A link that
// cannot be normalized is LinkNever. The links bucket is read by key, so the
// cost is the number asked about, not the size of the catalog.
func (c *Catalog) LinkStates(links []string) ([]LinkState, error) {
	states := make([]LinkState, len(links))
	err := c.view(func(tx *bolt.Tx) error {
		meta, err := readMeta(tx)
		if err != nil {
			return err
		}
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		for i, raw := range links {
			link, ok := NormalizeLink(raw)
			if !ok {
				continue
			}
			v := bk.links.Get([]byte(link))
			if v == nil {
				continue
			}
			_, gen, ok := decodeLinkValue(v)
			switch {
			case !ok:
				states[i] = LinkNever
			case meta.Gen == 0 || meta.InSitemap(gen):
				states[i] = LinkListed
			default:
				states[i] = LinkDropped
			}
		}
		return nil
	})
	return states, err
}

// ErrCatalogStop ends EachRecord early without being an error.
var ErrCatalogStop = errors.New("stop")

// LockCatalogScan takes the lock that keeps two scans from running at once, and
// reports false when another process holds it. The lock goes when unlock is
// called or the process ends, however it ends.
func LockCatalogScan() (unlock func(), ok bool, err error) {
	if err := os.MkdirAll(Dir(), 0o755); err != nil {
		return nil, false, fmt.Errorf("os.MkdirAll: %w", err)
	}
	f, err := os.OpenFile(pathTo(catalogScanLockFileName), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, false, fmt.Errorf("opening the lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("flock: %w", err)
	}
	return func() { f.Close() }, true, nil
}
