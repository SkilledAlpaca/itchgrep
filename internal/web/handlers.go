// Package web is the webserver's HTTP surface: the route handlers, the
// request-scoped middleware (rate limiting, security headers, access
// logging, scanner filtering), and the small helpers that turn a request's
// query string into the internal/cache.SearchOptions a search actually
// runs. It renders through internal/web/templates and reads the loaded
// dataset through internal/cache; it does not itself know how that dataset
// gets built or persisted.
package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"itchgrep/internal/cache"
	"itchgrep/internal/logging"
	"itchgrep/internal/metrics"
	"itchgrep/internal/storage"
	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/a-h/templ"
)

// fragmentMaxAge is how long a browser may reuse a rendered page without asking.
//
// Every visitor sees the same results for the same query, and the underlying
// data only changes when a crawl publishes. Five minutes is short enough that a
// person who reloads after a publish gets the new index soon, and long enough to
// absorb the bursts that matter. After it the browser revalidates with
// If-Modified-Since and gets a 304 until the data changes (see notModified).
const fragmentMaxAge = 300

// edgeMaxAge is how long a shared cache (the CDN in front of the site) may
// reuse a rendered page. The data changes on a weekly crawl publish, so an hour
// of edge staleness after one is the price of the edge answering nearly every
// request itself; the origin still revalidates with If-Modified-Since.
//
// EDGE_TTL_SECONDS changes it (see ParseEdgeTTL and SetEdgeTTL); this is the
// default.
const edgeMaxAge = 3600

// staleRevalidate and staleError extend what a shared cache may do with a copy
// past its lifetime: serve it for up to a day while it fetches a fresh one in
// the background, and for up to a week when the origin or the tunnel is down.
// They go on cacheable pages only, never on a no-store, damaged-data, error,
// redirect, or rate-limit response.
const (
	staleRevalidate = 86400
	staleError      = 604800
)

// cdnCacheControlHeader is where the edge-only part of a page's policy goes.
// Cloudflare reads it, strips it before the response leaves for a visitor, and
// ignores s-maxage in Cache-Control when it is present. A browser never sees it,
// so the stale directives, which only a shared cache should act on, no longer
// sit in the Cache-Control a browser also honours.
const cdnCacheControlHeader = "Cloudflare-CDN-Cache-Control"

// pageCacheControl is the Cache-Control of a cacheable page: the browser's
// lifetime only.
func pageCacheControl() string {
	return fmt.Sprintf("public, max-age=%d", fragmentMaxAge)
}

// pageCDNCacheControl is the edge policy of a cacheable page for an edge
// lifetime of edge seconds.
func pageCDNCacheControl(edge int) string {
	return fmt.Sprintf("public, max-age=%d, stale-while-revalidate=%d, stale-if-error=%d",
		edge, staleRevalidate, staleError)
}

// Bounds of EDGE_TTL_SECONDS: at least a minute, at most 30 days.
const (
	minEdgeTTL = 60
	maxEdgeTTL = 30 * 24 * 3600
)

