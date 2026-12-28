package cache

import "itchgrep/pkg/models"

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
