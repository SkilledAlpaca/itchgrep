package cache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/listings"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openFiles is how many listings files are open now: those Open returned minus
// the Close calls. A file closed twice makes it too small, and one never closed
// too large.
func openFiles() int64 {
	o, c := listings.Counts()
	return o - c
}

// logged captures what is logged for the length of the test.
func logged(t *testing.T) *syncBuffer {
	t.Helper()
	b := &syncBuffer{}
	t.Cleanup(logging.SetOutput(b))
	return b
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// republish builds and publishes assets again into the current data directory,
// the way the dataservice does, and gives assets.json a later time so that the
// cache sees a new publish.
func republish(t *testing.T, assets []models.Asset) {
	t.Helper()
	_, err := storage.BuildIndex(assets, storedRates)
	require.NoError(t, err)
	require.NoError(t, storage.PublishIndex())
	require.NoError(t, storage.PutAssets(assets))
	touchAssets(t, time.Now().Add(time.Duration(len(t.Name())+int(time.Now().UnixNano()%1000))*time.Minute))
}

// renamed is listingAssets with the titles changed, a second dataset of the same
// size to swap to.
func renamed(n int, prefix string) []models.Asset {
	out := listingAssets(n)
	for i := range out {
		out[i].Title = prefix + " " + out[i].Title
	}
	return out
}

func titlesOnPage1(t *testing.T, c *Cache) []string {
	t.Helper()
	got, err := c.Find(SearchOptions{Page: 1})
	require.NoError(t, err)
	out := make([]string, len(got.Assets))
	for i, a := range got.Assets {
		out[i] = a.Title
	}
	return out
}

func TestEveryListingsFileOpenedIsClosedExactlyOnce(t *testing.T) {
	settle := func(c *Cache) { c.retiring.Wait() }

	t.Run("retired by a swap and closed with the cache", func(t *testing.T) {
		base := openFiles()
		publishListings(t, listingAssets(300))
		c := refreshed(t)
		require.Equal(t, base+1, openFiles())

		republish(t, renamed(300, "Two"))
		require.NoError(t, c.RefreshDataCache())
		settle(c)
		assert.Equal(t, base+1, openFiles(), "the old file is closed once the swap is done, the new one is open")

		require.NoError(t, c.Close())
		assert.Equal(t, base, openFiles())
		require.NoError(t, c.Close())
		assert.Equal(t, base, openFiles(), "closing again closes nothing again")
	})

	t.Run("a swap waits for the requests on the old file", func(t *testing.T) {
		base := openFiles()
		publishListings(t, listingAssets(300))
		c := refreshed(t)
		v, done := c.view()

		republish(t, renamed(300, "Two"))
		require.NoError(t, c.RefreshDataCache())
		time.Sleep(50 * time.Millisecond)
		assert.Equal(t, base+2, openFiles(), "the old file stays open for the request still reading it")
		_, err := v.src.Range(0, 5)
		require.NoError(t, err)
		done()
		settle(c)
		assert.Equal(t, base+1, openFiles())
		require.NoError(t, c.Close())
		assert.Equal(t, base, openFiles())
	})

	t.Run("a failed index open", func(t *testing.T) {
		base := openFiles()
		publishListings(t, listingAssets(300))
		c := refreshed(t)

		republish(t, renamed(300, "Two"))
		require.NoError(t, os.WriteFile(filepath.Join(storage.IndexPath(), "index_meta.json"), []byte("not json"), 0o644))
		require.Error(t, c.RefreshDataCache())
		settle(c)
		assert.Equal(t, base+1, openFiles(), "the file opened for the failed refresh is closed again")
		require.NoError(t, c.Close())
		assert.Equal(t, base, openFiles())
	})

	t.Run("a file of another build", func(t *testing.T) {
		base := openFiles()
		publishListings(t, listingAssets(300))
		c := refreshed(t)

		republish(t, renamed(300, "Two"))
		other := renamed(300, "Three")
		path := filepath.Join(storage.IndexPath(), listings.FileName)
		require.NoError(t, os.Remove(path))
		require.NoError(t, listings.Write(path, len(other), func(i int) *models.Asset { return &other[i] }, storedRates, listings.NewBuildID()))
		require.NoError(t, c.RefreshDataCache())
		settle(c)
		_, isMem := c.current().src.(*memList)
		require.True(t, isMem, "the other build's file is not used")
		assert.Equal(t, base, openFiles(), "it was closed, and so was the old one")
		require.NoError(t, c.Close())
		assert.Equal(t, base, openFiles())
	})

	t.Run("a document map that cannot be built", func(t *testing.T) {
		base := openFiles()
		publishListings(t, listingAssets(300))
		c := refreshed(t)

		republish(t, renamed(300, "Two"))
		old := mapDocuments
		t.Cleanup(func() { mapDocuments = old })
		mapDocuments = func(bleve.Index, listSource, []int64, *engine, bool, bool) (*docMap, error) {
			return nil, errors.New("the mapping failed")
		}
		require.Error(t, c.RefreshDataCache())
		settle(c)
		assert.Equal(t, base+1, openFiles(), "the file opened for the failed refresh is closed again")
		require.NoError(t, c.Close())
		assert.Equal(t, base, openFiles())
	})
}

func TestTheGCPercentIsLoweredForARefreshAndPutBackHoweverItEnds(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(100))
	publishListings(t, listingAssets(50))
	old := refreshStartHook
	t.Cleanup(func() { refreshStartHook = old })
	var during int
	probe := func() { during = debug.SetGCPercent(33); debug.SetGCPercent(during) }

	for name, c := range map[string]struct {
		hook    func() error
		wantErr bool
	}{
		"success": {func() error { probe(); return nil }, false},
		"error":   {func() error { probe(); return errors.New("refused") }, true},
		"panic":   {func() error { probe(); panic("boom") }, true},
	} {
		t.Run(name, func(t *testing.T) {
			during = 0
			refreshStartHook = c.hook
			cache := NewCache(36)
			t.Cleanup(func() { _ = cache.Close() })

			err := cache.RefreshDataCache()

			assert.Equal(t, c.wantErr, err != nil)
			assert.Equal(t, refreshGCPercent, during, "lowered while the refresh runs")
			assert.Equal(t, 100, debug.SetGCPercent(100), "put back afterward")
		})
	}
}

