package cache

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
	"math"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/search/query"
)

// maxFacetTags is how many tags the sidebar asks bleve to count. The vocabulary
// is some 4,200 tags and the sidebar shows a few dozen, but the facet has to be wide
// enough that the displayed head is the real head rather than the head of an
// arbitrary truncation.
const maxFacetTags = 200

// MaxIndexResults is how deep into a result set the search index serves: a
// request for hits past it is answered as a page past the end, without asking
// the index. The index fills a collector sized from+size for every request, so
// an uncapped page number made one request allocate a collector of hundreds of
// thousands of entries, and a few hundred of them at once exhausted the
// server's memory. Ten thousand results is 278 pages of 36, far past what a
// person reads; a search that matters narrows long before that. The match total
// is still the real one. Requests answered in memory (no text query) are not
// bound by it.
const MaxIndexResults = 10000

// SearchOptions is one request for results. The zero value is the unfiltered
// first page in popularity order, which is the site's front page.
type SearchOptions struct {
	Query string
	// Tags are combined with AND: an asset must carry every one of them. OR
	// would have been the cheaper implementation and the wrong behavior -
	// adding a second tag to a filter is how a person narrows a search, and a
	// filter that grows the result set when you add to it reads as broken.
	Tags []string
	// ExcludeTags are the mirror image: an asset carrying any of them is out,
	// regardless of what else it matches. Narrowing by what you do not want is
	// often easier than naming what you do - "2d, not pixel-art" has no
	// positive phrasing.
	ExcludeTags []string
	// Author restricts to one creator, matched exactly rather than searched.
	Author string
	Price  string // "", or one of the models.Pricing* values
	Sort   string // one of the Sort* constants; empty picks a sensible default
	Page   int64

	// Kind restricts to one catalog: models.KindAssets, models.KindGames, or
	// "" for both. The catalogs are separate browses over one index, so this
	// is a filter rather than a different search path - and one every request
	// carries, since the ?kind= control shapes the whole result set.
	Kind string

	// Details are the filters of the More filters panel (platform, engine, license,
	// session length, input, language, accessibility). A listing with no details is
	// left out of an answer that has any of them, and a dataset with none answers
	// nothing. Sort SortGems is the hidden gems filter and ordering in one.
	Details models.DetailFilter

	// MinFirstSeen filters to assets whose FirstSeenUnix is at least this
	// value. Zero means no filter - most callers do not care when an asset
	// first appeared, and a document stamped FirstSeenUnix 0 (unknown) would
	// otherwise need special-casing to stay included by default.
	MinFirstSeen int64

	// Limit, when set, is the exact number of hits to fetch in one pass,
	// overriding pageSize for the size of the single bleve request. It exists
	// for /new, which shows a fixed-size page with no "next" to ask for -
	// every other caller pages through pageSize and leaves this zero.
	Limit int64

	// Like, when set, is the GameId of an asset to find similar items to. The
	// results are that asset's similarity list (see similar.go): the best few
	// hundred listings of each catalog by the likeness of their tags, never the
	// asset itself. Every other filter narrows that list, and the default
	// order is the likeness. An unknown id yields an empty result set rather
	// than an error, so a stale or hand-edited link degrades the same way an
	// unknown tag does.
	Like string

	// NoFacets skips the tag facet bleve would otherwise compute over the
	// whole match set. It exists for /new and /feed, which render a fixed
	// list with no sidebar to fill in - the facet costs a pass over up to
	// maxFacetTags terms regardless of whether anything reads Results.Tags
	// afterwards, so a caller that never will should say so up front rather
	// than pay for it and discard the answer.
	NoFacets bool

	// WantCatalogs asks for Results.Catalogs: how many results each catalog
	// holds under every other filter of this request, for the tabs. Only the
	// page that renders the tabs sets it; a load-more page leaves it off and
	// pays nothing.
	WantCatalogs bool

	// MinPrice and MaxPrice are the ends of a price range, canonical decimal
	// text (models.CanonicalRange) in Currency, or US dollars when that is
	// empty. Either may be empty: only Min means that amount and up, only Max
	// means up to it, both inclusive. A range replaces Price. Free items match
	// unless Min is above zero; an item whose price could not be read never
	// matches, whichever ends are set.
	MinPrice, MaxPrice string
	Currency           string

	// HideExplicit leaves out the listings that carry an explicit tag (see
	// models.ExplicitTags), and everything that counts them: the total, the tab
	// counts, the tags. The zero value hides nothing, so a caller that never heard
	// of the filter gets the answer it always did; the web layer turns it on by
	// default. It is switched off for a request that names an explicit tag or
	// follows an explicit listing (see hideFor), and for a dataset with nothing
	// explicit in it.
	HideExplicit bool

	// forced is set by degraded when a required explicit tag, or an explicit
	// similarity source, shows them, whichever way the request asked.
	forced bool

	// usdLo and usdHi are the range in dollars, filled by degraded from the
	// loaded snapshot of exchange rates; hasRange is whether there is one.
	// Every query path reads these and nothing else, so the in-memory engine and
	// the index cannot disagree about a boundary.
	usdLo, usdHi float64
	hasRange     bool
}

// Results is one page of assets plus the context the UI needs around them: how
// many matched in total, and which tags those matches carry.
type Results struct {
	Assets []models.Asset
	Total  int64
	// Tags are the most common tags across the whole match set, not just this
	// page, so the sidebar is a map of where the rest of the results are rather
	// than a description of the 36 on screen.
	Tags []models.Tag

	// LikeTitle is the title of the ?like= source asset, threaded through so
	// the caller can render "similar to X" without a second lookup. Empty
	// when Like was not set, or was set to an id nothing was found for.
	LikeTitle string

	// LikeNoTags is set when the ?like= source asset exists but has no tags,
	// so there is nothing to compare it by and the empty answer says so.
	LikeNoTags bool

	// AnyWordFallback is set when no asset contains every word of the text
	// query, and these results are the ones that match any word instead.
	// The caller says so; otherwise the page would read as a normal match.
	AnyWordFallback bool

	// IndexAnswered is set when the search index produced this answer, which
	// serves at most MaxIndexResults hits however many matched (Total is still
	// the real count). The caller uses it to stop offering further pages at the
	// cap and to say why.
	IndexAnswered bool

	// Catalogs is how many results each catalog holds under the filters of
	// this request, when it asked (SearchOptions.WantCatalogs) and the dataset
	// has both catalogs; nil otherwise. It counts in the same mode as the
	// results (AnyWordFallback), from the same dataset.
	Catalogs *Catalogs

	// ExplicitMatches is how many of the matches are explicit listings: the ones
	// left out when ExplicitHidden is set, the ones among the results when it is
	// not. It counts the matches of the request's own catalog under all its other
	// filters, so "N hidden" and the total add up to what showing them would give.
	ExplicitMatches int64
	// ExplicitHidden is set when explicit listings were left out of this answer.
	ExplicitHidden bool
	// ExplicitForced is set when the request asked to hide explicit listings and
	// did not get to, because it requires an explicit tag or follows an explicit
	// listing.
	ExplicitForced bool

	// Dataset describes the dataset this answer was computed from. A page that
	// shows more than the assets (their prices converted at the loaded rates, the
	// controls the dataset can honor, the validator the response is stamped with)
	// reads those from here rather than asking the cache again, which might by
	// then have swapped in the next dataset.
	Dataset DatasetInfo
}

// Catalogs is a result count per catalog. The count of everything is the sum, so
// it is not stored. More is the six more categories in the order of
// models.MoreKinds.
type Catalogs struct {
	Assets, Games int64
	More          [models.NumKinds - 2]int64
}

