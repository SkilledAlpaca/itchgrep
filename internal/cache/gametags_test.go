package cache

import (
	"fmt"
	"slices"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	shapeGames   = 3000
	shapeTags    = 300
	shapeAssetsN = 400
)

// realShape is a dataset with the shape the real one has and a flat fixture
// hides: many games, each tag read for about the same few games however large
// itch.io's total for it is, and most games carrying one tag, plus a genre.
// Every game tag sits far under one percent of the games, which is where the
// sidebar's floor used to be.
func realShape() (assets []models.Asset, universe []models.Tag) {
	genres := []string{"Action", "Puzzle", "Platformer", "Role Playing", "Visual Novel", ""}
	used := map[int]int{}
	for i := 0; i < shapeGames; i++ {
		tag := i % shapeTags
		used[tag]++
		g := models.Asset{
			GameId: fmt.Sprintf("g%04d", i), Title: fmt.Sprintf("Game %04d", i), Author: "dev",
			Kind: models.KindGames, Genre: genres[i%len(genres)], InvPopularity: int64(i/36 + 1),
			Tags: []string{fmt.Sprintf("game-tag-%03d", tag)},
		}
		if i%2 == 0 {
			g.Price = "$3.00"
		}
		assets = append(assets, g)
	}
	for i := 0; i < shapeAssetsN; i++ {
		a := models.Asset{
			GameId: fmt.Sprintf("a%04d", i), Title: fmt.Sprintf("Pack %04d", i), Author: "ana",
			Tags: []string{fmt.Sprintf("asset-tag-%02d", i%20)}, InvPopularity: int64(i/36 + 1),
		}
		if i%2 == 0 {
			a.Tags = append(a.Tags, "2d")
		}
		assets = append(assets, a)
	}
	for i := 0; i < shapeTags; i++ {
		universe = append(universe, models.Tag{
			Slug: fmt.Sprintf("game-tag-%03d", i), Count: int64(500_000 - i*1000), Catalog: models.KindGames,
		})
	}
	for _, slug := range []string{"action", "puzzle", "platformer", "rpg", "visual-novel"} {
		universe = append(universe, models.Tag{Slug: slug, Count: 100_000, Catalog: models.KindGames})
	}
	universe = append(universe, models.Tag{Slug: "2d", Count: 400_000})
	return assets, universe
}

func (c *Cache) loadTagStats(universe []models.Tag) {
	c.cur.kindCatalog = kindHistograms(c.cur.allAssets())
	c.cur.gameTotals = gameTotalsOf(universe)
}

func realShapeCache(t *testing.T) *Cache {
	t.Helper()
	assets, universe := realShape()
	models.AddGenreTags(assets)
	c := newLoadedCacheFromAssets(t, 36, assets)
	c.cur.hasKind, c.cur.hasGames = true, true
	c.cur.tagUniverse = universe
	c.loadTagStats(universe)
	return c
}

func slugsOf(tags []models.Tag) []string {
	out := make([]string, len(tags))
	for i, tag := range tags {
		out[i] = tag.Slug
	}
	return out
}

func TestTheGamesTabOffersTagsEvenWhenEveryGameTagIsUnderOnePercent(t *testing.T) {
	c := realShapeCache(t)

	res, err := c.Find(SearchOptions{Kind: models.KindGames, Page: 1})
	require.NoError(t, err)
	assert.EqualValues(t, shapeGames, res.Total)
	assert.GreaterOrEqual(t, len(res.Tags), 100, "enough for the front page to draw its ten from")
}

func TestTheGamesTabRanksItsTagsByOurCountThenItchsTotalThenSlug(t *testing.T) {
	c := realShapeCache(t)

	res, err := c.Find(SearchOptions{Kind: models.KindGames, Page: 1})
	require.NoError(t, err)
	for i := 1; i < len(res.Tags); i++ {
		prev, cur := res.Tags[i-1], res.Tags[i]
		require.GreaterOrEqual(t, prev.Count, cur.Count, "highest count first: %s then %s", prev.Slug, cur.Slug)
		if prev.Count == cur.Count {
			pt, ct := c.cur.gameTotals[prev.Slug], c.cur.gameTotals[cur.Slug]
			require.GreaterOrEqual(t, pt, ct, "itch.io's total breaks a tie: %s then %s", prev.Slug, cur.Slug)
			if pt == ct {
				require.Less(t, prev.Slug, cur.Slug)
			}
		}
	}
	slugs := slugsOf(res.Tags)
	assert.Equal(t, int64(shapeGames/6), res.Tags[0].Count, "a genre, the biggest group, leads")
	assert.Less(t, indexOf(slugs, "game-tag-010"), indexOf(slugs, "game-tag-200"))
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return len(list)
}

func TestTheGamesTabFallsBackToOurOwnCountsWithoutItchsTotals(t *testing.T) {
	c := realShapeCache(t)
	c.cur.tagUniverse = nil
	c.loadTagStats(nil)

	res, err := c.Find(SearchOptions{Kind: models.KindGames, Page: 1})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(res.Tags), 100)
	for i := 1; i < len(res.Tags); i++ {
		assert.GreaterOrEqual(t, res.Tags[i-1].Count, res.Tags[i].Count, "most used first, then by name")
	}
}