func TestAnIndexReplacedBetweenTheTwoOpensIsOpenedAgain(t *testing.T) {
	logs := logged(t)
	publishListings(t, listingAssets(300))
	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())

	republish(t, renamed(300, "Two"))
	old := betweenOpensHook
	t.Cleanup(func() { betweenOpensHook = old })
	calls := 0
	betweenOpensHook = func() {
		calls++
		if calls == 1 {
			// A publish lands after listings.dat was opened and before the index is.
			republish(t, renamed(300, "Three"))
		}
	}

	require.NoError(t, c.RefreshDataCache())

	assert.Equal(t, 2, calls, "the first try was thrown away")
	_, isFile := c.current().src.(*listings.File)
	assert.True(t, isFile, "and the second used the file of the index that is there now")
	assert.Contains(t, titlesOnPage1(t, c)[0], "Three")
	assert.Contains(t, logs.String(), "starting over")
}

func TestAListingsFileOfAnotherBuildIsNotUsedWhateverItsCount(t *testing.T) {
	logs := logged(t)
	assets := listingAssets(300)
	publishListings(t, assets)
	path := filepath.Join(storage.IndexPath(), listings.FileName)
	require.NoError(t, os.Remove(path))
	require.NoError(t, listings.Write(path, len(assets), func(i int) *models.Asset { return &assets[i] }, storedRates, listings.NewBuildID()))

	c := refreshed(t)

	_, isMem := c.current().src.(*memList)
	assert.True(t, isMem)
	assert.Contains(t, logs.String(), "another build")
}

