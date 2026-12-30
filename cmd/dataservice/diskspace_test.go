package main

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/logging"
	"itchgrep/internal/spool"
	"itchgrep/internal/storage"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// freeByCall fakes the free space: the first ok calls to the measurement see
// plenty, and every one after sees almost none. Every publish makes its checks
// in the same order (the temporary files, the build, then assets.json), so the
// call that fails says which check refused.
func freeByCall(t *testing.T, ok int) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	restore := spool.SetFreeBytesForTest(func(string) (uint64, error) {
		if int(calls.Add(1)) <= ok {
			return 1 << 30, nil
		}
		return 1 << 20, nil
	})
	t.Cleanup(restore)
	return &calls
}

func publishPaths() map[string]func() error {
	return map[string]func() error{
		"games publish": func() error {
			_, err := publishGames(gamesResult{games: gameEntries("n", 6), totalGames: 100, pages: 2})
			return err
		},
		"catalog publish": func() error { return catalogPublishCommand(nil, context.Background()) },
		"catalog publish with -remove-scanned": func() error {
			return catalogPublishCommand([]string{"-remove-scanned"}, context.Background())
		},
		"rebuild-index": rebuildIndexOffline,
		"crawl publish": func() error { return publishCrawl(assetEntries("a", 3), nil, nil) },
	}
}

// builds counts the index builds a test's publishes make.
func builds(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	orig := buildIndex
	t.Cleanup(func() { buildIndex = orig })
	buildIndex = func(src storage.AssetSource, r money.Rates) (int, error) {
		n.Add(1)
		return orig(src, r)
	}
	return &n
}

func TestTheBuildCheckRefusesEveryPublishBeforeTheIndexIsBuilt(t *testing.T) {
	for name, run := range publishPaths() {
		t.Run(name, func(t *testing.T) {
			before := seedForPublish(t)
			seedCatalog(t, catSeed{id: "1000", ratings: 5}, catSeed{id: "1001"}, catSeed{id: "1002"})
			calls := freeByCall(t, 1)
			built := builds(t)

			err := run()

			require.ErrorIs(t, err, spool.ErrNoSpace)
			assert.EqualValues(t, 2, calls.Load(), "the second check, the one made when the list is built, refused")
			assert.Zero(t, built.Load(), "before any index was built")
			spoolFolderEmpty(t)
			assert.Equal(t, before, publishedIDs(t))
			assert.True(t, indexHolds(t, "a0"))
			assert.False(t, storage.IndexMarkedStale())
		})
	}
}

func TestAFullDiskAfterTheIndexIsBuiltStopsEveryPublishBeforeAnythingPublishedChanges(t *testing.T) {
	for name, run := range publishPaths() {
		t.Run(name, func(t *testing.T) {
			before := seedForPublish(t)
			seedCatalog(t, catSeed{id: "1000", ratings: 5}, catSeed{id: "1001"}, catSeed{id: "1002"})
			assetsBefore, err := os.Stat(storage.Dir() + "/" + storage.DataFileName)
			require.NoError(t, err)
			calls := freeByCall(t, 2)
			built := builds(t)

			err = run()

			require.ErrorIs(t, err, spool.ErrNoSpace)
			assert.Contains(t, err.Error(), "assets.json")
			assert.EqualValues(t, 3, calls.Load(), "the third check, made just before the index is published, refused")
			assert.EqualValues(t, 1, built.Load(), "after the index was built")
			assert.NoDirExists(t, storage.StagingIndexPath(), "the unpublished index was removed")
			assert.False(t, storage.IndexMarkedStale(), "no marker was left for a publish that never started")
			spoolFolderEmpty(t)
			assert.Equal(t, before, publishedIDs(t))
			assetsAfter, err := os.Stat(storage.Dir() + "/" + storage.DataFileName)
			require.NoError(t, err)
			assert.Equal(t, assetsBefore.ModTime(), assetsAfter.ModTime(), "assets.json was not rewritten")
			assert.True(t, indexHolds(t, "a0"), "the index that was serving still is")
		})
	}
}

func TestOnlyThePublishesThatReadTheCatalogAreAskedToHaveRoomForIt(t *testing.T) {
	// A catalog of 10 GiB (a sparse file) would need 6 GiB of temporary files to
	// merge, and the volume has 4 GiB.
	cases := []struct {
		name        string
		prepare     func(t *testing.T)
		run         func() error
		wantRefused bool
	}{
		{"games publish", func(*testing.T) {}, publishPaths()["games publish"], true},
		{"catalog publish", func(*testing.T) {}, publishPaths()["catalog publish"], true},
		{"games publish with the scanned games removed", func(t *testing.T) { require.NoError(t, setScannedRemoved(true)) }, publishPaths()["games publish"], false},
		{"catalog publish with -remove-scanned", func(*testing.T) {}, publishPaths()["catalog publish with -remove-scanned"], false},
		{"rebuild-index", func(*testing.T) {}, publishPaths()["rebuild-index"], false},
		{"crawl publish", func(*testing.T) {}, publishPaths()["crawl publish"], false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			seedForPublish(t)
			seedCatalog(t, catSeed{id: "1000", ratings: 5})
			require.NoError(t, os.Truncate(storage.CatalogPath(), 10<<30))
			c.prepare(t)
			restore := spool.SetFreeBytesForTest(func(string) (uint64, error) { return 4 << 30, nil })
			t.Cleanup(restore)

			err := c.run()

			if c.wantRefused {
				require.ErrorIs(t, err, spool.ErrNoSpace)
				return
			}
			assert.NotErrorIs(t, err, spool.ErrNoSpace, "the catalog is not read, so its size is not asked for")
		})
	}
}

