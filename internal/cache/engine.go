package cache

import (
	"cmp"
	"context"
	"errors"
	"itchgrep/internal/listings"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
	"slices"
	"sort"
	"strconv"
)

// engine is the in-memory answer to a request with no text query: orderings
// computed once per refresh, so that serving a sort is slicing a list rather
// than a pass through the search index.
//
// bleve earns its keep on text relevance. A request with no text asks for
// nothing but a filter and an ordering, and answering that through the index
// meant visiting doc values for every match (the tag facet and the sort keys
// were 62% of the collector's time on the 127,000-asset benchmark). Everything
// the engine holds is derived from the asset list the cache already has, in the
// positions that list already has: an asset is its index into Cache.data.
//
// Built once per refresh outside the write lock and read-only afterwards, so
// request goroutines share it without locking.
type engine struct {
	n int

	// firstSeen is Asset.FirstSeenUnix() per asset.
	firstSeen []int64

	// usd is the price in dollars per asset, exactly as the index stores it
	// (Asset.PriceUSD with the snapshot the index was built with): zero for
	// free, models.UnknownPrice for an unreadable price. Kept as float64 rather
	// than integer cents because the band edges are compared against the same
	// float64 the index holds; a rounded copy could disagree on the cent.
	usd []float64
	// free is Asset.Free(). Kept beside usd because a paid asset can convert to
	// zero dollars and must still be paid.
	free []bool

	// kindNo is models.KindIndex of the listing's catalog, a byte per listing:
	// the ?kind= filter is an equality on it, and the passes that count every
	// catalog index by it.
	kindNo []uint8
	// games and assets are how many assets are in each catalog, counted at
	// load: the tab counts of every view the filters leave whole. byKind is the
	// same for every catalog (assets, games, then models.MoreKinds), and
	// moreKinds the more categories that have a listing.
	games, assets int64
	byKind        [models.NumKinds]int64
	moreKinds     []string

	// det is the page details of every listing, nil when none has any (see
	// detailcols.go). detInfo is what the panel offers, gemOrder the positions of
	// the hidden gems best first (never nil), and nScored how many listings have a
	// score and a count of ratings.
	det      *listings.DetailColumns
	detInfo  *DetailInfo
	gemOrder []int32
	nScored  int
	// datedOrder is the positions of the listings with a known date, newest
	// first and ties by position (never nil): the models.SortDated ordering.
	datedOrder []int32
	// nDated is how many listings have a Dated day of their own. datedOrder also
	// holds the game assets dated by when they were first seen (see feedKey).
	nDated int

	// explicit is a bit per listing, set when the listing carries a
	// models.ExplicitTags tag, decided at load from the tags already here, and
	// nExplicit is how many do. Nil when none does. See explicit.go.
	explicit  []uint64
	nExplicit int

	// Tags are interned: tagSlugs[id] is the slug, tagIDs the reverse. The
	// vocabulary is about four thousand, and each asset's ids are one run of
	// tagList delimited by tagOff (tagOff[i]:tagOff[i+1]), sorted and without
	// duplicates.
	tagSlugs []string
	tagIDs   map[string]uint32
	tagOff   []int32
	tagList  []uint32

	// authorOf is the asset's author as listings.AuthorID of the folded name
	// (models.AuthorKey) under authorKey, 0 for none.
	authorOf  []uint64
	authorKey listings.AuthorKey

	// ranked is whether any asset has a rank in the newest view (Asset.InvRecency),
	// which is what makes a "recently added" ordering mean something.
	ranked bool

	// tagWeight[id] is ln(1 + N/n) for a tag n of the N listings carry, so a rare
	// tag says more about what a listing is than "pixel-art" does, and norm[i] is
	// the length of listing i's weight vector. Both are what the similarity
	// ranking needs (see similar.go), computed once here.
	tagWeight []float64
	norm      []float64

	// orders holds the positions of every asset sorted by one key, for the four
	// orderings that are not the data's own. Popularity is the data's own
	// order (the list is sorted by it at refresh), so it needs no list.
	//
	// Each ends in InvPopularity, then the asset's position in the data. The
	// data is stable-sorted by InvPopularity, so equally popular assets are in
	// the order assets.json lists them, and that is the order of any tie here.
	// It is not the order the search index breaks the same tie in: the index
	// numbers a batch of documents in the order it happens to analyze them, which
	// differs between builds. Equally ranked results answered from here are
	// therefore the same after a rebuild of the same assets.json; the ones the
	// index answers (a text search, see docMap) follow the index, and can change
	// places when it is rebuilt.
	orders [numOrders][]int32

	// groups[k][p] numbers the distinct values of ordering k's own key in
	// ascending order, so that two assets with equal keys share a group. The
	// text search ranks ties by the index's document order, and needs to tell a
	// tie from a difference.
	groups [numOrders][]int32
}