func TestAnIndexWithoutABuildIDCountsAsHavingNoListingsFile(t *testing.T) {
	publishListings(t, listingAssets(300))
	idx, err := bleve.Open(storage.IndexPath())
	require.NoError(t, err)
	require.NoError(t, idx.DeleteInternal(storage.BuildIDKey))
	require.NoError(t, idx.Close())

	c := refreshed(t)

	_, isMem := c.current().src.(*memList)
	assert.True(t, isMem)
	assert.Equal(t, "memory", c.Status().Source)
}

func TestTheListingsFileOfTheIndexIsUsed(t *testing.T) {
	publishListings(t, listingAssets(300))
	c := refreshed(t)
	assert.Equal(t, Status{Source: "file"}, c.Status())
}

func TestAStatusOfAnEmptyCacheNamesNoSource(t *testing.T) {
	assert.Equal(t, Status{}, NewCache(36).Status())
}

func TestALargeFallbackIsRefusedWhileSomethingIsServedAndTheOldDataStaysOnline(t *testing.T) {
	logs := logged(t)
	old := largeFallbackBytes
	t.Cleanup(func() { largeFallbackBytes = old })
	publishListings(t, listingAssets(300))
	c := refreshed(t)
	before := titlesOnPage1(t, c)

	// A publish whose listings.dat is gone, with assets.json over the limit.
	republish(t, renamed(300, "Two"))
	require.NoError(t, os.Remove(filepath.Join(storage.IndexPath(), listings.FileName)))
	largeFallbackBytes = 1
	err := c.RefreshDataCache()

	require.ErrorIs(t, err, ErrFallbackRefused)
	assert.Equal(t, before, titlesOnPage1(t, c), "the data being served is still served")
	st := c.Status()
	assert.Equal(t, "file", st.Source)
	assert.Contains(t, st.Refused, "rebuild-index")
	assert.Contains(t, logs.String(), "ERRO")
	assert.Contains(t, logs.String(), "Not loading the new data")
	assert.True(t, c.Ready(), "being ready does not depend on the update")

	// Asking again, with nothing changed, logs nothing more at ERROR.
	n := strings.Count(logs.String(), "Not loading the new data")
	_ = c.RefreshDataCache()
	assert.Equal(t, n, strings.Count(logs.String(), "Not loading the new data"))

	// A publish with a listings.dat that works is loaded, and the refusal goes.
	republish(t, renamed(300, "Three"))
	require.NoError(t, c.RefreshDataCache())
	assert.Equal(t, Status{Source: "file"}, c.Status())
	assert.Contains(t, titlesOnPage1(t, c)[0], "Three")
}

func TestARefusedFallbackIsTriedAgainWhenTheFilesChange(t *testing.T) {
	old := largeFallbackBytes
	t.Cleanup(func() { largeFallbackBytes = old })
	publishListings(t, listingAssets(300))
	c := refreshed(t)
	republish(t, renamed(300, "Two"))
	require.NoError(t, os.Remove(filepath.Join(storage.IndexPath(), listings.FileName)))
	largeFallbackBytes = 1
	require.ErrorIs(t, c.RefreshDataCache(), ErrFallbackRefused)

	// The limit is not what changed: the file is put back, which is a change the
	// refresh key sees, so it is not held to the back-off.
	other := renamed(300, "Two")
	build, _, err := storage.ReadListingsBuild(storage.IndexPath())
	require.NoError(t, err)
	require.NoError(t, listings.Write(filepath.Join(storage.IndexPath(), listings.FileName), len(other), func(i int) *models.Asset { return &other[i] }, storedRates, build))

	require.NoError(t, c.RefreshDataCache())
	assert.Equal(t, "file", c.Status().Source)
}

