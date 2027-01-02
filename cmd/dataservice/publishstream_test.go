package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync"
	"testing"
	"time"

	"itchgrep/internal/spool"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spoolFolderEmpty fails the test when a publish left temporary files behind.
func spoolFolderEmpty(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(spool.Root(storage.Dir()))
	if os.IsNotExist(err) {
		return
	}
	require.NoError(t, err)
	var left []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".lock") {
			left = append(left, e.Name())
		}
	}
	assert.Empty(t, left, "the temporary files were removed")
}

func publishedIDs(t *testing.T) []string {
	t.Helper()
	all, err := storage.GetAssets()
	require.NoError(t, err)
	return ids(all)
}

func withFreeBytes(t *testing.T, free uint64) {
	t.Helper()
	restore := spool.SetFreeBytesForTest(func(string) (uint64, error) { return free, nil })
	t.Cleanup(restore)
}

// seedForPublish publishes a small list and returns what it holds.
func seedForPublish(t *testing.T) []string {
	t.Helper()
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("a", 3), append(gameEntries("g", 4), scannedEntries("s", 3)...))
	all, err := storage.GetAssets()
	require.NoError(t, err)
	_, err = storage.BuildIndex(all, ratesSource())
	require.NoError(t, err)
	require.NoError(t, storage.PublishIndex())
	return publishedIDs(t)
}

func TestAFailureAtEachStepOfAGamesPublishLeavesThePublishedDataUsableAndNoTemporaryFiles(t *testing.T) {
	steps := map[string]func(t *testing.T){
		"the index build": func(t *testing.T) {
			orig := buildIndex
			t.Cleanup(func() { buildIndex = orig })
			buildIndex = func(storage.AssetSource, money.Rates) (int, error) { return 0, errors.New("build failed") }
		},
		"the index publish": func(t *testing.T) {
			orig := publishIndex
			t.Cleanup(func() { publishIndex = orig })
			publishIndex = func() error { return errors.New("publish failed") }
		},
		"the assets write": func(t *testing.T) {
			orig := putAssets
			t.Cleanup(func() { putAssets = orig })
			putAssets = func(storage.AssetSource) error { return errors.New("put failed") }
		},
	}
	for name, inject := range steps {
		t.Run(name, func(t *testing.T) {
			before := seedForPublish(t)
			inject(t)

			_, err := publishGames(gamesResult{games: gameEntries("n", 6), totalGames: 100, pages: 2})

			require.Error(t, err)
			spoolFolderEmpty(t)
			if name != "the assets write" {
				assert.Equal(t, before, publishedIDs(t), "assets.json is the one that was published")
			}
			_, err = storage.GetAssets()
			assert.NoError(t, err)
			assert.True(t, indexHolds(t, "a0") || storage.IndexMarkedStale(), "the index is usable, or the marker has the next start repair it")
		})
	}
}

func TestAFailureAtEachStepOfACatalogPublishLeavesNoTemporaryFiles(t *testing.T) {
	cases := map[string]func(t *testing.T){
		"the index build": func(t *testing.T) {
			orig := buildIndex
			t.Cleanup(func() { buildIndex = orig })
			buildIndex = func(storage.AssetSource, money.Rates) (int, error) { return 0, errors.New("build failed") }
		},
		"the index publish": func(t *testing.T) {
			orig := publishIndex
			t.Cleanup(func() { publishIndex = orig })
			publishIndex = func() error { return errors.New("publish failed") }
		},
		"the assets write": func(t *testing.T) {
			orig := putAssets
			t.Cleanup(func() { putAssets = orig })
			putAssets = func(storage.AssetSource) error { return errors.New("put failed") }
		},
	}
	for name, inject := range cases {
		t.Run(name, func(t *testing.T) {
			before := seedForPublish(t)
			seedCatalog(t, catSeed{id: "1000", ratings: 5}, catSeed{id: "1001"})
			inject(t)

			err := catalogPublishCommand(nil, context.Background())

			require.Error(t, err)
			spoolFolderEmpty(t)
			if name != "the assets write" {
				assert.Equal(t, before, publishedIDs(t))
			}
		})
	}
}

func TestAFailureWhileRebuildingTheIndexFromAssetsJSONLeavesNoTemporaryFilesAndTheListIntact(t *testing.T) {
	before := seedForPublish(t)
	orig := buildIndex
	t.Cleanup(func() { buildIndex = orig })
	buildIndex = func(storage.AssetSource, money.Rates) (int, error) { return 0, errors.New("build failed") }

	require.Error(t, rebuildIndexOffline())

	spoolFolderEmpty(t)
	assert.Equal(t, before, publishedIDs(t))
	assert.False(t, storage.IndexMarkedStale(), "nothing was written, so nothing is marked")
}