type orderKind int

const (
	orderTitle orderKind = iota
	orderPrice
	orderRecent
	orderNew
	numOrders
)

// buildEngine derives the engine from the asset list, which must already be in
// popularity order. rates must be the snapshot the index was built with, so
// that the price ordering is the one the index would give.
func buildEngine(data []models.Asset, rates money.Rates) *engine {
	return engineFromColumns(listings.Compute(len(data), func(i int) *models.Asset { return &data[i] }, rates))
}

// engineFromColumns builds the engine from the per-listing columns, which come
// from the assets (listings.Compute, when there is no listings.dat) or from
// listings.dat (listings.Open). Either way the engine is made here, from the
// same numbers, so that the two ways of loading cannot differ in what they
// answer. Of the columns it keeps the ones it reads on a request and leaves
// the rest (popularity, recency, title groups) to the caller to drop.
func engineFromColumns(c *listings.Columns) *engine {
	n := c.N
	e := &engine{
		n:         n,
		firstSeen: c.FirstSeen,
		usd:       c.USD,
		free:      make([]bool, n),
		kindNo:    make([]uint8, n),
		tagSlugs:  c.TagSlugs,
		tagIDs:    make(map[string]uint32, len(c.TagSlugs)),
		tagOff:    c.TagOff,
		tagList:   c.TagList,
		authorOf:  c.Author,
		authorKey: c.AuthorKey,
	}
	for id, slug := range c.TagSlugs {
		e.tagIDs[slug] = uint32(id)
	}
	for i := 0; i < n; i++ {
		e.free[i] = c.Flags[i]&listings.FlagFree != 0
		no := models.KindIndex(listings.KindOfFlags(c.Flags[i]))
		e.kindNo[i] = uint8(no)
		e.byKind[no]++
		if c.Recency[i] != listings.Unranked {
			e.ranked = true
		}
	}
	e.assets, e.games = e.byKind[0], e.byKind[1]
	for i, k := range models.MoreKinds {
		if e.byKind[2+i] > 0 {
			e.moreKinds = append(e.moreKinds, k)
		}
	}
	e.setupDetails(c.Details)
	e.markExplicit()
	e.weighTags(n)
	prices, recency, title := e.usd, c.Recency, c.TitleGroup

	e.orders[orderTitle], e.groups[orderTitle] = orderByKey(title, false)
	e.orders[orderPrice], e.groups[orderPrice] = orderByKey(prices, false)
	e.orders[orderRecent], e.groups[orderRecent] = orderByKey(recency, false)
	// Descending: a later FirstSeenUnix is a newer arrival.
	e.orders[orderNew], e.groups[orderNew] = orderByKey(e.firstSeen, true)
	return e
}

// keyed is one listing's sort key beside its position, so that a sort reads
// one array in order and not the key column at random.
type keyed[K cmp.Ordered] struct {
	key K
	pos int32
}

