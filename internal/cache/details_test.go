package cache

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// detailAssets is parityAssets with kinds and page details added, deterministic
// for a seed: about a third of the listings carry details, a sixth of them are
// games and a tenth are in the more categories.
func detailAssets(seed int64, n int) []models.Asset {
	assets := parityAssets(seed, n, true)
	rng := rand.New(rand.NewSource(seed + 1))
	engines := []string{"Godot", "Unity", "Unreal Engine", "GameMaker", "RPG Maker", "Ren'Py", "Twine"}
	licenses := []string{"CC0", "CC BY", "MIT", "Commercial use"}
	for i := range assets {
		a := &assets[i]
		switch r := rng.Intn(20); {
		case r < 3:
			a.Kind = models.KindGames
		case r < 5:
			a.Kind = models.MoreKinds[rng.Intn(len(models.MoreKinds))]
		}
		if rng.Intn(3) != 0 {
			continue
		}
		a.Ratings = 1 + rng.Intn(120)
		a.Score = 10 + rng.Intn(41)
		for _, p := range models.Platforms {
			if rng.Intn(3) == 0 {
				a.Platforms = append(a.Platforms, p.Slug)
			}
		}
		for k := rng.Intn(3); k > 0; k-- {
			e := engines[rng.Intn(len(engines))]
			if !slices.Contains(a.Engines, e) {
				a.Engines = append(a.Engines, e)
			}
		}
		if rng.Intn(2) == 0 {
			a.Licenses = []string{licenses[rng.Intn(len(licenses))]}
		}
		if rng.Intn(2) == 0 {
			a.Session = models.Sessions[rng.Intn(len(models.Sessions))].Slug
		}
		for _, in := range models.Inputs {
			if rng.Intn(4) == 0 {
				a.Inputs = append(a.Inputs, in.Slug)
			}
		}
		for k := rng.Intn(3); k > 0; k-- {
			l := models.Languages[rng.Intn(8)].Slug
			if !slices.Contains(a.Languages, l) {
				a.Languages = append(a.Languages, l)
			}
		}
		for _, ac := range models.Access {
			if rng.Intn(6) == 0 {
				a.Access = append(a.Access, ac.Slug)
			}
		}
	}
	return assets
}

// matchesDetails is the filter written out plainly over a listing, the reference
// the engine and the text path are held to.
func matchesDetails(a models.Asset, d models.DetailFilter) bool {
	has := func(list []string, slug string) bool { return slug == "" || slices.Contains(list, slug) }
	named := func(list []string, slug string) bool {
		if slug == "" {
			return true
		}
		for _, n := range list {
			if models.DetailSlug(n) == slug {
				return true
			}
		}
		return false
	}
	return has(a.Platforms, d.Platform) && named(a.Engines, d.Engine) && named(a.Licenses, d.License) &&
		(d.Session == "" || a.Session == d.Session) && has(a.Inputs, d.Input) && has(a.Languages, d.Language) && has(a.Access, d.Access)
}

func idsOf(assets []models.Asset) []string {
	out := make([]string, len(assets))
	for i, a := range assets {
		out[i] = a.GameId
	}
	return out
}

var detailFilters = []models.DetailFilter{
	{Platform: "windows"},
	{Platform: "web", Input: "keyboard"},
	{Engine: "godot"},
	{Engine: "unreal-engine"},
	{Engine: "renpy", Session: "hour"},
	{License: "cc0"},
	{License: "commercial-use", Platform: "linux"},
	{Session: "minutes"},
	{Input: "gamepad"},
	{Language: "en"},
	{Language: "es", Access: "subtitles"},
	{Access: "remap"},
	{Engine: "no-such-engine"},
	{Language: "zh"},
}