// All is the count of every catalog together.
func (c Catalogs) All() int64 {
	n := c.Assets + c.Games
	for _, m := range c.More {
		n += m
	}
	return n
}

// For is the count of one catalog, zero for a kind that is none.
func (c Catalogs) For(kind string) int64 {
	switch i := models.KindIndex(kind); {
	case i == 0:
		return c.Assets
	case i == 1:
		return c.Games
	case i >= 2:
		return c.More[i-2]
	}
	return 0
}

// catalogsOf is Catalogs from counts in the order of models.KindIndex.
func catalogsOf(n [models.NumKinds]int64) *Catalogs {
	c := &Catalogs{Assets: n[0], Games: n[1]}
	copy(c.More[:], n[2:])
	return c
}

// DatasetInfo is what a response needs to know about the dataset it was built
// from, copied out of it so that it can be used after the request's view is
// done.
type DatasetInfo struct {
	// Updated is when the dataset was published: the data time Last-Modified
	// follows. Zero when nothing was loaded.
	Updated time.Time
	// Rates is the exchange-rate snapshot the dataset's prices convert with.
	Rates money.Rates
	// HasPriceBands, HasKind and HasGames are the dataset's capabilities (see the
	// fields of the same names on the dataset).
	HasPriceBands, HasKind, HasGames bool

	hasRecency bool

	// Details is what the More filters panel can offer, nil when the dataset has
	// no details; MoreKinds the more categories that have a listing, in the order
	// of models.MoreKinds; hasGems whether the Hidden gems sort is offered.
	Details   *DetailInfo
	MoreKinds []string
	hasGems   bool
	// HasDated is set when at least one listing has a known date of its own
	// (Asset.Dated), which the scoped feeds need for the listings other than game
	// assets (models.SortDated). It is false for data published before the dates
	// were. Game assets are dated by when they were first seen when they have no
	// date of their own, so they do not need it.
	HasDated bool
}

// HasGems reports whether the dataset has enough scored listings to offer the
// Hidden gems sort.
func (d DatasetInfo) HasGems() bool { return d.hasGems }

// HasRecencyFor is Cache.HasRecencyFor for the dataset.
func (d DatasetInfo) HasRecencyFor(kind string) bool { return recencyFor(d.hasRecency, kind) }

func (d *dataset) info() DatasetInfo {
	info := DatasetInfo{Updated: d.dataUpdatedTime, Rates: d.rates, HasPriceBands: d.hasPriceBands, HasKind: d.hasKind, HasGames: d.hasGames, hasRecency: d.hasRecency}
	if e := d.eng; e != nil {
		info.Details, info.MoreKinds, info.hasGems = e.detInfo, e.moreKinds, e.hasGems()
		info.HasDated = e.nDated > 0
	}
	return info
}

// resolvedSort is the ordering to apply, filling in the default. Relevance is
// only meaningful when something was searched for; with no query every document
// scores identically and "best match" degenerates into index order.
func (o SearchOptions) resolvedSort() string {
	switch o.Sort {
	case models.SortPopular, models.SortTitle, models.SortPrice, models.SortRecent, models.SortNew, models.SortGems, models.SortDated:
		return o.Sort
	case models.SortRelevance:
		if o.Query != "" {
			return models.SortRelevance
		}
	}
	// The likeness is what a similarity list is for, so it leads while there is
	// one, whatever else narrows it. Asking for it with no source is asking for
	// nothing to rank by.
	if o.Like != "" {
		return models.SortSimilar
	}
	if o.Query == "" {
		return models.SortPopular
	}
	return models.SortRelevance
}

// filtered reports whether anything narrows the catalog. An unfiltered,
// unsorted, unsearched request is the front page, which has a much cheaper
// answer than a search.
func (o SearchOptions) filtered() bool {
	return o.Query != "" || len(o.Tags) > 0 || len(o.ExcludeTags) > 0 ||
		o.Price != "" || o.hasRange || o.MinPrice != "" || o.MaxPrice != "" || o.Author != "" || o.Kind != "" || o.MinFirstSeen > 0 || o.Like != "" ||
		!o.Details.IsZero() || o.Sort == models.SortGems || o.Sort == models.SortDated
}

// EnsureFresh starts a reload of the dataset if storage holds a newer one, and
// never makes a request wait for it once a dataset is loaded: the refresh runs
// in the background, requests go on answering from the dataset they have, and
// the first request after the swap sees the new one. The reload does its work
// beside the live dataset and swaps it in whole (see doRefresh), and only one
// runs at a time. A failure is logged and the loaded dataset keeps serving.
// Cheap when nothing changed - the staleness check is throttled (see
// IsCacheExpired) - so the handlers that answer a conditional request call it
// before comparing the data time, or a process that only ever sent 304s would
// never notice a new publish.
//
// Before the first dataset there is nothing to serve meanwhile, so the request
// that notices waits for the load, as it always has: the answer is a page, or
// ErrNotReady if the load failed. A refresh that fails on files it has already
// failed on returns at once (see ErrBackedOff), so a broken publish costs one
// attempt, not one per request.
func (c *Cache) EnsureFresh() {
	if !c.IsCacheExpired() {
		return
	}
	if !c.Ready() {
		c.reportRefresh(c.RefreshDataCache())
		return
	}
	c.refreshMu.Lock()
	busy := c.refreshing || c.closed
	c.refreshMu.Unlock()
	if busy {
		return
	}
	go c.refreshInBackground()
}

// refreshInBackground is one refresh no request is waiting for. A panic in it
// would end the process (no HTTP server is above this goroutine to recover it),
// so it is caught here; the refresh itself already turns the panics it expects,
// from the index, into errors (see safeRefresh).
func (c *Cache) refreshInBackground() {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("Background refresh panicked, keeping what is loaded: %v\n%s", r, debug.Stack())
		}
	}()
	c.reportRefresh(c.RefreshDataCache())
}

func (c *Cache) reportRefresh(err error) {
	if err != nil && !errors.Is(err, ErrBackedOff) && !errors.Is(err, ErrClosed) {
		logging.Error("Failed to refresh cache, serving previous data if available: %v", err)
	}
}

// degraded drops what the loaded dataset cannot answer, so a stale link
// degrades to the reading a visitor would recognize rather than an empty page.
//
// The flags are the view's, so a refresh landing mid-request cannot hand a
// request one dataset's answer for one flag and the next dataset's for another.
func (v *view) degraded(opts SearchOptions) SearchOptions {
	// A recency ordering is only offered when the loaded dataset actually
	// carries ranks for what was asked for; asking for one anyway - from a stale
	// bookmark, from an index built before the crawl started collecting them, or
	// over games alone, which carry none - falls back rather than returning
	// everything in the arbitrary order of "no rank at all".
	if opts.Sort == models.SortRecent && !recencyFor(v.hasRecency, opts.Kind) {
		opts.Sort = models.SortPopular
	}

	// Same treatment for the bounded price filters, and for the same reason: a
	// bookmark carrying ?price=under-5 against an index with no converted prices
	// would otherwise return an empty page rather than the results the rest of
	// the URL asks for. Dropping the clause is the reading a visitor would
	// recognize; an empty page is not.
	if !v.hasPriceBands && (opts.Price == models.PricingUnder5 || opts.Price == models.PricingUnder20) {
		opts.Price = ""
	}
	opts = v.resolvePriceRange(opts, v.hasPriceBands)
	// A pre-games index has no Kind field at all. A games filter then matches
	// nothing, which is the honest answer - the dataset holds no games - while
	// an assets filter would match nothing for the wrong reason, so it degrades
	// to no filter: the whole dataset is assets.
	if opts.Kind == models.KindAssets && !v.hasKind {
		opts.Kind = ""
	}
	// The Hidden gems sort needs scores: without enough of them it is the default
	// order, as a recency sort without ranks is.
	if opts.Sort == models.SortGems && !v.eng.hasGems() {
		opts.Sort = models.SortPopular
	}
	opts.HideExplicit, opts.forced = v.hideFor(opts)
	return opts
}