// ParseEdgeTTL reads the EDGE_TTL_SECONDS setting. An empty value is the
// default; a value that is not a whole number of seconds between a minute and
// 30 days is refused, and the caller keeps the default.
func ParseEdgeTTL(s string) (seconds int, err error) {
	if strings.TrimSpace(s) == "" {
		return edgeMaxAge, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < minEdgeTTL || n > maxEdgeTTL {
		return edgeMaxAge, fmt.Errorf("EDGE_TTL_SECONDS must be a whole number of seconds from %d to %d, got %q", minEdgeTTL, maxEdgeTTL, s)
	}
	return n, nil
}

// SetEdgeTTL sets how long the edge may reuse a cacheable page. Call it before
// the handler serves; it is not safe to change while requests are in flight.
func (h *handler) SetEdgeTTL(seconds int) {
	h.pageCache = pageCacheControl()
	h.pageCDN = pageCDNCacheControl(seconds)
	h.redirectCache = fmt.Sprintf("public, max-age=%d, s-maxage=%d", fragmentMaxAge, seconds)
}

// searchEdge keeps a narrowed first-page search on the default edge lifetime
// whatever EDGE_TTL_SECONDS says. Searches are counted when they reach the
// origin, so a longer edge lifetime would make the public counter undercount
// more. Tag pages are left on the setting: they are SEO pages, and the request
// log counts them by path. It changes only a response that got the page policy.
//
// The decision depends on the request's path and query alone. Cloudflare's cache
// key holds neither HX-Current-URL nor any other header, so two requests for one
// URL share one cached copy and must get the same lifetime; the search counter
// (isSearchRequest) may look at HX-Current-URL, this may not.
func (h *handler) searchEdge(w http.ResponseWriter, r *http.Request) {
	if w.Header().Get(cdnCacheControlHeader) == "" {
		return
	}
	if narrowedFirstPage(r.URL) {
		w.Header().Set(cdnCacheControlHeader, pageCDNCacheControl(edgeMaxAge))
	}
}

// narrowedFirstPage reports whether a URL is the first page of a narrowed search
// on / or /results: what the search counter counts, judged from the URL alone.
func narrowedFirstPage(u *url.URL) bool {
	if u.Path != "/" && u.Path != "/results" {
		return false
	}
	q := u.Query()
	if p := q.Get("page"); p != "" && p != "1" {
		return false
	}
	return narrowingKey(q) != ""
}

// cacheableRedirect is cacheable for a redirect: the same lifetimes, without
// the stale directives, so a moved address is never served from a stale copy.
func (h *handler) cacheableRedirect(w http.ResponseWriter, stamp time.Time) {
	h.cacheable(w, stamp)
	if w.Header().Get(cdnCacheControlHeader) != "" {
		w.Header().Del(cdnCacheControlHeader)
		w.Header().Set("Cache-Control", h.redirectCache)
	}
}

// statsMaxAge is shorter than fragmentMaxAge: a stats page five minutes stale
// invites "is the site down?" bug reports in a way a five-minute-old result
// list does not.
const statsMaxAge = 60

// maxQueryLen bounds what reaches the index. The fuzzy passes cost more the
// longer the input, and no legitimate search needs more than this.
const maxQueryLen = 200

// maxNewAssets caps /new. It is a page, not a feed - there is no "load more"
// - so this has to be generous enough to feel complete on its own rather than
// a teaser for a list the page never offers the rest of.
const maxNewAssets = 72

// maxFeedEntries caps /feed for the same reason maxNewAssets caps /new: a
// feed has no pagination a reader would ever ask for a further page through,
// so the cap has to be generous enough that a normal poll interval never
// truncates it rather than a teaser for a list the feed never offers the
// rest of.
const maxFeedEntries = 50

// feedMaxAge is longer than fragmentMaxAge: a feed reader polls on a
// schedule of its own choosing rather than a person reloading a page, and the
// underlying data only changes once a crawl publishes - see fragmentMaxAge
// for the same reasoning applied to a shorter window.
const feedMaxAge = 3600

// maxAuthorLen bounds an author parameter. itch.io display names are far
// shorter; this only exists to keep a hand-written URL from becoming a long
// term lookup.
const maxAuthorLen = 120

// maxGameIdLen bounds a like= parameter. itch.io's ids are unpadded decimal
// numbers well under this (see internal/fetcher.ParseAssetPage, which reads
// data-game_id straight off the listing markup); this exists to keep a
// hand-written URL from turning into a pathologically long dataMap key
// rather than to restrain any real id.
const maxGameIdLen = 32

// maxCatalogEntries is the most results any list can hold: the largest catalog
// the crawl can publish, with headroom. The games phase is bounded to 180,000
// entries (GAMES_MAX_PAGES), and the asset catalog is about 130,000 at full
// size, so 320,000 covers both together with room to grow. A page number past
// what this needs is a page past the end, so ?page= is rejected beyond it.
const maxCatalogEntries = 320000

// maxPageFor bounds ?page= for pages of pageSize results: the last page of the
// largest possible catalog. Without a cap (page-1)*pageSize overflows int64 for
// a large enough input, wrapping negative and reaching the cache's slicing
// arithmetic as a negative start/from - a panic, not a 400, for what is
// otherwise an ordinary out-of-range request. cache.browse and cache.search
// each guard their own arithmetic too, belt-and-braces, but this is the cheap
// rejection that keeps a hostile page number from reaching the cache at all.
// Lists answered by the search index stop far short of it (see
// cache.MaxIndexResults); lists answered in memory page to the end, at the cost
// of a slice per request, so this bounds nothing expensive.
func maxPageFor(pageSize int64) int64 {
	if pageSize < 1 {
		pageSize = 1
	}
	return (maxCatalogEntries + pageSize - 1) / pageSize
}

// bodyCacheEntries and bodyCacheBytes bound the handler's rendered-body cache.
// A full tag list is 2.2-2.4 MB (some 4,200 tags) and a feed a few tens of KB,
// so 32 MB holds 13-15 distinct lists, or many more feeds; the entry cap keeps
// small bodies from filling the map. 32 MB is under 2% of the container's 2 GB,
// and the site has a handful of distinct lists (one per tab and filter that
// the sidebar links to), so more room would only let a crawler of odd filter
// combinations hold more memory; the bound stays.
const (
	bodyCacheEntries = 128
	bodyCacheBytes   = 32 << 20
)

type handler struct {
	cache *cache.Cache

	// crawlInterval is how often the dataservice rebuilds the index, used only
	// to say when the next rebuild is due. Zero when rebuilds are triggered by
	// hand, in which case the page says nothing about a next one.
	crawlInterval time.Duration

	// metrics backs HandleStats. Nil-tolerant - metrics.Counters' methods are
	// all no-ops on a nil receiver - so handlers_test.go can build a handler
	// without wiring up counters it has no reason to exercise.
	metrics *metrics.Counters

	// started is when this process began serving. A page is a function of the
	// code as well as the data, and a deploy changes the code without touching
	// the data, so no page can claim to be older than the process that renders
	// it: Last-Modified is the later of this and the data time (see
	// lastModified). Captured once, so the validator does not drift.
	started time.Time

	// build identifies the running release; see BuildID.
	build string

	// pageCache is the Cache-Control of a cacheable page and pageCDN its edge
	// policy (Cloudflare-CDN-Cache-Control): see pageCacheControl.
	pageCache string
	pageCDN   string

	// redirectCache is the same without the stale directives, for redirects.
	redirectCache string

	// bodies keeps the rendered bodies that are the same for every request in a
	// dataset generation: the tag list, the feed, and the sitemap.
	bodies *bodyCache

	// heavy bounds the full tag lists in flight, written or waiting to be (see
	// heavyResponses).
	heavy *heavyPlaces

	// vocabState caches the tag names the "#" search resolves against.
	vocabState

	// suggestState caches the tags an empty search offers, and trendsState the
	// lists of /trends.
	suggestState
	trendsState
}

// NewHandler builds the handler every page route in cmd/webserver/main.go is
// registered against. m may be nil - see the metrics field's own comment.
func NewHandler(cache *cache.Cache, crawlInterval time.Duration, m *metrics.Counters) *handler {
	h := &handler{
		cache:         cache,
		crawlInterval: crawlInterval,
		metrics:       m,
		started:       time.Now(),
		bodies:        newBodyCache(bodyCacheEntries, bodyCacheBytes),
		heavy:         newHeavyPlaces(heavyResponses, heavyWait),
		build:         BuildID(),
	}
	h.SetEdgeTTL(edgeMaxAge)
	return h
}

// cacheable marks a response as reusable by shared caches, and stamps it with
// the validator it was begun under (see begin) so revalidation works.
func (h *handler) cacheable(w http.ResponseWriter, stamp time.Time) {
	if h.uncacheable(w, stamp) {
		return
	}
	w.Header().Set("Cache-Control", h.pageCache)
	w.Header().Set(cdnCacheControlHeader, h.pageCDN)
	stampDataTime(w, stamp)
}

// cacheableBriefly is cacheable without the long edge lifetime, for a page that
// is correct now and likely to be wrong after a publish: the page past the last
// one, which a shorter result list turns from a real page into an error.
func (h *handler) cacheableBriefly(w http.ResponseWriter, stamp time.Time) {
	if h.uncacheable(w, stamp) {
		return
	}
	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", fragmentMaxAge))
	w.Header().Del(cdnCacheControlHeader)
	stampDataTime(w, stamp)
}

// damagedMaxAge is how long, in seconds, a browser or the edge may keep a
// response made while the loaded data is short of what it should give, when the
// response itself is whole, and how long a healthy pruning redirect is kept.
const damagedMaxAge = 60

// damagedCacheControl is the short public lifetime for those responses.
var damagedCacheControl = fmt.Sprintf("public, max-age=%d, s-maxage=%d", damagedMaxAge, damagedMaxAge)

// uncacheable sets the policy of a response made while the loaded data is short
// of what it should give (a page left a damaged listing out, or the page details
// are off: cache.Uncacheable), and reports whether it did. A response that skipped
// a damaged record, or that depends on details while they are off (cache.NoStore),
// is no-store. A whole response is kept briefly, so the edge still absorbs the
// load while the repair runs and the gap does not outlast it by much. It is also
// no-store while no dataset has loaded. Such a response has no validator to
// revalidate against, and a shared cache holding it for a day would keep showing
// the not-ready site after data arrives.
func (h *handler) uncacheable(w http.ResponseWriter, stamp time.Time) bool {
	if stamp.IsZero() || h.cache.NoStore() {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Del(cdnCacheControlHeader)
		return true
	}
	if h.cache.Uncacheable() {
		w.Header().Set("Cache-Control", damagedCacheControl)
		w.Header().Del(cdnCacheControlHeader)
		stampDataTime(w, stamp)
		return true
	}
	return false
}

// redirectCacheControl sets the policy of a redirect whose target depends on the
// loaded data: no-store while the data is short of what it should give, else the
// given policy.
func (h *handler) redirectCacheControl(w http.ResponseWriter, healthy string) {
	if h.cache.Uncacheable() {
		healthy = "no-store"
	}
	w.Header().Set("Cache-Control", healthy)
}

func stampDataTime(w http.ResponseWriter, stamp time.Time) {
	if !stamp.IsZero() {
		w.Header().Set("Last-Modified", stamp.UTC().Format(http.TimeFormat))
	}
}

// lastModified is the validator for every cacheable page: the later of the data
// time and the start of this process, to the second (the resolution of the
// header). The data time alone would let a code-only deploy answer 304 to
// clients holding pages rendered by the previous release, with the old markup
// and old script names. Zero while nothing has loaded.
func (h *handler) lastModified() time.Time {
	data := h.cache.DataUpdatedTime()
	if data.IsZero() {
		return data
	}
	// Never later than the clock: a file stamped in the future would otherwise
	// send a Last-Modified in the future, which caches treat as invalid. The
	// validator still moves forward with the clock, so no copy is held stale.
	if now := time.Now(); data.After(now) {
		data = now
	}
	if h.started.After(data) {
		data = h.started
	}
	return data.Truncate(time.Second)
}

// begin starts a cacheable response: it lets the cache notice a newer publish,
// reads the validator the response will carry, and answers a conditional request
// that the validator satisfies (reported as done). It must come before the
// handler reads anything from the cache.
//
// A refresh swaps the next dataset in whenever it finishes, which can be in the
// middle of a request, so the order matters. A response built from some dataset N
// and stamped with a validator read earlier is stamped N or older, which only
// costs a client one more fetch when it revalidates. Stamped with one read
// later, it could carry the next dataset's time over the previous dataset's page,
// and every cache holding it would answer 304 for that page until the following
// publish. Every cacheable handler therefore reads the validator here, first, and
// uses that value for the 304 and for the 200 alike.
func (h *handler) begin(w http.ResponseWriter, r *http.Request) (stamp time.Time, done bool) {
	stamp = h.validator()
	return stamp, h.notModified(w, r, stamp)
}

// validator is the first half of begin, for the two handlers that read the tag
// names and the rates (parseSearch) before they can answer a conditional request.
func (h *handler) validator() time.Time {
	h.cache.EnsureFresh()
	return h.lastModified()
}

// withDetailsNote adds the note that the More filters are off to the notes of a
// results page that asked for one, while the page details cannot be used. The
// filter then matches nothing, and the note says why, where an empty list would
// only look like a search that found nothing.
func (h *handler) withDetailsNote(f templates.Filters, lines []string) []string {
	if f.Details.IsZero() || !h.cache.DetailsOff() {
		return lines
	}
	return append(slices.Clone(lines), DetailsOffNote)
}

// DetailsOffNote is the note a results page gives for a More filter while the
// page details are off.
const DetailsOffNote = "More filters are unavailable right now."

// notModified answers a conditional request with 304 and reports whether it
// did, before any search or render work. The response is a function of the URL
// and the data time (apart from the coarse "updated 3 days ago" label, which a
// revalidation may leave a little stale), and Last-Modified is the data time, so
// a client whose copy is at least that new has the current page.
//
// The cache has been brought up to date first (see begin). Otherwise a process
// that only ever answered 304s would never notice a crawl had published, and
// clients would be told their old copy was current indefinitely.
//
// An If-None-Match makes If-Modified-Since moot (RFC 9110), and this server
// sends no ETag, so a request carrying one is never answered here.
func (h *handler) notModified(w http.ResponseWriter, r *http.Request, stamp time.Time) bool {
	if !satisfies(r, stamp) {
		return false
	}
	// A 304 must not promise more than the 200 it stands for would. It cannot
	// tell whether a later page is past the end of the results (that takes the
	// search this path exists to skip), and a past-the-end page gets the short
	// policy, so every later page revalidates under it.
	if page, ok := pageParam(r, h.cache.PageSize()); ok && page > 1 {
		h.cacheableBriefly(w, stamp)
	} else {
		h.cacheable(w, stamp)
		h.searchEdge(w, r)
	}
	w.WriteHeader(http.StatusNotModified)
	return true
}

// satisfies reports whether a conditional request's If-Modified-Since is at
// least as new as the validator, so the client's copy is current. It is the
// check every 304 in the server rests on.
func satisfies(r *http.Request, stamp time.Time) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	since := r.Header.Get("If-Modified-Since")
	if since == "" || r.Header.Get("If-None-Match") != "" {
		return false
	}
	if stamp.IsZero() {
		return false
	}
	asked, err := http.ParseTime(since)
	if err != nil {
		return false
	}
	// Last-Modified has one-second resolution; lastModified is already at it.
	return !stamp.After(asked)
}

