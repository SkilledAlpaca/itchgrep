package main

import (
	"context"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestACatalogPublishUpdatesTheStatsAndAddsAHistoryRecord(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("7", 2), append(gameEntries("old", 3), scannedEntries("8", 4)...))
	seedCatalog(t, catSeed{id: "1000", ratings: 5}, catSeed{id: "1001"})
	weekAgo := time.Now().UTC().Add(-7 * 24 * time.Hour)
	require.NoError(t, storage.PutStats(models.Stats{Indexed: 2, Catalog: 50, GamesIndexed: 7, GamesCatalog: 900, CrawledAt: weekAgo}))
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: weekAgo, Indexed: 2, Catalog: 50, FreeAssets: 1, GamesIndexed: 7, GamesStatus: models.GamesStatusFresh}))

	before := time.Now().UTC()
	require.NoError(t, catalogPublishCommand(nil, context.Background()))

	_, games := publishedKinds(t)
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, len(games), stats.GamesIndexed)
	assert.EqualValues(t, 2, stats.Indexed)
	assert.EqualValues(t, 50, stats.Catalog, "what itch.io reported is kept")
	assert.False(t, stats.CatalogPublishedAt.Before(before), "the date the site shows is the publish time")
	assert.Equal(t, weekAgo.Unix(), stats.CrawledAt.Unix(), "a catalog publish does not move the crawl date")
	crawled, err := storage.GetAssetsCrawled()
	require.NoError(t, err)
	assert.Equal(t, weekAgo.Unix(), crawled.Unix(), "nor the crawl schedule, record or not")

	hist, err := storage.GetHistory()
	require.NoError(t, err)
	require.Len(t, hist, 2, "an earlier day's record is left alone and the publish has its own")
	assert.Equal(t, weekAgo.Unix(), hist[0].When.Unix())
	last := hist[1]
	assert.False(t, last.When.Before(before))
	assert.EqualValues(t, 2, last.Indexed)
	assert.EqualValues(t, len(games), last.GamesIndexed)
	assert.EqualValues(t, 50, last.Catalog)
	assert.EqualValues(t, 900, last.GamesCatalog)
	assert.EqualValues(t, 1, last.FreeAssets, "the assets are as they were")
	assert.Equal(t, models.GamesStatusFresh, last.GamesStatus)
	assert.Equal(t, models.RecordSourceCatalog, last.Source, "marked as an import, not a crawl")
	assert.True(t, last.IsImport())
	assert.False(t, hist[0].IsImport())
}

func TestRemoveScannedUpdatesTheCountsAndMovesNoDate(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("7", 2), append(gameEntries("old", 3), scannedEntries("8", 4)...))
	seedCatalog(t, catSeed{id: "1000", ratings: 5}, catSeed{id: "1001"})
	weekAgo := time.Now().UTC().Add(-7 * 24 * time.Hour)
	published := weekAgo.Add(24 * time.Hour)
	require.NoError(t, storage.PutStats(models.Stats{Indexed: 2, GamesIndexed: 7, CrawledAt: weekAgo, CatalogPublishedAt: published}))
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: weekAgo, Indexed: 2, GamesIndexed: 7, GamesStatus: models.GamesStatusFresh}))

	require.NoError(t, catalogPublishCommand([]string{"-remove-scanned"}, context.Background()))

	_, games := publishedKinds(t)
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, len(games), stats.GamesIndexed)
	assert.Equal(t, weekAgo.Unix(), stats.CrawledAt.Unix())
	assert.Equal(t, published.Unix(), stats.CatalogPublishedAt.Unix())
}

func TestACatalogPublishOnTheDayOfACrawlAmendsItsRecord(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("7", 2), append(gameEntries("old", 3), scannedEntries("8", 4)...))
	seedCatalog(t, catSeed{id: "1000", ratings: 5}, catSeed{id: "1001"})
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().UTC(), Indexed: 2, Catalog: 50, Pages: 3000, DurationSeconds: 19000, GamesStatus: models.GamesStatusPending}))

	require.NoError(t, catalogPublishCommand(nil, context.Background()))
	require.NoError(t, catalogPublishCommand([]string{"-remove-scanned"}, context.Background()))

	hist, err := storage.GetHistory()
	require.NoError(t, err)
	require.Len(t, hist, 1, "the same day's record is amended, not repeated")
	_, games := publishedKinds(t)
	assert.EqualValues(t, len(games), hist[0].GamesIndexed, "-remove-scanned is recorded too")
	assert.EqualValues(t, 3000, hist[0].Pages, "the crawl's own figures stay")
	assert.EqualValues(t, 19000, hist[0].DurationSeconds)
	assert.Equal(t, models.GamesStatusPending, hist[0].GamesStatus, "an unfinished games phase must stay pending")
	assert.False(t, hist[0].IsImport(), "the crawl's own record stays a crawl's")
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.False(t, stats.CatalogPublishedAt.IsZero())
}

func TestACatalogPublishFillsAnEmptyGamesStatusOfTheDaysRecord(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("7", 2), append(gameEntries("old", 3), scannedEntries("8", 4)...))
	seedCatalog(t, catSeed{id: "1000", ratings: 5}, catSeed{id: "1001"})
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().UTC(), Indexed: 2, Pages: 3000}))

	require.NoError(t, catalogPublishCommand(nil, context.Background()))

	hist, err := storage.GetHistory()
	require.NoError(t, err)
	require.Len(t, hist, 1)
	assert.Equal(t, models.GamesStatusFresh, hist[0].GamesStatus)
}

func TestARefusedCatalogPublishLeavesTheNumbersAlone(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("7", 2), append(gameEntries("old", 3), scannedEntries("8", 20)...))
	seedCatalog(t, catSeed{id: "1000", ratings: 5})
	when := time.Now().UTC().Add(-72 * time.Hour)
	require.NoError(t, storage.PutStats(models.Stats{Indexed: 2, GamesIndexed: 23, CrawledAt: when}))
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: when, Indexed: 2, GamesIndexed: 23}))

	err := catalogPublishCommand(nil, context.Background())
	require.Error(t, err, "far fewer scanned games than are published is refused")

	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 23, stats.GamesIndexed)
	assert.Equal(t, when.Unix(), stats.CrawledAt.Unix())
	hist, err := storage.GetHistory()
	require.NoError(t, err)
	assert.Len(t, hist, 1)
}
