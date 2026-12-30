package cache

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// likeAsset is a listing for the similarity tests, popular in the order it is
// made.
func likeAsset(n *int, kind string, tags ...string) models.Asset {
	*n++
	return models.Asset{GameId: fmt.Sprint(*n), Title: fmt.Sprintf("Listing %d", *n), Kind: kind, Tags: tags, InvPopularity: int64(*n)}
}

func positionsOf(c *Cache, list *simList) []string {
	v, done := c.view()
	defer done()
	out := make([]string, len(list.pos))
	for i, p := range list.pos {
		out[i] = v.src.ID(int(p))
	}
	return out
}

func listFor(t *testing.T, c *Cache, id string) *simList {
	t.Helper()
	v, done := c.view()
	defer done()
	l, err := v.similar(context.Background(), v.posOf(id))
	require.NoError(t, err)
	return l
}

func TestTagWeightsAndLengthsFollowTheFormula(t *testing.T) {
	var n int
	assets := []models.Asset{
		likeAsset(&n, "", "common", "rare"),
		likeAsset(&n, "", "common"),
		likeAsset(&n, "", "common"),
		likeAsset(&n, "", "common", "other"),
	}
	e := buildEngine(assets, storedRates)
	w := func(tag string) float64 { return e.tagWeight[e.tagIDs[tag]] }
	assert.InDelta(t, math.Log(1+4.0/4), w("common"), 1e-12)
	assert.InDelta(t, math.Log(1+4.0/1), w("rare"), 1e-12)
	assert.InDelta(t, math.Sqrt(w("common")*w("common")+w("rare")*w("rare")), e.norm[0], 1e-12)
	assert.InDelta(t, w("common"), e.norm[1], 1e-12)
}