func TestAFallbackIsAlwaysAllowedWhenNothingIsServed(t *testing.T) {
	old := largeFallbackBytes
	t.Cleanup(func() { largeFallbackBytes = old })
	publishListings(t, listingAssets(300))
	require.NoError(t, os.Remove(filepath.Join(storage.IndexPath(), listings.FileName)))
	largeFallbackBytes = 1

	c := refreshed(t)

	assert.Equal(t, Status{Source: "memory"}, c.Status())
}

func TestASmallFallbackIsAllowedWhileSomethingIsServed(t *testing.T) {
	publishListings(t, listingAssets(300))
	c := refreshed(t)
	republish(t, renamed(300, "Two"))
	require.NoError(t, os.Remove(filepath.Join(storage.IndexPath(), listings.FileName)))

	require.NoError(t, c.RefreshDataCache())

	assert.Equal(t, Status{Source: "memory"}, c.Status())
	assert.Contains(t, titlesOnPage1(t, c)[0], "Two")
}

func TestAStartInFallbackThenAPublishWithAGoodFileMovesToTheFile(t *testing.T) {
	old := largeFallbackBytes
	t.Cleanup(func() { largeFallbackBytes = old })
	publishListings(t, listingAssets(300))
	require.NoError(t, os.Remove(filepath.Join(storage.IndexPath(), listings.FileName)))
	largeFallbackBytes = 1
	c := refreshed(t)
	require.Equal(t, "memory", c.Status().Source)

	republish(t, renamed(300, "Two"))
	require.NoError(t, c.RefreshDataCache())

	assert.Equal(t, "file", c.Status().Source)
	assert.Contains(t, titlesOnPage1(t, c)[0], "Two")
}

func TestADamagedRecordIsLoggedOncePerMinuteNotOncePerPage(t *testing.T) {
	logs := logged(t)
	assets := listingAssets(300)
	publishListings(t, assets)
	c := refreshed(t)
	f := c.current().src.(*listings.File)
	damageListings(t, f.RecordOffset(100)+12)

	for i := 0; i < 5; i++ {
		got, err := c.Find(SearchOptions{Page: 3})
		require.NoError(t, err)
		assert.Len(t, got.Assets, 35)
	}
	for _, opts := range []SearchOptions{{Page: 3, Sort: models.SortTitle}, {Page: 3, Tags: []string{"2d"}}} {
		_, err := c.Find(opts)
		require.NoError(t, err)
	}

	assert.Equal(t, 1, strings.Count(logs.String(), "damaged listing"))
	assert.Contains(t, logs.String(), "ERRO")
}