func TestARepairTheDiskRefusesDoesNotUseUpTheMarkersAttemptsAndRunsWhenThereIsRoom(t *testing.T) {
	publishedWithMarkerSetup(t)
	noSpaceLogLast = map[string]time.Time{}
	var logs syncLog
	t.Cleanup(logging.SetOutput(&logs))
	require.NoError(t, storage.MarkIndexStale("a publish was cut short"))
	restoreFree := spool.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 20, nil })
	t.Cleanup(restoreFree)

	for i := 0; i < maxIndexStaleAttempts+4; i++ {
		indexRepairNotBefore = time.Time{}
		repairMarkedIndexIfDue()
		require.True(t, storage.IndexMarkedStale(), "refusal %d kept the marker", i+1)
	}
	assert.True(t, indexRepairNotBefore.After(time.Now().Add(noSpaceRetryAfter-time.Minute)), "and the next try waits")
	marker, err := os.ReadFile(storage.Dir() + "/" + storage.IndexStaleFileName)
	require.NoError(t, err)
	assert.NotContains(t, string(marker), "repair attempted", "no refusal was counted as an attempt")
	assert.Equal(t, 1, strings.Count(logs.String(), "refused for lack of disk space"), "the refusal was logged once, not at every look")
	assert.NotContains(t, logs.String(), "ERRO")

	restoreFree()
	rebuilds := countRebuilds(t, false)
	indexRepairNotBefore = time.Time{}
	repairMarkedIndexIfDue()
	assert.Equal(t, 1, *rebuilds, "the repair ran as soon as there was room")
	assert.False(t, storage.IndexMarkedStale())
}

func TestARepairThatReallyFailsStillUsesUpTheMarkersAttempts(t *testing.T) {
	publishedWithMarkerSetup(t)
	require.NoError(t, storage.MarkIndexStale("a publish was cut short"))
	restoreFree := spool.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 20, nil })
	t.Cleanup(restoreFree)
	indexRepairNotBefore = time.Time{}
	repairMarkedIndexIfDue()
	restoreFree()
	rebuilds := countRebuilds(t, true)

	for i := 0; i < maxIndexStaleAttempts+2; i++ {
		indexRepairNotBefore = time.Time{}
		repairMarkedIndexIfDue()
	}

	assert.Equal(t, maxIndexStaleAttempts, *rebuilds, "the refusal before them did not count, the failures did")
	assert.False(t, storage.IndexMarkedStale())
}

func TestAListingsRepairTheDiskRefusesIsNotAnAttemptAndIsLoggedOnce(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	noSpaceLogLast = map[string]time.Time{}
	var logs syncLog
	t.Cleanup(logging.SetOutput(&logs))
	require.NoError(t, os.Truncate(listingsPath(), 100))
	restoreFree := spool.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 20, nil })
	t.Cleanup(restoreFree)

	for i := 0; i < maxIndexStaleAttempts+3; i++ {
		err := checkListings(0)
		require.ErrorIs(t, err, spool.ErrNoSpace, "look %d", i+1)
		assert.Equal(t, storage.ListingsRepair{}, storage.ReadListingsRepair(), "a refusal leaves no attempt on record")
	}
	for i := 0; i < 3; i++ {
		listingsCheckNotBefore = time.Time{}
		checkListingsIfDue()
	}
	assert.Zero(t, rebuilds.Load())
	assert.True(t, listingsCheckNotBefore.After(time.Now().Add(noSpaceRetryAfter-time.Minute)))
	assert.Equal(t, 1, strings.Count(logs.String(), "refused for lack of disk space"))

	restoreFree()
	require.NoError(t, checkListings(0))
	assert.EqualValues(t, 1, rebuilds.Load(), "repaired once there was room")
	assert.Empty(t, listingsProblem(storage.IndexPath()))
}

func TestAFullDiskDuringTheSortOfScannedGamesIsAnErrorAndNotABadCatalog(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedCatalog(t, catSeed{id: "1000", ratings: 5}, catSeed{id: "1001", ratings: 7}, catSeed{id: "1002"})
	seedPublished(t, assetEntries("a", 2), append(gameEntries("g", 2), scannedEntries("s", 4)...))
	old := scanSortBudget
	scanSortBudget = 1
	t.Cleanup(func() { scanSortBudget = old })
	run, err := storage.NewSpoolRun()
	require.NoError(t, err)
	defer run.Close()
	// What a full disk does to the sort: its run files cannot be written.
	require.NoError(t, os.RemoveAll(run.Dir()))

	scanned, err := scannedGamesForPublish(run, map[string]struct{}{}, 4, 2, false)

	require.Error(t, err, "a publish that cannot write its temporary files stops")
	assert.True(t, isSpoolFailure(err))
	assert.Nil(t, scanned, "and does not fall back to the games already published as if the catalog were bad")
}
