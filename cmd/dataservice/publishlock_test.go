package main

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func shortLockWait(t *testing.T) {
	t.Helper()
	prev := storage.PublishLockWait
	storage.PublishLockWait = 300 * time.Millisecond
	t.Cleanup(func() { storage.PublishLockWait = prev })
}

func TestTwoRebuildsAtOnceBothFinishAndLeaveAWholeIndex(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("a", 400), gameEntries("g", 100))
	require.NoError(t, rebuildIndexOffline())

	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = rebuildIndexOffline() }()
	}
	wg.Wait()

	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.EqualValues(t, 500, indexedDocuments(t), "the index is the whole dataset, not a build another one was writing")
	_, statErr := os.Stat(storage.StagingIndexPath())
	assert.True(t, os.IsNotExist(statErr), "no staging directory is left behind")
}

func TestARebuildFailsClearlyAndChangesNothingWhileAnotherHoldsTheLock(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("a", 5), nil)
	require.NoError(t, rebuildIndexOffline())
	before, err := os.Stat(storage.IndexPath())
	require.NoError(t, err)
	assetsBefore, err := os.Stat(filepath.Join(storage.Dir(), storage.DataFileName))
	require.NoError(t, err)
	unlock, err := storage.LockPublish("crawl publish", time.Second)
	require.NoError(t, err)
	defer unlock()
	shortLockWait(t)

	err = rebuildIndexOffline()

	require.ErrorIs(t, err, storage.ErrPublishLockBusy)
	assert.Contains(t, err.Error(), "crawl publish")
	after, _ := os.Stat(storage.IndexPath())
	assert.Equal(t, before.ModTime(), after.ModTime())
	assetsAfter, _ := os.Stat(filepath.Join(storage.Dir(), storage.DataFileName))
	assert.Equal(t, assetsBefore.ModTime(), assetsAfter.ModTime())
	_, statErr := os.Stat(storage.StagingIndexPath())
	assert.True(t, os.IsNotExist(statErr), "no staging directory from the refused rebuild")
}

func TestACrawlPublishWaitsOutAnotherBuildAndFailsWithoutWritingIfItNeverEnds(t *testing.T) {
	fakePhases(t, assetEntries("new", 3), nil)
	seedPublished(t, assetEntries("old", 3), nil)
	unlock, err := storage.LockPublish("rebuild-index", time.Second)
	require.NoError(t, err)
	defer unlock()
	shortLockWait(t)

	err = fetchAndStoreAssets()

	require.ErrorIs(t, err, storage.ErrPublishLockBusy)
	assets, _ := publishedKinds(t)
	assert.Equal(t, []string{"old0", "old1", "old2"}, ids(assets))
	_, statErr := os.Stat(storage.IndexPath())
	assert.True(t, os.IsNotExist(statErr))
}

func TestAGamesPublishFailsWithoutWritingWhileTheLockIsHeld(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("a", 2), gameEntries("g", 4))
	unlock, err := storage.LockPublish("rebuild-index", time.Second)
	require.NoError(t, err)
	defer unlock()
	shortLockWait(t)

	status, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 1})

	require.ErrorIs(t, err, storage.ErrPublishLockBusy)
	assert.Equal(t, models.GamesStatusFailed, status)
	_, games := publishedKinds(t)
	assert.Equal(t, []string{"g0", "g1", "g2", "g3"}, ids(games))
}

func TestARebuildAfterAFailedGamesAssetsWriteRunsUnderTheGamesPublishLock(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("a", 2), gameEntries("g", 4))
	origPut := putAssets
	t.Cleanup(func() { putAssets = origPut })
	putAssets = func(storage.AssetSource) error { return os.ErrPermission }

	status, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 1})

	require.Error(t, err)
	assert.Equal(t, models.GamesStatusFailed, status)
	assert.NotContains(t, err.Error(), "rebuild failed", "the repair does not wait on the lock its own publish holds")
	assert.EqualValues(t, 6, indexedDocuments(t))
}
