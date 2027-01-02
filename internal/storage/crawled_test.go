package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setMtime(t *testing.T, name string, at time.Time) {
	t.Helper()
	require.NoError(t, os.Chtimes(filepath.Join(Dir(), name), at, at))
}

func TestTheCrawlTimeIsNothingWhenNothingIsPublished(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	_, err := GetAssetsCrawled()
	assert.Error(t, err)
}

func TestTheCrawlTimeOfAFirstPublishIsTheFileTime(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, PutAssets([]models.Asset{{GameId: "1"}}))
	got, err := GetAssetsCrawled()
	require.NoError(t, err)
	written, _ := GetAssetsUpdateTime()
	assert.True(t, got.Equal(written))
}

func TestTheStoredCrawlTimeSurvivesEveryRepublish(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	crawled := time.Now().Add(-4 * 24 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, PutAssets([]models.Asset{{GameId: "1"}}))
	require.NoError(t, PutStats(models.Stats{CrawledAt: crawled}))

	require.NoError(t, PutAssets([]models.Asset{{GameId: "1"}, {GameId: "2"}}))

	got, err := GetAssetsCrawled()
	require.NoError(t, err)
	assert.True(t, got.Equal(crawled), "assets.json was written again; the crawl was not")
	written, _ := GetAssetsUpdateTime()
	assert.True(t, written.After(got))
}

func TestOldDataFallsBackToTheNewestHistoryRecordThenToTheFile(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, PutAssets([]models.Asset{{GameId: "1"}}))
	require.NoError(t, PutStats(models.Stats{Indexed: 1}))
	older := time.Now().Add(-9 * 24 * time.Hour).UTC().Truncate(time.Second)
	newest := time.Now().Add(-3 * 24 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, PutHistory(models.CrawlRecord{When: older}))
	require.NoError(t, PutHistory(models.CrawlRecord{When: newest}))

	got, err := GetAssetsCrawled()
	require.NoError(t, err)
	assert.True(t, got.Equal(newest), "stats without CrawledAt: the newest history record")
}

func TestACrawlWhoseStatsWriteWasLostIsStillDatedByItsOtherRecords(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, PutAssets([]models.Asset{{GameId: "1"}}))
	old := time.Now().Add(-8 * 24 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, PutStats(models.Stats{CrawledAt: old}))

	fresh := time.Now().Add(-time.Hour)
	require.NoError(t, PutFirstSeen(FirstSeenMap{"1": {}}))
	setMtime(t, FirstSeenFileName, fresh)

	got, err := GetAssetsCrawled()
	require.NoError(t, err)
	assert.WithinDuration(t, fresh, got, time.Second, "a kill between the publish and the stats write must not make the next start crawl again")
}

func TestAnImportRecordDoesNotDateTheCrawl(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, PutAssets([]models.Asset{{GameId: "1"}}))
	crawl := time.Now().Add(-5 * 24 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, PutHistory(models.CrawlRecord{When: crawl}))
	require.NoError(t, PutHistory(models.CrawlRecord{When: time.Now().UTC(), Source: models.RecordSourceCatalog}))

	got, err := GetAssetsCrawled()
	require.NoError(t, err)
	assert.True(t, got.Equal(crawl), "the newest crawl record dates the crawl, not the import after it")
}
