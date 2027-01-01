package main

import (
	"context"
	"os"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func kindOf(all []models.Asset, kind string) []string {
	var out []string
	for _, a := range all {
		if a.KindOrAsset() == kind {
			out = append(out, a.GameId)
		}
	}
	return out
}

// seedCatalogRecords writes records with their own links, one complete sitemap
// generation listing all of them.
func seedCatalogRecords(t *testing.T, recs ...storage.CatalogRecord) {
	t.Helper()
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		var links []string
		var results []storage.CatalogResult
		for _, rec := range recs {
			if rec.Link == "" {
				rec.Link = catLink(rec.ID)
			}
			if rec.Title == "" {
				rec.Title = "Listing " + rec.ID
			}
			if rec.Outcome == "" {
				rec.Outcome = storage.CatalogOK
			}
			if rec.At == 0 {
				rec.At = 50
			}
			rec.Source = storage.CatalogSourcePage
			links = append(links, rec.Link)
			results = append(results, storage.CatalogResult{Link: rec.Link, Rec: rec})
		}
		if _, err := c.AddLinks(links, 1); err != nil {
			return err
		}
		if _, err := c.FinishSitemap(1, len(links), true, time.Now()); err != nil {
			return err
		}
		return c.SaveResults(results)
	}))
}

func record(id, category string, ratings int) storage.CatalogRecord {
	return storage.CatalogRecord{ID: id, Category: category, Ratings: ratings, Description: "About " + id}
}

func publishedAll(t *testing.T) []models.Asset {
	t.Helper()
	all, err := storage.GetAssets()
	require.NoError(t, err)
	return all
}

func pick(all []models.Asset, id string) models.Asset {
	for _, a := range all {
		if a.GameId == id {
			return a
		}
	}
	return models.Asset{}
}

func TestCatalogPublishWithCategoriesPublishesTheSixAfterTheScannedGames(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 2), gameEntries("5", 2))
	seedCatalogRecords(t,
		record("8001", "games", 4),
		record("7001", "tools", 9), record("7002", "tools", 1),
		record("7101", "books", 0), record("7201", "comics", 0), record("7301", "soundtracks", 0),
		record("7401", "physical-games", 0), record("7501", "game-mods", 0),
		record("7601", "misc", 0), record("7701", "game-assets", 0),
	)
	require.NoError(t, catalogPublishCommand([]string{"-categories"}, context.Background()))

	all := publishedAll(t)
	var order []string
	for _, a := range all {
		order = append(order, a.GameId)
	}
	assert.Equal(t, []string{"a0", "a1", "50", "51", "8001", "7001", "7002", "7101", "7201", "7301", "7401", "7501"}, order,
		"assets, ranked games, scanned games, then each category with the most rated first; misc and game assets are not published")
	assert.Equal(t, models.KindTools, pick(all, "7001").Kind)
	assert.Equal(t, models.KindPhysical, pick(all, "7401").Kind)
	assert.Equal(t, models.KindMods, pick(all, "7501").Kind)
	assert.Equal(t, models.KindBooks, pick(all, "7101").Kind)
	assert.Greater(t, pick(all, "7001").InvPopularity, int64(models.UnrankedPopularity), "a category listing has no page rank")
}

func TestCatalogPublishWithoutTheFlagKeepsThePublishedCategoriesAndAddsNone(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	tool := models.Asset{GameId: "7001", Title: "Old tool", Kind: models.KindTools, InvPopularity: unrankedPopularityFor(3)}
	seedPublished(t, assetEntries("a", 1), append(gameEntries("5", 1), tool))
	seedCatalogRecords(t, record("8001", "games", 1), record("7001", "tools", 3), record("7002", "tools", 1), record("7101", "books", 1))

	require.NoError(t, catalogPublishCommand(nil, context.Background()))
	all := publishedAll(t)
	assert.Equal(t, []string{"7001"}, kindOf(all, models.KindTools), "the published tool stays, the new ones are not added")
	assert.Empty(t, kindOf(all, models.KindBooks))
	assert.Equal(t, "Old tool", pick(all, "7001").Title, "and is as it was published")
	assert.Equal(t, []string{"8001"}, kindOf(all, models.KindGames)[len(kindOf(all, models.KindGames))-1:], "the scanned game is added as before")
}