// orderByKey sorts the positions 0..len(keys)-1 by key, ascending or
// descending, equal keys in position order (which is popularity order), and
// numbers the distinct keys in that order: groups[p] is the number of p's key,
// so that equal keys share one.
func orderByKey[K cmp.Ordered](keys []K, desc bool) (order, groups []int32) {
	pairs := make([]keyed[K], len(keys))
	for i, k := range keys {
		pairs[i] = keyed[K]{k, int32(i)}
	}
	slices.SortFunc(pairs, func(a, b keyed[K]) int {
		c := cmp.Compare(a.key, b.key)
		if desc {
			c = -c
		}
		return cmp.Or(c, cmp.Compare(a.pos, b.pos))
	})
	order = make([]int32, len(keys))
	groups = make([]int32, len(keys))
	var group int32
	for r, p := range pairs {
		if r > 0 && cmp.Compare(pairs[r-1].key, p.key) != 0 {
			group++
		}
		order[r] = p.pos
		groups[p.pos] = group
	}
	return order, groups
}

// authorID is the id the engine knows an author by (see listings.Columns), for
// a folded name.
func (e *engine) authorID(key string) uint64 {
	return listings.AuthorID(e.authorKey, key)
}

// order returns the positions in the order of one sort, or nil for popularity,
// which is the identity.
func (e *engine) order(sortKey string) []int32 {
	switch sortKey {
	case models.SortTitle:
		return e.orders[orderTitle]
	case models.SortPrice:
		return e.orders[orderPrice]
	case models.SortRecent:
		return e.orders[orderRecent]
	case models.SortNew:
		return e.orders[orderNew]
	case models.SortGems:
		// Only the hidden gems, best first: asking for the sort is asking for the
		// filter, so the list is shorter than the dataset.
		return e.gemOrder
	case models.SortDated:
		return e.datedOrder
	}
	return nil
}

// engineServes reports whether the engine can answer opts: any request with no
// text query. Text relevance is what the search index is for.
func engineServes(opts SearchOptions) bool { return opts.Query == "" }

// engineFilter is a request's filters translated into the engine's terms.
type engineFilter struct {
	// none is set when a filter can match nothing at all (a required tag no
	// asset carries), so the pass can be skipped.
	none bool
	// req are the required tags (AND) and excl the excluded ones (any).
	req, excl []uint32
	// sim is the ?like= source's list of similar listings, nil for no such
	// filter. A request that has one looks at those listings alone: the source
	// is never in it, and nothing else is similar.
	sim       *simList
	author    uint64
	hasAuthor bool
	price     string
	rng       bool
	lo, hi    float64
	kind      string
	// kindNo is models.KindIndex of kind: -1 for a kind nothing has.
	kindNo   int
	minFirst int64
	// det is the details filters and the gems rule, nil for none.
	det *detailPred
	// hide leaves explicit listings out. It is the last test of matches, and the
	// passes that report how many were left out use matchesBase instead.
	hide bool
}

// pure reports whether nothing but MinFirstSeen narrows the catalog, which
// makes the matches a prefix of an ordering and the pass unnecessary. Hiding
// explicit listings narrows it, so a hiding request makes the pass.
func (f *engineFilter) pure() bool {
	return len(f.req) == 0 && len(f.excl) == 0 && f.sim == nil && !f.hasAuthor && f.price == "" && !f.rng && f.kind == "" && !f.hide && f.det == nil
}

func (e *engine) filterFor(opts SearchOptions, sim *simList) *engineFilter {
	f := &engineFilter{sim: sim, price: opts.Price, kind: opts.resolvedKind(), minFirst: opts.MinFirstSeen, rng: opts.hasRange, lo: opts.usdLo, hi: opts.usdHi, hide: opts.HideExplicit}
	f.kindNo = models.KindIndex(f.kind)
	if f.det = e.detailPredFor(opts.Details, opts.Sort); f.det != nil && f.det.none {
		f.none = true
	}
	for _, t := range opts.Tags {
		id, ok := e.tagIDs[t]
		if !ok {
			f.none = true
			continue
		}
		f.req = append(f.req, id)
	}
	for _, t := range opts.ExcludeTags {
		// A tag no asset carries excludes nothing.
		if id, ok := e.tagIDs[t]; ok {
			f.excl = append(f.excl, id)
		}
	}
	if opts.Author != "" {
		f.hasAuthor = true
		f.author = e.authorID(models.AuthorKey(opts.Author))
		if f.author == 0 {
			f.none = true
		}
	}
	if sim != nil && len(sim.pos) == 0 {
		// A source with no tags has nothing to be similar by, and one with no
		// close neighbor has nothing to show.
		f.none = true
	}
	switch opts.Price {
	case "", models.PricingFree, models.PricingPaid, models.PricingUnder5, models.PricingUnder20:
	default:
		// priceQuery ignores a value it does not know.
		f.price = ""
	}
	return f
}