func TestADamagedRecordOnATextSearchPageLeavesTheRestOfThePage(t *testing.T) {
	assets := listingAssets(300)
	publishListings(t, assets)
	c := refreshed(t)
	f := c.current().src.(*listings.File)
	want, err := c.Find(SearchOptions{Query: "Title", Page: 1})
	require.NoError(t, err)
	require.NotEmpty(t, want.Assets)
	first := want.Assets[0].GameId
	p, ok := f.Pos(first)
	require.True(t, ok)
	damageListings(t, f.RecordOffset(p)+12)

	got, err := c.Find(SearchOptions{Query: "Title", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, want.Total, got.Total)
	assert.Len(t, got.Assets, len(want.Assets)-1)
	for _, a := range got.Assets {
		assert.NotEqual(t, first, a.GameId)
	}
}

func TestARepeatedTagCountsOncePerListingWhicheverWayTheDataIsLoaded(t *testing.T) {
	assets := listingAssets(60)
	for i := range assets {
		assets[i].Tags = append(assets[i].Tags, assets[i].Tags...)
		assets[i].Tags = append(assets[i].Tags, "2d", "2d")
	}
	byPop := append([]models.Asset(nil), assets...)
	e := buildEngine(byPop, storedRates)

	assert.Equal(t, e.tagHistogram(), tagHistogram(byPop))
	assert.Equal(t, e.kindHistograms(), kindHistograms(byPop))
	for tag, n := range tagHistogram(byPop) {
		assert.LessOrEqual(t, n, int64(len(byPop)), "%s is counted once for a listing", tag)
	}
}

func TestASwapUnderLoadThroughTheFileKeepsEveryRequestWorking(t *testing.T) {
	publishListings(t, renamed(400, "One"))
	base := openFiles()
	c := refreshed(t)
	require.Equal(t, "file", c.Status().Source)

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var requests, failures atomic.Int64
	var firstErr atomic.Value
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ctx.Err() == nil; i++ {
				opts := []SearchOptions{
					{Page: 1}, {Page: 2, Sort: models.SortTitle}, {Page: 3, Tags: []string{"2d"}},
					{Query: "Title", Page: 1}, {Page: 1, Kind: models.KindGames}, {Page: 4, Sort: models.SortNew},
				}[(i+w)%6]
				got, err := c.Find(opts)
				requests.Add(1)
				if err != nil || len(got.Assets) == 0 && got.Total > 36*(opts.Page-1) {
					failures.Add(1)
					firstErr.CompareAndSwap(nil, fmt.Sprintf("%+v: %v", opts, err))
				}
			}
		}()
	}
	for swap, prefix := range []string{"Two", "Three", "Four", "Five", "Six"} {
		republish(t, renamed(400, prefix))
		require.NoError(t, c.RefreshDataCache(), "swap %d", swap)
		require.Equal(t, "file", c.Status().Source, "swap %d was published by BuildIndex and has a listings.dat", swap)
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	wg.Wait()

	assert.Zero(t, failures.Load(), "%v", firstErr.Load())
	assert.Greater(t, requests.Load(), int64(50))
	c.retiring.Wait()
	assert.Equal(t, base+1, openFiles(), "only the current file is open")
	require.NoError(t, c.Close())
	assert.Equal(t, base, openFiles())
}

func TestAnUnusableListingsFileIsWarnedAboutOnceWhileItStaysThatWay(t *testing.T) {
	logs := logged(t)
	publishListings(t, listingAssets(300))
	damageListings(t, 20)
	c := refreshed(t)

	assert.Contains(t, logs.String(), "WARN")
	assert.Contains(t, logs.String(), listings.FileName+" in ")
	assert.Contains(t, logs.String(), "reading assets.json instead")

	touchAssets(t, time.Now().Add(3*time.Hour))
	require.NoError(t, c.RefreshDataCache())
	assert.Equal(t, 1, strings.Count(logs.String(), "reading assets.json instead"), "the same fault is not reported again")
}

// countedIndex counts the indexes the cache opens and has not closed.
// bleveIndex names the embedded interface, whose own name is also a method.
type bleveIndex = bleve.Index

type countedIndex struct {
	bleveIndex
	open *atomic.Int64
}

func (c *countedIndex) Close() error {
	c.open.Add(-1)
	return c.bleveIndex.Close()
}

func trackIndexes(t *testing.T) *atomic.Int64 {
	t.Helper()
	var open atomic.Int64
	real := openIndex
	openIndex = func(path string, cfg map[string]interface{}) (bleve.Index, error) {
		idx, err := real(path, cfg)
		if err != nil {
			return nil, err
		}
		open.Add(1)
		return &countedIndex{bleveIndex: idx, open: &open}, nil
	}
	t.Cleanup(func() { openIndex = real })
	return &open
}