// documentModified is notModified for the two documents that are not pages, the
// feed and the sitemap. They keep their own lifetime, so the caller passes the
// response policy (a func that sets Cache-Control and Last-Modified, as it
// would on a 200), which the 304 repeats.
func documentModified(w http.ResponseWriter, r *http.Request, stamp time.Time, policy func()) bool {
	if !satisfies(r, stamp) {
		return false
	}
	policy()
	w.WriteHeader(http.StatusNotModified)
	return true
}

// freshness measures the served dataset against the wall clock, for the age
// line in the masthead. Read per request rather than at startup, so the line
// updates itself when a crawl publishes underneath a long-running process.
func (h *handler) freshness() templates.Freshness {
	now := time.Now()
	crawled := h.cache.CrawledTime()
	if crawled.After(now) {
		crawled = now
	}
	// The one place the dates of the pages are made. "Next update" counts from
	// the crawl; "Last index" and "Updated" show the later of the crawl and the
	// last catalog publish.
	return templates.NewFreshness(crawled, now, h.crawlInterval).
		WithCatalogPublish(h.cache.Stats().CatalogPublishedAt, now)
}

func (h *handler) coverage() templates.Coverage {
	return templates.NewCoverage(h.cache.Stats())
}

// history reads the crawl log directly from storage rather than through the
// cache: history.json changes only once per crawl, is small even at its
// two-year cap, and /stats already carries statsMaxAge cache headers - adding
// a reload-triggered cache field for it would be a second caching layer
// solving a load problem that does not exist.
//
// Only a crawl writes history.json, but a catalog publish changes what is
// served without one, so the counts the cache holds and the time it was
// published (both already in memory, no disk read) add one derived row when
// they differ from the newest record. The row is gone once a crawl records them.
func (h *handler) history() templates.History {
	records, err := storage.GetHistory()
	if err != nil {
		logging.Warning("Failed to read crawl history, /stats will show none: %v", err)
		records = nil
	}
	served := h.cache.Stats()
	return templates.NewHistory(records).WithServed(templates.Served{
		Indexed: served.Indexed,
		Games:   served.GamesIndexed,
		When:    h.cache.DataUpdatedTime(),
	})
}

// pageParam reads ?page=, defaulting to the first. Unlike the filter
// parameters a bad page is rejected rather than ignored: it is structural
// rather than a preference, and quietly serving page 1 for ?page=abc would look
// like the results had simply run out.
func pageParam(r *http.Request, pageSize int64) (int64, bool) {
	p := r.URL.Query().Get("page")
	if p == "" {
		return 1, true
	}
	parsed, err := strconv.ParseInt(p, 10, 64)
	if err != nil || parsed < 1 || parsed > maxPageFor(pageSize) {
		return 0, false
	}
	return parsed, true
}

// HandleNotFound renders the site's styled 404 page with an HTTP 404 status
// code. It is wired up as chi's NotFound handler. Never cached, so the index date
// in its header is always read at the moment of the request.
func (h *handler) HandleNotFound(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	shell := templates.Shell{Age: h.freshness(), Build: h.build, NotFound: true, Meta: templates.NoIndexMeta()}
	templates.Layout("Not Found — itchgrep", shell, templates.Error404()).Render(r.Context(), w)
}