// TagCounts is every tag the matches of opts carry, most used first, with how
// many matches carry it. Unlike Results.Tags it has no cap and no floor: it is
// the whole vocabulary a visitor can narrow by, which is what finding a tag by
// name needs, where the sidebar's ranked head would hide the long tail.
// Applied tags are in it (their count is the match total); tags in
// ExcludeTags are in it too, with their catalog-wide count, so the list can
// offer to stop hiding them.
//
// Page, Sort, and Limit are ignored. An unfiltered request is answered from the
// whole-dataset histogram, and a request with no text query counts its matches'
// tags in the engine's memory, with no search slot. Only a text query asks the
// index, for one pass over its matches (which takes a slot), the same pass a
// narrowed search already makes for its sidebar.
func (c *Cache) TagCounts(opts SearchOptions) ([]models.Tag, error) {
	return c.TagCountsContext(context.Background(), opts)
}

// TagCountsContext is TagCounts for a request: it gives up when ctx ends, and
// waits for a search slot only when the answer needs the index.
func (c *Cache) TagCountsContext(ctx context.Context, opts SearchOptions) ([]models.Tag, error) {
	c.EnsureFresh()
	v, done := c.view()
	defer done()
	opts = v.degraded(opts)
	opts.Page, opts.Limit = 1, 0

	if v.index == nil || !v.loaded() {
		return nil, ErrNotReady
	}

	var counts map[string]int64
	if !opts.filtered() {
		counts = v.tagHistogramFor(opts.HideExplicit)
	} else {
		var like *simList
		if opts.Like != "" {
			idx, ok := v.src.Pos(opts.Like)
			if !ok {
				return v.withExcluded(nil, opts), nil
			}
			var err error
			if like, err = v.similar(ctx, idx); err != nil {
				return nil, err
			}
		}
		var err error
		if counts, err = v.facetAll(ctx, opts, like); err != nil {
			return nil, err
		}
	}
	tags := make([]models.Tag, 0, len(counts)+len(opts.ExcludeTags))
	for slug, n := range counts {
		if n > 0 {
			tags = append(tags, models.Tag{Slug: slug, Count: n})
		}
	}
	return v.withExcluded(tags, opts), nil
}

// facetAll counts every tag over the matches of opts, from memory: a request
// with no text query is a pass over the engine, and one with text takes the
// matches from the index and the tags from the engine (see docMap). A text query
// that no document satisfies in full is run again with any-word matching, as a
// normal search is, so the list agrees with the results beside it.
func (v *view) facetAll(ctx context.Context, opts SearchOptions, like *simList) (map[string]int64, error) {
	if engineServes(opts) {
		return v.facetEngine(opts, like), nil
	}
	for _, anyWord := range []bool{false, true} {
		if anyWord && !canFallBack(opts) {
			break
		}
		got, err := v.collect(ctx, buildQueryMode(opts, like, anyWord), opts.resolvedSort(), like, 0, true, nil, opts.HideExplicit, v.postFor(opts))
		if err != nil {
			return nil, err
		}
		if got.total == 0 && got.explicit == 0 && !anyWord && canFallBack(opts) {
			continue
		}
		return v.eng.countMap(got.counts), nil
	}
	return map[string]int64{}, nil
}

// facetEngine is facetAll for a request with no text query.
func (v *view) facetEngine(opts SearchOptions, like *simList) map[string]int64 {
	e := v.eng
	f := e.filterFor(opts, like)
	counts := make([]int32, len(e.tagSlugs))
	count := func(i int) {
		if e.matches(f, i) {
			for _, t := range e.tagList[e.tagOff[i]:e.tagOff[i+1]] {
				counts[t]++
			}
		}
	}
	switch {
	case f.none:
	case f.sim != nil:
		for _, p := range f.sim.byPos {
			count(int(p))
		}
	default:
		for i := 0; i < e.n; i++ {
			count(i)
		}
	}
	return e.countMap(counts)
}

// withExcluded adds the hidden tags the matches cannot carry, ordered like the
// rest: count descending, then slug. The Games tab's own list breaks a tie in
// count by itch.io's total first, as its sidebar does (see rankLift).
func (v *view) withExcluded(tags []models.Tag, opts SearchOptions) []models.Tag {
	have := make(map[string]struct{}, len(tags))
	for _, t := range tags {
		have[t.Slug] = struct{}{}
	}
	for _, slug := range opts.ExcludeTags {
		if _, ok := have[slug]; !ok {
			// An explicit tag is counted in full: hiding takes its listings out of
			// every count but its own, which would read 0 beside a working link.
			o := opts
			if models.IsExplicitTag(slug) {
				o.HideExplicit = false
			}
			tags = append(tags, models.Tag{Slug: slug, Count: v.catalogFor(o)[slug]})
		}
	}
	byTotals := opts.kindOnly() && opts.resolvedKind() == models.KindGames
	slices.SortFunc(tags, func(a, b models.Tag) int {
		if a.Count != b.Count {
			return cmp.Compare(b.Count, a.Count)
		}
		if byTotals {
			if x, y := v.gameTotals[a.Slug], v.gameTotals[b.Slug]; x != y {
				return cmp.Compare(y, x)
			}
		}
		return cmp.Compare(a.Slug, b.Slug)
	})
	return tags
}

// Find answers a search, a filtered browse, or the plain front page.
//
// One entry point rather than the separate browse and search calls it replaces:
// once tags, price and ordering can be combined with a query, "browse" is just
// a search with an empty query, and two code paths would only differ in which
// filters they forgot to apply.
func (c *Cache) Find(opts SearchOptions) (Results, error) {
	return c.FindContext(context.Background(), opts)
}

// FindContext is Find for a request. A search that needs the index waits for a
// slot (ErrBusy when none frees in time) and stops when ctx ends; answers
// served from memory take no slot and cannot be refused, except that a similarity
// list not built yet waits for a build slot of its own (see view.similar).
func (c *Cache) FindContext(ctx context.Context, opts SearchOptions) (Results, error) {
	if opts.Page < 1 {
		return Results{}, fmt.Errorf("cache: page must be >= 1, got %d", opts.Page)
	}

	c.EnsureFresh()

	v, done := c.view()
	defer done()
	res, err := v.find(ctx, opts)
	if err == nil {
		res.Dataset = v.info()
	}
	return res, err
}

// find answers opts from this view's dataset.
func (v *view) find(ctx context.Context, opts SearchOptions) (Results, error) {
	opts = v.degraded(opts)
	// Tabs are only drawn for a dataset with both catalogs.
	opts.WantCatalogs = opts.WantCatalogs && v.hasKind && (v.hasGames || len(v.eng.moreKindsOrNil()) > 0)

	res, err := v.findDegraded(ctx, opts)
	if err == nil {
		res.ExplicitHidden = opts.HideExplicit
		res.ExplicitForced = opts.forced
	}
	return res, err
}