func TestAListingsFileThatIsNotThisIndexsLeavesTheMarkerForTheDataService(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, assets []models.Asset){
		"another build": func(t *testing.T, assets []models.Asset) {
			path := filepath.Join(storage.IndexPath(), listings.FileName)
			require.NoError(t, os.Remove(path))
			require.NoError(t, listings.Write(path, len(assets), func(i int) *models.Asset { return &assets[i] }, storedRates, listings.NewBuildID()))
		},
		"damaged": func(t *testing.T, assets []models.Asset) { damageListings(t, 20) },
	} {
		t.Run(name, func(t *testing.T) {
			assets := listingAssets(300)
			publishListings(t, assets)
			damage(t, assets)
			require.False(t, storage.IndexMarkedStale())

			refreshed(t)

			assert.True(t, storage.IndexMarkedStale(), "the dataservice cannot tell that an old listings.dat and its listings.build were restored together")
		})
	}
	t.Run("a good file leaves none", func(t *testing.T) {
		publishListings(t, listingAssets(300))
		refreshed(t)
		assert.False(t, storage.IndexMarkedStale())
	})
	t.Run("no file leaves none", func(t *testing.T) {
		publishListings(t, listingAssets(300))
		require.NoError(t, os.Remove(filepath.Join(storage.IndexPath(), listings.FileName)))
		refreshed(t)
		assert.False(t, storage.IndexMarkedStale(), "the dataservice's own look finds a missing file")
	})
}

func TestARefusalForAListTheFormatCannotHoldSaysRebuildingWillNotHelp(t *testing.T) {
	old := largeFallbackBytes
	t.Cleanup(func() { largeFallbackBytes = old })
	publishListings(t, listingAssets(300))
	c := refreshed(t)
	odd := renamed(300, "Two")
	odd[5].GameId = "not-a-number"
	republish(t, odd)
	largeFallbackBytes = 1

	err := c.RefreshDataCache()

	require.ErrorIs(t, err, ErrFallbackRefused)
	assert.Contains(t, c.Status().Refused, "cannot hold")
	assert.Contains(t, c.Status().Refused, "rebuild-index does not help")
	assert.NotContains(t, c.Status().Refused, "Run rebuild-index")
}

func TestARefusedUpdateClosesTheIndexItOpened(t *testing.T) {
	old := largeFallbackBytes
	t.Cleanup(func() { largeFallbackBytes = old })
	open := trackIndexes(t)
	publishListings(t, listingAssets(300))
	c := refreshed(t)
	require.EqualValues(t, 1, open.Load())
	republish(t, renamed(300, "Two"))
	require.NoError(t, os.Remove(filepath.Join(storage.IndexPath(), listings.FileName)))
	largeFallbackBytes = 1

	require.ErrorIs(t, c.RefreshDataCache(), ErrFallbackRefused)

	assert.EqualValues(t, 1, open.Load(), "only the index being served is open")
}

func TestAnIndexReplacedOnEveryTryClosesWhatEachTryOpened(t *testing.T) {
	open := trackIndexes(t)
	base := openFiles()
	publishListings(t, listingAssets(300))
	c := refreshed(t)
	republish(t, renamed(300, "Two"))
	old := betweenOpensHook
	t.Cleanup(func() { betweenOpensHook = old })
	n := 0
	betweenOpensHook = func() { n++; republish(t, renamed(300, fmt.Sprint("Again", n))) }

	err := c.RefreshDataCache()

	require.ErrorIs(t, err, errReplaced)
	assert.Equal(t, maxReplacedTries, n)
	assert.EqualValues(t, 1, open.Load(), "every index a try opened was closed")
	assert.Equal(t, base+1, openFiles(), "and so was every listings file")
}

func TestALikeSearchFromAListingThatCannotBeReadAnswersAsForAnIdThatIsNotThere(t *testing.T) {
	assets := listingAssets(300)
	publishListings(t, assets)
	c := refreshed(t)
	f := c.current().src.(*listings.File)
	id := f.ID(10)
	damageListings(t, f.RecordOffset(10)+12)

	for name, opts := range map[string]SearchOptions{
		"the engine": {Like: id, Page: 1},
		"the index":  {Like: id, Query: "Title", Page: 1},
	} {
		got, err := c.Find(opts)
		require.NoError(t, err, name)
		assert.Empty(t, got.Assets, name)
		assert.Zero(t, got.Total, name)
	}
	_, err := c.Find(SearchOptions{Like: "999999999", Page: 1})
	assert.NoError(t, err, "as for an id that is not there")
}