func TestEveryPublishPathRefusesWithAClearErrorWhenThereIsNotEnoughDiskAndKeepsTheDataOnline(t *testing.T) {
	paths := map[string]func() error{
		"games publish": func() error {
			_, err := publishGames(gamesResult{games: gameEntries("n", 6), totalGames: 100, pages: 2})
			return err
		},
		"catalog publish": func() error { return catalogPublishCommand(nil, context.Background()) },
		"catalog publish with -remove-scanned": func() error {
			return catalogPublishCommand([]string{"-remove-scanned"}, context.Background())
		},
		"rebuild-index": rebuildIndexOffline,
		"crawl publish": func() error {
			return publishCrawl(assetEntries("a", 3), nil, nil)
		},
	}
	for name, run := range paths {
		t.Run(name, func(t *testing.T) {
			before := seedForPublish(t)
			seedCatalog(t, catSeed{id: "1000", ratings: 5})
			withFreeBytes(t, 1<<20)

			err := run()

			require.Error(t, err)
			assert.ErrorIs(t, err, spool.ErrNoSpace)
			assert.Contains(t, err.Error(), "free")
			spoolFolderEmpty(t)
			assert.Equal(t, before, publishedIDs(t), "the published data is untouched")
			assert.True(t, indexHolds(t, "a0"), "and the index is still the one that was serving")
			assert.False(t, storage.IndexMarkedStale())
		})
	}
}

func TestTheTemporaryFilesOfAProcessThatDiedAreRemovedAtTheNextPublishAndAStartOneStillRunningKeepsItsOwn(t *testing.T) {
	seedForPublish(t)
	dead := filepath.Join(spool.Root(storage.Dir()), "run-4242-1")
	require.NoError(t, os.MkdirAll(dead, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dead, "list"), make([]byte, 4096), 0o644))
	require.NoError(t, os.WriteFile(dead+".lock", nil, 0o644))

	live, err := storage.NewSpoolRun()
	require.NoError(t, err)
	defer live.Close()
	require.NoError(t, os.WriteFile(live.Path("keep"), []byte("x"), 0o644))

	unlock, err := storage.LockPublish("test", 0)
	require.NoError(t, err)
	unlock()

	assert.NoDirExists(t, dead, "taking the publish lock removed what the dead process left")
	assert.FileExists(t, live.Path("keep"), "and the folder of a process that is running was not touched")
}

// TestAPublishDoesNotHoldTheListInMemory publishes a list far larger than the
// heap it is allowed and checks the peak: the rebuild reads assets.json one
// listing at a time and keeps only small fixed-size keys.
func TestAPublishDoesNotHoldTheListInMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 150 MB list")
	}
	fakePhases(t, nil, nil)
	const n = 120000
	desc := strings.Repeat("A long description that is mostly text nobody reads in a heap. ", 18)
	big := make([]models.Asset, 0, n)
	for i := 0; i < n; i++ {
		big = append(big, models.Asset{
			GameId: fmt.Sprint(1000 + i), Title: fmt.Sprintf("Title %d", i), Author: fmt.Sprint("author", i%5000),
			Description: desc + fmt.Sprint(i), Link: fmt.Sprintf("https://a%d.itch.io/g%d", i%5000, i),
			Tags: []string{"a", "b", fmt.Sprint("t", i%50)}, InvPopularity: int64(i), Kind: models.KindGames,
		})
	}
	require.NoError(t, storage.PutAssets(big))
	info, err := os.Stat(filepath.Join(storage.Dir(), storage.DataFileName))
	require.NoError(t, err)
	dataSize := uint64(info.Size())
	big = nil
	runtime.GC()

	var mu sync.Mutex
	var peak uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		// The heap the last collection found live: garbage that is not collected
		// yet is not in it, so the default collector pacing does not inflate the
		// figure and the test needs no tuned one.
		sample := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
		for {
			metrics.Read(sample)
			mu.Lock()
			if sample[0].Value.Kind() == metrics.KindUint64 {
				peak = max(peak, sample[0].Value.Uint64())
			}
			mu.Unlock()
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()

	require.NoError(t, rebuildIndexOffline())
	close(stop)
	<-done

	mu.Lock()
	defer mu.Unlock()
	t.Logf("assets.json %d MiB; peak live heap %d MiB", dataSize>>20, peak>>20)
	// The index being built holds one batch of documents in memory whatever the
	// size of the list, so the margin grows with the list: this list peaks at
	// 0.6 of its size and the code that read the whole list at 1.7 times it; at
	// 2 million listings the first is a small part of the data and the second
	// several times it.
	assert.Less(t, peak, dataSize*4/5, "the peak live heap is far below the size of the data")
	spoolFolderEmpty(t)
}