// HandleIndex serves the full page, results included. Rendering the results
// server-side rather than leaving htmx to fetch them is what makes every
// filtered URL shareable: the recipient gets the page they were sent, not an
// empty one that then populates.
func (h *handler) HandleIndex(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	stamp := h.validator()
	filters, notes := h.parseSearch(r)

	// Honored here too, not just on the fragment endpoint, so that the
	// load-more link works with scripting off and so a deep-linked page of
	// results survives being shared.
	page, ok := pageParam(r, h.cache.PageSize())
	if !ok {
		h.badPage(w, r, filters.ShareURL())
		return
	}

	// One address per result set. Dropped values, an unsorted or duplicated tag
	// list, parameters at their default and unknown parameters are all different
	// URLs for the same page, which a shared cache stores separately and a
	// crawler counts separately. Only here and not on /results: that endpoint is
	// a fragment fetched by htmx, which cannot follow a redirect to a full page.
	//
	// A 302 with a short max-age rather than a 301: what counts as canonical
	// depends on the tag caps and on which exchange-rate table is loaded (a
	// currency is valid only if the table has it), so a permanent redirect would
	// bake in today's rules in every browser that saw it. robots.txt already
	// disallows query strings, so permanence bought nothing.
	//
	// It converges in one hop because the target is the output of PageURL, which
	// parses back to the same filters (TestCanonicalURLIsAFixedPoint), and the
	// comparison is against that exact string.
	//
	// A search whose "#" words named no tag, or named too many, is the one
	// exception: the canonical address has no room for the sentence that says
	// so, and a redirect would swallow it. It renders in place with the
	// message, and there is no loop because nothing redirects.
	if canonical := filters.PageURL(page); len(notes.Lines) == 0 && canonical != requestedForm(r) {
		h.redirectCacheControl(w, fmt.Sprintf("public, max-age=%d", fragmentMaxAge))
		http.Redirect(w, r, canonical, http.StatusFound)
		return
	}

	if h.notModified(w, r, stamp) {
		return
	}

	release, err := h.heavy.acquire(r.Context(), filters.AllTags)
	defer release()
	var results templates.Results
	if err == nil {
		results, err = h.find(r.Context(), filters, page, true)
	}
	var page1 templ.Component
	var heavy []byte
	if err == nil && len(notes.Lines) == 0 {
		// A catalog, More filters word or sort the loaded data lacks is dropped the
		// way the other unknown values are, by sending the visitor to the address
		// without it. This needs the answer (it says what the data holds), so it
		// comes after the search, not with the redirect above.
		//
		// Not while the data is short of what it should give (details off, or a
		// damaged listing): what it lacks is then not what the repair will
		// publish, and a redirect would send the visitor to the address without
		// the choice, and some cache would keep it. The page renders in place,
		// with the note that says why.
		if pruned := onlyWhatTheDataHas(filters, results); !h.cache.Uncacheable() && pruned.PageURL(page) != filters.PageURL(page) {
			w.Header().Set("Cache-Control", damagedCacheControl)
			http.Redirect(w, r, pruned.PageURL(page), http.StatusFound)
			return
		}
	}
	if err == nil {
		results.Notes = h.withDetailsNote(filters, notes.Lines)
		// LayoutHead, not Layout: this is the one page a feed for the current
		// filters makes sense on, so it carries the auto-discovery link every
		// other page has no reason to.
		shell := h.searchShell(filters)
		if filters.Bare() && page == 1 && r.URL.RawQuery == "" && len(notes.Lines) == 0 {
			shell.Meta = templates.Meta{Description: templates.HomeDescription, Canonical: templates.BaseURL + "/", JSONLD: templates.HomeJSONLD()}
		}
		page1 = templates.LayoutHead(templates.PageTitle(filters, results.LikeTitle), templates.FeedLink(filters, results.LikeTitle, results.Details), shell, templates.Index(filters, results))
		if filters.AllTags {
			heavy, err = h.renderUnderSlot(r.Context(), page1)
		}
	}
	if err != nil {
		// The page itself still renders - masthead, search box, filters - with
		// the problem shown where the results would be. A visitor arriving
		// while the index loads gets something they can retry from.
		logFailure("Error rendering index", err)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(failStatus(w, err))
		// No results reached, so nothing is known about the ?like= source's
		// title yet - the feed link falls back to describing the filter by
		// id alone, the same way it would for an unknown one.
		templates.LayoutHead(templates.PageTitle(filters, ""), templates.FeedLink(filters, "", nil), h.problemShell(h.searchShell(filters)), h.indexProblem(filters, err)).Render(r.Context(), w)
		return
	}

	h.cacheableFor(w, stamp, page, results)
	h.searchEdge(w, r)
	if heavy != nil {
		writeHeavy(w, heavy)
		return
	}
	page1.Render(r.Context(), w)
}

// renderUnderSlot renders a page that lists the whole tag vocabulary (the
// no-script "Show all tags" view) into memory under a search slot, which is
// given back before the caller writes anything, so a slow client cannot hold
// one. Rendering some 4,200 rows costs far more than counting them, and without
// the slot a flood of different filters renders them all at once. The caller
// holds no slot (find gave back its own), so this cannot wait on itself.
func (h *handler) renderUnderSlot(ctx context.Context, c templ.Component) ([]byte, error) {
	release, err := h.cache.AcquireSearchSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	var buf bytes.Buffer
	if err := c.Render(ctx, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// badPage renders the styled 400 for a malformed ?page= on a full-page route.
// The status stays 400, so it still shows up as a client error, but the body is
// the site's own page with a way back instead of a bare "Invalid page".
func (h *handler) badPage(w http.ResponseWriter, r *http.Request, firstPage string) {
	setHTML(w)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusBadRequest)
	templates.Layout("Invalid Page — itchgrep", h.shell(""), templates.BadPage(firstPage)).Render(r.Context(), w)
}

// shell is the page frame for every route that is not a result list. current
// is the nav item the page belongs to, or "" for a page that is not in the nav.
//
// The frame says noindex until a handler says otherwise (see indexable), so a
// page that is new, or that failed, is never offered to a search engine by
// default.
func (h *handler) shell(current templates.Page) templates.Shell {
	return templates.Shell{Age: h.freshness(), Coverage: h.coverage(), Current: current, Build: h.build, Meta: templates.NoIndexMeta()}
}

// indexable is the frame of a page that search engines may index, with its own
// description and its canonical address.
func (h *handler) indexable(current templates.Page, path, description string) templates.Shell {
	s := h.shell(current)
	s.Meta = templates.PageMeta(path, description)
	return s
}

// searchShell is the page frame for the routes built around a result list.
// Every one names itself in a visually hidden h1: the front page "Search
// itch.io", the rest "Search results". There is no visible headline above the
// search box, so this is the page's only h1 (a tag page names itself in a
// visible one instead).
func (h *handler) searchShell(f templates.Filters) templates.Shell {
	s := h.shell(templates.PageSearch)
	s.Search = true
	s.Meta = templates.NoIndexMeta()
	s.Meta.Adult = f.Explicit || f.RequiresExplicit()
	s.Home = f.Bare()
	if s.Home {
		s.Heading = "Search itch.io"
	} else {
		s.Heading = "Search Results"
	}
	return s
}

// problemShell gives a search page that could not show results an h1 of its
// own, in case the shell left it without one.
func (h *handler) problemShell(s templates.Shell) templates.Shell {
	if s.Heading == "" {
		s.Heading = "Search Results"
	}
	return s
}

// requestedForm is the request's own address in the shape Filters.PageURL
// writes, so the two compare directly.
func requestedForm(r *http.Request) string {
	if r.URL.RawQuery == "" {
		return r.URL.Path
	}
	return r.URL.Path + "?" + r.URL.RawQuery
}

// HandleResults serves one page of results as a fragment.
//
// It is a GET rather than the POST the search used to be, for three reasons: a
// POST is never cached by any shared cache, so every search reached the origin;
// a POST cannot be linked, bookmarked or reloaded; and the back button did not
// work. The response carries HX-Push-Url so the address bar shows the shareable
// /?... form rather than this endpoint.
func (h *handler) HandleResults(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	h.stampBuild(w)
	// The same parse as the full page, so a "#" search does the same thing
	// whichever path carries it. The address pushed below is the cleaned one.
	stamp := h.validator()
	filters, notes := h.parseSearch(r)

	page, ok := pageParam(r, h.cache.PageSize())
	if !ok {
		// A fragment, not a page: htmx swaps this into the results region
		// (app.js lets a 400 through), where a full document would nest one.
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusBadRequest)
		templates.BadPage(filters.ShareURL()).Render(r.Context(), w)
		return
	}

	// Set before the lookup, and taken back if the lookup fails: the address bar
	// follows what is shown, and a refused request shows nothing new.
	//
	// Set unconditionally rather than only for htmx requests. It is inert for
	// anything else, and making the response vary by request header would force
	// a Vary that fragments the edge cache.
	//
	// Only for the first page: infinite scroll must not rewrite the address bar
	// on every batch it pulls in.
	if page == 1 {
		w.Header().Set("HX-Push-Url", filters.ShareURL())
	}

	if h.notModified(w, r, stamp) {
		return
	}

	release, err := h.heavy.acquire(r.Context(), filters.AllTags && page == 1)
	defer release()
	var results templates.Results
	if err == nil {
		results, err = h.find(r.Context(), filters, page, page == 1)
	}
	var fragment templ.Component
	var heavy []byte
	if err == nil {
		results.Notes = h.withDetailsNote(filters, notes.Lines)
		// Page 1 replaces the whole region, because changing a filter changes the
		// sidebar counts and the controls as well as the cards. Later pages are
		// appended to the existing list, so they are cards alone.
		if page == 1 {
			fragment = templates.ResultsFragment(filters, results)
			if filters.AllTags {
				heavy, err = h.renderUnderSlot(r.Context(), fragment)
			}
		} else {
			fragment = templates.AssetPage(filters, results)
		}
	}
	if err != nil {
		logFailure("Error fetching results", err)
		w.Header().Del("HX-Push-Url")
		renderProblem(w, r, err)
		return
	}

	h.cacheableFor(w, stamp, page, results)
	h.searchEdge(w, r)
	if heavy != nil {
		writeHeavy(w, heavy)
		return
	}
	fragment.Render(r.Context(), w)
}