func TestANarrowedGamesSearchStillOffersTags(t *testing.T) {
	c := realShapeCache(t)

	free, err := c.Find(SearchOptions{Kind: models.KindGames, Price: models.PricingPaid, Page: 1})
	require.NoError(t, err)
	assert.Greater(t, len(free.Tags), 30, "paid games are every other one, so every tag is far under one percent of them")

	viaIndex, err := c.referenceSearch(SearchOptions{Kind: models.KindGames, Query: "game", Page: 1})
	require.NoError(t, err)
	assert.Greater(t, len(viaIndex.Tags), 30, "the search index path ranks the same way")
}

func TestAGenreIsATagOfEveryGameWithThatGenre(t *testing.T) {
	c := realShapeCache(t)

	res, err := c.Find(SearchOptions{Kind: models.KindGames, Tags: []string{"puzzle"}, Page: 1})
	require.NoError(t, err)
	assert.EqualValues(t, shapeGames/6, res.Total)

	all, err := c.TagCounts(SearchOptions{Kind: models.KindGames})
	require.NoError(t, err)
	assert.EqualValues(t, shapeGames/6, tagMap(all)["puzzle"])
	assert.EqualValues(t, shapeGames/6, tagMap(all)["rpg"])
	for i := 1; i < len(all); i++ {
		assert.GreaterOrEqual(t, all[i-1].Count, all[i].Count, "the whole list is most used first too")
	}
}

func TestTheAssetsTabIsNotMovedByGameGenres(t *testing.T) {
	c := realShapeCache(t)

	res, err := c.Find(SearchOptions{Kind: models.KindAssets, Page: 1})
	require.NoError(t, err)
	require.NotEmpty(t, res.Tags)
	assert.Equal(t, "2d", res.Tags[0].Slug)
	for _, tag := range res.Tags {
		assert.NotContains(t, tag.Slug, "game-tag", "no game tag on the assets tab")
		assert.NotEqual(t, "action", tag.Slug)
	}
}

func TestTheAllTabCountsGenresAsTags(t *testing.T) {
	c := realShapeCache(t)

	all, err := c.TagCounts(SearchOptions{})
	require.NoError(t, err)
	assert.EqualValues(t, shapeGames/6, tagMap(all)["action"])
}

func TestAGamesCatalogTotalIsNeverTakenForOurCount(t *testing.T) {
	c := realShapeCache(t)

	res, err := c.Find(SearchOptions{Kind: models.KindGames, Page: 1})
	require.NoError(t, err)
	for _, tag := range res.Tags {
		assert.Less(t, tag.Count, int64(shapeGames), tag.Slug)
	}
}

func TestARealRefreshGivesTheGamesTabItsTotalsAndGenreTags(t *testing.T) {
	assets, universe := realShape()
	c := loadedCacheWith(t, assets, universe)
	require.True(t, c.cur.hasKind)

	res, err := c.Find(SearchOptions{Kind: models.KindGames, Page: 1})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(res.Tags), 100)
	assert.EqualValues(t, int64(500_000), c.cur.gameTotals["game-tag-000"])

	puzzle, err := c.Find(SearchOptions{Tags: []string{"puzzle"}, Page: 1})
	require.NoError(t, err)
	assert.EqualValues(t, shapeGames/6, puzzle.Total, "the stored list had no genre tags; the refresh gives them")

	res2, err := c.referenceSearch(SearchOptions{Kind: models.KindGames, Tags: []string{"puzzle"}, Page: 1})
	require.NoError(t, err)
	assert.EqualValues(t, shapeGames/6, res2.Total, "and so does the index")
}

func TestEveryGamesTagCountIsWhatAClickReturns(t *testing.T) {
	c := realShapeCache(t)
	for _, base := range []SearchOptions{
		{Kind: models.KindGames, Page: 1},
		{Kind: models.KindGames, Price: models.PricingPaid, Page: 1},
		{Kind: models.KindGames, Tags: []string{"puzzle"}, Page: 1},
	} {
		res, err := c.Find(base)
		require.NoError(t, err)
		require.NotEmpty(t, res.Tags)
		for _, tag := range res.Tags[:20] {
			click := base
			click.Tags = append(append([]string{}, base.Tags...), tag.Slug)
			got, err := c.Find(click)
			require.NoError(t, err)
			assert.Equal(t, tag.Count, got.Total, "%s over %+v", tag.Slug, base)
		}
		all, err := c.TagCounts(base)
		require.NoError(t, err)
		for _, tag := range all[:10] {
			if slices.Contains(base.Tags, tag.Slug) {
				continue
			}
			click := base
			click.Tags = append(append([]string{}, base.Tags...), tag.Slug)
			got, err := c.Find(click)
			require.NoError(t, err)
			assert.Equal(t, tag.Count, got.Total, "all-tags %s over %+v", tag.Slug, base)
		}
	}
}
