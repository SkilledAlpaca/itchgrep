package cache

import (
	"math/rand"
	"slices"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// datedAssets is detailAssets with a day on about half the listings, from its own
// random stream so the rest of the data is what detailAssets gives. Days repeat
// often, so ties are the common case.
func datedAssets(seed int64, n int) []models.Asset {
	assets := detailAssets(seed, n)
	rng := rand.New(rand.NewSource(seed + 99))
	for i := range assets {
		if rng.Intn(2) == 0 {
			assets[i].Dated = 19000 + rng.Intn(60)
		}
	}
	return assets
}

// feedKeyOf is the date a scoped feed gives a listing, written out plainly as
// minutes since 1970: for a game asset always the minute it was first seen, for
// any other listing the end of its Dated day, else 0 for none.
func feedKeyOf(a models.Asset) int64 {
	if a.IsAsset() {
		if a.FirstSeen.Unix() > 0 {
			return a.FirstSeen.Unix() / 60
		}
		return 0
	}
	if a.Dated > 0 {
		return int64(a.Dated)*1440 + 1439
	}
	return 0
}

func TestDatedListingsOfADayOrderAmongSameDayAssetsByTheEndOfTheDay(t *testing.T) {
	const day = 20000
	at := func(h, m int) time.Time { return time.Unix(int64(day)*86400+int64(h*3600+m*60), 0).UTC() }
	assets := []models.Asset{
		{GameId: "asset-late", Title: "Asset late", Link: "https://x.itch.io/1", FirstSeen: at(22, 30)},
		{GameId: "tool", Title: "Tool", Kind: "tools", Link: "https://x.itch.io/2", Dated: day, FirstSeen: at(1, 0)},
		{GameId: "asset-early", Title: "Asset early", Link: "https://x.itch.io/3", FirstSeen: at(5, 0), Dated: day + 3},
		{GameId: "game", Title: "Game", Kind: models.KindGames, Link: "https://x.itch.io/4", Dated: day - 1},
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	got, err := c.Find(SearchOptions{Sort: models.SortDated, Page: 1, Limit: 10, NoFacets: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"tool", "asset-late", "asset-early", "game"}, ids(got),
		"a dated listing is the end of its day, after any asset first seen that day, and an asset ignores its Dated")
}

func TestDatedSortIsOnlyDatedListingsNewestFirstWithStableTies(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, datedAssets(61, 3000))
	pos := map[string]int{}
	var dated []models.Asset
	for i, a := range c.cur.allAssets() {
		pos[a.GameId] = i
		if feedKeyOf(a) > 0 {
			dated = append(dated, a)
		}
	}
	require.Greater(t, len(dated), 500)
	slices.SortFunc(dated, func(a, b models.Asset) int {
		if ka, kb := feedKeyOf(a), feedKeyOf(b); ka != kb {
			return int(kb - ka)
		}
		return pos[a.GameId] - pos[b.GameId]
	})
	want := idsOf(dated)

	got, err := c.Find(SearchOptions{Sort: models.SortDated, Page: 1, Limit: 3000, NoFacets: true})
	require.NoError(t, err)
	assert.Equal(t, want, ids(got))
	assert.EqualValues(t, len(want), got.Total)
	for _, a := range got.Assets {
		assert.NotZero(t, feedKeyOf(a))
		if !a.IsAsset() {
			assert.NotZero(t, a.Dated, "only game assets are dated by when they were first seen")
		}
	}

	again, err := c.Find(SearchOptions{Sort: models.SortDated, Page: 1, Limit: 3000, NoFacets: true})
	require.NoError(t, err)
	assert.Equal(t, ids(got), ids(again))
	page2, err := c.Find(SearchOptions{Sort: models.SortDated, Page: 2, NoFacets: true})
	require.NoError(t, err)
	assert.Equal(t, want[36:72], ids(page2))
}

func TestDatedSortCombinesWithEveryFilterAndTheTextPath(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, datedAssets(62, 3000))
	pos := map[string]int{}
	for i, a := range c.cur.allAssets() {
		pos[a.GameId] = i
	}
	for _, opts := range []SearchOptions{
		{},
		{Kind: models.KindGames},
		{Kind: "tools"},
		{Details: models.DetailFilter{Platform: "windows"}},
		{Tags: []string{"tag-00"}},
		{Price: models.PricingFree},
		{Query: "pixel"},
		{Query: "sword", Details: models.DetailFilter{Engine: "godot"}},
		{Query: "tile", Kind: models.KindAssets},
	} {
		base := opts
		base.Page, base.NoFacets, base.Sort = 1, true, models.SortPopular
		var dated []models.Asset
		for seen := int64(0); ; base.Page++ {
			res, err := c.Find(base)
			require.NoError(t, err)
			for _, a := range res.Assets {
				if feedKeyOf(a) > 0 {
					dated = append(dated, a)
				}
			}
			seen += int64(len(res.Assets))
			if len(res.Assets) == 0 || seen >= res.Total {
				break
			}
		}
		slices.SortFunc(dated, func(a, b models.Asset) int {
			if ka, kb := feedKeyOf(a), feedKeyOf(b); ka != kb {
				return int(kb - ka)
			}
			return pos[a.GameId] - pos[b.GameId]
		})
		opts.Sort, opts.Page, opts.Limit, opts.NoFacets = models.SortDated, 1, 3000, true
		got, err := c.Find(opts)
		require.NoError(t, err)
		assert.Equal(t, idsOf(dated), ids(got), "%+v", opts)
		assert.EqualValues(t, len(dated), got.Total, "%+v", opts)
	}
}

func TestDatedSortOnADatasetWithNoDatesHoldsOnlyTheFirstSeenGameAssetsAndTheDefaultsAreUnchanged(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, detailAssets(63, 800))
	want := 0
	for _, a := range c.cur.allAssets() {
		require.Zero(t, a.Dated)
		if feedKeyOf(a) > 0 {
			want++
		}
	}
	got, err := c.Find(SearchOptions{Sort: models.SortDated, Page: 1, Limit: 800, NoFacets: true})
	require.NoError(t, err)
	assert.EqualValues(t, want, got.Total)
	for _, a := range got.Assets {
		assert.True(t, a.IsAsset(), "a game or another category has no date to fall back on")
	}
	assert.False(t, c.Dataset().HasDated, "no listing has a date of its own")

	plain, err := c.Find(SearchOptions{Page: 1, NoFacets: true})
	require.NoError(t, err)
	assert.EqualValues(t, 800, plain.Total)
}

func TestTheDateDoesNotChangeTheOtherOrderings(t *testing.T) {
	with := datedAssets(64, 1500)
	without := slices.Clone(with)
	for i := range without {
		without[i].Dated = 0
	}
	a := newLoadedCacheFromAssets(t, 36, with)
	b := newLoadedCacheFromAssets(t, 36, without)
	for _, sort := range []string{models.SortPopular, models.SortRecent, models.SortNew, models.SortTitle, models.SortGems} {
		x, err := a.Find(SearchOptions{Sort: sort, Page: 1, NoFacets: true})
		require.NoError(t, err)
		y, err := b.Find(SearchOptions{Sort: sort, Page: 1, NoFacets: true})
		require.NoError(t, err)
		assert.Equal(t, ids(y), ids(x), sort)
	}
}