// kindOnly reports whether nothing but the catalog narrows the request, so each
// catalog's match count is the one counted at load.
func (f *engineFilter) kindOnly() bool {
	return !f.none && f.minFirst == 0 && len(f.req) == 0 && len(f.excl) == 0 && f.sim == nil && !f.hasAuthor && f.price == "" && !f.rng && f.det == nil
}

// matches reports whether asset i passes every filter, the explicit one
// included.
func (e *engine) matches(f *engineFilter, i int) bool {
	return e.matchesBase(f, i) && !(f.hide && e.isExplicit(i))
}

// matchesBase is matches without the explicit filter: whether asset i would be
// a match if explicit listings were shown, which is what the count of hidden
// listings is a count of. The conditions are ordered cheapest and most selective
// first; they are all conjuncts, so the order changes nothing but the time.
func (e *engine) matchesBase(f *engineFilter, i int) bool {
	if f.minFirst > 0 && e.firstSeen[i] < f.minFirst {
		return false
	}
	if f.hasAuthor && e.authorOf[i] != f.author {
		return false
	}
	if f.kind != "" && int(e.kindNo[i]) != f.kindNo {
		return false
	}
	if f.det != nil && !f.det.ok(e, i) {
		return false
	}
	if f.rng {
		// Inclusive at both ends, as the index's range is. Unreadable prices sit
		// at models.UnknownPrice, above any ceiling a range can have.
		if u := e.usd[i]; !(u >= f.lo && u <= f.hi) {
			return false
		}
	}
	switch f.price {
	case "":
	case models.PricingFree:
		if !e.free[i] {
			return false
		}
	case models.PricingPaid:
		if e.free[i] {
			return false
		}
	case models.PricingUnder5:
		// Exclusive at both ends, as the index's range is: zero is what the
		// free filter is for, and the ceiling is "under".
		if u := e.usd[i]; !(u > 0 && u < models.CeilingUnder5) {
			return false
		}
	case models.PricingUnder20:
		if u := e.usd[i]; !(u > 0 && u < models.CeilingUnder20) {
			return false
		}
	}
	tags := e.tagList[e.tagOff[i]:e.tagOff[i+1]]
	for _, t := range f.req {
		if !slices.Contains(tags, t) {
			return false
		}
	}
	for _, t := range f.excl {
		if slices.Contains(tags, t) {
			return false
		}
	}
	return true
}

