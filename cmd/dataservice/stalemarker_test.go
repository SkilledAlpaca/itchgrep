package main

import (
	"fmt"
	"testing"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gamesToPublish(t *testing.T) {
	t.Helper()
	fakePhases(t, assetEntries("a", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 4), totalGames: 900, pages: 3}, nil
	})
	seedPublished(t, nil, gameEntries("g", 4))
}

func TestTheGamesPublishMarksTheIndexStaleBeforeItsFirstWriteAndClearsItAfterTheLast(t *testing.T) {
	gamesToPublish(t)
	var atIndex, atAssets bool
	origIndex, origPut := publishIndex, putAssets
	t.Cleanup(func() { publishIndex, putAssets = origIndex, origPut })
	publishIndex = func() error {
		atIndex = storage.IndexMarkedStale()
		return origIndex()
	}
	putAssets = func(a []models.Asset) error {
		atAssets = storage.IndexMarkedStale()
		return origPut(a)
	}

	require.NoError(t, fetchAndStoreAssets())

	assert.True(t, atIndex, "marked before the index is written")
	assert.True(t, atAssets, "still marked between the index and assets.json")
	assert.False(t, storage.IndexMarkedStale(), "cleared after the last write")
}

func TestAKillBetweenTheIndexAndAssetsJSONLeavesAMarkerTheNextStartRepairs(t *testing.T) {
	gamesToPublish(t)
	origPut := putAssets
	t.Cleanup(func() { putAssets = origPut })
	putAssets = func([]models.Asset) error {
		panic("killed between the two writes")
	}

	assert.Panics(t, func() { _, _ = publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 900, pages: 3}) })

	assert.True(t, storage.IndexMarkedStale(), "the marker outlives the process")
	assert.True(t, indexHolds(t, "n0"), "the index is the fresh one")
	_, g := publishedKinds(t)
	assert.Equal(t, []string{"g0", "g1", "g2", "g3"}, ids(g), "assets.json is the previous one")

	putAssets = origPut
	require.NoError(t, selfHealIndexFormat())

	assert.False(t, storage.IndexMarkedStale())
	assert.False(t, indexHolds(t, "n0"))
	assert.True(t, indexHolds(t, "g0"), "the index agrees with assets.json again")
}

func TestAFailedIndexPublishLeavesNoMarkerBehind(t *testing.T) {
	gamesToPublish(t)
	origIndex := publishIndex
	t.Cleanup(func() { publishIndex = origIndex })
	publishIndex = func() error { return fmt.Errorf("rename failed") }

	assert.Error(t, fetchAndStoreAssets())

	assert.False(t, storage.IndexMarkedStale(), "nothing was written, so nothing disagrees")
}

func TestTheAssetsPublishMarksBeforeItsIndexAndClearsAfterItsAssets(t *testing.T) {
	fakePhases(t, assetEntries("a", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 4), totalGames: 900, pages: 3}, nil
	})
	seedPublished(t, assetEntries("old", 1), nil)
	var atIndex bool
	origIndex := publishIndex
	t.Cleanup(func() { publishIndex = origIndex })
	publishIndex = func() error {
		atIndex = storage.IndexMarkedStale()
		return origIndex()
	}

	require.NoError(t, fetchAndStoreAssets())

	assert.True(t, atIndex)
	assert.False(t, storage.IndexMarkedStale())
}

func TestAnOfflineRebuildMarksBetweenItsTwoWritesAndClearsAfterwards(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 3), gameEntries("g", 2))
	var atIndex bool
	orig := publishRebuiltIndex
	t.Cleanup(func() { publishRebuiltIndex = orig })
	publishRebuiltIndex = func() error {
		atIndex = storage.IndexMarkedStale()
		return orig()
	}

	require.NoError(t, rebuildIndexOffline())

	assert.True(t, atIndex)
	assert.False(t, storage.IndexMarkedStale())
}

func TestARebuildThatPublishesOnlyTheIndexLeavesNoMarker(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 3), nil)
	var atIndex bool
	orig := publishRebuiltIndex
	t.Cleanup(func() { publishRebuiltIndex = orig })
	publishRebuiltIndex = func() error {
		atIndex = storage.IndexMarkedStale()
		return orig()
	}

	require.NoError(t, rebuildIndexFromPublishedData())

	assert.False(t, atIndex)
	assert.False(t, storage.IndexMarkedStale())
}

func TestAMarkerThatCannotBeRepairedIsGivenUpOnAfterAFewStarts(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 3), nil)
	require.NoError(t, rebuildIndexFromPublishedData())
	require.NoError(t, storage.MarkIndexStale("test"))
	rebuilds := 0
	orig := publishRebuiltIndex
	t.Cleanup(func() { publishRebuiltIndex = orig })
	publishRebuiltIndex = func() error {
		rebuilds++
		return fmt.Errorf("disk full")
	}

	for start := 1; start <= maxIndexStaleAttempts; start++ {
		assert.Error(t, selfHealIndexFormat(), "start %d", start)
	}
	require.Equal(t, maxIndexStaleAttempts, rebuilds)
	assert.True(t, storage.IndexMarkedStale(), "kept while attempts remain")

	assert.NoError(t, selfHealIndexFormat(), "the next start gives up")
	assert.Equal(t, maxIndexStaleAttempts, rebuilds, "without another rebuild")
	assert.False(t, storage.IndexMarkedStale(), "and without a marker to loop on")
}

func TestAMarkerLeftByACompletedPublishCostsOneRebuildNotALoop(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 3), nil)
	require.NoError(t, rebuildIndexFromPublishedData())
	require.NoError(t, storage.MarkIndexStale("killed after the last write"))
	rebuilds := 0
	orig := publishRebuiltIndex
	t.Cleanup(func() { publishRebuiltIndex = orig })
	publishRebuiltIndex = func() error {
		rebuilds++
		return orig()
	}

	require.NoError(t, selfHealIndexFormat())
	require.NoError(t, selfHealIndexFormat())

	assert.Equal(t, 1, rebuilds)
	assert.False(t, storage.IndexMarkedStale())
}