// findDegraded is find for options degraded has already seen.
func (v *view) findDegraded(ctx context.Context, opts SearchOptions) (Results, error) {
	if !opts.filtered() && opts.resolvedSort() == models.SortPopular {
		res, err := v.browse(opts.Page, opts.HideExplicit)
		if err == nil && opts.WantCatalogs && v.eng != nil {
			res.Catalogs = v.catalogCounts(opts.HideExplicit)
		}
		return res, err
	}
	if res, handled, err := v.searchEngine(ctx, opts); handled {
		return res, err
	}
	return v.searchIndexContext(ctx, opts, true)
}

// browse serves the unfiltered listing straight from the popularity-sorted
// slice built at refresh time. No index involved: this is the front page and
// every scroll of it, and a match-all query against bleve would be work done
// solely to arrive back at the order the slice is already in. With hide set the
// list is the one without the explicit listings (see visible), which is as
// cheap: the page's positions are found by skipping the explicit bits.
func (v *view) browse(page int64, hide bool) (Results, error) {
	if !v.loaded() {
		return Results{}, ErrNotReady
	}
	total := int64(v.count())
	var explicit int64
	if v.eng != nil {
		explicit = int64(v.eng.nExplicit)
	}
	var vis *visible
	if hide {
		vis = v.vis
		if vis != nil {
			total = int64(vis.n)
		}
	}
	tags := v.defaultTags(hide)

	start := (page - 1) * v.pageSize
	// start < 0 covers a page number large enough to overflow this
	// multiplication and wrap negative - pageParam rejects that before a
	// request ever reaches here (see maxPage), but this guard is what keeps a
	// negative start from reaching the slice below and panicking, for any
	// caller that did not go through pageParam.
	if start < 0 || start >= total {
		// Out of range: an empty page (not an error) is how infinite scroll on
		// the client knows to stop requesting further pages.
		return Results{Total: total, Tags: tags, ExplicitMatches: explicit}, nil
	}
	end := start + v.pageSize
	if end < start || end > total {
		// end < start is the same overflow, one multiplication later: start
		// was small enough to pass the guard above, but adding pageSize wrapped
		// past int64's range.
		end = total
	}
	res := Results{Total: total, Tags: tags, ExplicitMatches: explicit}
	var err error
	if vis != nil {
		res.Assets, err = v.src.Get(v.eng.visibleRange(start, end))
	} else {
		res.Assets, err = v.src.Range(start, end)
	}
	if err != nil {
		return Results{}, err
	}
	return res, nil
}

// searchIndexContext answers a request against the search index, through the
// hit cache when it is a text query the cache can hold (useHitCache is for the
// parity tests, which compare the index's answer with the engine's).
func (v *view) searchIndexContext(ctx context.Context, opts SearchOptions, useHitCache bool) (Results, error) {
	if v.index == nil {
		return Results{}, ErrNotReady
	}

	// The source asset's tags come from dataMap rather than a bleve lookup:
	// dataMap already indexes every asset in data by GameId (see doRefresh),
	// which is exactly what search() below resolves each hit against - so
	// this reuses that lookup instead of adding a second, index-side way of
	// reading the same document.
	var likeTitle string
	var like *simList
	likeNoTags := false
	if opts.Like != "" {
		idx, ok := v.src.Pos(opts.Like)
		if !ok {
			// Unknown id: nothing to be similar to. Answered as a normal
			// empty result rather than an error, the same way an unknown tag
			// or author matches nothing instead of failing the request.
			return Results{}, nil
		}
		source, err := v.at(idx)
		if errors.Is(err, errListingGone) {
			return Results{}, nil
		}
		if err != nil {
			return Results{}, err
		}
		likeTitle = source.Title
		likeNoTags = len(source.Tags) == 0
		if like, err = v.similar(ctx, idx); err != nil {
			return Results{}, err
		}
	}

	from64 := (opts.Page - 1) * v.pageSize
	if from64 < 0 {
		// A page number large enough to overflow that multiplication wraps
		// negative. pageParam rejects it before a request reaches here (see
		// maxPage), but bleve's SearchRequestOptions has no defined behavior
		// for a negative from, so any other caller gets the same "out of
		// range" empty page browse() gives rather than whatever bleve would
		// do with it.
		return Results{LikeTitle: likeTitle, LikeNoTags: likeNoTags}, nil
	}
	size64 := v.pageSize
	if opts.Limit > 0 {
		size64 = opts.Limit
	}

	// Past the cap there is nothing to ask the index for: answer as a page past
	// the end, the way an out-of-range page of a short result set is.
	if from64 >= MaxIndexResults {
		return Results{LikeTitle: likeTitle, LikeNoTags: likeNoTags, IndexAnswered: true}, nil
	}
	if from64+size64 > MaxIndexResults {
		size64 = MaxIndexResults - from64
	}

	// A text search is the expensive request, and the same one is asked for
	// again for every further page: serve it from the hit cache when it fits.
	if useHitCache && v.hits != nil && hitCacheable(opts) && from64+size64 <= hitCacheDepth*v.pageSize && hitCacheDepth*v.pageSize <= MaxIndexResults {
		entry, err := v.hits.getContext(ctx, hitKey(opts), func(ctx context.Context) (*hitEntry, error) {
			// The whole depth in one pass, facet included, whichever page asked
			// first: the pages after it are then slices of the same answer.
			ans, err := v.queryIndex(ctx, opts, like, 0, int(hitCacheDepth*v.pageSize), true)
			if err != nil {
				return nil, err
			}
			ent := &hitEntry{pos: ans.pos, total: ans.total, tags: ans.tags, anyWord: ans.anyWord, explicit: ans.explicit}
			ent.cat.Store(ans.cat)
			return ent, nil
		})
		if err != nil {
			return Results{}, err
		}
		results := Results{Total: entry.total, LikeTitle: likeTitle, LikeNoTags: likeNoTags, AnyWordFallback: entry.anyWord, IndexAnswered: true, ExplicitMatches: entry.explicit}
		if opts.WantCatalogs && entry.total > 0 {
			// An entry filled by a request that did not ask for the counts (a
			// load-more page, or a deep link) gets them now, and keeps them.
			if entry.catalogs() == nil {
				cat, err := v.countCatalogsHeld(ctx, opts, like, entry.total, entry.anyWord)
				if err != nil {
					return Results{}, err
				}
				entry.cat.Store(cat)
			}
			results.Catalogs = entry.catalogs()
		}
		if !opts.NoFacets {
			results.Tags = entry.tags
		}
		if from64 < int64(len(entry.pos)) {
			end := from64 + size64
			if end > int64(len(entry.pos)) {
				end = int64(len(entry.pos))
			}
			assets, err := v.src.Get(entry.pos[from64:end])
			if err != nil {
				return Results{}, err
			}
			results.Assets = assets
		}
		return results, nil
	}

	ans, err := v.queryIndex(ctx, opts, like, int(from64), int(size64), !opts.NoFacets)
	if err != nil {
		return Results{}, err
	}
	results := Results{Total: ans.total, Tags: ans.tags, LikeTitle: likeTitle, LikeNoTags: likeNoTags, AnyWordFallback: ans.anyWord, IndexAnswered: true, Catalogs: ans.cat, ExplicitMatches: ans.explicit}
	if results.Assets, err = v.src.Get(ans.pos); err != nil {
		return Results{}, err
	}
	if len(ans.pos) == 0 {
		results.Assets = nil
	}
	return results, nil
}

// errIndexFault is what a search of an index that an earlier search faulted on
// returns at once.
var errIndexFault = errors.New("cache: the index is damaged and is being rebuilt")