func TestRemoveScannedRemovesTheCategoriesAndNoPublishBringsThemBack(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	book := models.Asset{GameId: "7101", Title: "A book", Kind: models.KindBooks, InvPopularity: unrankedPopularityFor(1)}
	seedPublished(t, assetEntries("a", 2), append(gameEntries("5", 1), book))
	seedCatalogRecords(t, record("8001", "games", 1), record("7101", "books", 1))

	require.NoError(t, catalogPublishCommand([]string{"-remove-scanned"}, context.Background()))
	assert.Empty(t, kindOf(publishedAll(t), models.KindBooks))

	require.NoError(t, catalogPublishCommand([]string{"-categories"}, context.Background()), "running again without -remove-scanned brings them back")
	assert.Equal(t, []string{"7101"}, kindOf(publishedAll(t), models.KindBooks))

	require.NoError(t, catalogPublishCommand([]string{"-remove-scanned"}, context.Background()))
	require.NoError(t, publishCrawl(assetEntries("n", 2), nil, nil))
	assert.Empty(t, kindOf(publishedAll(t), models.KindBooks), "a crawl publish after the removal does not put them back")
}

func TestCategoriesAndRemoveScannedCannotBeUsedTogether(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 1), gameEntries("5", 1))
	assert.Error(t, catalogPublishCommand([]string{"-categories", "-remove-scanned"}, context.Background()))
}

func TestACrawlPublishCarriesTheCategoriesAndLetsAnAssetWinAClash(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	comic := models.Asset{GameId: "7201", Title: "A comic", Kind: models.KindComics, InvPopularity: unrankedPopularityFor(1)}
	moved := models.Asset{GameId: "7202", Title: "Moved", Kind: models.KindComics, InvPopularity: unrankedPopularityFor(1)}
	seedPublished(t, assetEntries("a", 1), []models.Asset{comic, moved})

	fresh := append(assetEntries("n", 2), models.Asset{GameId: "7202", Title: "Now an asset", InvPopularity: 5})
	require.NoError(t, publishCrawl(fresh, nil, nil))
	all := publishedAll(t)
	assert.Equal(t, []string{"7201"}, kindOf(all, models.KindComics))
	assert.Equal(t, "Now an asset", pick(all, "7202").Title)
	assert.Equal(t, models.KindAssets, pick(all, "7202").KindOrAsset())
}

func TestEachCategoryIsGuardedAgainstAShortCatalogOnItsOwn(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	var tools []models.Asset
	for _, id := range []string{"7001", "7002", "7003", "7004"} {
		tools = append(tools, models.Asset{GameId: id, Title: "Tool " + id, Kind: models.KindTools, InvPopularity: unrankedPopularityFor(1)})
	}
	seedPublished(t, assetEntries("a", 1), append(gameEntries("5", 1), tools...))
	seedCatalogRecords(t, record("8001", "games", 1), record("7001", "tools", 1), record("7101", "books", 1), record("7102", "books", 1))

	err := catalogPublishCommand([]string{"-categories"}, context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tools")
	assert.Contains(t, err.Error(), "-allow-fewer")
	assert.Len(t, kindOf(publishedAll(t), models.KindTools), 4, "nothing was changed")

	require.NoError(t, catalogPublishCommand([]string{"-categories", "-allow-fewer"}, context.Background()))
	all := publishedAll(t)
	assert.Equal(t, []string{"7001"}, kindOf(all, models.KindTools))
	assert.Len(t, kindOf(all, models.KindBooks), 2)
}

func TestAnIDInTwoCategoriesIsPublishedOnceInTheFirstAndNeverTwice(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 1), gameEntries("5", 1))
	tool := record("7001", "tools", 2)
	tool.Link = "https://dev.itch.io/tool-one"
	book := record("7001", "books", 9)
	book.Link = "https://dev.itch.io/book-one"
	game := record("7001", "games", 9)
	game.Link = "https://dev.itch.io/game-one"
	other := record("7002", "books", 1)
	seedCatalogRecords(t, record("8001", "games", 1), tool, book, other)
	require.NoError(t, catalogPublishCommand([]string{"-categories"}, context.Background()))
	all := publishedAll(t)
	count := 0
	for _, a := range all {
		if a.GameId == "7001" {
			count++
		}
	}
	assert.Equal(t, 1, count)
	assert.Equal(t, []string{"7002"}, kindOf(all, models.KindBooks))

	game7 := record("7003", "games", 1)
	game7.Link = "https://dev.itch.io/g-three"
	clash := record("7003", "comics", 1)
	clash.Link = "https://dev.itch.io/c-three"
	seedCatalogRecords(t, game7, clash)
	require.NoError(t, catalogPublishCommand([]string{"-categories", "-allow-fewer"}, context.Background()))
	all = publishedAll(t)
	assert.Equal(t, models.KindGames, pick(all, "7003").KindOrAsset(), "a scanned game's id is not given to a category as well")
}