// searchEngine answers opts from the engine. handled is false when the engine
// does not take this request (or has not been built), and the caller falls
// through to the search index.
//
// It is the filtering pass bleve would make, minus the machinery: one
// sequential sweep over the assets that tests each against the filters, counts
// the match total and, when a sidebar is wanted, every match's tags; then a walk
// down the requested ordering that stops once the page is full. The ordering
// is a precomputed list, so no sort happens per request.
func (v *view) searchEngine(ctx context.Context, opts SearchOptions) (res Results, handled bool, err error) {
	if v.eng == nil || !engineServes(opts) {
		return Results{}, false, nil
	}
	if !v.loaded() {
		return Results{}, true, ErrNotReady
	}
	e := v.eng

	// The source is found in the data, as in the index path.
	var likeTitle string
	likeIdx := -1
	likeNoTags := false
	if opts.Like != "" {
		idx, ok := v.src.Pos(opts.Like)
		if !ok {
			return Results{}, true, nil
		}
		likeIdx = idx
		source, err := v.at(idx)
		if errors.Is(err, errListingGone) {
			return Results{}, true, nil
		}
		if err != nil {
			return Results{}, true, err
		}
		likeTitle = source.Title
		likeNoTags = len(source.Tags) == 0
	}

	// start < 0 and end < start cover page numbers large enough to overflow the
	// multiplication; see browse.
	start := (opts.Page - 1) * v.pageSize
	if start < 0 {
		return Results{LikeTitle: likeTitle, LikeNoTags: likeNoTags}, true, nil
	}
	size := v.pageSize
	if opts.Limit > 0 {
		size = opts.Limit
	}

	// The same filters are asked for again and again: the tabs, the tag pages,
	// the pages of one list. The answer to one is a few hundred positions and a
	// sidebar, so it is kept (see maxEngineHit) and the pass over the data is
	// made once.
	key := engineKey(opts, start, size)
	if ent := v.hits.peek(key); ent != nil {
		assets, err := v.src.Get(ent.pos)
		if err != nil {
			return Results{}, true, err
		}
		return Results{Total: ent.total, LikeTitle: likeTitle, LikeNoTags: likeNoTags, Tags: ent.tags, Assets: assets, Catalogs: ent.catalogs(), ExplicitMatches: ent.explicit}, true, nil
	}

	var sim *simList
	if likeIdx >= 0 {
		if sim, err = v.similar(ctx, likeIdx); err != nil {
			return Results{}, true, err
		}
	}
	f := e.filterFor(opts, sim)
	order := e.order(opts.resolvedSort())
	byLift := opts.filtered()
	wantTags := !opts.NoFacets

	var total int64
	var positions []int32
	var counts []int32

	// The tab counts come from the one pass below. Counting the other catalog's
	// matches means the pass tests its assets against the same filters, so the
	// catalog is checked after them (kind) rather than before; with nothing but
	// the catalog to filter on, the counts were made at load and the pass is not
	// asked for them.
	var cat *Catalogs
	var kindN [models.NumKinds]int64
	countKinds := false
	if opts.WantCatalogs {
		switch {
		case f.none:
			cat = &Catalogs{}
		case f.kindOnly():
			cat = v.catalogCounts(opts.HideExplicit)
		default:
			countKinds = true
		}
	}
	pass := f
	if countKinds {
		open := *f
		open.kind = ""
		pass = &open
	}

	// admit decides whether asset i is one of the matches, and keeps the figures
	// the pass counts beside them. An explicit listing the request hides is left
	// out of the tab counts, the total, and the tags; it is counted as hidden
	// when it is in the catalog the request asked for. One that is shown is
	// counted as explicit, so the page can say how many of its results are. The
	// filters are the same for both, so the two counts are of the same matches.
	var explicitN int64
	admit := func(i int) bool {
		if !e.matchesBase(pass, i) {
			return false
		}
		x := e.isExplicit(i)
		if x && pass.hide {
			if f.kind == "" || int(e.kindNo[i]) == f.kindNo {
				explicitN++
			}
			return false
		}
		if countKinds {
			kindN[e.kindNo[i]]++
			if f.kind != "" && int(e.kindNo[i]) != f.kindNo {
				return false
			}
		}
		if x {
			explicitN++
		}
		return true
	}

	switch {
	case f.none:
		// Nothing can match; the sidebar is empty too.
	case f.sim != nil:
		// A similarity list is a thousand listings at most, so the pass is over
		// those and the ordering is made here rather than walked from a list of
		// every listing.
		var matched []int32
		if wantTags {
			counts = make([]int32, len(e.tagSlugs))
		}
		for _, p := range f.sim.byPos {
			i := int(p)
			if !admit(i) {
				continue
			}
			matched = append(matched, p)
			if wantTags {
				for _, t := range e.tagList[e.tagOff[i]:e.tagOff[i+1]] {
					counts[t]++
				}
			}
		}
		total = int64(len(matched))
		e.sortLike(matched, f.sim, opts.resolvedSort())
		if start < total {
			positions = matched[start:min(start+size, total)]
		}
	case f.pure() && opts.MinFirstSeen == 0 && !(wantTags && byLift):
		// Everything matches. (byLift with nothing to filter on is a request
		// that excludes a tag no asset carries: its sidebar is still ranked, and
		// that needs the pass below.)
		total = int64(e.n)
		explicitN = int64(e.nExplicit)
	case f.pure() && opts.resolvedSort() == models.SortNew && !wantTags && !opts.WantCatalogs:
		// A prefix of the newest-first ordering, and no sidebar to fill in.
		total = int64(sort.Search(e.n, func(k int) bool { return e.firstSeen[order[k]] < opts.MinFirstSeen }))
		if e.nExplicit > 0 {
			for k := int64(0); k < total; k++ {
				if e.isExplicit(int(order[k])) {
					explicitN++
				}
			}
		}
	default:
		bits := make([]uint64, (e.n+63)/64)
		if wantTags {
			counts = make([]int32, len(e.tagSlugs))
		}
		for i := 0; i < e.n; i++ {
			if !admit(i) {
				continue
			}
			bits[i>>6] |= 1 << (uint(i) & 63)
			total++
			if wantTags {
				for _, t := range e.tagList[e.tagOff[i]:e.tagOff[i+1]] {
					counts[t]++
				}
			}
		}
		// Walk the ordering to the page, skipping what did not match.
		if start < total {
			need := start + size
			var seen int64
			walk := e.n
			if order != nil {
				walk = len(order)
			}
			for k := 0; k < walk && seen < need; k++ {
				i := k
				if order != nil {
					i = int(order[k])
				}
				if bits[i>>6]&(1<<(uint(i)&63)) == 0 {
					continue
				}
				if seen >= start {
					positions = append(positions, int32(i))
				}
				seen++
			}
		}
	}

	page := positions
	if page == nil && start < total && size > 0 {
		// The unfiltered shapes: the page is a slice of the ordering.
		end := start + size
		if end < start || end > total {
			end = total
		}
		page = make([]int32, 0, end-start)
		for k := start; k < end; k++ {
			i := k
			if order != nil {
				i = int64(order[k])
			}
			page = append(page, int32(i))
		}
	}
	if countKinds {
		cat = catalogsOf(kindN)
	}
	assets, err := v.src.Get(page)
	if err != nil {
		return Results{}, true, err
	}
	res = Results{Total: total, LikeTitle: likeTitle, LikeNoTags: likeNoTags, Assets: assets, Catalogs: cat, ExplicitMatches: explicitN}

	switch {
	case !wantTags:
	case !byLift:
		res.Tags = v.defaultTags(opts.HideExplicit)
	default:
		res.Tags = v.rankLift(e.countTags(counts), opts, total)
	}
	if len(page) <= maxEngineHit {
		ent := &hitEntry{pos: page, total: total, tags: res.Tags, explicit: explicitN}
		ent.cat.Store(cat)
		v.hits.put(key, ent)
	}
	return res, true, nil
}

