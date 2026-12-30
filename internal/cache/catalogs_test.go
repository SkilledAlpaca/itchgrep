package cache

import (
	"fmt"
	"math/rand"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withGames makes about a third of the assets games, as the catalogs are mixed
// in the real index.
func withGames(assets []models.Asset, seed int64) []models.Asset {
	rng := rand.New(rand.NewSource(seed))
	for i := range assets {
		if rng.Intn(3) == 0 {
			assets[i].Kind = models.KindGames
		}
	}
	return assets
}

func gamesCache(t *testing.T, seed int64, n int) (*Cache, []models.Asset) {
	t.Helper()
	assets := withGames(parityAssets(seed, n, true), seed)
	c := newLoadedCacheFromAssets(t, 36, assets)
	c.cur.hasKind, c.cur.hasGames = true, true
	return c, assets
}

// catalogOracle is what each tab should count: the plain index search of the
// same request restricted to that catalog, in the word mode the shown results
// came in.
func catalogOracle(t *testing.T, c *Cache, opts SearchOptions, anyWord bool) Catalogs {
	t.Helper()
	v, done := c.view()
	defer done()
	opts = v.degraded(opts)
	opts.Page, opts.Limit = 1, 0
	var like *simList
	if opts.Like != "" {
		idx, ok := v.src.Pos(opts.Like)
		if !ok {
			return Catalogs{}
		}
		like = referenceSimilar(v.allAssets(), idx)
	}
	count := func(kind string) int64 {
		o := opts
		o.Kind = kind
		return v.referenceQuery(o, like, 0, 0, false, anyWord).total
	}
	return Catalogs{Assets: count(models.KindAssets), Games: count(models.KindGames)}
}

func checkCatalogs(t *testing.T, c *Cache, opts SearchOptions, desc string) (answered bool) {
	t.Helper()
	opts.WantCatalogs = true
	opts.Page = 1
	got, err := c.Find(opts)
	require.NoError(t, err, desc)
	if got.Total == 0 {
		return false
	}
	require.NotNil(t, got.Catalogs, desc)
	want := catalogOracle(t, c, opts, got.AnyWordFallback)
	assert.Equal(t, want, *got.Catalogs, desc)
	assert.Equal(t, want.Assets+want.Games, got.Catalogs.All(), desc)
	switch opts.Kind {
	case models.KindAssets:
		assert.Equal(t, got.Total, got.Catalogs.Assets, "the selected tab is the heading: "+desc)
	case models.KindGames:
		assert.Equal(t, got.Total, got.Catalogs.Games, "the selected tab is the heading: "+desc)
	default:
		assert.Equal(t, got.Total, got.Catalogs.All(), "the selected tab is the heading: "+desc)
	}

	// The same request again, from the hit cache, says the same.
	again, err := c.Find(opts)
	require.NoError(t, err, desc)
	assert.Equal(t, got.Catalogs, again.Catalogs, desc)

	// A request that did not ask pays for nothing and gets nothing.
	opts.WantCatalogs = false
	plain, err := c.Find(opts)
	require.NoError(t, err, desc)
	assert.Nil(t, plain.Catalogs, desc)
	assert.Equal(t, got.Total, plain.Total, desc)
	return true
}

func TestCatalogCountsMatchThePlainIndexSearchOfEachCatalog(t *testing.T) {
	c, assets := gamesCache(t, 411, 3000)
	rng := rand.New(rand.NewSource(9))
	kinds := []string{"", models.KindAssets, models.KindGames}
	var plain, text, anyWord int
	for n := 0; n < 900; n++ {
		var opts SearchOptions
		if n%2 == 0 {
			opts = randomRequest(rng, assets)
		} else {
			opts = textRequest(rng, assets)
		}
		opts.Kind = kinds[rng.Intn(3)]
		opts.Limit, opts.Page = 0, 1
		desc := fmt.Sprintf("#%d %+v", n, opts)
		if !checkCatalogs(t, c, opts, desc) {
			continue
		}
		if opts.Query == "" {
			plain++
		} else {
			text++
			opts.WantCatalogs = true
			if r, _ := c.Find(opts); r.AnyWordFallback {
				anyWord++
			}
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	assert.Greater(t, plain, 100)
	assert.Greater(t, text, 100)
	assert.Greater(t, anyWord, 5, "the any-word fallback must be among what is compared")
}

func TestCatalogCountsOfTheNamedShapes(t *testing.T) {
	c, assets := gamesCache(t, 412, 2000)
	var games int64
	for _, a := range assets {
		if a.Kind == models.KindGames {
			games++
		}
	}
	first := assets[0].GameId
	cases := map[string]SearchOptions{
		"front page":    {},
		"kind only":     {Kind: models.KindGames},
		"assets only":   {Kind: models.KindAssets},
		"tag":           {Tags: []string{"tag-00"}},
		"hidden tag":    {ExcludeTags: []string{"tag-00"}, Kind: models.KindGames},
		"preset price":  {Price: models.PricingPaid},
		"under 5":       {Price: models.PricingUnder5, Kind: models.KindAssets},
		"custom range":  {MinPrice: "1", MaxPrice: "20", Currency: "EUR"},
		"author":        {Author: "Maker 7"},
		"similar":       {Like: first},
		"text":          {Query: "pixel"},
		"text games":    {Query: "pixel", Kind: models.KindGames},
		"text assets":   {Query: "sword", Kind: models.KindAssets},
		"text tag":      {Query: "tile", Tags: []string{"tag-01"}},
		"text price":    {Query: "icons", Price: models.PricingFree, Kind: models.KindGames},
		"any word":      {Query: "pixel qzxwv"},
		"any word game": {Query: "pixel qzxwv", Kind: models.KindGames},
		"phrase":        {Query: `"pixel sword"`},
		"similar text":  {Query: "robot", Like: first},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			checkCatalogs(t, c, opts, name)
		})
	}

	got, err := c.Find(SearchOptions{Page: 1, WantCatalogs: true})
	require.NoError(t, err)
	require.NotNil(t, got.Catalogs)
	assert.Equal(t, Catalogs{Assets: int64(len(assets)) - games, Games: games}, *got.Catalogs, "the front page is the index total of each")
}

func TestCatalogCountsAreFilledLazilyForAnEntryAnotherPageFilled(t *testing.T) {
	c, _ := gamesCache(t, 413, 2000)
	opts := SearchOptions{Query: "pixel", Kind: models.KindGames, Page: 2, NoFacets: true}
	first, err := c.Find(opts)
	require.NoError(t, err)
	assert.Nil(t, first.Catalogs)
	opts.Page, opts.NoFacets, opts.WantCatalogs = 1, false, true
	got, err := c.Find(opts)
	require.NoError(t, err)
	require.NotNil(t, got.Catalogs)
	assert.Equal(t, got.Total, got.Catalogs.Games)
	assert.Equal(t, catalogOracle(t, c, opts, false), *got.Catalogs)
}

func TestACatalogCountIsOneSearchSlotAndOneExtraSearch(t *testing.T) {
	c, _ := gamesCache(t, 414, 2000)
	c.SetSearchLimit(1, 50*1_000_000)
	opts := SearchOptions{Query: "pixel", Kind: models.KindAssets, Page: 1, WantCatalogs: true}
	got, err := c.Find(opts)
	require.NoError(t, err, "the count must not wait for a second slot")
	require.NotNil(t, got.Catalogs)
}

func TestNoTabCountsWithoutGames(t *testing.T) {
	assets := parityAssets(415, 800, true)
	c := newLoadedCacheFromAssets(t, 36, assets)
	c.cur.hasKind, c.cur.hasGames = true, false
	for _, q := range []string{"", "pixel"} {
		got, err := c.Find(SearchOptions{Query: q, Page: 1, WantCatalogs: true})
		require.NoError(t, err)
		assert.Nil(t, got.Catalogs, q)
	}
	c.cur.hasKind, c.cur.hasGames = false, true
	got, err := c.Find(SearchOptions{Page: 1, WantCatalogs: true})
	require.NoError(t, err)
	assert.Nil(t, got.Catalogs)
}

func TestCatalogCountsStayExactWhenTheIndexHasMatchesTheAssetListLacks(t *testing.T) {
	c, _ := gamesCache(t, 416, 2000)
	for n := 0; n < len(c.cur.docs.pos); n += 7 {
		c.cur.docs.pos[n] = -1
	}
	for _, kind := range []string{"", models.KindAssets, models.KindGames} {
		opts := SearchOptions{Query: "pixel", Kind: kind, Page: 1, WantCatalogs: true}
		got, err := c.Find(opts)
		require.NoError(t, err)
		require.NotNil(t, got.Catalogs)
		assert.Equal(t, catalogOracle(t, c, opts, false), *got.Catalogs, kind)
	}
}

func TestResultsAreTheSameWithAndWithoutTheCounts(t *testing.T) {
	c, assets := gamesCache(t, 417, 3000)
	rng := rand.New(rand.NewSource(3))
	for n := 0; n < 600; n++ {
		opts := textRequest(rng, assets)
		opts.Kind = []string{"", models.KindAssets, models.KindGames}[rng.Intn(3)]
		opts.Limit, opts.Page = 0, 1
		desc := fmt.Sprintf("#%d %+v", n, opts)
		plain, err := c.Find(opts)
		require.NoError(t, err, desc)
		opts.WantCatalogs = true
		// A different key in the hit cache for no reason but the test: clear it.
		c.cur.hits = newHitCache(hitCacheSize)
		counted, err := c.Find(opts)
		require.NoError(t, err, desc)
		assert.Equal(t, ids(plain), ids(counted), desc)
		assert.Equal(t, plain.Total, counted.Total, desc)
		assert.Equal(t, plain.AnyWordFallback, counted.AnyWordFallback, desc)
		assert.Equal(t, plain.Tags, counted.Tags, desc)
	}
}
