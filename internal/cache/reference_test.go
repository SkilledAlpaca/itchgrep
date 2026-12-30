package cache

import (
	"cmp"
	"context"
	"math"
	"slices"

	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/search"
)

// referenceSearch answers opts the way a text search was answered before the
// cache took the sort keys and tags from the engine's memory: one plain bleve
// search that sorts by the index's own sort fields and counts tags with its own
// facet, and nothing of the cache's but the query it builds and the sidebar
// ranking it hands the counts to. It is the reference the parity tests hold the
// engine, the document mapping and the hit cache to, and it reads like bleve's
// own documentation on purpose, so that nothing in it can share a mistake with
// the code it checks. It does not use the hit cache or a search slot.
func (c *Cache) referenceSearch(opts SearchOptions) (Results, error) {
	v, done := c.view()
	defer done()

	var likeTitle string
	var like *simList
	likeNoTags := false
	if opts.Like != "" {
		idx, ok := v.src.Pos(opts.Like)
		if !ok {
			return Results{}, nil
		}
		likeTitle, like = v.allAssets()[idx].Title, referenceSimilar(v.allAssets(), idx)
		likeNoTags = len(v.allAssets()[idx].Tags) == 0
	}
	from := (opts.Page - 1) * v.pageSize
	if from < 0 {
		return Results{LikeTitle: likeTitle, LikeNoTags: likeNoTags}, nil
	}
	size := v.pageSize
	if opts.Limit > 0 {
		size = opts.Limit
	}
	if from >= MaxIndexResults {
		return Results{LikeTitle: likeTitle, LikeNoTags: likeNoTags, IndexAnswered: true}, nil
	}
	if from+size > MaxIndexResults {
		size = MaxIndexResults - from
	}

	ans := v.referenceQuery(opts, like, int(from), int(size), !opts.NoFacets, false)
	if ans.total == 0 && canFallBack(opts) {
		ans = v.referenceQuery(opts, like, int(from), int(size), !opts.NoFacets, true)
		ans.anyWord = ans.total > 0
	}
	res := Results{Total: ans.total, Tags: ans.tags, LikeTitle: likeTitle, LikeNoTags: likeNoTags, AnyWordFallback: ans.anyWord, IndexAnswered: true}
	for _, p := range ans.pos {
		res.Assets = append(res.Assets, v.allAssets()[p])
	}
	return res, nil
}

func (v *view) referenceQuery(opts SearchOptions, like *simList, from, size int, facets, anyWord bool) indexAnswer {
	from0, size0 := from, size
	byLikeness := opts.resolvedSort() == models.SortSimilar && like != nil
	if byLikeness {
		// The index has no field for it: take every hit of the list, in the
		// order of the list, and cut the page out afterwards.
		from, size = 0, len(like.pos)
	}
	req := bleve.NewSearchRequestOptions(buildQueryMode(opts, like, anyWord), size, from, false)
	req.SortBy(referenceSortOrder(opts.resolvedSort()))
	facetSize := maxFacetTags
	if opts.filtered() && len(v.tagCatalog) > facetSize {
		facetSize = len(v.tagCatalog)
	}
	if facets {
		req.AddFacet("tags", bleve.NewFacetRequest("TagSlugs", facetSize))
	}
	res, err := v.index.SearchInContext(context.Background(), req)
	if err != nil {
		panic(err)
	}
	ans := indexAnswer{total: int64(res.Total)}
	if opts.filtered() {
		var counts []models.Tag
		if f := res.Facets["tags"]; f != nil {
			for _, term := range f.Terms.Terms() {
				counts = append(counts, models.Tag{Slug: term.Term, Count: int64(term.Count)})
			}
		}
		if facets {
			ans.tags = v.rankLift(counts, opts, ans.total)
		}
	} else {
		ans.tags = referenceFacetTags(res.Facets["tags"], opts.Tags)
	}
	for _, hit := range res.Hits {
		if idx, ok := v.src.Pos(hit.ID); ok {
			ans.pos = append(ans.pos, int32(idx))
		}
	}
	if byLikeness {
		slices.SortFunc(ans.pos, func(a, b int32) int { return cmp.Compare(like.rankOf(a), like.rankOf(b)) })
		ans.pos = ans.pos[min(from0, len(ans.pos)):min(from0+size0, len(ans.pos))]
	}
	return ans
}

