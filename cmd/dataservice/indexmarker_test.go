package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func boltID(t *testing.T) string {
	t.Helper()
	fi, err := os.Stat(filepath.Join(storage.IndexPath(), "store", "root.bolt"))
	require.NoError(t, err)
	return storage.IndexFileID(fi)
}

func markUnopenable(t *testing.T) {
	t.Helper()
	fi, err := os.Stat(filepath.Join(storage.IndexPath(), "store", "root.bolt"))
	require.NoError(t, err)
	require.NoError(t, storage.MarkIndexUnopenable("the webserver could not open the index", fi))
}

// publishedWithMarkerSetup seeds a published dataset with an old assets.json and
// a known crawl time, and fresh state for the scheduled repair.
func publishedWithMarkerSetup(t *testing.T) (crawled time.Time, assetsAt time.Time) {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	indexRepairNotBefore = time.Time{}
	t.Cleanup(func() { indexRepairNotBefore = time.Time{}; scrapeInProgress.Store(false) })
	seedPublished(t, assetEntries("a", 3), gameEntries("g", 2))
	crawled = time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	require.NoError(t, storage.PutStats(models.Stats{CrawledAt: crawled}))
	require.NoError(t, rebuildIndexFromPublishedData())
	assetsAt = time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.DataFileName), assetsAt, assetsAt))
	return crawled, assetsAt
}

func countRebuilds(t *testing.T, fail bool) *int {
	t.Helper()
	n := 0
	orig := publishRebuiltIndex
	t.Cleanup(func() { publishRebuiltIndex = orig })
	publishRebuiltIndex = func() error {
		n++
		if fail {
			return fmt.Errorf("disk full")
		}
		return orig()
	}
	return &n
}

func TestAMarkerTheWebserverLeavesIsRepairedByTheRunningScheduler(t *testing.T) {
	crawled, assetsAt := publishedWithMarkerSetup(t)
	before := boltID(t)
	markUnopenable(t)
	rebuilds := countRebuilds(t, false)

	repairMarkedIndexIfDue()

	assert.Equal(t, 1, *rebuilds)
	assert.False(t, storage.IndexMarkedStale())
	assert.NotEqual(t, before, boltID(t), "a new index is published")
	at, err := storage.GetAssetsUpdateTime()
	require.NoError(t, err)
	assert.True(t, at.After(assetsAt.Add(time.Minute)), "assets.json is rewritten last, which is what a webserver with data loaded watches")
	got, err := storage.GetAssetsCrawled()
	require.NoError(t, err)
	assert.True(t, got.Equal(crawled), "the Indexed date does not move: %v vs %v", got, crawled)

	repairMarkedIndexIfDue()
	assert.Equal(t, 1, *rebuilds, "never twice for the same marker")
}

func TestAMarkerAboutAnIndexAPublishReplacedIsDroppedWithoutARebuild(t *testing.T) {
	publishedWithMarkerSetup(t)
	markUnopenable(t)
	require.NoError(t, rebuildIndexFromPublishedData())
	require.True(t, storage.IndexMarkedStale())
	rebuilds := countRebuilds(t, false)

	repairMarkedIndexIfDue()

	assert.Zero(t, *rebuilds, "the good, just-published index is not rebuilt")
	assert.False(t, storage.IndexMarkedStale())
}

func TestTheScheduledRepairWaitsForACrawlOrAnyOtherPublishInProgress(t *testing.T) {
	publishedWithMarkerSetup(t)
	markUnopenable(t)
	rebuilds := countRebuilds(t, false)

	scrapeInProgress.Store(true)
	repairMarkedIndexIfDue()
	assert.Zero(t, *rebuilds, "not while a crawl, a games publish or a game details rebuild holds the guard")
	scrapeInProgress.Store(false)

	oldWait := indexRepairLockWait
	indexRepairLockWait = 200 * time.Millisecond
	t.Cleanup(func() { indexRepairLockWait = oldWait })
	unlock, err := storage.LockPublish("another process", time.Second)
	require.NoError(t, err)
	repairMarkedIndexIfDue()
	unlock()
	assert.Zero(t, *rebuilds, "nor while another process holds the publish lock")
	assert.True(t, storage.IndexMarkedStale())
	assert.True(t, time.Now().Before(indexRepairNotBefore), "and it looks again later, not at once")

	indexRepairNotBefore = time.Time{}
	repairMarkedIndexIfDue()
	assert.Equal(t, 1, *rebuilds)
	assert.False(t, storage.IndexMarkedStale())
}

func TestAFailingScheduledRepairBacksOffAndGivesUp(t *testing.T) {
	publishedWithMarkerSetup(t)
	markUnopenable(t)
	rebuilds := countRebuilds(t, true)

	repairMarkedIndexIfDue()
	repairMarkedIndexIfDue()
	repairMarkedIndexIfDue()
	assert.Equal(t, 1, *rebuilds, "no tight loop: the next try waits out the backoff")

	for range maxIndexStaleAttempts + 2 {
		indexRepairNotBefore = time.Time{}
		repairMarkedIndexIfDue()
	}
	assert.Equal(t, maxIndexStaleAttempts, *rebuilds, "bounded")
	assert.False(t, storage.IndexMarkedStale(), "the marker is dropped, the next crawl repairs it")
}

func TestARepairWithoutAMarkerDoesNothing(t *testing.T) {
	publishedWithMarkerSetup(t)
	rebuilds := countRebuilds(t, false)

	repairMarkedIndexIfDue()

	assert.Zero(t, *rebuilds)
}

func TestAMarkerRepairAtStartRewritesAssetsLastToo(t *testing.T) {
	_, assetsAt := publishedWithMarkerSetup(t)
	require.NoError(t, storage.MarkIndexStale("a publish was cut short"))

	require.NoError(t, selfHealIndexFormat())

	at, err := storage.GetAssetsUpdateTime()
	require.NoError(t, err)
	assert.True(t, at.After(assetsAt.Add(time.Minute)), "a webserver with data loaded notices the new index")
	assert.False(t, storage.IndexMarkedStale())
}