func TestTheLikenessIsTheWeightedCosineAndTheRareTagCountsMore(t *testing.T) {
	// The source has a common and a rare tag. A shares the rare one with it and
	// B the common one; each also shares a second tag so both are listed.
	var n int
	var assets []models.Asset
	assets = append(assets, likeAsset(&n, "", "common", "rare", "mid"))
	assets = append(assets, likeAsset(&n, "", "common", "mid"))
	assets = append(assets, likeAsset(&n, "", "rare", "mid"))
	for i := 0; i < 60; i++ {
		assets = append(assets, likeAsset(&n, "", "common", "filler"))
	}
	for i := 0; i < 20; i++ {
		assets = append(assets, likeAsset(&n, "", "mid"))
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	l := listFor(t, c, "1")
	got := positionsOf(c, l)
	require.Equal(t, []string{"3", "2"}, got[:2], "sharing the rare tag is closer than sharing the common one")

	e := c.cur.eng
	cos := func(a, b int) float64 {
		var dot float64
		for _, ta := range e.tagList[e.tagOff[a]:e.tagOff[a+1]] {
			if slices.Contains(e.tagList[e.tagOff[b]:e.tagOff[b+1]], ta) {
				dot += e.tagWeight[ta] * e.tagWeight[ta]
			}
		}
		return dot / (e.norm[a] * e.norm[b])
	}
	assert.Greater(t, cos(0, 2), cos(0, 1))
	assert.GreaterOrEqual(t, cos(0, 1), similarFloor)
}

func TestAListingWithEveryTagDoesNotWinByCarryingThem(t *testing.T) {
	var n int
	assets := []models.Asset{likeAsset(&n, "", "a", "b")}
	exact := likeAsset(&n, "", "a", "b")
	greedy := likeAsset(&n, "", "a", "b", "c", "d", "e", "f", "g", "h")
	assets = append(assets, greedy, exact)
	for i := 0; i < 50; i++ {
		assets = append(assets, likeAsset(&n, "", fmt.Sprintf("t%d", i%7)))
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	got := positionsOf(c, listFor(t, c, "1"))
	assert.Equal(t, []string{exact.GameId}, got[:1], "the same two tags beat the same two among eight, though the greedy one is more popular")
}

func TestTheFloorDropsListingsThatShareOnlyCommonTags(t *testing.T) {
	// The source carries two rare tags and two common ones. A listing with the
	// two common ones shares two tags but is, to a person, unrelated: its score
	// is about 0.2, under the floor. One with a rare tag and a common one is in.
	var n int
	var assets []models.Asset
	assets = append(assets, likeAsset(&n, "", "c1", "c2", "r1", "r2"))
	assets = append(assets, likeAsset(&n, "", "c1", "r1"))
	assets = append(assets, likeAsset(&n, "", "r1", "r2"))
	assets = append(assets, likeAsset(&n, "", "c1", "u"))
	for i := 0; i < 400; i++ {
		assets = append(assets, likeAsset(&n, "", "c1", "c2"))
	}
	for i := 0; i < 500; i++ {
		assets = append(assets, likeAsset(&n, "", "u"))
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	got := positionsOf(c, listFor(t, c, "1"))
	assert.Equal(t, []string{"3", "2"}, got, "the 400 that share two common tags, and the one that shares one, are under the floor")
}

func TestListingsWithEqualScoresKeepPopularityOrder(t *testing.T) {
	var n int
	assets := []models.Asset{likeAsset(&n, "", "a", "b", "c")}
	for i := 0; i < 8; i++ {
		assets = append(assets, likeAsset(&n, "", "a", "b", "c"))
	}
	for i := 0; i < 30; i++ {
		assets = append(assets, likeAsset(&n, "", "z"))
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	got := positionsOf(c, listFor(t, c, "1"))
	assert.Equal(t, []string{"2", "3", "4", "5", "6", "7", "8", "9"}, got)
	again := positionsOf(c, listFor(t, c, "1"))
	assert.Equal(t, got, again)
}

func TestASourceWithOneTagNeedsOnlyOneSharedTag(t *testing.T) {
	var n int
	assets := []models.Asset{likeAsset(&n, "", "solo")}
	only := likeAsset(&n, "", "solo")
	assets = append(assets, only, likeAsset(&n, "", "solo", "g1", "g2", "g3", "g4", "g5", "g6", "g7", "g8", "g9", "g10", "g11", "g12"), likeAsset(&n, "", "other"))
	for i := 0; i < 40; i++ {
		assets = append(assets, likeAsset(&n, "", fmt.Sprintf("x%d", i%9+1)))
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	got := positionsOf(c, listFor(t, c, "1"))
	assert.Equal(t, []string{only.GameId}, got, "the listing that is only that tag; the one with thirteen tags is diluted under the floor")
}

func TestASourceWithTwoTagsNeedsBoth(t *testing.T) {
	var n int
	assets := []models.Asset{likeAsset(&n, "", "p", "q"), likeAsset(&n, "", "p"), likeAsset(&n, "", "q"), likeAsset(&n, "", "p", "q")}
	for i := 0; i < 20; i++ {
		assets = append(assets, likeAsset(&n, "", "z"))
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	assert.Equal(t, []string{"4"}, positionsOf(c, listFor(t, c, "1")))
}

func TestASourceWithNoTagsOrAnUnknownIDHasNoListAndSaysWhy(t *testing.T) {
	var n int
	assets := []models.Asset{likeAsset(&n, ""), likeAsset(&n, "", "a", "b")}
	c := newLoadedCacheFromAssets(t, 36, assets)

	l := listFor(t, c, "1")
	assert.True(t, l.noTags)
	assert.Empty(t, l.pos)

	got, err := c.Find(SearchOptions{Like: "1", Page: 1, WantCatalogs: true})
	require.NoError(t, err)
	assert.True(t, got.LikeNoTags)
	assert.Equal(t, "Listing 1", got.LikeTitle)
	assert.Empty(t, got.Assets)
	assert.Zero(t, got.Total)

	got, err = c.Find(SearchOptions{Like: "1", Query: "listing", Page: 1})
	require.NoError(t, err)
	assert.True(t, got.LikeNoTags)
	assert.Empty(t, got.Assets)

	got, err = c.Find(SearchOptions{Like: "nope", Page: 1})
	require.NoError(t, err)
	assert.False(t, got.LikeNoTags)
	assert.Empty(t, got.LikeTitle)

	tags, err := c.TagCounts(SearchOptions{Like: "1"})
	require.NoError(t, err)
	assert.Empty(t, tags)
}

// bigPair is 700 games and 700 assets that all carry the same two tags, and the
// listings around them that make those tags uncommon.
func bigPair(t *testing.T) (*Cache, []models.Asset) {
	t.Helper()
	var n int
	var assets []models.Asset
	for i := 0; i < 700; i++ {
		assets = append(assets, likeAsset(&n, models.KindGames, "a", "b"))
		assets = append(assets, likeAsset(&n, models.KindAssets, "a", "b"))
	}
	for i := 0; i < 1500; i++ {
		assets = append(assets, likeAsset(&n, models.KindAssets, "filler"))
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	c.cur.hasKind, c.cur.hasGames = true, true
	return c, assets
}

func TestTheListHoldsTheBestOfEachCatalogSoNeitherTabIsEmpty(t *testing.T) {
	c, _ := bigPair(t)
	// Listing 1 is a game. 699 other games and 700 assets are all as close as can
	// be, so a list capped at 500 across both would be games alone.
	l := listFor(t, c, "1")
	assert.Len(t, l.pos, 2*similarCap)

	all, err := c.Find(SearchOptions{Like: "1", Page: 1, WantCatalogs: true})
	require.NoError(t, err)
	assert.EqualValues(t, 2*similarCap, all.Total)
	require.NotNil(t, all.Catalogs)
	assert.Equal(t, Catalogs{Assets: similarCap, Games: similarCap}, *all.Catalogs)
	assert.Equal(t, all.Total, all.Catalogs.All())

	for _, kind := range []string{models.KindGames, models.KindAssets} {
		got, err := c.Find(SearchOptions{Like: "1", Kind: kind, Page: 1, WantCatalogs: true})
		require.NoError(t, err, kind)
		assert.EqualValues(t, similarCap, got.Total, kind)
		assert.Equal(t, Catalogs{Assets: similarCap, Games: similarCap}, *got.Catalogs, "the tabs describe the same list from either tab: "+kind)
		for _, a := range got.Assets {
			assert.Equal(t, kind, a.KindOrAsset())
		}
	}
	tab, err := c.Find(SearchOptions{Like: "1", Kind: models.KindAssets, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, "2", tab.Assets[0].GameId, "the first of the list, in popularity order for equal scores")
}

func TestLoadMoreWalksTheListWithoutRepeats(t *testing.T) {
	c, _ := bigPair(t)
	var seen []string
	for page := int64(1); ; page++ {
		got, err := c.Find(SearchOptions{Like: "1", Kind: models.KindGames, Page: page})
		require.NoError(t, err)
		if len(got.Assets) == 0 {
			break
		}
		seen = append(seen, ids(got)...)
	}
	assert.Len(t, seen, similarCap)
	sorted := slices.Clone(seen)
	slices.Sort(sorted)
	assert.Len(t, slices.Compact(sorted), similarCap, "no listing twice")
	assert.NotContains(t, seen, "1")
}

func TestEverySortAndAddedFilterAgreesWithTheReference(t *testing.T) {
	c, assets := gamesCache(t, 77, 2500)
	var sources []string
	for i := range assets {
		if l := referenceSimilar(c.cur.allAssets(), c.cur.posOf(assets[i].GameId)); len(l.pos) >= 80 && len(sources) < 6 {
			sources = append(sources, assets[i].GameId)
		}
	}
	require.GreaterOrEqual(t, len(sources), 3)
	sorts := []string{"", models.SortSimilar, models.SortPopular, models.SortTitle, models.SortPrice, models.SortRecent, models.SortNew, models.SortRelevance}
	kinds := []string{"", models.KindAssets, models.KindGames}
	checked := 0
	for _, src := range sources {
		for _, sortKey := range sorts {
			for _, kind := range kinds {
				if sortKey == models.SortRecent && kind == models.KindGames {
					// Games carry no recency rank, so Find answers it as popular.
					continue
				}
				for _, extra := range []SearchOptions{
					{},
					{Tags: []string{"tag-00"}},
					{ExcludeTags: []string{"tag-01"}},
					{Price: models.PricingFree},
					{Query: "pixel"},
					{Query: "sword castle"},
					{Query: "pixel", Tags: []string{"tag-02"}},
				} {
					opts := extra
					opts.Like, opts.Sort, opts.Kind, opts.Page, opts.WantCatalogs = src, sortKey, kind, 1, true
					got, err := c.Find(opts)
					require.NoError(t, err)
					want, err := c.referenceSearch(opts)
					require.NoError(t, err)
					desc := fmt.Sprintf("%+v", opts)
					assert.Equal(t, ids(want), ids(got), desc)
					assert.Equal(t, want.Total, got.Total, desc)
					if got.Total > 0 {
						require.NotNil(t, got.Catalogs, desc)
						assert.Equal(t, catalogOracle(t, c, opts, got.AnyWordFallback), *got.Catalogs, desc)
						checked++
					}
					if t.Failed() {
						t.FailNow()
					}
				}
			}
		}
	}
	assert.Greater(t, checked, 300)
}

func TestWordsFilterTheSameListAndKeepItsOrder(t *testing.T) {
	c, assets := gamesCache(t, 78, 2500)
	src := ""
	for i := range assets {
		if len(referenceSimilar(c.cur.allAssets(), c.cur.posOf(assets[i].GameId)).pos) >= 150 {
			src = assets[i].GameId
			break
		}
	}
	require.NotEmpty(t, src)
	in := map[string]bool{}
	for _, id := range positionsOf(c, listFor(t, c, src)) {
		in[id] = true
	}
	plain, err := c.Find(SearchOptions{Like: src, Page: 1, Limit: 500})
	require.NoError(t, err)
	order := map[string]int{}
	for i, a := range plain.Assets {
		order[a.GameId] = i
	}
	got, err := c.Find(SearchOptions{Like: src, Query: "pixel", Sort: models.SortSimilar, Page: 1})
	require.NoError(t, err)
	require.NotEmpty(t, got.Assets)
	prev := -1
	for _, a := range got.Assets {
		assert.True(t, in[a.GameId], "%s is not in the list", a.GameId)
		assert.Greater(t, order[a.GameId], prev, "the likeness order holds among the matches")
		prev = order[a.GameId]
	}
	assert.Less(t, got.Total, int64(len(in)))
}

func TestOnePassBuildsAListAndConcurrentRequestsShareIt(t *testing.T) {
	c, _ := bigPair(t)
	before := c.cur.sims.misses.Load()
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.Find(SearchOptions{Like: "1", Page: 1, WantCatalogs: true})
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	assert.EqualValues(t, 1, c.cur.sims.misses.Load()-before, "one build for forty requests")
}

func TestManyDifferentSourcesStayWithinTheCacheBound(t *testing.T) {
	c, assets := gamesCache(t, 79, 2500)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i := range assets {
		wg.Add(1)
		sem <- struct{}{}
		go func(id string) {
			defer wg.Done()
			defer func() { <-sem }()
			_, err := c.Find(SearchOptions{Like: id, Page: 1, WantCatalogs: true})
			assert.NoError(t, err)
		}(assets[i].GameId)
	}
	wg.Wait()
	assert.LessOrEqual(t, c.cur.sims.len(), simCacheSize)
	assert.Equal(t, simCacheSize, c.cur.sims.len(), "the bound is reached and held")
	assert.LessOrEqual(t, c.cur.hits.len(), hitCacheSize)
}

func TestABuildThatCannotGetASlotIsBusyNotStuck(t *testing.T) {
	c, _ := bigPair(t)
	c.simSlots = newSearchSlots(1, 20*time.Millisecond)
	release, err := c.simSlots.acquire(context.Background())
	require.NoError(t, err)
	defer release()

	_, err = c.Find(SearchOptions{Like: "1", Page: 1})
	assert.ErrorIs(t, err, ErrBusy)
	_, err = c.TagCounts(SearchOptions{Like: "1"})
	assert.ErrorIs(t, err, ErrBusy)

	_, err = c.Find(SearchOptions{Page: 1, Tags: []string{"a"}})
	assert.NoError(t, err, "everything that is not a similarity list is untouched")
}

func TestASortOfLikenessWithoutASourceIsTheOrdinaryDefault(t *testing.T) {
	assert.Equal(t, models.SortPopular, SearchOptions{Sort: models.SortSimilar}.resolvedSort())
	assert.Equal(t, models.SortRelevance, SearchOptions{Sort: models.SortSimilar, Query: "x"}.resolvedSort())
	assert.Equal(t, models.SortSimilar, SearchOptions{Like: "1"}.resolvedSort())
	assert.Equal(t, models.SortSimilar, SearchOptions{Like: "1", Query: "x"}.resolvedSort())
	assert.Equal(t, models.SortRelevance, SearchOptions{Like: "1", Query: "x", Sort: models.SortRelevance}.resolvedSort())
	assert.Equal(t, models.SortSimilar, SearchOptions{Like: "1", Sort: models.SortRelevance}.resolvedSort(), "no query, no relevance: the likeness leads")
}