// generation is the token the sidebar fragment URL carries (v=): the data time
// and the first characters of app.js's content fingerprint. Either changing
// gives the fragment a new URL, so an edge copy rendered for the old data or the
// old script is never handed to a page that expects the new. The data time is
// the one of the dataset the page was built from (cache.Results.Dataset), never
// older than it, so the fragment a page asks for is not older than the page.
func generation(dataset time.Time) string {
	return fmt.Sprintf("%d-%s", dataset.Unix(), assetHashPrefix("app.js"))
}

// assetHashPrefix is the first 8 characters of a static file's fingerprint, read
// back out of its fingerprinted URL (/static/app.<hash>.js); empty if the file
// is not fingerprinted.
func assetHashPrefix(name string) string {
	parts := strings.Split(templates.Asset(name), ".")
	if len(parts) < 3 {
		return ""
	}
	hash := parts[len(parts)-2]
	if len(hash) > 8 {
		hash = hash[:8]
	}
	return hash
}

// cacheableFor is cacheable for a page of results, with the short lifetime for
// a page past the last (see cacheableBriefly).
func (h *handler) cacheableFor(w http.ResponseWriter, stamp time.Time, page int64, results templates.Results) {
	if page > 1 && len(results.Assets) == 0 {
		h.cacheableBriefly(w, stamp)
		return
	}
	h.cacheable(w, stamp)
}

