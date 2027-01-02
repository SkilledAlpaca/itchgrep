package cache

import (
	"slices"
	"sort"

	"itchgrep/pkg/models"
)

// kindHistograms counts how many entries of each catalog carry each tag.
func kindHistograms(assets []models.Asset) map[string]map[string]int64 {
	out := emptyKindHistograms()
	for _, a := range assets {
		hist := out[a.KindOrAsset()]
		for i, t := range a.Tags {
			if !slices.Contains(a.Tags[:i], t) {
				hist[t]++
			}
		}
	}
	return out
}

// emptyKindHistograms is a histogram for every catalog, the two large ones sized
// for the vocabulary.
func emptyKindHistograms() map[string]map[string]int64 {
	out := make(map[string]map[string]int64, models.NumKinds)
	for i := 0; i < models.NumKinds; i++ {
		size := 0
		if i < 2 {
			size = 1024
		}
		out[models.KindAt(i)] = make(map[string]int64, size)
	}
	return out
}

// gameTotalsOf is itch.io's total for each tag of its games catalog, from the
// discovered tag universe. A tag measured only for assets is not in it, and a
// universe written before games were discovered gives none, in which case the
// Games tab ranks by our own counts.
func gameTotalsOf(universe []models.Tag) map[string]int64 {
	out := make(map[string]int64, len(universe))
	for _, t := range universe {
		if t.Catalog == models.KindGames && t.Count > 0 {
			out[t.Slug] = t.Count
		}
	}
	return out
}

// tagHistogram is the engine's count of how many listings carry each tag: the
// histogram of the whole dataset, for a dataset loaded from listings.dat, which
// has no asset list to count (tagHistogram, the function, counts one). The two
// agree when no listing repeats a tag, which the lists hold.
func (e *engine) tagHistogram() map[string]int64 {
	counts := make([]int32, len(e.tagSlugs))
	for _, t := range e.tagList {
		counts[t]++
	}
	return e.countMap(counts)
}

// kindHistograms is kindHistograms, the function, over the engine's columns.
func (e *engine) kindHistograms() map[string]map[string]int64 {
	var per [models.NumKinds][]int32
	for i := 0; i < e.n; i++ {
		k := e.kindNo[i]
		if per[k] == nil {
			per[k] = make([]int32, len(e.tagSlugs))
		}
		for _, t := range e.tagList[e.tagOff[i]:e.tagOff[i+1]] {
			per[k][t]++
		}
	}
	return e.kindMaps(per)
}

// kindMaps turns a count of every tag per catalog (nil for a catalog with no
// listing) into the histograms kindHistograms returns: a map for every catalog,
// holding the tags with a count.
func (e *engine) kindMaps(per [models.NumKinds][]int32) map[string]map[string]int64 {
	out := emptyKindHistograms()
	for k, counts := range per {
		hist := out[models.KindAt(k)]
		for id, n := range counts {
			if n > 0 {
				hist[e.tagSlugs[id]] = int64(n)
			}
		}
	}
	return out
}

// TagListings is every tag the loaded listings carry that has at least min of
// them, with its count in all and per catalog, in slug order. It reads the
// histograms built at load, so it costs a pass over the tags and no search.
//
// The counts are what the tag's own page shows a visitor who has not asked for
// explicit listings: an ordinary tag counts the listings that are not explicit,
// and an explicit tag, whose page shows every listing it has, counts all of them.
// So the sitemap, the All Tags page, and the page itself agree on a tag's count
// and on whether it reaches min.
func (c *Cache) TagListings(min int64) []models.TagListing {
	d := c.current()
	out := make([]models.TagListing, 0, len(d.tagCatalog))
	for slug := range d.tagCatalog {
		l := d.listing(slug)
		if l.Total < min {
			continue
		}
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

// listing is the count of one tag as its own page states it (see TagListings).
func (d *dataset) listing(slug string) models.TagListing {
	all, kinds := d.tagCatalog, d.kindCatalog
	if d.vis != nil && !models.IsExplicitTag(slug) {
		all, kinds = d.vis.tagCatalog, d.vis.kindCatalog
	}
	return models.TagListing{
		Slug:   slug,
		Total:  all[slug],
		Assets: kinds[models.KindAssets][slug],
		Games:  kinds[models.KindGames][slug],
	}
}
