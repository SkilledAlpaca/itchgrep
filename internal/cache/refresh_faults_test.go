package cache

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func panickingOpen(calls *int) func(string, map[string]interface{}) (bleve.Index, error) {
	return func(string, map[string]interface{}) (bleve.Index, error) {
		*calls++
		panic("assertion failed: Page expected to be: 8")
	}
}

// replaceIndexDir publishes a new index directory the way the dataservice does:
// a different directory at the same path, so the cache cannot reuse its open one.
// The old directory is moved aside, not deleted: ext4 gives a deleted file's inode
// to the next file created, and the new index would then pass for the old one.
func replaceIndexDir(t *testing.T, assets []models.Asset) {
	t.Helper()
	if err := os.Rename(storage.IndexPath(), filepath.Join(t.TempDir(), "replaced")); err != nil {
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	index, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	for _, a := range assets {
		require.NoError(t, index.Index(a.GameId, models.NewIndexedAsset(a, priceUSD(a))))
	}
	require.NoError(t, index.Close())
}

func touchAssets(t *testing.T, when time.Time) {
	t.Helper()
	require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.DataFileName), when, when))
}

func withOpener(t *testing.T, f func(string, map[string]interface{}) (bleve.Index, error)) {
	t.Helper()
	orig := openIndex
	openIndex = f
	t.Cleanup(func() { openIndex = orig })
}

func TestAPanickingIndexOpenAtStartIsAnErrorAndALaterGoodPublishLoads(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := fixtures()
	require.NoError(t, storage.PutAssets(assets))
	replaceIndexDir(t, assets)

	var calls int
	orig := openIndex
	withOpener(t, panickingOpen(&calls))

	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	var err error
	require.NotPanics(t, func() { err = c.RefreshDataCache() })
	require.Error(t, err)
	assert.False(t, c.Ready())
	_, ferr := c.Find(SearchOptions{Query: "zebra", Page: 1})
	assert.ErrorIs(t, ferr, ErrNotReady)

	openIndex = orig
	replaceIndexDir(t, assets)
	touchAssets(t, time.Now().Add(time.Minute))
	require.NoError(t, c.RefreshDataCache(), "a good publish loads without a restart")
	assert.True(t, c.Ready())
}

func TestAPanickingIndexOpenOnARunningCacheKeepsServingAndDoesNotStallRequests(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	assets := fixtures()
	replaceIndexDir(t, assets)
	touchAssets(t, time.Now().Add(time.Minute))

	// The refresh runs in the background, so the opener counts atomically and the
	// test waits for what it did rather than for EnsureFresh to return.
	var calls atomic.Int64
	real := panickingOpen(new(int))
	withOpener(t, func(path string, cfg map[string]interface{}) (bleve.Index, error) {
		calls.Add(1)
		return real(path, cfg)
	})
	settled := func(n int64) func() bool {
		return func() bool {
			c.refreshMu.Lock()
			defer c.refreshMu.Unlock()
			return calls.Load() == n && !c.refreshing
		}
	}

	expire(c)
	require.NotPanics(t, func() { c.EnsureFresh() })
	require.Eventually(t, settled(1), 5*time.Second, 5*time.Millisecond)
	touchAssets(t, time.Now().Add(2*time.Minute))
	start0 := time.Now()
	expire(c)
	c.EnsureFresh()
	time.Sleep(100 * time.Millisecond)
	assert.EqualValues(t, 1, calls.Load(), "the file the open panicked on is not opened again, even after the files changed")
	assert.Less(t, time.Since(start0), time.Second, "no wait on the lock the panic left held")
	replaceIndexDir(t, assets)
	touchAssets(t, time.Now().Add(3*time.Minute))
	expire(c)
	c.EnsureFresh()
	require.Eventually(t, settled(2), 5*time.Second, 5*time.Millisecond, "a replaced index directory is a new file and is tried")
	assert.True(t, c.Ready(), "the loaded data keeps serving")
	got, err := c.Find(SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ids(got))

	start := time.Now()
	for range 50 {
		expire(c)
		c.EnsureFresh()
	}
	time.Sleep(100 * time.Millisecond)
	assert.EqualValues(t, 2, calls.Load(), "the same broken files are not opened again")
	assert.Less(t, time.Since(start), time.Second)
}

