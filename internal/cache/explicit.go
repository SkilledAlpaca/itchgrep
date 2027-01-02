package cache

import (
	mbits "math/bits"
	"slices"

	"itchgrep/pkg/models"
)

// What "explicit" means for a search, in one place.
//
// A listing is explicit when it carries one of models.ExplicitTags. The engine
// decides that once per listing when the dataset loads, from the tags already in
// memory, so there is no index field and no rebuild. A request hides explicit
// listings when SearchOptions.HideExplicit is set; the zero value hides nothing,
// so a caller outside the web layer sees what it always did.
//
// Hiding changes every number that describes a list: its total, the tab counts,
// the tags beside it, and the tag counts. The default view, which is the front
// page and the one every unfiltered request starts from, has its answers worked
// out here once per load (see visible), so it stays a slice and a lookup.
//
// Two things switch hiding off for a request, because hiding would contradict
// what was asked: a required tag that is itself explicit, and a similarity list
// whose source is explicit. Results.ExplicitForced says so. A dataset in which no
// listing is explicit (no tags loaded) has nothing to hide and is answered as an
// ordinary one.

// visible is the dataset as a request that hides explicit listings sees it, for
// the answers that do not depend on the request: the unfiltered list in
// popularity order, the tag histograms, and the catalog counts. Built once per
// load, only when some listing is explicit, and read-only afterwards.
type visible struct {
	// n is how many listings are not explicit. Their positions are not kept: the
	// engine's explicit bits say which to skip (see engine.visibleRange), so the
	// default view costs no table of its own.
	n int
	// tagCounts is topTags of tagCatalog: the sidebar head of the unfiltered view.
	tagCounts []models.Tag
	// tagCatalog and kindCatalog are the dataset's histograms without the explicit
	// listings (see dataset.tagCatalog and dataset.kindCatalog).
	tagCatalog  map[string]int64
	kindCatalog map[string]map[string]int64
	// byKind is how many visible listings each catalog holds, in the order of
	// models.KindIndex.
	byKind [models.NumKinds]int64
}

// buildVisible works out the default view of the dataset with its explicit
// listings left out, or returns nil when there are none to leave out.
//
// It reads the engine's columns, not the listings, so a dataset loaded from
// listings.dat, which holds none in memory, gets the same answers as one loaded
// from assets.json.
func buildVisible(e *engine) *visible {
	if e == nil || e.nExplicit == 0 {
		return nil
	}
	vis := &visible{n: e.n - e.nExplicit}
	// Counted in arrays by tag id, and turned into maps once at the end: a map
	// write per tag of every listing was most of this pass.
	var per [models.NumKinds][]int32
	all := make([]int32, len(e.tagSlugs))
	for i := 0; i < e.n; i++ {
		if e.isExplicit(i) {
			continue
		}
		k := e.kindNo[i]
		vis.byKind[k]++
		if per[k] == nil {
			per[k] = make([]int32, len(e.tagSlugs))
		}
		for _, t := range e.tagList[e.tagOff[i]:e.tagOff[i+1]] {
			all[t]++
			per[k][t]++
		}
	}
	vis.tagCatalog = e.countMap(all)
	vis.kindCatalog = e.kindMaps(per)
	vis.tagCounts = topTags(vis.tagCatalog)
	return vis
}

// markExplicit sets the explicit bit of every listing that carries an explicit
// tag. It reads the tag runs the engine already holds and allocates only the bits:
// the explicit tag ids are found in the vocabulary first, so the pass over the
// listings compares numbers.
func (e *engine) markExplicit() {
	var ids []uint32
	for id, slug := range e.tagSlugs {
		if models.IsExplicitTag(slug) {
			ids = append(ids, uint32(id))
		}
	}
	if len(ids) == 0 {
		return
	}
	bits := make([]uint64, (e.n+63)/64)
	for i := 0; i < e.n; i++ {
		for _, t := range e.tagList[e.tagOff[i]:e.tagOff[i+1]] {
			if slices.Contains(ids, t) {
				bits[i>>6] |= 1 << (uint(i) & 63)
				e.nExplicit++
				break
			}
		}
	}
	if e.nExplicit > 0 {
		e.explicit = bits
	}
}

// isExplicit reports whether the listing at position i is explicit.
func (e *engine) isExplicit(i int) bool {
	return e.explicit != nil && e.explicit[i>>6]>>(uint(i)&63)&1 != 0
}

// visibleRange is the positions of the listings from the start-th to before the
// end-th of those that are not explicit, in popularity order. Whole words of
// explicit bits are skipped by their count, so a deep page costs a pass over
// n/64 words and not over n listings.
func (e *engine) visibleRange(start, end int64) []int32 {
	out := make([]int32, 0, end-start)
	var seen int64
	for w := 0; w*64 < e.n && seen < end; w++ {
		bits := ^e.explicit[w]
		if last := e.n - w*64; last < 64 {
			bits &= 1<<uint(last) - 1
		}
		if c := int64(mbits.OnesCount64(bits)); seen+c <= start {
			seen += c
			continue
		}
		for ; bits != 0 && seen < end; bits &= bits - 1 {
			if seen >= start {
				out = append(out, int32(w*64+mbits.TrailingZeros64(bits)))
			}
			seen++
		}
	}
	return out
}

// hideFor reports whether a request that asked to hide explicit listings does:
// there is something to hide, and nothing asked for contradicts it. forced is set
// whenever a required explicit tag, or an explicit similarity source, shows them,
// whichever way the request asked. It is the one place that decides, and every
// path after it reads opts.HideExplicit alone.
func (v *view) hideFor(opts SearchOptions) (hide, forced bool) {
	if v.eng == nil || v.eng.nExplicit == 0 {
		return false, false
	}
	if models.HasExplicitTag(opts.Tags) {
		return false, true
	}
	if opts.Like != "" {
		if idx, ok := v.src.Pos(opts.Like); ok && v.eng.isExplicit(idx) {
			return false, true
		}
	}
	return opts.HideExplicit, false
}

// defaultTags is the sidebar head of the unfiltered view: the dataset's most used
// tags, over the listings the request can see.
func (v *view) defaultTags(hide bool) []models.Tag {
	if hide && v.vis != nil {
		return v.vis.tagCounts
	}
	return v.tagCounts
}

// catalogCounts is how many listings each catalog holds under no filter but the
// explicit one.
func (v *view) catalogCounts(hide bool) *Catalogs {
	if hide && v.vis != nil {
		return catalogsOf(v.vis.byKind)
	}
	return catalogsOf(v.eng.byKind)
}

// tagHistogramFor is the whole-dataset tag histogram a request is counted from.
func (v *view) tagHistogramFor(hide bool) map[string]int64 {
	if hide && v.vis != nil {
		return v.vis.tagCatalog
	}
	return v.tagCatalog
}

// ExplicitCount is how many listings of the loaded dataset are explicit.
func (c *Cache) ExplicitCount() int {
	if e := c.current().eng; e != nil {
		return e.nExplicit
	}
	return 0
}