// HandleResultsTags serves /results/tags: every tag the matches of the filters
// in the query string carry, as list rows, for app.js to search while the
// visitor types and to show under "Show all tags". The page itself holds only
// the ten most used; this is the whole vocabulary, not the first 200 of it. A
// fragment of rows and nothing else, so an error is an empty body with the
// honest status. The v parameter in the URL only keys the caches by data
// generation; the answer is always the current one.
func (h *handler) HandleResultsTags(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	h.stampBuild(w)
	// The tags the list leaves out while explicit listings are hidden, so the
	// finder does not call "#nsfw" unknown. Here and not in the page: a page that
	// hides explicit listings should not carry these words for a crawler to read.
	w.Header().Set("X-Itchgrep-Explicit-Tags", strings.Join(models.ExplicitTags, " "))
	stamp, done := h.begin(w, r)
	if done {
		return
	}
	filters := parseFilters(r, h.cache.Rates())
	// A place first, then (inside the build) a slot, in that order always. Held
	// until the body has been written, a hit on the body cache included, because
	// a copy being written is as large as one being built.
	release, err := h.heavy.acquire(r.Context(), true)
	if err != nil {
		logFailure("Error fetching the tag list", err)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(failStatus(w, err))
		return
	}
	defer release()
	// The same list for every request with these filters until the next publish,
	// and a large one (the whole vocabulary), so it is rendered once per
	// generation and shared. The generation is read before the list is built, so
	// the body is never older than the generation it is filed under, or than the
	// stamp the response carries.
	body, err := h.bodies.get(r.Context(), h.bodyGeneration(), "tags\x00"+filters.ShareURL(), func(ctx context.Context) ([]byte, error) {
		tags, err := h.cache.TagCountsContext(ctx, searchOptions(filters, 1))
		if err != nil {
			return nil, err
		}
		// Rendering 4,200 rows is far more work than counting them, and holds
		// megabytes. It takes a search slot, after the count has given back any
		// it took, so a flood of different filters is refused rather than served
		// all at once.
		release, err := h.cache.AcquireSearchSlot(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
		var buf bytes.Buffer
		if err := templates.TagRows(filters, tags).Render(ctx, &buf); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	})
	if err != nil {
		logFailure("Error fetching the tag list", err)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(failStatus(w, err))
		return
	}

	h.cacheable(w, stamp)
	writeHeavy(w, body)
}

// bodyGeneration names the dataset the rendered-body cache is valid for. Full
// nanosecond resolution, so two publishes in one second never share it.
func (h *handler) bodyGeneration() string {
	return strconv.FormatInt(h.cache.DataUpdatedTime().UnixNano(), 10)
}

// parseSearch is parseFilters plus the "#" search: tag words in the text become
// the tag filters, and what could not be honored comes back as sentences. The
// text is only looked at when it holds a "#", so an ordinary search costs
// nothing extra.
func (h *handler) parseSearch(r *http.Request) (templates.Filters, searchNotes) {
	filters := parseFilters(r, h.cache.Rates())
	if !strings.Contains(filters.Query, "#") {
		return filters, searchNotes{}
	}
	filters, notes, _ := applyHashTags(filters, h.vocabularyFor())
	// "#nsfw" typed makes an explicit tag a required one, after the choice was
	// read: the page shows them anyway and its address has no parameter to say so.
	if filters.RequiresExplicit() {
		filters.Explicit = false
	}
	return filters, notes
}

// searchOptions is the query layer's reading of a set of filters.
func searchOptions(filters templates.Filters, page int64) cache.SearchOptions {
	return cache.SearchOptions{
		Query:       filters.Query,
		Tags:        filters.Tags,
		ExcludeTags: filters.NotTags,
		Author:      filters.Author,
		Price:       filters.Price,
		MinPrice:    filters.Min,
		MaxPrice:    filters.Max,
		Currency:    filters.Currency,
		Kind:        filters.Kind,
		Details:     filters.Details,
		Sort:        filters.Sort,
		Like:        filters.Like,
		Page:        page,
		// Hidden unless asked for. The cache decides when that cannot hold (an
		// explicit required tag or source), so the choice is all the web layer says.
		HideExplicit: !filters.Explicit,
	}
}

// find runs the query and shapes the answer for the templates. Everything the
// answer says about the dataset (prices' rates, the controls it can honor, the
// generation) comes from the dataset the results came from. The "show all tags"
// list is counted by a second call and may come from a newer one: it names tags,
// never assets.
func (h *handler) find(ctx context.Context, filters templates.Filters, page int64, facets bool) (templates.Results, error) {
	opts := searchOptions(filters, page)
	// A load-more page appends cards alone, so the facet (and the lift ranking
	// over it) would be computed and thrown away. A full page render, even of
	// page 2, still needs the sidebar.
	opts.NoFacets = !facets
	// The tabs are drawn with the sidebar, and a load-more page draws neither.
	opts.WantCatalogs = facets
	found, err := h.cache.FindContext(ctx, opts)
	if err != nil {
		return templates.Results{}, err
	}
	var allTags []models.Tag
	if facets && filters.AllTags {
		// The no-script "Show all tags" page lists the whole vocabulary itself.
		if allTags, err = h.cache.TagCountsContext(ctx, searchOptions(filters, 1)); err != nil {
			return templates.Results{}, err
		}
	}
	// The index serves at most cache.MaxIndexResults hits, so a list it answered
	// stops there even when more matched.
	var shownCap int64
	reach := found.Total
	if found.IndexAnswered && found.Total > cache.MaxIndexResults {
		shownCap, reach = cache.MaxIndexResults, cache.MaxIndexResults
	}
	res := templates.Results{
		ShownCap:   shownCap,
		AllTags:    allTags,
		Assets:     found.Assets,
		Total:      found.Total,
		Tags:       found.Tags,
		Page:       page,
		PageSize:   h.cache.PageSize(),
		Rates:      found.Dataset.Rates,
		Generation: generation(found.Dataset.Updated),
		HasRecency: found.Dataset.HasRecencyFor(filters.Kind),
		HasGames:   found.Dataset.HasGames,
		MoreKinds:  found.Dataset.MoreKinds,
		HasGems:    found.Dataset.HasGems(),
		Details:    detailChoices(found.Dataset.Details),
		HasDated:   found.Dataset.HasDated,
		Catalogs:   catalogCounts(found.Catalogs),
		// Computed from the totals rather than from whether this page came back
		// full, so the last page of results does not trigger one more request
		// that can only return nothing.
		HasMore: page*h.cache.PageSize() < reach,
		// LikeTitle threads the ?like= source asset's title from the search
		// layer through to the chip row - see cache.Results.LikeTitle.
		LikeTitle:       found.LikeTitle,
		LikeNoTags:      found.LikeNoTags,
		AnyWordFallback: found.AnyWordFallback,

		ExplicitMatches: found.ExplicitMatches,
		ExplicitHidden:  found.ExplicitHidden,
		ExplicitForced:  found.ExplicitForced,
	}
	if facets && found.Total == 0 && found.ExplicitMatches == 0 && filters.Like == "" {
		res.TagSuggestions = h.tagSuggestions(filters)
	}
	return res, nil
}

// catalogCounts is the tab counts as the templates take them.
func catalogCounts(c *cache.Catalogs) *templates.CatalogCounts {
	if c == nil {
		return nil
	}
	return &templates.CatalogCounts{Assets: c.Assets, Games: c.Games, More: c.More}
}

// HandleNew serves /new: the newest arrivals the crawl has stamped a
// FirstSeen for, most recent first, capped rather than paged.
//
// MinFirstSeen: 1 is "FirstSeenUnix > 0" - every genuine arrival has a real
// Unix second in it, so anything at or above 1 is stamped and anything at 0
// is the unknown old stock this page must never show. Limit bypasses the
// configured page size entirely: this page has no further page to request, so
// its cap is a property of the page, not of pagination.
func (h *handler) HandleNew(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	stamp, done := h.begin(w, r)
	if done {
		return
	}
	show := r.URL.Query().Get(templates.ExplicitParam) == templates.ExplicitShow
	newest := func(hide bool) cache.SearchOptions { return newOptions(hide) }
	found, err := h.cache.FindContext(r.Context(), newest(!show))
	if err == nil && !show && found.ExplicitMatches > 0 {
		// The newest 72 with them in is what the page would hold if shown, and
		// the line counts the explicit ones among those, not every match.
		var all cache.Results
		if all, err = h.cache.FindContext(r.Context(), newest(false)); err == nil {
			found.ExplicitMatches = explicitAmong(all.Assets)
		}
	} else if err == nil && show {
		found.ExplicitMatches = explicitAmong(found.Assets)
	}
	if err != nil {
		logFailure("Error rendering /new", err)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(failStatus(w, err))
		templates.Layout(templates.NewTitle, h.shell(templates.PageNew), templates.ArrivalsPage(nil, h.cache.Rates(), templates.NewExplicit{}, false)).Render(r.Context(), w)
		return
	}

	h.cacheable(w, stamp)
	shell := h.indexable(templates.PageNew, "/new", templates.NewDescription)
	shell.Covers = len(found.Assets) > 0
	shell.Meta.JSONLD = templates.BreadcrumbJSONLD("/new", "New Assets")
	if show {
		// A page of explicit listings by choice: like every page with a query
		// string, not one to index, and rated adult.
		shell.Meta = templates.Meta{Robots: templates.RobotsNoIndex, Adult: true}
	}
	ex := templates.NewExplicit{Matches: found.ExplicitMatches, Hidden: found.ExplicitHidden, Show: show}
	templates.Layout(templates.NewTitle, shell, templates.ArrivalsPage(found.Assets, found.Dataset.Rates, ex, show)).Render(r.Context(), w)
}

// explicitAmong is how many of the listings are explicit.
func explicitAmong(assets []models.Asset) int64 {
	var n int64
	for _, a := range assets {
		if a.Explicit() {
			n++
		}
	}
	return n
}

// newOptions is the query /new asks, hiding explicit listings or not.
func newOptions(hide bool) cache.SearchOptions {
	return cache.SearchOptions{
		HideExplicit: hide,
		MinFirstSeen: 1,
		// Assets only: games enter and leave a popularity-bounded sample, so
		// their FirstSeen means nothing. The crawl leaves it zero, and this
		// keeps a dataset an earlier build stamped from listing them anyway.
		Kind:  models.KindAssets,
		Sort:  models.SortNew,
		Limit: maxNewAssets,
		Page:  1,
		// This page has no sidebar - nothing ever reads Results.Tags here -
		// so the facet bleve would otherwise compute over the whole match
		// set is work with no reader.
		NoFacets: true,
	}
}

// HandleFeed serves /feed: an Atom document for the current filters.
// parseFilters is reused exactly, so any share URL's query string is a valid
// feed query - the same tags, author and price narrowing the results page
// would apply. Entries are bounded to genuine arrivals the same way /new is
// (MinFirstSeen: 1), newest first, capped rather than paged, because a feed
// reader has no notion of "load more" to offer.
func (h *handler) HandleFeed(w http.ResponseWriter, r *http.Request) {
	// The validator is read first, as begin does for a page, and a reader that
	// already holds a copy at least that new is told so without a search.
	stamp := h.validator()
	policy := func() { h.feedPolicy(w, stamp) }
	if documentModified(w, r, stamp, policy) {
		return
	}
	filters := parseFilters(r, h.cache.Rates())

	// The same document for every request with these filters until the next
	// publish, and feed readers poll, so it is built once per generation. The
	// key is the feed's address, which carries explicit=show, so the two kinds of
	// feed never share a body.
	scope, scoped := templates.FeedQuery(r.URL.Query())
	plan := feedSearch(scope, scoped)
	feedKey := filters.FeedURL()
	if scoped {
		feedKey = filters.FeedURLFor(scope)
	}
	body, err := h.bodies.get(r.Context(), h.bodyGeneration(), "feed\x00"+feedKey, func(ctx context.Context) ([]byte, error) {
		opts := cache.SearchOptions{
			HideExplicit: !filters.Explicit,
			Query:        filters.Query,
			Tags:         filters.Tags,
			ExcludeTags:  filters.NotTags,
			Author:       filters.Author,
			Price:        filters.Price,
			MinPrice:     filters.Min,
			MaxPrice:     filters.Max,
			Currency:     filters.Currency,
			Like:         filters.Like,
			// The More filters choices narrow a feed as they narrow the page.
			Details:      filters.Details,
			MinFirstSeen: plan.minFirstSeen,
			// Assets only unless the address names a scope (see feedSearch),
			// for the same reason as /new. Overrides ?kind=.
			Kind:  plan.kind,
			Sort:  plan.sort,
			Limit: maxFeedEntries,
			Page:  1,
			// An Atom feed has no sidebar either - see the same field on
			// HandleNew above.
			NoFacets: true,
		}
		found, err := h.cache.FindContext(ctx, opts)
		if err != nil {
			return nil, err
		}
		if !scoped {
			return templates.NewFeed(filters, found.Assets, found.Dataset.Rates, found.Dataset.Updated, found.LikeTitle, detailChoices(found.Dataset.Details)).Render()
		}
		dated, assets := plan.dated, found.Assets
		if !found.Dataset.HasDated {
			// No listing has a date, so the dated ordering has nothing to list.
			// The scopes with assets fall back to the original feed; the rest
			// are empty, still a valid feed.
			assets, dated = nil, false
			if fb, ok := feedFallback(scope); ok {
				opts.Kind, opts.MinFirstSeen, opts.Sort = fb.kind, fb.minFirstSeen, fb.sort
				if found, err = h.cache.FindContext(ctx, opts); err != nil {
					return nil, err
				}
				assets = found.Assets
			}
		}
		return templates.NewScopedFeed(filters, scope, assets, found.Dataset.Rates, found.Dataset.Updated, found.LikeTitle, detailChoices(found.Dataset.Details), dated).Render()
	})
	if err != nil {
		logFailure("Error rendering /feed", err)
		w.Header().Set("Cache-Control", "no-store")
		// xml.Marshal on this struct only fails on a value it cannot encode,
		// which nothing here supplies - but the response has already promised
		// atom+xml, so a failure here must not fall through to writing one
		// anyway; it is a plain 500 rather than the retryable 503.
		status := http.StatusInternalServerError
		if errors.Is(err, cache.ErrNotReady) || isBusy(err) {
			status = failStatus(w, err)
		}
		http.Error(w, "Feed temporarily unavailable", status)
		return
	}

	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	policy()
	w.Write(body)
}

// feedPolicy sets the feed's Cache-Control and Last-Modified: the validator the
// request began under, kept for an hour, briefly while the data is damaged, and
// not at all while it is not ready.
func (h *handler) feedPolicy(w http.ResponseWriter, stamp time.Time) {
	switch {
	case stamp.IsZero() || h.cache.NoStore():
		w.Header().Set("Cache-Control", "no-store")
	case h.cache.Uncacheable():
		w.Header().Set("Cache-Control", damagedCacheControl)
		stampDataTime(w, stamp)
	default:
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", feedMaxAge))
		stampDataTime(w, stamp)
	}
}

// parseFilters reads the filter state out of a request.
//
// Unrecognized values for the enumerated parameters are dropped rather than
// rejected. They can only come from a hand-edited or stale URL, and answering
// those with a 400 would put an error page behind a link that has an obvious,
// harmless reading - whereas a bad ?page= is structural and does get rejected.
func parseFilters(r *http.Request, rates money.Rates) templates.Filters {
	return parseFilterValues(r.URL.Query(), rates)
}

// parseFilterValues is parseFilters over an already-parsed query string, so
// the request logger can read the HX-Current-URL header the same way.
func parseFilterValues(q url.Values, rates money.Rates) templates.Filters {

	f := templates.Filters{Query: clampQuery(q.Get("q"))}

	// Both encodings are accepted: ?tags=a,b is what the links generate, while
	// ?tags=a&tags=b is what a plain HTML form submission produces from the
	// hidden fields that carry the filters through a search.
	//
	// Parsing stops at the cap rather than looping over every value and letting
	// WithTag refuse each one: an over-long URL has nothing past the cap worth
	// reading, and the caller redirects it to the canonical form anyway.
tags:
	for _, raw := range q["tags"] {
		for _, tag := range strings.Split(raw, ",") {
			if f.AtTagLimit() {
				break tags
			}
			if tag = normalizeTag(tag); tag != "" {
				f = f.WithTag(tag)
			}
		}
	}
	// Applied after the inclusions, so that a URL asserting both ends up
	// excluding: WithNotTag drops the tag from the required list, and the last
	// instruction in the URL is the one that stands.
not:
	for _, raw := range q["not"] {
		for _, tag := range strings.Split(raw, ",") {
			if f.AtNotTagLimit() {
				break not
			}
			if tag = normalizeTag(tag); tag != "" {
				f = f.WithNotTag(tag)
			}
		}
	}

	f.Like = normalizeGameId(q.Get("like"))

	f.Author = clampAuthor(q.Get("author"))

	switch q.Get("price") {
	case models.PricingFree:
		f.Price = models.PricingFree
	case models.PricingPaid:
		f.Price = models.PricingPaid
	case models.PricingUnder5:
		f.Price = models.PricingUnder5
	case models.PricingUnder20:
		f.Price = models.PricingUnder20
	}

	// The catalog split. Like the other enumerated parameters, an unknown value
	// is dropped rather than rejected: it can only come from a stale or
	// hand-edited URL, and "" (both catalogs) is the harmless reading.
	if kind := q.Get("kind"); models.ValidKind(kind) {
		f.Kind = kind
	}
	f.Details = parseDetails(q)

	switch q.Get("sort") {
	case models.SortRelevance:
		f.Sort = models.SortRelevance
	case models.SortPopular:
		f.Sort = models.SortPopular
	case models.SortTitle:
		f.Sort = models.SortTitle
	case models.SortPrice:
		f.Sort = models.SortPrice
	case models.SortRecent:
		f.Sort = models.SortRecent
	case models.SortGems:
		f.Sort = models.SortGems
	}

	// Relevance means nothing without a query - every document scores the
	// same - so the control shows "Popular" as active there. Dropping it lets
	// the canonical redirect remove it from the address.
	if f.Sort == models.SortRelevance && f.Query == "" {
		f.Sort = ""
	}

	f.Currency = normalizeCurrency(q.Get("cur"), rates)

	// A price range replaces the preset: when a hand-typed address carries both,
	// the range wins and the preset is dropped, so the canonical address has
	// one or the other. Ends that are not plain amounts are ignored. The amounts
	// are in the selected currency, so the currency is read first (below) and
	// the range is checked against nothing else here.
	f = f.WithRange(q.Get("min"), q.Get("max"))

	// The no-script "More tags" link. Display only; see Filters.AllTags.
	f.AllTags = q.Get(templates.MoreTagsParam) == "1"

	// Only the one value counts; anything else is the default, hidden. Dropped
	// when a required tag is explicit, because that page shows them anyway and its
	// address has no parameter to say so.
	f.Explicit = q.Get(templates.ExplicitParam) == templates.ExplicitShow && !f.RequiresExplicit()

	return f
}

// normalizeCurrency accepts only a currency the loaded snapshot can actually
// convert to. An unknown code is dropped rather than carried, so the control
// never shows a selection that silently converts nothing.
func normalizeCurrency(cur string, rates money.Rates) string {
	cur = strings.ToUpper(strings.TrimSpace(cur))
	if cur == "" || !rates.Has(cur) {
		return ""
	}
	return cur
}

// clampAuthor bounds an author parameter. It is matched exactly against a
// keyword field, so anything longer than a plausible display name can only be
// junk - but unlike a tag it has no restricted alphabet, since itch.io names
// contain spaces, punctuation and every script there is.
func clampAuthor(author string) string {
	author = strings.TrimSpace(author)
	if len(author) > maxAuthorLen {
		return ""
	}
	return author
}

// normalizeTag reduces a tag parameter to a slug, or to "" if it is not one.
// itch.io slugs are lowercase alphanumerics and hyphens; anything else is a
// typo or an injection attempt, and either way matches no document.
func normalizeTag(tag string) string { return models.NormalizeTagSlug(tag) }

// normalizeGameId reduces a like= parameter to a GameId, or to "" if it is
// not shaped like one. itch.io ids are decimal digits only, so anything else
// cannot match a real asset and is dropped the same way an out-of-alphabet
// tag is - the search layer then treats an empty Like exactly like the
// parameter being absent.
func normalizeGameId(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > maxGameIdLen {
		return ""
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return id
}

// clampQuery bounds an incoming query so a pathological one cannot be turned
// into an expensive index pass.
//
// Cut on a rune boundary, not a byte one. itch.io's catalog is searched in
// every script there is, and slicing a multi-byte character in half produces
// invalid UTF-8 that then travels into the query, the page title and the value
// of the search box.
func clampQuery(q string) string {
	q = strings.TrimSpace(q)
	if len(q) <= maxQueryLen {
		return q
	}
	cut := maxQueryLen
	for cut > 0 && !utf8.RuneStart(q[cut]) {
		cut--
	}
	// Trimmed again: the cut can land just after whitespace, and a query that
	// still ends in a space is not a fixed point of this function, which would
	// make the canonical redirect take a second hop.
	return strings.TrimSpace(q[:cut])
}

// statusFor maps a cache.Find error onto a response status.
//
// Everything that is not ErrNotReady is a server fault - a corrupt segment or
// an IO failure out of bleve, not a mistake in what the visitor asked for.
// The one error that used to reach here from a bad request, an invalid page
// number, never gets this far: HandleIndex, HandleResults and HandleTag all
// call pageParam and answer 400 themselves before touching the cache, so by
// the time an error comes back from Find it is always the cache's fault, not
// the request's - and hiding that behind 400 would keep it out of 5xx
// monitoring, which is exactly the failure this exists to stop.
func statusFor(err error) int {
	if errors.Is(err, cache.ErrNotReady) || isBusy(err) {
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// renderProblem answers a failed fetch with a rendered notice rather than a
// bare error string. The status code stays honest. app.js does not swap a 503
// into the page: it shows its own message with Try again and leaves the results
// as they were, naming the kind of refusal from X-Itchgrep-Reason. The notice is
// for a client that reads the body (a first load without a swap, or no script).
func renderProblem(w http.ResponseWriter, r *http.Request, err error) {
	setHTML(w)
	// A transient failure must not be cached, least of all by a shared cache.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(failStatus(w, err))
	if errors.Is(err, cache.ErrNotReady) {
		templates.NotReady().Render(r.Context(), w)
		return
	}
	if isBusy(err) {
		templates.Busy().Render(r.Context(), w)
		return
	}
	templates.SearchFailed().Render(r.Context(), w)
}

// HandleAbout serves /about: the project's credits and license page.
//
// Always the full document. This used to answer HX-Request with a bare
// fragment for the masthead links to swap in place, but that left the
// visitor on the previous URL reading about-content; the links are plain
// navigations now, so nothing sends an HX-Request here any more.
func (h *handler) HandleAbout(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	stamp, done := h.begin(w, r)
	if done {
		return
	}
	h.cacheable(w, stamp)
	shell := h.shell(templates.PageAbout)
	shell.Meta = templates.PageMetaWithTrail("/about", templates.AboutDescription, "About itchgrep")
	templates.Layout("About — itchgrep", shell, templates.About(h.freshness(), h.coverage())).Render(r.Context(), w)
}

// HandlePrivacy serves /privacy, the privacy policy.
func (h *handler) HandlePrivacy(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	stamp, done := h.begin(w, r)
	if done {
		return
	}
	h.cacheable(w, stamp)
	shell := h.shell(templates.PagePrivacy)
	shell.Meta = templates.PageMetaWithTrail("/privacy", templates.PrivacyDescription, "Privacy Policy")
	templates.Layout("Privacy Policy — itchgrep", shell, templates.Privacy()).Render(r.Context(), w)
}

// HandleSaved serves /saved: the masthead around an empty grid that app.js
// fills from localStorage. There is no query to run and nothing per-visitor
// to look up - the saved list itself never reaches this handler, or any
// other part of the server - so the response is the same document for every
// request, cacheable exactly like the other static shells.
func (h *handler) HandleSaved(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	stamp, done := h.begin(w, r)
	if done {
		return
	}
	h.cacheable(w, stamp)
	shell := h.shell(templates.PageSaved)
	shell.Meta.Description = templates.SavedDescription
	templates.Layout("Saved — itchgrep", shell, templates.SavedPage()).Render(r.Context(), w)
}

// HandleStats serves the public traffic page. It renders inside the
// rate-limited route group like every other page, and it is cached far more
// briefly than a result fragment - see statsMaxAge.
func (h *handler) HandleStats(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", statsMaxAge))
	traffic := templates.NewTraffic(h.metrics.Snapshot(), time.Now())
	shell := h.shell(templates.PageStats)
	shell.Meta = templates.PageMetaWithTrail("/stats", templates.StatsDescription, "Stats")
	templates.Layout(templates.StatsTitle, shell, templates.StatsPage(traffic, h.history(), h.coverage(), h.freshness())).Render(r.Context(), w)
}

// retryAfterSeconds is how long a client is told to wait before asking again
// when the index has not loaded yet.
const retryAfterSeconds = "30"

// busyRetryAfterSeconds is the same for a search refused because every search
// slot stayed taken (cache.ErrBusy): a burst clears in seconds, not minutes.
const busyRetryAfterSeconds = "2"

// isBusy reports whether err is the server declining work for want of capacity,
// or the client having gone away: a 503 the visitor can retry, and not a fault
// to count.
func isBusy(err error) bool {
	return errors.Is(err, cache.ErrBusy) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// logFailure logs a failed lookup at the level it deserves. A client that went
// away is not worth a line, and a refusal for capacity is the limit working,
// so neither is logged as an error that pages someone.
func logFailure(what string, err error) {
	switch {
	case errors.Is(err, context.Canceled):
	case isBusy(err):
		logging.Warning("%s: search capacity busy, asked the client to retry: %s", what, err)
	default:
		logging.Error("%s: %s", what, err)
	}
}

// setHTML names the type of an HTML response. Left to net/http's sniffing, a
// fragment that opens with an element the sniffer does not know (a list item,
// an article) goes out as text/plain.
func setHTML(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
}

// failStatus is statusFor for a handler that is about to write the status: a
// 503 also carries Retry-After, so a client or a crawler backs off for the
// time a first load needs instead of retrying at once. X-Itchgrep-Reason says
// which kind of refusal it is (busy, or loading for an index not yet built), so
// app.js can word its message without reading the body. Call it before
// WriteHeader, because headers set after are not sent.
func failStatus(w http.ResponseWriter, err error) int {
	status := statusFor(err)
	if status == http.StatusServiceUnavailable {
		if isBusy(err) {
			w.Header().Set("Retry-After", busyRetryAfterSeconds)
			w.Header().Set("X-Itchgrep-Reason", "busy")
		} else {
			w.Header().Set("Retry-After", retryAfterSeconds)
			w.Header().Set("X-Itchgrep-Reason", "loading")
		}
	}
	return status
}

// indexProblem is the notice a search page shows where its results would be.
func (h *handler) indexProblem(f templates.Filters, err error) templ.Component {
	switch {
	case isBusy(err):
		return templates.IndexBusy(f)
	default:
		return templates.IndexProblem(f, errors.Is(err, cache.ErrNotReady))
	}
}
