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
func (c *Cache) TagListings(min int64) []models.TagListing {
	d := c.current()
	out := make([]models.TagListing, 0, len(d.tagCatalog))
	for slug, total := range d.tagCatalog {
		if total < min {
			continue
		}
		out = append(out, d.listing(slug, total))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

func (d *dataset) listing(slug string, total int64) models.TagListing {
	return models.TagListing{
		Slug:   slug,
		Total:  total,
		Assets: d.kindCatalog[models.KindAssets][slug],
		Games:  d.kindCatalog[models.KindGames][slug],
	}
}