// maxEngineHit is the most assets on a page whose answer the engine keeps. A
// page is 36 or a few dozen (/new, /feed), so this only refuses a page size
// nobody asked the site for, which would otherwise make entries as big as the
// answer is long.
const maxEngineHit = 200

// engineKey names an engine answer by everything that shapes it: the filters
// (the same as a text search's), which hits of them, and whether the sidebar
// was asked for. A text search's key starts with its query, never with this
// prefix, so the two share a cache without meeting.
func engineKey(opts SearchOptions, start, size int64) string {
	return "e\x00" + hitKey(opts) + strconv.FormatInt(start, 10) + "\x00" + strconv.FormatInt(size, 10) + "\x00" + strconv.FormatBool(opts.NoFacets) + strconv.FormatBool(opts.WantCatalogs)
}

// countTags turns per-tag-id counts into tags, leaving out the tags nothing
// matched, in id order.
func (e *engine) countTags(counts []int32) []models.Tag {
	terms := make([]models.Tag, 0, len(counts))
	for id, n := range counts {
		if n > 0 {
			terms = append(terms, models.Tag{Slug: e.tagSlugs[id], Count: int64(n)})
		}
	}
	return terms
}

// countMap is countTags keyed by slug.
func (e *engine) countMap(counts []int32) map[string]int64 {
	out := make(map[string]int64)
	for id, n := range counts {
		if n > 0 {
			out[e.tagSlugs[id]] = int64(n)
		}
	}
	return out
}
