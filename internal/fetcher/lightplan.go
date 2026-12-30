package fetcher

import (
	"hash/fnv"
	"itchgrep/pkg/models"
)

// The light weekly crawl (ADR 0016) reads far fewer views than PlanSlices makes:
// the root view and the newest view of the whole catalog, the newest view of
// every tag, and one part of the rest, so that a full rotation of parts is the
// whole plan.

const (
	// LightViewDepthCap is how many pages the light plan reads of a view that a
	// full crawl may abandon. A full crawl judges such a view on a window of 16
	// pages (the trailing window of its walk), so 16 is what it would have read at
	// least, and a run that has seen little would otherwise take such a view to its
	// 200 pages.
	LightViewDepthCap = 16

	// LightNoMarkPages is how many pages of a newest tag view a run reads when it
	// has no mark to stop on, such as the first light run on data a full crawl
	// published before newest ranks were kept.
	LightNoMarkPages = 8
)

// IsNewestTag reports whether this is the newest-first view of one tag, the view
// the light walk reads two pages at a time and stops by listing id.
func (s Slice) IsNewestTag() bool {
	return s.Sort == SortNewest && s.Filter == FilterNone && len(s.Tags) == 1
}

// LightPart is the part of a rotation of parts that label belongs to: the
// FNV-1a hash of the label, modulo parts. A label always lands in the same part,
// whatever else is in the plan, so a new tag moves no other view. Fewer than one
// part is one part.
func LightPart(label string, parts int) int {
	if parts <= 1 {
		return 0
	}
	h := fnv.New64a()
	h.Write([]byte(label))
	return int(h.Sum64() % uint64(parts))
}

// PlanLightSlices is the plan of one light run of the assets catalog: the root
// view, the newest view, the newest view of every tag, and then the views of
// PlanSlices that fall in this part. part is counted from zero.
//
// The root view is the only source of popularity ranks and the newest view the
// only source of recency ranks, both as in a full crawl. The tag views of the
// newest order find the new listings with their tags: one request returns 36 of
// them where reading listing pages returns one. They stop by id, see
// Slice.StopBelowID, and with no mark (zero) read LightNoMarkPages pages each.
//
// What the rest of the plan has, and the first three views cover, is left out:
// the root and newest views themselves, the last-30-days views, and the newest
// re-ordering of a big tag. A view in the rotation that a full crawl may abandon
// gets PageCap LightViewDepthCap.
//
// Pure function: no I/O, no network.
func PlanLightSlices(tags []models.Tag, itemsPerPage int64, part, parts int, mark uint64) []Slice {
	full := PlanSlices(CatalogAssets, tags, itemsPerPage)

	var out []Slice
	for _, s := range full {
		if s.IsRoot() || s.IsNewestRoot() {
			out = append(out, s)
		}
	}

	seen := map[string]struct{}{}
	for _, t := range tags {
		if t.Slug == "" {
			continue
		}
		if _, dup := seen[t.Slug]; dup {
			continue
		}
		seen[t.Slug] = struct{}{}
		s := Slice{Catalog: CatalogAssets, Sort: SortNewest, Tags: []string{t.Slug}, Count: t.Count}
		if mark > 0 {
			s.StopBelowID = mark
		} else {
			s.PageCap = LightNoMarkPages
		}
		out = append(out, s)
	}

	for _, s := range full {
		if s.IsRoot() || s.IsNewestRoot() || s.Filter == FilterRecent || s.IsNewestTag() {
			continue
		}
		if LightPart(s.Label(), parts) != part {
			continue
		}
		if !s.PageInFull {
			s.PageCap = LightViewDepthCap
		}
		out = append(out, s)
	}
	return out
}
