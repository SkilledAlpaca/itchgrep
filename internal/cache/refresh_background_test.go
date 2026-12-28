package cache

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/storage"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gatedOpen is an opener that waits for release before opening the real index,
// and counts the opens it was asked for.
func gatedOpen(t *testing.T, release <-chan struct{}) *atomic.Int64 {
	t.Helper()
	real := openIndex
	var calls atomic.Int64
	withOpener(t, func(path string, cfg map[string]interface{}) (bleve.Index, error) {
		calls.Add(1)
		<-release
		return real(path, cfg)
	})
	return &calls
}

// expire makes the cache check storage on the next request.
func expire(c *Cache) {
	c.expiryCheckMu.Lock()
	c.lastExpiryCheck = time.Time{}
	c.expiryCheckMu.Unlock()
}

// publishRenamed replaces the published files with a dataset whose asset 2 is
// named differently, stamped later than anything loaded.
func publishRenamed(t *testing.T, c *Cache, title string, at time.Time) {
	t.Helper()
	assets := fixtures()
	assets[1].Title = title
	require.NoError(t, storage.PutAssets(assets))
	replaceIndexDir(t, assets)
	touchAssets(t, at)
	expire(c)
}

func TestARefreshNeverMakesARequestWaitOnceADatasetIsLoaded(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	release := make(chan struct{})
	calls := gatedOpen(t, release)
	publishRenamed(t, c, "Giraffe Sprite Pack", time.Now().Add(time.Minute))

	start := time.Now()
	c.EnsureFresh()
	got, err := c.Find(SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ids(got), "the loaded dataset answers while the new one loads")
	assert.Less(t, time.Since(start), time.Second)
	require.Eventually(t, func() bool { return calls.Load() == 1 }, 5*time.Second, 5*time.Millisecond)

	for range 20 {
		expire(c)
		c.EnsureFresh()
	}
	time.Sleep(50 * time.Millisecond)
	assert.EqualValues(t, 1, calls.Load(), "one refresh runs at a time")

	close(release)
	require.Eventually(t, func() bool {
		res, err := c.Find(SearchOptions{Query: "giraffe", Page: 1})
		return err == nil && len(res.Assets) == 1
	}, 10*time.Second, 10*time.Millisecond, "the next dataset is served once its load finishes")
	got, err = c.Find(SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	assert.Empty(t, got.Assets)
}

func TestTheFirstDatasetIsWaitedFor(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := fixtures()
	require.NoError(t, storage.PutAssets(assets))
	replaceIndexDir(t, assets)

	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.False(t, c.Ready())
	c.EnsureFresh()
	assert.True(t, c.Ready(), "with nothing to serve meanwhile, the request that notices loads it")
}

func TestNothingLoadedAndNothingPublishedStaysNotReady(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	c := NewCache(36)
	c.EnsureFresh()
	assert.False(t, c.Ready())
	_, err := c.Find(SearchOptions{Query: "zebra", Page: 1})
	assert.ErrorIs(t, err, ErrNotReady)
	assert.True(t, c.DataUpdatedTime().IsZero(), "/readyz stays 503")
}

func TestABrokenBackgroundRefreshIsRecordedBackedOffAndKeepsServing(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	touchAssets(t, time.Now().Add(time.Minute))
	require.NoError(t, writeFile(storage.Dir()+"/"+storage.DataFileName, "not json{{{"))
	touchAssets(t, time.Now().Add(2*time.Minute))
	expire(c)

	c.EnsureFresh()
	require.Eventually(t, func() bool {
		c.refreshMu.Lock()
		defer c.refreshMu.Unlock()
		return c.failErr != nil && !c.refreshing
	}, 5*time.Second, 5*time.Millisecond, "the failure is recorded")
	assert.True(t, c.Ready())
	got, err := c.Find(SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ids(got))

	expire(c)
	assert.ErrorIs(t, c.RefreshDataCache(), ErrBackedOff, "the same files are left alone")
}

// closeSpy counts the closes of an index.
type closeSpy struct {
	indexAPI
	closed atomic.Int64
}

func (s *closeSpy) Close() error {
	s.closed.Add(1)
	return s.indexAPI.Close()
}

func TestTheOldIndexIsClosedOnlyWhenItsLastRequestIsDone(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	spy := &closeSpy{indexAPI: c.cur.index}
	c.cur.index = spy
	blk := newBlockIndex(spy)
	c.cur.index = blk

	held := findAsync(context.Background(), c, "zebra")
	blk.waitStarted(t, 1)

	publishRenamed(t, c, "Giraffe Sprite Pack", time.Now().Add(time.Minute))
	require.NoError(t, c.RefreshDataCache())
	got, err := c.Find(SearchOptions{Query: "giraffe", Page: 1})
	require.NoError(t, err)
	assert.Len(t, got.Assets, 1, "the new dataset is live")

	time.Sleep(100 * time.Millisecond)
	assert.EqualValues(t, 0, spy.closed.Load(), "a request is still reading the old index")
	close(blk.release)
	res := <-held
	require.NoError(t, res.err)
	assert.Equal(t, []string{"2"}, ids(res.res), "and it finishes on the dataset it started with")
	require.Eventually(t, func() bool { return spy.closed.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
}

func TestTheOldIndexIsClosedWhenItsLastRequestPanics(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	spy := &closeSpy{indexAPI: c.cur.index}
	c.cur.index = spy

	func() {
		defer func() { _ = recover() }()
		_, done := c.view()
		defer done()
		publishRenamed(t, c, "Giraffe Sprite Pack", time.Now().Add(time.Minute))
		require.NoError(t, c.RefreshDataCache())
		panic("a handler blew up")
	}()
	require.Eventually(t, func() bool { return spy.closed.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
}

func TestCloseWaitsForARequestStillUsingTheIndex(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	v, done := c.view()
	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()
	select {
	case <-closed:
		t.Fatal("Close returned under a request that still reads the index")
	case <-time.After(100 * time.Millisecond):
	}
	_, err := v.find(context.Background(), SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	done()
	require.NoError(t, <-closed)
}

func TestARequestKeepsOneDatasetAcrossSwaps(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	v, done := c.view()
	defer done()
	first := v.dataUpdatedTime

	publishRenamed(t, c, "Giraffe Sprite Pack", time.Now().Add(time.Minute))
	require.NoError(t, c.RefreshDataCache())

	assert.True(t, v.dataUpdatedTime.Equal(first))
	res, err := v.find(context.Background(), SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ids(res), "the view still answers from its own index and asset list")
	assert.Equal(t, "Zebra Sprite Pack", res.Assets[0].Title)
	assert.False(t, c.DataUpdatedTime().Equal(first), "while the cache itself has moved on")
}