// indexSearches counts the searches run in the index, for a test to tell that a
// request which needs none ran none.
var indexSearches atomic.Int64

// indexSearch runs one search in the index, inside a search slot and under ctx.
// Every request-path search goes through here, so the number running at once is
// bounded and one whose caller has gone stops instead of finishing for no one.
//
// The index's segments are mapped into memory, and one that is cut short after it
// was opened makes a read past its end a fault, which ends the process unless the
// goroutine asked for a panic instead. Asked for here, for the search's own
// goroutine; the panic becomes an error for this request, and the index is marked
// for a rebuild, and not searched again until a new dataset replaces it, so that a
// later search does not walk into the same damage by a path this cannot guard. A
// fault in a goroutine the search starts (bleve reads a field's dictionary in
// its own) still ends the process; the container's restart then opens the index
// again, and one that will not open is marked (openGuarded).
func (v *view) indexSearch(ctx context.Context, req *bleve.SearchRequest) (res *bleve.SearchResult, err error) {
	indexSearches.Add(1)
	if v.indexFault.Load() {
		return nil, errIndexFault
	}
	if ctx.Value(slotHeld{}) == nil {
		release, err := v.slots.acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			// Only a memory fault (what SetPanicOnFault produces) is damage to the
			// index. Any other panic is a bug in this request's path: it goes on to
			// net/http, which ends that one request, and the index stays in use.
			if !isMemoryFault(r) {
				panic(r)
			}
			v.indexFault.Store(true)
			res, err = nil, fmt.Errorf("cache: searching the index panicked: %v", r)
			logging.Error("Searching the index panicked, the index may be damaged: %v\n%s", r, debug.Stack())
			if v.owner != nil {
				v.owner.markListingsFault(storage.IndexPath(), fmt.Sprintf("a search of the index at %s panicked: %v", storage.IndexPath(), r))
			}
		}
	}()
	return v.index.SearchInContext(ctx, req)
}

// isMemoryFault reports whether a recovered panic value is a fault on a memory
// address: a runtime error with an Addr method, which is what a read past the end
// of a mapped file gives when the goroutine asked for a panic on fault.
func isMemoryFault(r any) bool {
	re, ok := r.(runtime.Error)
	if !ok {
		return false
	}
	_, ok = re.(interface{ Addr() uintptr })
	return ok
}

// slotHeld marks a context whose caller already holds a search slot, for a
// request that makes more than one index search and takes the slot once for all
// of them (see holdSlot).
type slotHeld struct{}

// holdSlot takes a search slot for every index search made under the returned
// context, which the caller must give back with release.
func (v *view) holdSlot(ctx context.Context) (held context.Context, release func(), err error) {
	release, err = v.slots.acquire(ctx)
	if err != nil {
		return ctx, nil, err
	}
	return context.WithValue(ctx, slotHeld{}, true), release, nil
}

// indexAnswer is what one pass through the search index yields, already mapped
// onto the asset list: the positions of the hits in Cache.data, the match total
// and the ranked sidebar.
type indexAnswer struct {
	pos   []int32
	total int64
	tags  []models.Tag
	// anyWord marks an answer produced by the any-word fallback.
	anyWord bool
	// cat is the tab counts, when the request asked for them and found a match.
	cat *Catalogs
	// dropped is the number of matches with no asset behind them, which a pass
	// that counts catalogs cannot place in one.
	dropped int
	// explicit is how many matches are explicit (see collected.explicit).
	explicit int64
}

// queryIndex runs opts against the search index for hits [from, from+size) and,
// when facets is set, the sidebar.
//
// A text query of two or more words that matches nothing under the all-words
// rule is run again with any-word matching, filters unchanged, and the answer
// is flagged. The second pass costs only when the first found nothing.
//
// A request that wants the tab counts (opts.WantCatalogs) takes one search slot
// for everything it asks the index, and gets the counts from the same pass that
// finds its hits (see catalogSplit), in the word mode the hits were found in.
func (v *view) queryIndex(ctx context.Context, opts SearchOptions, like *simList, from, size int, facets bool) (indexAnswer, error) {
	if !opts.WantCatalogs {
		return v.queryWords(ctx, opts, like, from, size, facets, false)
	}
	held, release, err := v.holdSlot(ctx)
	if err != nil {
		return indexAnswer{}, err
	}
	defer release()
	ans, err := v.queryWords(held, opts, like, from, size, facets, true)
	if err != nil {
		return ans, err
	}
	if ans.dropped > 0 {
		// A match with no asset has no catalog the pass can read, so the pass
		// cannot split. Ask the index for the catalogs directly.
		if ans, err = v.queryWords(held, opts, like, from, size, facets, false); err == nil && ans.total > 0 {
			ans.cat, err = v.countCatalogs(held, opts, like, ans.total, ans.anyWord)
		}
	}
	return ans, err
}

// queryWords is queryIndex's all-words search and, when that finds nothing, its
// any-word one. With split set, each is a pass that counts the catalogs.
func (v *view) queryWords(ctx context.Context, opts SearchOptions, like *simList, from, size int, facets, split bool) (indexAnswer, error) {
	ans, err := v.runQuery(ctx, opts, like, from, size, facets, false, split)
	// Hidden explicit matches are matches: the any-word fallback is for a search
	// nothing satisfies, and a search that only explicit listings satisfy is
	// answered as that, or the page would say "all matches are explicit" about
	// the wrong set.
	if err != nil || ans.total > 0 || ans.explicit > 0 || !canFallBack(opts) {
		return ans, err
	}
	ans, err = v.runQuery(ctx, opts, like, from, size, facets, true, split)
	ans.anyWord = err == nil && (ans.total > 0 || ans.explicit > 0)
	return ans, err
}

// countCatalogs is the tab counts of a text search that matched total results,
// in the mode the results were found in, for an answer that did not count them
// (a page that did not ask, or an index with matches the asset list lacks). The
// request's own catalog is the total it already has; the others cost one
// count-only search (see countMatches).
func (v *view) countCatalogs(ctx context.Context, opts SearchOptions, like *simList, total int64, anyWord bool) (*Catalogs, error) {
	other := opts
	other.Kind = ""
	post := v.postFor(opts)
	n, dropped, err := v.countKinds(ctx, buildQueryMode(other, like, anyWord), opts.HideExplicit, post)
	if err != nil {
		return nil, err
	}
	if dropped > 0 && post == nil {
		// A match with no asset has no catalog the pass can read: ask the index for
		// each catalog's count, as the term it keeps says.
		kinds := append([]string{models.KindAssets, models.KindGames}, v.eng.moreKinds...)
		for _, kind := range kinds {
			other.Kind = kind
			c, err := v.countMatches(ctx, buildQueryMode(other, like, anyWord), opts.HideExplicit)
			if err != nil {
				return nil, err
			}
			n[models.KindIndex(kind)] = c
		}
	}
	return catalogsOf(n), nil
}

// countCatalogsHeld is countCatalogs under a slot of its own.
func (v *view) countCatalogsHeld(ctx context.Context, opts SearchOptions, like *simList, total int64, anyWord bool) (*Catalogs, error) {
	held, release, err := v.holdSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return v.countCatalogs(held, opts, like, total, anyWord)
}

