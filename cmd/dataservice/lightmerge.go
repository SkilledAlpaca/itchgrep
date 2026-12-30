package main

import (
	"reflect"
	"sort"

	"itchgrep/pkg/models"
)

// lightMergeStats counts what a merge did to the published assets: kept as they
// were, updated (any field differs, rank and recency included), added, removed
// as confirmed gone, and turned over to the games because the page check or the
// games sample shows they changed category.
type lightMergeStats struct{ kept, updated, added, removed, toGames int }

// mergeLight is the list a light run publishes: the published assets, each
// updated by this run's sighting of it when there is one, plus the assets that
// are new. published streams the assets of the last publish (games are skipped
// here: the games have their own feed). drop holds the ids confirmed gone, and
// freshGames the ids of this run's games sample.
//
// What an asset takes from which source:
//   - title, author, description, link, thumbnail, price and pay-what-you-want:
//     this run's sighting, else the published value (so a price that went empty
//     is free now);
//   - tags: the union of both, since only a full crawl may drop a tag;
//   - popularity rank: this run's root page; otherwise the published rank, raised
//     to one past the root depth when it was a root rank, because the asset has
//     left the root view or the run would have seen it there; a new asset gets
//     the rank of the slice it was found in;
//   - recency rank: this run's newest page, else none; when the run did not trust
//     its newest view (lightRun.keepRecency), the published rank, so the mark of
//     the next run stays where it was;
//   - first seen: untouched here; the publish stamps it as it always does.
//
// An asset the run sighted is never dropped and stays an asset. One it did not
// sight goes if it is in drop, and goes to the games if freshGames holds its id.
// A published id that appears twice is kept once.
func mergeLight(published func(func(*models.Asset) error) error, r lightRun, drop, freshGames map[string]struct{}) ([]models.Asset, lightMergeStats, error) {
	sighted := make(map[string]int, len(r.sighted))
	for i := range r.sighted {
		sighted[r.sighted[i].GameId] = i
	}
	var (
		out   []models.Asset
		stats lightMergeStats
		seen  = make(map[string]struct{}, len(r.sighted))
	)
	err := published(func(p *models.Asset) error {
		if p.KindOrAsset() == models.KindGames {
			return nil
		}
		if _, dup := seen[p.GameId]; dup {
			return nil
		}
		seen[p.GameId] = struct{}{}

		merged := *p
		if i, ok := sighted[p.GameId]; ok {
			merged = mergeSighting(*p, r.sighted[i], r.rootDepth)
			if r.keepRecency {
				merged.InvRecency = p.InvRecency
			}
		} else {
			if _, gone := drop[p.GameId]; gone {
				stats.removed++
				return nil
			}
			if _, game := freshGames[p.GameId]; game {
				stats.toGames++
				return nil
			}
			if !r.keepRecency {
				merged.InvRecency = 0
			}
			if merged.InvPopularity > 0 && merged.InvPopularity <= r.rootDepth {
				merged.InvPopularity = r.rootDepth + 1
			}
		}
		if reflect.DeepEqual(merged, *p) {
			stats.kept++
		} else {
			stats.updated++
		}
		out = append(out, merged)
		return nil
	})
	if err != nil {
		return nil, lightMergeStats{}, err
	}
	for i := range r.sighted {
		a := r.sighted[i]
		if _, ok := seen[a.GameId]; ok {
			continue
		}
		seen[a.GameId] = struct{}{}
		if r.keepRecency {
			a.InvRecency = 0
		}
		out = append(out, a)
		stats.added++
	}
	return out, stats, nil
}

// mergeSighting is a published asset with this run's sighting of it laid over.
func mergeSighting(p, s models.Asset, rootDepth int64) models.Asset {
	m := p
	m.Title, m.Author, m.Description, m.Link, m.ThumbUrl = s.Title, s.Author, s.Description, s.Link, s.ThumbUrl
	m.Price, m.PayWhatYouWant = s.Price, s.PayWhatYouWant
	m.Tags = unionTags(p.Tags, s.Tags)
	m.InvRecency = s.InvRecency
	switch {
	case s.InvPopularity > 0 && s.InvPopularity <= rootDepth:
		m.InvPopularity = s.InvPopularity
	case p.InvPopularity <= 0:
		m.InvPopularity = s.InvPopularity
	case p.InvPopularity <= rootDepth:
		m.InvPopularity = rootDepth + 1
	}
	return m
}

// unionTags is the sorted union of two tag lists, a nil one when both are empty.
func unionTags(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		return b
	}
	set := make(map[string]struct{}, len(a)+len(b))
	for _, t := range a {
		set[t] = struct{}{}
	}
	for _, t := range b {
		set[t] = struct{}{}
	}
	if len(set) == len(a) {
		return a
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