func detailed(rec storage.CatalogRecord) storage.CatalogRecord {
	rec.Details = storage.CatalogDetailsVersion
	rec.Score, rec.Ratings = 47, 31
	rec.Platforms, rec.Engine, rec.License = "Windows, Linux", "Godot", "CC0"
	rec.Languages, rec.Inputs = "English", "Keyboard, Mouse"
	return rec
}

func TestCatalogDetailsAreOnTheListingsAPublishWrites(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 1), gameEntries("5", 1))
	seedCatalogRecords(t, detailed(record("8001", "games", 31)), detailed(record("7001", "tools", 31)), record("8002", "games", 1))
	require.NoError(t, catalogPublishCommand([]string{"-categories"}, context.Background()))

	all := publishedAll(t)
	for _, id := range []string{"8001", "7001"} {
		a := pick(all, id)
		assert.Equal(t, 47, a.Score, id)
		assert.Equal(t, 31, a.Ratings, id)
		assert.Contains(t, a.Platforms, "windows", id)
		assert.Contains(t, a.Platforms, "linux", id)
		assert.Equal(t, []string{"Godot"}, a.Engines, id)
		assert.Equal(t, []string{"CC0"}, a.Licenses, id)
		assert.Contains(t, a.Languages, "en", id)
	}
	assert.False(t, pick(all, "8002").HasDetails(), "a listing with no details has none")
}

func TestPublishedDetailsSurviveACrawlPublishWithAndWithoutACatalog(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	asset := models.Asset{GameId: "9001", Title: "Pack", InvPopularity: 1, Score: 45, Ratings: 12, Platforms: []string{"web"}, Engines: []string{"Unity"}}
	seedPublished(t, []models.Asset{asset}, gameEntries("5", 1))

	fresh := []models.Asset{{GameId: "9001", Title: "Pack, renamed", InvPopularity: 1}, {GameId: "9002", Title: "New", InvPopularity: 2}}
	require.NoError(t, publishCrawl(fresh, nil, nil))
	all := publishedAll(t)
	got := pick(all, "9001")
	assert.Equal(t, "Pack, renamed", got.Title)
	assert.Equal(t, 45, got.Score)
	assert.Equal(t, 12, got.Ratings)
	assert.Equal(t, []string{"web"}, got.Platforms)
	assert.Equal(t, []string{"Unity"}, got.Engines)
	assert.False(t, pick(all, "9002").HasDetails())

	require.NoError(t, rebuildPublished(false))
	assert.Equal(t, 45, pick(publishedAll(t), "9001").Score, "a rebuild keeps them too")
}

func TestANewerCatalogReadReplacesThePublishedDetails(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	asset := models.Asset{GameId: "9001", Title: "Pack", InvPopularity: 1, Score: 30, Ratings: 5, Platforms: []string{"web"}}
	seedPublished(t, []models.Asset{asset}, gameEntries("5", 1))
	rec := detailed(record("9001", "game-assets", 31))
	rec.At = 1_900_000_000
	seedCatalogRecords(t, rec)

	require.NoError(t, publishCrawl([]models.Asset{{GameId: "9001", Title: "Pack", InvPopularity: 1}}, nil, nil))
	got := pick(publishedAll(t), "9001")
	assert.Equal(t, 47, got.Score)
	assert.Equal(t, 31, got.Ratings)
	assert.Contains(t, got.Platforms, "windows")
	assert.NotContains(t, got.Platforms, "web", "the newer read replaces the details whole")
}

func TestAnUnreadableCatalogKeepsThePublishedDetails(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	asset := models.Asset{GameId: "9001", Title: "Pack", InvPopularity: 1, Score: 30, Ratings: 5}
	seedPublished(t, []models.Asset{asset}, gameEntries("5", 1))
	require.NoError(t, os.WriteFile(storage.CatalogPath(), []byte("not a catalog"), 0o644))
	require.NoError(t, publishCrawl([]models.Asset{{GameId: "9001", Title: "Pack", InvPopularity: 1}}, nil, nil))
	assert.Equal(t, 30, pick(publishedAll(t), "9001").Score)
}