func TestABrokenPublishIsNotReparsedUntilItChangesOrTheBackoffPasses(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	path := filepath.Join(storage.Dir(), storage.DataFileName)
	require.NoError(t, os.WriteFile(path, []byte("not json{{{"), 0o644))

	err := c.RefreshDataCache()
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrBackedOff, "the first failure is a real attempt")

	require.NoError(t, os.Chtimes(path, time.Now(), time.Now()))
	again := c.RefreshDataCache()
	assert.NotErrorIs(t, again, ErrBackedOff, "a changed file is tried at once")

	back := c.RefreshDataCache()
	assert.ErrorIs(t, back, ErrBackedOff, "the same file is left alone")

	c.failAt = c.failAt.Add(-c.failDelay)
	before := c.failDelay
	assert.NotErrorIs(t, c.RefreshDataCache(), ErrBackedOff, "after the wait it is tried again")
	assert.Equal(t, min(before*2, refreshBackoffMax), c.failDelay, "and the wait doubles")

	for range 10 {
		c.failAt = c.failAt.Add(-c.failDelay)
		_ = c.RefreshDataCache()
	}
	assert.Equal(t, refreshBackoffMax, c.failDelay, "up to about a minute")

	good := fixtures()
	require.NoError(t, storage.PutAssets(good))
	require.NoError(t, c.RefreshDataCache(), "a repaired file loads at once")
}

func TestAFuturePublishTimeDoesNotPinTheCacheToIt(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	future := time.Now().Add(48 * time.Hour)
	touchAssets(t, future)
	c.lastExpiryCheck = time.Time{}
	require.True(t, c.IsCacheExpired())
	require.NoError(t, c.RefreshDataCache())
	assert.True(t, c.DataUpdatedTime().After(time.Now().Add(24*time.Hour)))

	c.lastExpiryCheck = time.Time{}
	assert.False(t, c.IsCacheExpired(), "loaded once, no reload loop")

	touchAssets(t, time.Now().Add(-time.Minute))
	c.lastExpiryCheck = time.Time{}
	assert.True(t, c.IsCacheExpired(), "a later publish is loaded although its time is earlier")
	require.NoError(t, c.RefreshDataCache())
	c.lastExpiryCheck = time.Time{}
	assert.False(t, c.IsCacheExpired(), "a time that went backward loads once and stops")
}

func TestUnreadableMetadataKeepsTheLastGoodValues(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := fixtures()
	require.NoError(t, storage.PutAssets(assets))
	require.NoError(t, storage.PutTags([]models.Tag{{Slug: "pixel-art", Count: 9}, {Slug: "unreleased"}}))
	rates := money.Fallback()
	rates.Date = "2026-01-02"
	require.NoError(t, storage.PutRates(rates))
	require.NoError(t, storage.PutStats(models.Stats{Indexed: 77}))
	replaceIndexDir(t, assets)

	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	require.True(t, c.HasTag("unreleased"))
	wantStats, wantRates := c.Stats(), c.Rates()
	require.Equal(t, int64(77), wantStats.Indexed)
	require.Equal(t, "2026-01-02", wantRates.Date)

	for _, name := range []string{storage.TagsFileName, storage.StatsFileName, storage.RatesFileName} {
		require.NoError(t, os.WriteFile(filepath.Join(storage.Dir(), name), []byte("not json{{{"), 0o644))
	}
	touchAssets(t, time.Now().Add(time.Minute))
	require.NoError(t, c.RefreshDataCache())
	assert.True(t, c.HasTag("unreleased"), "tags kept")
	assert.Equal(t, []string{"pixel-art", "unreleased"}, c.TagSlugs())
	assert.Equal(t, wantStats, c.Stats())
	assert.Equal(t, wantRates, c.Rates())

	require.NoError(t, os.Remove(filepath.Join(storage.Dir(), storage.TagsFileName)))
	touchAssets(t, time.Now().Add(2*time.Minute))
	require.NoError(t, c.RefreshDataCache())
	assert.False(t, c.HasTag("unreleased"), "a file that is gone clears what it fed")
}

func TestAnUnreadableMetadataFileIsLoggedOnceNotAtEveryRefresh(t *testing.T) {
	c := loadedCacheWithTags(t, []models.Tag{{Slug: "pixel-art", Count: 9}})
	require.NoError(t, os.WriteFile(filepath.Join(storage.Dir(), storage.TagsFileName), []byte("not json{{{"), 0o644))
	for i := range 3 {
		touchAssets(t, time.Now().Add(time.Duration(i+1)*time.Minute))
		require.NoError(t, c.RefreshDataCache())
	}
	assert.Len(t, c.warned, 1)
}
