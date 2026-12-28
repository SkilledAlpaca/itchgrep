package main

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func aged(t *testing.T, ago time.Duration) {
	t.Helper()
	at := time.Now().Add(-ago)
	require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.DataFileName), at, at))
}

func TestRepublishingTheSameDataDoesNotMakeItLookNew(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	lastCrawlPublished.Store(0)
	crawled := time.Now().Add(-6 * 24 * time.Hour).UTC()
	seedPublished(t, assetEntries("a", 3), gameEntries("g", 2))
	require.NoError(t, storage.PutStats(models.Stats{Indexed: 3, CrawledAt: crawled}))
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: crawled, Indexed: 3, GamesStatus: models.GamesStatusFresh}))
	aged(t, 6*24*time.Hour)

	require.NoError(t, rebuildIndexOffline())
	age, err := publishedAge()
	require.NoError(t, err)
	assert.Greater(t, age, 5*24*time.Hour, "rebuild-index and the tag rebuild write assets.json again; the crawl is as old as it was")

	assert.Equal(t, actionNone, decideCrawlAction(true, age, 7*24*time.Hour))
	aged(t, 6*24*time.Hour)
	age, _ = publishedAge()
	assert.Equal(t, actionCrawl, decideCrawlAction(true, age+2*24*time.Hour, 7*24*time.Hour), "and it comes due on its own schedule")
}

func TestAGamesPublishDoesNotRestartTheSchedule(t *testing.T) {
	fakePhases(t, assetEntries("a", 2), func(crawlConfig, bool) (gamesResult, error) {
		aged(t, 3*24*time.Hour)
		return gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2}, nil
	})
	seedPublished(t, assetEntries("old", 1), nil)
	require.NoError(t, fetchAndStoreAssets())

	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), stats.CrawledAt, time.Minute, "the crawl records its own time")
	written, err := storage.GetAssetsUpdateTime()
	require.NoError(t, err)
	assert.False(t, stats.CrawledAt.After(written.Add(time.Minute)))

	age, err := publishedAge()
	require.NoError(t, err)
	assert.Less(t, age, time.Minute)
	assert.Equal(t, actionNone, decideCrawlAction(true, age, 7*24*time.Hour), "a crawl is not due right after one")
}

func TestOldDataWithoutACrawlTimeIsScheduledFromItsLastHistoryRecord(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	lastCrawlPublished.Store(0)
	seedPublished(t, assetEntries("a", 3), nil)
	require.NoError(t, storage.PutStats(models.Stats{Indexed: 3}))
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().Add(-8 * 24 * time.Hour), Indexed: 3}))

	age, err := publishedAge()
	require.NoError(t, err)
	assert.Greater(t, age, 7*24*time.Hour)
	assert.Equal(t, actionCrawl, decideCrawlAction(true, age, 7*24*time.Hour), "truly due")
}

func TestAFirstLaunchDoesNotCrawlTwice(t *testing.T) {
	quickScheduler(t)
	var crawls atomic.Int64
	fakePhases(t, assetEntries("a", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2}, nil
	})
	inner := crawlAssetsPhase
	crawlAssetsPhase = func(cfg crawlConfig) (crawlResult, error) {
		crawls.Add(1)
		return inner(cfg)
	}
	stop := runScheduler(t, time.Hour)
	require.Eventually(t, func() bool { return crawls.Load() == 1 && !scrapeInProgress.Load() }, 10*time.Second, 5*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	stop()
	assert.EqualValues(t, 1, crawls.Load())
}

func TestACrawlWhoseBookkeepingCouldNotBeWrittenDoesNotLoop(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	lastCrawlPublished.Store(0)
	seedPublished(t, assetEntries("a", 1), nil)
	require.NoError(t, storage.PutStats(models.Stats{CrawledAt: time.Now().Add(-30 * 24 * time.Hour)}))
	lastCrawlPublished.Store(time.Now().UnixNano())
	t.Cleanup(func() { lastCrawlPublished.Store(0) })

	age, err := publishedAge()
	require.NoError(t, err)
	assert.Less(t, age, time.Minute, "this process published a crawl a moment ago, whatever the files say")
}