func TestEngineDetailFiltersMatchAPlainReference(t *testing.T) {
	assets := detailAssets(31, 3000)
	c := newLoadedCacheFromAssets(t, 36, assets)
	ordered := c.cur.allAssets()
	for _, d := range detailFilters {
		want := []string{}
		for _, a := range ordered {
			if matchesDetails(a, d) {
				want = append(want, a.GameId)
			}
		}
		got, err := c.Find(SearchOptions{Details: d, Page: 1, NoFacets: true})
		require.NoError(t, err)
		assert.EqualValues(t, len(want), got.Total, "%+v", d)
		assert.Equal(t, want[:min(36, len(want))], ids(got), "%+v", d)
		if len(want) > 36 {
			p2, err := c.Find(SearchOptions{Details: d, Page: 2, NoFacets: true})
			require.NoError(t, err)
			assert.Equal(t, want[36:min(72, len(want))], ids(p2), "page 2 of %+v", d)
		}
	}
}

func TestEngineAndLicenseFiltersMatchEveryNameOfASlug(t *testing.T) {
	assets := detailAssets(35, 3000)
	for i := range assets {
		if i%2 == 1 {
			for j, e := range assets[i].Engines {
				if e == "Ren'Py" {
					assets[i].Engines[j] = "RenPy"
				}
			}
			for j, l := range assets[i].Licenses {
				if l == "CC0" {
					assets[i].Licenses[j] = "cc0"
				}
			}
		}
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	for _, d := range []models.DetailFilter{{Engine: "renpy"}, {License: "cc0"}, {Engine: "renpy", License: "cc0"}} {
		want := []string{}
		for _, a := range c.cur.allAssets() {
			if matchesDetails(a, d) {
				want = append(want, a.GameId)
			}
		}
		require.NotEmpty(t, want, "%+v", d)
		got, err := c.Find(SearchOptions{Details: d, Page: 1, Limit: 3000, NoFacets: true})
		require.NoError(t, err)
		assert.EqualValues(t, len(want), got.Total, "%+v", d)
		assert.Equal(t, want, ids(got), "%+v", d)
	}
}

func TestDetailFiltersCombineWithKindTagPriceAndSort(t *testing.T) {
	assets := detailAssets(32, 3000)
	c := newLoadedCacheFromAssets(t, 36, assets)
	c.cur.hasKind, c.cur.hasGames = true, true
	d := models.DetailFilter{Platform: "windows"}
	for _, kind := range append([]string{""}, models.KindAssets, models.KindGames, models.KindTools, models.KindMods) {
		for _, price := range []string{"", models.PricingFree} {
			opts := SearchOptions{Details: d, Kind: kind, Price: price, Tags: []string{"tag-00"}, Page: 1, Limit: 3000, NoFacets: true}
			want := []string{}
			for _, a := range c.cur.allAssets() {
				if !matchesDetails(a, d) || !slices.Contains(a.Tags, "tag-00") {
					continue
				}
				if kind != "" && a.KindOrAsset() != kind {
					continue
				}
				if price == models.PricingFree && !a.Free() {
					continue
				}
				want = append(want, a.GameId)
			}
			got, err := c.Find(opts)
			require.NoError(t, err)
			assert.Equal(t, want, ids(got), "%+v", opts)
		}
	}
	got, err := c.Find(SearchOptions{Details: d, Sort: models.SortTitle, Page: 1, NoFacets: true})
	require.NoError(t, err)
	for _, a := range got.Assets {
		assert.True(t, matchesDetails(a, d))
	}
}

func TestTextSearchAppliesDetailFiltersToItsMatches(t *testing.T) {
	assets := detailAssets(33, 3000)
	c := newLoadedCacheFromAssets(t, 36, assets)
	for _, q := range []string{"pixel", "sword", "icons"} {
		base, err := c.referenceSearch(SearchOptions{Query: q, Sort: models.SortPopular, Page: 1, Limit: 3000, NoFacets: true})
		require.NoError(t, err)
		for _, d := range detailFilters {
			want := []string{}
			for _, a := range base.Assets {
				if matchesDetails(a, d) {
					want = append(want, a.GameId)
				}
			}
			got, err := c.Find(SearchOptions{Query: q, Details: d, Sort: models.SortPopular, Page: 1, Limit: 3000, NoFacets: true})
			require.NoError(t, err)
			assert.Equal(t, want, ids(got), "%q %+v", q, d)
			assert.EqualValues(t, len(want), got.Total, "%q %+v: the total counts only what the filter keeps", q, d)
		}
	}
}

func TestAnEngineOrLicenseNothingHasAnswersAtOnceWithNoTextSearch(t *testing.T) {
	assets := detailAssets(34, 3000)
	c := newLoadedCacheFromAssets(t, 37, assets)
	c.cur.hasKind, c.cur.hasGames = true, true
	for _, d := range []models.DetailFilter{{Engine: "no-such-engine"}, {License: "no-such-license"}, {Engine: "unity", License: "no-such-license"}} {
		for _, q := range []string{"pixel", "pixel sword", ""} {
			before := indexSearches.Load()
			got, err := c.Find(SearchOptions{Query: q, Details: d, Page: 1, WantCatalogs: true})
			require.NoError(t, err)
			assert.EqualValues(t, 0, got.Total, "%q %+v", q, d)
			assert.Empty(t, got.Assets, "%q %+v", q, d)
			assert.Equal(t, before, indexSearches.Load(), "%q %+v: no text search is run", q, d)
			if got.Catalogs != nil {
				assert.EqualValues(t, 0, got.Catalogs.All(), "%q %+v: every tab counts none", q, d)
			}
		}
	}
	got, err := c.Find(SearchOptions{Query: "pixel", Details: models.DetailFilter{Engine: "unity"}, Page: 1, WantCatalogs: true})
	require.NoError(t, err)
	assert.Positive(t, got.Total, "a known engine still searches")
}

func TestDetailFiltersChangeTheSidebarAndTabCountsToo(t *testing.T) {
	assets := detailAssets(34, 3000)
	c := newLoadedCacheFromAssets(t, 36, assets)
	c.cur.hasKind, c.cur.hasGames = true, true
	d := models.DetailFilter{Engine: "unity"}
	for _, q := range []string{"", "pixel"} {
		got, err := c.Find(SearchOptions{Query: q, Details: d, Page: 1, WantCatalogs: true})
		require.NoError(t, err)
		require.NotNil(t, got.Catalogs, q)
		var want [models.NumKinds]int64
		for _, a := range c.cur.allAssets() {
			if matchesDetails(a, d) && (q == "" || containsWord(a, q)) {
				want[models.KindIndex(a.KindOrAsset())]++
			}
		}
		for i := 0; i < models.NumKinds; i++ {
			assert.Equal(t, want[i], got.Catalogs.For(models.KindAt(i)), "%q kind %s", q, models.KindAt(i))
		}
		assert.Equal(t, got.Total, got.Catalogs.All())
	}
}

func containsWord(a models.Asset, w string) bool {
	return slices.Contains(titleWords(a.Title), w)
}

func titleWords(title string) []string {
	var out []string
	for _, f := range splitLower(title) {
		out = append(out, f)
	}
	return out
}

func splitLower(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ' ' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func TestHiddenGemsSortIsTheFilterBestFirst(t *testing.T) {
	assets := detailAssets(35, 3000)
	c := newLoadedCacheFromAssets(t, 36, assets)
	var gems []models.Asset
	for _, a := range c.cur.allAssets() {
		if models.IsGem(a.Score, a.Ratings) {
			gems = append(gems, a)
		}
	}
	require.Greater(t, len(gems), 20)
	pos := map[string]int{}
	for i, a := range c.cur.allAssets() {
		pos[a.GameId] = i
	}
	slices.SortFunc(gems, func(a, b models.Asset) int {
		if wa, wb := models.GemWeight(a.Score, a.Ratings), models.GemWeight(b.Score, b.Ratings); wa != wb {
			return wb - wa
		}
		return pos[a.GameId] - pos[b.GameId]
	})
	want := idsOf(gems)

	got, err := c.Find(SearchOptions{Sort: models.SortGems, Page: 1, Limit: 3000, NoFacets: true})
	require.NoError(t, err)
	assert.Equal(t, want, ids(got), "the engine's order")
	assert.EqualValues(t, len(want), got.Total)

	again, err := c.Find(SearchOptions{Sort: models.SortGems, Page: 1, Limit: 3000, NoFacets: true})
	require.NoError(t, err)
	assert.Equal(t, ids(got), ids(again), "stable between requests")

	page2, err := c.Find(SearchOptions{Sort: models.SortGems, Page: 2, NoFacets: true})
	require.NoError(t, err)
	assert.Equal(t, want[36:min(72, len(want))], ids(page2))
}

func TestHiddenGemsSortWorksWithTextAndOtherFilters(t *testing.T) {
	assets := detailAssets(36, 3000)
	c := newLoadedCacheFromAssets(t, 36, assets)
	pos := map[string]int{}
	for i, a := range c.cur.allAssets() {
		pos[a.GameId] = i
	}
	for _, opts := range []SearchOptions{
		{Query: "pixel"},
		{Query: "sword", Details: models.DetailFilter{Platform: "windows"}},
		{Tags: []string{"tag-00"}, Kind: models.KindAssets},
		{Query: "tile", Price: models.PricingFree},
	} {
		base := opts
		base.Page, base.Limit, base.NoFacets = 1, 3000, true
		base.Sort = models.SortPopular
		all, err := c.Find(base)
		require.NoError(t, err)
		var gems []models.Asset
		for _, a := range all.Assets {
			if models.IsGem(a.Score, a.Ratings) {
				gems = append(gems, a)
			}
		}
		slices.SortFunc(gems, func(a, b models.Asset) int {
			if wa, wb := models.GemWeight(a.Score, a.Ratings), models.GemWeight(b.Score, b.Ratings); wa != wb {
				return wb - wa
			}
			return pos[a.GameId] - pos[b.GameId]
		})
		opts.Sort, opts.Page, opts.Limit, opts.NoFacets = models.SortGems, 1, 3000, true
		got, err := c.Find(opts)
		require.NoError(t, err)
		assert.Equal(t, idsOf(gems), ids(got), "%+v", opts)
		assert.EqualValues(t, len(gems), got.Total, "%+v", opts)
	}
}

func TestHiddenGemsFallBackWhenTheDataHasTooFewScores(t *testing.T) {
	assets := parityAssets(37, 400, true)
	c := newLoadedCacheFromAssets(t, 36, assets)
	assert.False(t, c.cur.info().HasGems())
	got, err := c.Find(SearchOptions{Sort: models.SortGems, Page: 1})
	require.NoError(t, err)
	want, err := c.Find(SearchOptions{Page: 1})
	require.NoError(t, err)
	assert.Equal(t, ids(want), ids(got), "a link to a sort the data cannot support shows the default")

	rich := detailAssets(38, 3000)
	c = newLoadedCacheFromAssets(t, 36, rich)
	assert.True(t, c.cur.info().HasGems())
	assert.NotNil(t, c.cur.info().Details)
}

func TestDatasetWithoutDetailsHasNoDetailInfoAndIgnoresTheFilters(t *testing.T) {
	assets := parityAssets(39, 500, true)
	c := newLoadedCacheFromAssets(t, 36, assets)
	assert.Nil(t, c.cur.info().Details)
	got, err := c.Find(SearchOptions{Details: models.DetailFilter{Platform: "windows"}, Page: 1})
	require.NoError(t, err)
	assert.EqualValues(t, 0, got.Total, "a listing without details is left out when a filter is chosen")
}

func TestDetailInfoListsOnlyWhatTheDataHolds(t *testing.T) {
	assets := detailAssets(40, 2000)
	c := newLoadedCacheFromAssets(t, 36, assets)
	info := c.cur.info().Details
	require.NotNil(t, info)
	slugs := func(opts []DetailOption) []string {
		var out []string
		for _, o := range opts {
			out = append(out, o.Slug)
			assert.NotEmpty(t, o.Name)
			assert.Greater(t, o.Count, int64(0))
		}
		return out
	}
	assert.Contains(t, slugs(info.Platforms), "windows")
	assert.Contains(t, slugs(info.Engines), "godot")
	assert.Contains(t, slugs(info.Licenses), "cc0")
	assert.Contains(t, slugs(info.Languages), "en")
	assert.NotContains(t, slugs(info.Languages), "zh", "a language no listing has is not offered")
	assert.LessOrEqual(t, len(info.Engines), models.MaxServedEngines)
	assert.LessOrEqual(t, len(info.Languages), maxLanguageOptions)
	var windows int64
	for _, a := range c.cur.allAssets() {
		if slices.Contains(a.Platforms, "windows") {
			windows++
		}
	}
	for _, o := range info.Platforms {
		if o.Slug == "windows" {
			assert.Equal(t, windows, o.Count)
		}
	}
}

func TestEveryKindHasItsOwnTabCountAndFilter(t *testing.T) {
	assets := detailAssets(41, 3000)
	c := newLoadedCacheFromAssets(t, 36, assets)
	c.cur.hasKind, c.cur.hasGames = true, true
	for _, kind := range models.MoreKinds {
		var want []string
		for _, a := range c.cur.allAssets() {
			if a.Kind == kind {
				want = append(want, a.GameId)
			}
		}
		require.NotEmpty(t, want, kind)
		got, err := c.Find(SearchOptions{Kind: kind, Page: 1, Limit: 3000, NoFacets: true, WantCatalogs: true})
		require.NoError(t, err)
		assert.Equal(t, want, ids(got), kind)
		assert.EqualValues(t, len(want), got.Total, kind)
		require.NotNil(t, got.Catalogs)
		assert.EqualValues(t, len(want), got.Catalogs.For(kind))

		text, err := c.Find(SearchOptions{Query: "pixel", Kind: kind, Page: 1, Limit: 3000, NoFacets: true, WantCatalogs: true})
		require.NoError(t, err)
		for _, a := range text.Assets {
			assert.Equal(t, kind, a.Kind)
		}
		require.NotNil(t, text.Catalogs)
		assert.EqualValues(t, text.Total, text.Catalogs.For(kind))
	}
	all, err := c.Find(SearchOptions{Page: 1, WantCatalogs: true, NoFacets: true})
	require.NoError(t, err)
	assert.EqualValues(t, len(assets), all.Total, "All covers every category")
	assert.EqualValues(t, len(assets), all.Catalogs.All())
	sum := int64(0)
	for i := 0; i < models.NumKinds; i++ {
		sum += all.Catalogs.For(models.KindAt(i))
	}
	assert.Equal(t, all.Catalogs.All(), sum)
}

func TestTheMoreKindsAreOfferedOnlyWhenTheDataHasThem(t *testing.T) {
	plain := parityAssets(42, 400, true)
	c := newLoadedCacheFromAssets(t, 36, plain)
	assert.Empty(t, c.cur.info().MoreKinds)
	rich := detailAssets(43, 800)
	c = newLoadedCacheFromAssets(t, 36, rich)
	assert.ElementsMatch(t, models.MoreKinds, c.cur.info().MoreKinds)
	only := parityAssets(44, 200, true)
	for i := range only {
		only[i].Kind = models.KindBooks
	}
	c = newLoadedCacheFromAssets(t, 36, only)
	assert.Equal(t, []string{models.KindBooks}, c.cur.info().MoreKinds)
}

func TestManyDifferentFiltersDoNotGrowTheHitCacheWithoutBound(t *testing.T) {
	assets := detailAssets(45, 1500)
	c := newLoadedCacheFromAssets(t, 36, assets)
	rng := rand.New(rand.NewSource(5))
	for i := 0; i < 3*hitCacheSize; i++ {
		d := models.DetailFilter{Platform: models.Platforms[rng.Intn(6)].Slug, Engine: fmt.Sprint("e", i), Session: models.Sessions[rng.Intn(6)].Slug}
		_, err := c.Find(SearchOptions{Details: d, Page: 1})
		require.NoError(t, err)
		_, err = c.Find(SearchOptions{Query: "pixel", Details: d, Page: 1})
		require.NoError(t, err)
	}
	assert.LessOrEqual(t, c.cur.hits.len(), hitCacheSize)
}

func TestDetailFiltersAreInTheCacheKeys(t *testing.T) {
	a := SearchOptions{Query: "x", Page: 1}
	b := a
	b.Details = models.DetailFilter{Platform: "linux"}
	assert.NotEqual(t, hitKey(a), hitKey(b))
	assert.NotEqual(t, engineKey(a, 0, 36), engineKey(b, 0, 36))
	c := a
	c.Details = models.DetailFilter{Engine: "linux"}
	assert.NotEqual(t, hitKey(b), hitKey(c), "the same word in two filters is two keys")
}