// referenceSortOrder is the bleve sort fields each ordering is.
func referenceSortOrder(sort string) []string {
	switch sort {
	case models.SortTitle:
		return []string{"SortTitle", "InvPopularity"}
	case models.SortPopular:
		return []string{"InvPopularity"}
	case models.SortPrice:
		return []string{"PriceUSD", "InvPopularity"}
	case models.SortRecent:
		return []string{"RecencyRank", "InvPopularity"}
	case models.SortNew:
		return []string{"-FirstSeenUnix", "InvPopularity"}
	default:
		return []string{"-_score", "InvPopularity"}
	}
}

// referenceFacetTags is a bleve facet as the sidebar's list, minus the applied tags.
func referenceFacetTags(facet *search.FacetResult, applied []string) []models.Tag {
	if facet == nil {
		return nil
	}
	skip := make(map[string]struct{}, len(applied))
	for _, t := range applied {
		skip[t] = struct{}{}
	}
	var out []models.Tag
	for _, term := range facet.Terms.Terms() {
		if _, ok := skip[term.Term]; !ok {
			out = append(out, models.Tag{Slug: term.Term, Count: int64(term.Count)})
		}
	}
	return out
}

// referenceSimilar is the similarity list written out as the spec words it,
// with maps and sorts and none of the engine's tables: the weight of a tag is
// ln(1 + N/n), the score the weighted cosine of the two tag sets, the list the
// best similarCap of each catalog with at least two shared tags (one for a
// one-tag source) and a score of at least the floor, in score then position
// order, both catalogs merged by the same order. The source is not in it.
func referenceSimilar(data []models.Asset, src int) *simList {
	count := map[string]int{}
	for _, a := range data {
		seen := map[string]bool{}
		for _, t := range a.Tags {
			if !seen[t] {
				seen[t] = true
				count[t]++
			}
		}
	}
	weight := func(t string) float64 { return math.Log(1 + float64(len(data))/float64(count[t])) }
	length := func(tags []string) float64 {
		var sq float64
		seen := map[string]bool{}
		for _, t := range tags {
			if !seen[t] {
				seen[t] = true
				sq += weight(t) * weight(t)
			}
		}
		return math.Sqrt(sq)
	}
	out := &simList{src: newMemList(data)}
	srcTags := map[string]bool{}
	for _, t := range data[src].Tags {
		srcTags[t] = true
	}
	if len(srcTags) == 0 {
		out.noTags = true
		return out
	}
	need := min(2, len(srcTags))
	var games, assets []scored
	for i, a := range data {
		if i == src {
			continue
		}
		var dot float64
		shared := 0
		seen := map[string]bool{}
		for _, t := range a.Tags {
			if srcTags[t] && !seen[t] {
				seen[t] = true
				dot += weight(t) * weight(t)
				shared++
			}
		}
		if shared < need {
			continue
		}
		score := math.Round(dot/(length(data[src].Tags)*length(a.Tags))*1e9) / 1e9
		if score < 0.25 {
			continue
		}
		if a.KindOrAsset() == models.KindGames {
			games = append(games, scored{score, int32(i)})
		} else {
			assets = append(assets, scored{score, int32(i)})
		}
	}
	var all []scored
	for _, l := range [][]scored{games, assets} {
		slices.SortFunc(l, scored.compare)
		all = append(all, l[:min(len(l), similarCap)]...)
	}
	slices.SortFunc(all, scored.compare)
	for _, c := range all {
		out.pos = append(out.pos, c.pos)
	}
	out.byPos = slices.Clone(out.pos)
	slices.Sort(out.byPos)
	out.rankAt = make([]int32, len(out.pos))
	for k, p := range out.pos {
		i, _ := slices.BinarySearch(out.byPos, p)
		out.rankAt[i] = int32(k)
	}
	return out
}