func (v *view) runQuery(ctx context.Context, opts SearchOptions, like *simList, from, size int, facets, anyWord, split bool) (indexAnswer, error) {
	q := opts
	var cs *catalogSplit
	if split {
		// No catalog clause: the pass sorts the matches into catalogs itself.
		cs = &catalogSplit{only: opts.resolvedKind()}
		q.Kind = ""
	}
	got, err := v.collect(ctx, buildQueryMode(q, like, anyWord), opts.resolvedSort(), like, from+size, facets, cs, opts.HideExplicit, v.postFor(opts))
	if err != nil {
		return indexAnswer{}, err
	}

	ans := indexAnswer{total: got.total, pos: []int32{}, dropped: got.dropped, explicit: got.explicit}
	if cs != nil && got.dropped == 0 {
		ans.cat = catalogsOf(cs.n)
	}
	if facets {
		// A narrowed search ranks its tags by lift, which needs every tag the
		// matches carry: the niche ones that make the ranking useful sit far below
		// the 200 most common.
		ans.tags = v.rankLift(v.eng.countTags(got.counts), opts, ans.total)
	}
	// A hit with no asset behind it is dropped rather than rendered (see
	// docMap.pos): a zero Asset would render as a card with no title, no link and
	// no image - worse than one fewer result on the page.
	if from < len(got.pos) {
		ans.pos = got.pos[from:]
	}
	logging.Info("Got %d hits for %s", got.total, describe(opts))
	return ans, nil
}

// canFallBack reports whether a zero-hit answer should be retried with
// any-word matching: the text must hold at least two distinct terms the
// index keeps and no quoted phrase. Single terms have nothing to relax, and
// someone who quoted a phrase asked for exactly that.
func canFallBack(opts SearchOptions) bool {
	phrases, rest := splitPhrases(opts.Query)
	if len(phrases) > 0 {
		return false
	}
	return len(queryTerms(rest)) >= 2
}

// buildQuery assembles the text query and the filters into one bleve query.
// like is the ?like= source asset's similarity list, already built by the
// caller - buildQuery has no dataMap access of its own, and takes it as
// input the same way it takes every other filter value.
//
// The filters are separate conjuncts rather than extra clauses on the fuzzy
// disjunction, and that separation is the point: a filter must decide whether a
// document is in the result set at all, whereas the text query decides where in
// it the document ranks. Folding "free" into the disjunction would merely make
// free assets score higher, which is not what a toggle labeled Free means.
func buildQuery(opts SearchOptions, like *simList) query.Query {
	return buildQueryMode(opts, like, false)
}

// buildQueryMode is buildQuery with the text words either all required
// (anyWord false) or any one sufficient, the fallback queryIndex uses.
func buildQueryMode(opts SearchOptions, like *simList, anyWord bool) query.Query {
	var conjuncts []query.Query

	// Quoted runs are pulled out first and matched as phrases, which is the one
	// thing the fuzzy machinery below cannot do: it scores documents containing
	// the words, in any order, anywhere. Someone who typed quotation marks has
	// said they want them adjacent and in that order.
	phrases, rest := splitPhrases(opts.Query)
	for _, phrase := range phrases {
		conjuncts = append(conjuncts, phraseQuery(phrase))
	}

	if rest != "" {
		// Every whitespace-separated term must match in at least one field
		// (title, description, author, tags), so each added word narrows the
		// result set instead of widening it. Per term, two layers by how
		// literally they read it, boosted so a literal hit outranks a typo
		// when both match: exact, and a single-character edit (fuzzyness 1)
		// with the first 2 characters held exact.
		conjuncts = append(conjuncts, textQuery(rest, anyWord))
	}

	// TermQuery, not MatchQuery: TagSlugs is indexed with the keyword analyzer,
	// so the stored term is the whole slug. A MatchQuery would run the query
	// string through the default analyzer and look for "pixel" and "art" as
	// separate terms, neither of which exists in that field.
	for _, tag := range opts.Tags {
		tq := bleve.NewTermQuery(tag)
		tq.SetField("TagSlugs")
		conjuncts = append(conjuncts, tq)
	}
	if opts.Author != "" {
		aq := bleve.NewTermQuery(models.AuthorKey(opts.Author))
		aq.SetField("AuthorKey")
		conjuncts = append(conjuncts, aq)
	}
	if opts.hasRange {
		conjuncts = append(conjuncts, rangeQuery(opts.usdLo, opts.usdHi))
	}
	if pq := priceQuery(opts.Price); pq != nil {
		conjuncts = append(conjuncts, pq)
	}
	// Kind is the ?kind= catalog split: assets and games share one index and
	// are told apart by this term alone. Unknown values are ignored, the same
	// rule priceQuery applies to Price.
	if kind := opts.resolvedKind(); kind != "" {
		tq := bleve.NewTermQuery(kind)
		tq.SetField("Kind")
		conjuncts = append(conjuncts, tq)
	}
	if opts.MinFirstSeen > 0 {
		min := float64(opts.MinFirstSeen)
		inclusive := true
		rq := bleve.NewNumericRangeInclusiveQuery(&min, nil, &inclusive, nil)
		rq.SetField("FirstSeenUnix")
		conjuncts = append(conjuncts, rq)
	}
	if opts.Like != "" {
		if like == nil || len(like.pos) == 0 {
			// A source asset with no tags at all, or no close neighbor, has
			// nothing to be similar by. Matching nothing here, rather than
			// falling through to an unfiltered search, keeps this the same
			// reading an unknown id gets: "similar to X" with no basis for
			// "similar" is not "show everything".
			conjuncts = append(conjuncts, bleve.NewMatchNoneQuery())
		} else {
			// The words are looked for among the listings of the similarity
			// list, which the index cannot rank but can be told the ids of.
			conjuncts = append(conjuncts, bleve.NewDocIDQuery(like.gameIDs()))
		}
	}

	var exclusions []query.Query
	for _, tag := range opts.ExcludeTags {
		tq := bleve.NewTermQuery(tag)
		tq.SetField("TagSlugs")
		exclusions = append(exclusions, tq)
	}

	if len(exclusions) > 0 {
		// A boolean query, because a conjunction has no way to say "not this".
		// With nothing positive to match, everything is a candidate and the
		// exclusions do the whole job - hence the explicit match-all, without
		// which bleve would answer an all-negative query with nothing at all.
		b := bleve.NewBooleanQuery()
		if len(conjuncts) == 0 {
			b.AddMust(bleve.NewMatchAllQuery())
		} else {
			b.AddMust(conjuncts...)
		}
		b.AddMustNot(exclusions...)
		return b
	}

	if len(conjuncts) == 0 {
		return bleve.NewMatchAllQuery()
	}
	if len(conjuncts) == 1 {
		return conjuncts[0]
	}
	return bleve.NewConjunctionQuery(conjuncts...)
}

// resolvedKind maps opts.Kind to a catalog value the index can filter on, or
// "" for anything else - the same "ignore a value we do not know" rule
// priceQuery applies to Price.
func (o SearchOptions) resolvedKind() string {
	if models.ValidKind(o.Kind) {
		return o.Kind
	}
	return ""
}

// priceQuery turns a price filter into a query, or nil for "no filter".
//
// Free and paid are a keyword match on what the asset is. The two ceilings are
// numeric ranges over the converted dollar value instead, and deliberately
// exclude zero: "under $5" sitting beside a "free" button should mean the cheap
// paid things, not silently contain everything the free button already shows.
func priceQuery(price string) query.Query {
	ceiling := 0.0
	switch price {
	case "":
		return nil
	case models.PricingFree, models.PricingPaid:
		pq := bleve.NewTermQuery(price)
		pq.SetField("Pricing")
		return pq
	case models.PricingUnder5:
		ceiling = models.CeilingUnder5
	case models.PricingUnder20:
		ceiling = models.CeilingUnder20
	default:
		return nil
	}

	min, max := 0.0, ceiling
	inclusive := false
	rq := bleve.NewNumericRangeInclusiveQuery(&min, &max, &inclusive, &inclusive)
	rq.SetField("PriceUSD")
	return rq
}

