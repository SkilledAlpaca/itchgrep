package cache

import (
	"sort"

	"itchgrep/pkg/models"
)

// kindHistograms counts how many entries of each catalog carry each tag.
func kindHistograms(assets []models.Asset) map[string]map[string]int64 {
	out := map[string]map[string]int64{
		models.KindAssets: make(map[string]int64, 1024),
		models.KindGames:  make(map[string]int64, 1024),
	}
	for _, a := range assets {
		hist := out[a.KindOrAsset()]
		for _, t := range a.Tags {
			hist[t]++
		}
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