// indexHasPriceUSD reports whether an index carries the converted dollar value
// at all, by asking it the widest version of the question the price bands ask.
//
// Free assets store 0 and unparseable ones store UnknownPrice, so every document
// written by a current dataservice falls inside this range; an index built
// before the field existed has no document in it whatsoever. Errors count as
// absent, which is the safe direction - it hides two controls rather than
// offering two that cannot work.
func indexHasPriceUSD(index bleve.Index) bool {
	min := 0.0
	inclusive := true
	rq := bleve.NewNumericRangeInclusiveQuery(&min, nil, &inclusive, nil)
	rq.SetField("PriceUSD")

	res, err := index.Search(bleve.NewSearchRequestOptions(rq, 0, 0, false))
	if err != nil {
		logging.Error("Could not probe the index for PriceUSD: %v", err)
		return false
	}
	return res.Total > 0
}

// indexHasFirstSeen reports whether an index carries FirstSeenUnix, which the
// "new" ordering sorts by, the way indexHasPriceUSD asks for PriceUSD: every
// document a current dataservice writes has it (zero when unknown).
func indexHasFirstSeen(index bleve.Index) bool {
	min := 0.0
	inclusive := true
	rq := bleve.NewNumericRangeInclusiveQuery(&min, nil, &inclusive, nil)
	rq.SetField("FirstSeenUnix")

	res, err := index.Search(bleve.NewSearchRequestOptions(rq, 0, 0, false))
	if err != nil {
		logging.Error("Could not probe the index for FirstSeenUnix: %v", err)
		return false
	}
	return res.Total > 0
}

// indexHasKind reports whether an index carries the catalog field at all, by
// asking it the same question the ?kind= filter asks. Every document a current
// dataservice writes has Kind set (NewIndexedAsset normalizes the empty value
// to "assets"), so a field that exists has at least this one term in it; an
// index built before the field existed has no document in it whatsoever.
// Errors count as absent, which is the safe direction - it hides the games
// control rather than offering one that cannot work.
func indexHasKind(index bleve.Index) bool {
	tq := bleve.NewTermQuery(models.KindAssets)
	tq.SetField("Kind")

	res, err := index.Search(bleve.NewSearchRequestOptions(tq, 0, 0, false))
	if err != nil {
		logging.Error("Could not probe the index for Kind: %v", err)
		return false
	}
	return res.Total > 0
}

// phraseQuery matches an exact run of words across the fields worth searching,
// with the same field weighting the loose query uses.
func phraseQuery(phrase string) query.Query {
	title := bleve.NewMatchPhraseQuery(phrase)
	title.SetField("Title")
	title.SetBoost(titleBoost)
	description := bleve.NewMatchPhraseQuery(phrase)
	description.SetField("Description")
	description.SetBoost(descriptionBoost)
	tags := bleve.NewMatchPhraseQuery(phrase)
	tags.SetField("Tags")
	tags.SetBoost(tagBoost)
	return bleve.NewDisjunctionQuery(title, description, tags)
}

// splitPhrases separates "quoted runs" from the rest of a query.
//
// An unclosed quote is treated as ordinary text rather than as a phrase running
// to the end of the input: half-typed queries arrive constantly, and turning
// one into a strict phrase match makes the results collapse to nothing at the
// moment the user opens a quote.
func splitPhrases(q string) (phrases []string, rest string) {
	var loose []string
	for {
		open := strings.Index(q, `"`)
		if open < 0 {
			break
		}
		close := strings.Index(q[open+1:], `"`)
		if close < 0 {
			break
		}
		close += open + 1

		loose = append(loose, q[:open])
		if phrase := strings.TrimSpace(q[open+1 : close]); phrase != "" {
			phrases = append(phrases, phrase)
		}
		q = q[close+1:]
	}
	loose = append(loose, q)
	return phrases, strings.TrimSpace(strings.Join(loose, " "))
}

// minFacetCount is the fewest results a tag must be on to be offered for a
// narrowed search: a tag on one or two results is noise however high its lift.
// The floor is three, or one percent of the matches for a large result set. It
// never exceeds total-1, because a tag on every result narrows nothing and is
// dropped separately, and a floor above that would leave a small result set
// with no sidebar at all.
func minFacetCount(total int64) int64 {
	min := (total + 99) / 100
	if min < 3 {
		min = 3
	}
	if min > total-1 {
		min = total - 1
	}
	if min < 1 {
		min = 1
	}
	return min
}

// tagFloor is the fewest results a tag must be on to be offered, given the
// counts of the candidates (every tag on some but not all of the results, the
// applied ones left out).
//
// It is minFacetCount, with one exception for a result set whose tags are all
// small: when fewer than rankedWanted candidates reach that floor but at least
// that many have three results, the floor comes down to the count of the
// rankedWanted most common. The crawler reads about the same few hundred games
// for every tag, so over the games catalog every tag sits far under one percent
// of the games and the plain floor would leave the sidebar empty. A set with
// ordinary tags reaches the plain floor with room to spare and is unchanged.
func tagFloor(total int64, counts []int64) int64 {
	floor := minFacetCount(total)
	least := min(3, max(total-1, 1))
	if floor <= least {
		return floor
	}
	sorted := slices.Clone(counts)
	slices.SortFunc(sorted, func(a, b int64) int { return cmp.Compare(b, a) })
	reaching := sort.Search(len(sorted), func(i int) bool { return sorted[i] < floor })
	if reaching >= rankedWanted || len(sorted) < rankedWanted || sorted[rankedWanted-1] < least {
		return floor
	}
	return sorted[rankedWanted-1]
}

// rankedWanted is how many tags a result set should be able to offer before its
// floor is lowered to find them: the front page draws its ten from a pool of a
// hundred, and a narrowed search keeps a few dozen.
const rankedWanted = 40

// catalogFor is the tag histogram a request is ranked against: its own
// catalog's when it names one, the whole dataset's otherwise.
func (v *view) catalogFor(opts SearchOptions) map[string]int64 {
	kinds, all := v.kindCatalog, v.tagCatalog
	if opts.HideExplicit && v.vis != nil {
		kinds, all = v.vis.kindCatalog, v.vis.tagCatalog
	}
	if kind := opts.resolvedKind(); kind != "" {
		if hist, ok := kinds[kind]; ok {
			return hist
		}
	}
	return all
}

// kindOnly reports whether a catalog is all that narrows the request: the tab's
// own front page.
func (o SearchOptions) kindOnly() bool {
	return o.resolvedKind() != "" && o.Query == "" && len(o.Tags) == 0 && len(o.ExcludeTags) == 0 &&
		o.Price == "" && !o.hasRange && o.MinPrice == "" && o.MaxPrice == "" && o.Author == "" &&
		o.MinFirstSeen == 0 && o.Like == "" && o.Details.IsZero() && o.Sort != models.SortGems && o.Sort != models.SortDated
}

// rankLift ranks the tags of a narrowed result set by lift, from counts taken
// by a pass over the matches (see docMap and searchEngine).
//
// The Games tab's own front page is the one request ranked another way. Its
// matches are the whole catalog, so every tag's lift is the same. It is ordered
// by our own count, the number shown beside the tag, highest first; itch.io's
// total for the tag (see gameTotals) breaks a tie, then the slug. The floor is
// the least that is not noise, so the block is never empty.
func (v *view) rankLift(terms []models.Tag, opts SearchOptions, total int64) []models.Tag {
	applied := opts.Tags
	byTotals := opts.kindOnly() && opts.resolvedKind() == models.KindGames

	counts := make([]int64, 0, len(terms))
	for _, term := range terms {
		if term.Count < total && !slices.Contains(applied, term.Slug) {
			counts = append(counts, term.Count)
		}
	}
	floor := tagFloor(total, counts)
	if byTotals {
		floor = min(3, max(total-1, 1))
	}

	catalog := v.catalogFor(opts)
	type ranked struct {
		tag   models.Tag
		cat   int64
		total int64
	}
	cands := make([]ranked, 0, len(terms))
terms:
	for _, term := range terms {
		count := term.Count
		if count >= total || count < floor {
			continue
		}
		for _, a := range applied {
			if a == term.Slug {
				continue terms
			}
		}
		cat := catalog[term.Slug]
		if cat < count {
			// The index and the asset list can disagree for a moment around a
			// publish; a catalog count below the match count cannot be right.
			cat = count
		}
		cands = append(cands, ranked{term, cat, v.gameTotals[term.Slug]})
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if byTotals {
			if a.tag.Count != b.tag.Count {
				return a.tag.Count > b.tag.Count
			}
			if a.total != b.total {
				return a.total > b.total
			}
			return a.tag.Slug < b.tag.Slug
		}
		if l, r := a.tag.Count*b.cat, b.tag.Count*a.cat; l != r {
			return l > r
		}
		if a.tag.Count != b.tag.Count {
			return a.tag.Count > b.tag.Count
		}
		return a.tag.Slug < b.tag.Slug
	})
	if len(cands) > maxFacetTags {
		cands = cands[:maxFacetTags]
	}
	out := make([]models.Tag, len(cands))
	for i, cand := range cands {
		out[i] = cand.tag
	}
	return out
}

// tagHistogram counts how many assets carry each tag across the whole dataset.
// A listing counts once for a tag it lists twice, as it does in the engine, whose
// tag lists have no repeats: the two ways of loading must give the same sidebar.
func tagHistogram(assets []models.Asset) map[string]int64 {
	counts := make(map[string]int64, 1024)
	for _, a := range assets {
		for i, t := range a.Tags {
			if !slices.Contains(a.Tags[:i], t) {
				counts[t]++
			}
		}
	}
	return counts
}

// topTags orders a histogram by count and keeps the sidebar's head.
func topTags(counts map[string]int64) []models.Tag {
	out := make([]models.Tag, 0, len(counts))
	for slug, n := range counts {
		out = append(out, models.Tag{Slug: slug, Count: n})
	}
	// Count descending, then slug, so the order is stable across refreshes
	// rather than following Go's randomized map iteration.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Slug < out[j].Slug
	})
	if len(out) > maxFacetTags {
		out = out[:maxFacetTags]
	}
	return out
}

// describe renders a request's shape for the log line, so a slow or empty
// search can be traced back to what shaped it - without ever writing what a
// visitor typed. The query and the author are visitor-entered content, so
// only their presence is logged, never the value; tags, price, sort and page
// come from a fixed vocabulary or the site's own controls, not free text, and
// are logged as-is the same way the access log's query-present boolean (see
// internal/web/logmiddleware.go) draws the same line for the same reason.
func describe(opts SearchOptions) string {
	parts := make([]string, 0, 6)
	if opts.Query != "" {
		parts = append(parts, "query present")
	}
	if len(opts.Tags) > 0 {
		parts = append(parts, "tags "+strings.Join(opts.Tags, "+"))
	}
	if len(opts.ExcludeTags) > 0 {
		parts = append(parts, "without "+strings.Join(opts.ExcludeTags, "+"))
	}
	if opts.Author != "" {
		parts = append(parts, "author filter present")
	}
	if opts.Price != "" {
		parts = append(parts, opts.Price)
	}
	if opts.hasRange {
		parts = append(parts, "price range")
	}
	if kind := opts.resolvedKind(); kind != "" {
		parts = append(parts, "catalog "+kind)
	}
	if opts.MinFirstSeen > 0 {
		parts = append(parts, fmt.Sprintf("first seen >= %d", opts.MinFirstSeen))
	}
	if opts.Like != "" {
		parts = append(parts, "like "+opts.Like)
	}
	if n := opts.Details.Count(); n > 0 {
		parts = append(parts, fmt.Sprintf("%d detail filters", n))
	}
	parts = append(parts, fmt.Sprintf("page %d", opts.Page))
	parts = append(parts, "sorted by "+opts.resolvedSort())
	return strings.Join(parts, ", ")
}

// TagVocabulary is every tag a search can name: the discovered universe and
// every tag the loaded data carries, which should be the same set but is not
// guaranteed to be (a tag can reach the data before the universe is
// rediscovered). Sorted, each slug once.
func (c *Cache) TagVocabulary() []string {
	d := c.current()
	seen := make(map[string]struct{}, len(d.tagUniverse)+len(d.tagCatalog))
	for _, t := range d.tagUniverse {
		seen[t.Slug] = struct{}{}
	}
	for slug := range d.tagCatalog {
		seen[slug] = struct{}{}
	}
	slugs := make([]string, 0, len(seen))
	for slug := range seen {
		slugs = append(slugs, slug)
	}
	slices.Sort(slugs)
	return slugs
}

// rangeSlack is the relative slack on the ends of a price range, absorbing the
// last bit of floating point so an end typed at exactly an item's price cannot
// miss it.
const rangeSlack = 1e-9

// resolvePriceRange turns the typed range into dollars with the snapshot of
// exchange rates the index was built with, or drops it when the index carries
// no dollar prices (as it does for the preset bands). A range replaces the
// preset price.
//
// Each end is widened by half of the smallest unit the chosen currency shows,
// because prices are shown rounded to that unit: an item displayed at exactly
// the typed amount is inside the range, even when its unrounded dollar value is
// a fraction of a cent either side. A missing Max is capped just under
// models.UnknownPrice, which is what keeps unreadable prices out of a Min-only
// range.
func (v *view) resolvePriceRange(opts SearchOptions, priceBands bool) SearchOptions {
	opts.hasRange, opts.usdLo, opts.usdHi = false, 0, 0
	min, max := models.CanonicalRange(opts.MinPrice, opts.MaxPrice)
	if min == "" && max == "" {
		return opts
	}
	opts.Price = ""
	if !priceBands {
		return opts
	}
	rates := v.rates
	cur := opts.Currency
	if !rates.Has(cur) {
		cur = "USD"
	}
	half := 0.5 * math.Pow10(-money.MinorDigits(cur))
	hi := models.UnknownPrice - 1
	if max != "" {
		v, _ := strconv.ParseFloat(max, 64)
		u, ok := rates.ToUSD(v+half, cur)
		if !ok {
			return opts
		}
		hi = u * (1 + rangeSlack)
	}
	lo := 0.0
	if min != "" {
		v, _ := strconv.ParseFloat(min, 64)
		u, ok := rates.ToUSD(v-half, cur)
		if !ok {
			return opts
		}
		lo = u * (1 - rangeSlack)
	}
	opts.hasRange, opts.usdLo, opts.usdHi = true, lo, hi
	return opts
}

// rangeQuery is the index's form of the range: inclusive at both ends over the
// stored dollar value.
func rangeQuery(lo, hi float64) query.Query {
	inclusive := true
	rq := bleve.NewNumericRangeInclusiveQuery(&lo, &hi, &inclusive, &inclusive)
	rq.SetField("PriceUSD")
	return rq
}
