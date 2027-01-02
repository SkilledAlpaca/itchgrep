package cache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"itchgrep/internal/listings"
	"itchgrep/internal/storage"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolterrors "go.etcd.io/bbolt/errors"
)

func TestAPageThatLeftADamagedListingOutIsUncacheableAndAsksForOneRepair(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	publishListings(t, listingAssets(300))
	c := refreshed(t)
	require.False(t, c.Uncacheable())
	require.False(t, storage.IndexMarkedStale())
	f := c.current().src.(*listings.File)
	damageListings(t, f.RecordOffset(100)+12)

	for i := 0; i < 5; i++ {
		_, err := c.Find(SearchOptions{Page: 3})
		require.NoError(t, err)
	}

	assert.True(t, c.Uncacheable(), "what shows the short page must not be kept")
	assert.True(t, storage.IndexMarkedStale(), "the dataservice is asked to rebuild listings.dat now, not at its next six-hourly look")
	assert.Equal(t, 1, c.listingsMarks, "once, however many pages meet the damage")

	// The repair publishes a new dataset, which is whole.
	republish(t, listingAssets(300))
	require.NoError(t, c.RefreshDataCache())
	assert.False(t, c.Uncacheable())
}

func TestADetailsFileThatCannotBeUsedTurnsTheDetailsOffAndAsksForARepair(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	publishListings(t, listingAssets(300))
	require.NoError(t, os.WriteFile(filepath.Join(storage.IndexPath(), listings.DetailsFileName), []byte("not a details file"), 0o644))

	c := refreshed(t)

	assert.True(t, c.DetailsOff())
	assert.True(t, c.Uncacheable())
	assert.True(t, storage.IndexMarkedStale())
	assert.Equal(t, 1, c.listingsMarks)

	require.NoError(t, os.Remove(filepath.Join(storage.IndexPath(), listings.DetailsFileName)))
	require.NoError(t, c.RefreshDataCache())
}

func TestASegmentCutShortUnderARunningIndexIsAnErrorForTheRequestAndMarksTheIndex(t *testing.T) {
	publishListings(t, listingAssets(300))
	c := refreshed(t)
	segs, err := filepath.Glob(filepath.Join(storage.IndexPath(), "store", "*.zap"))
	require.NoError(t, err)
	require.NotEmpty(t, segs)
	for _, s := range segs {
		fi, err := os.Stat(s)
		require.NoError(t, err)
		require.NoError(t, os.Truncate(s, fi.Size()/3))
	}

	require.NotPanics(t, func() {
		_, err = c.Find(SearchOptions{Query: "Title", Page: 1})
	})
	require.Error(t, err, "a read past the end of a mapped segment is a fault, which would have ended the process")
	assert.True(t, storage.IndexMarkedStale())
	assert.Equal(t, 1, c.listingsMarks)

	_, err = c.Find(SearchOptions{Query: "Title", Page: 2})
	assert.ErrorIs(t, err, errIndexFault, "the damaged index is not searched again")
	assert.Equal(t, 1, c.listingsMarks, "and asks for nothing more")
}

// stubIndex stands in for the bleve index, whose search panics with what it is
// given.
type stubIndex struct {
	indexIface
	panicWith any
}

// indexIface names the embedded interface so its field does not clash with the
// Index method.
type indexIface = bleve.Index

func (s stubIndex) SearchInContext(context.Context, *bleve.SearchRequest) (*bleve.SearchResult, error) {
	panic(s.panicWith)
}

// memFault is what debug.SetPanicOnFault panics with: a runtime error that knows
// the address it faulted at.
type memFault struct{}

func (memFault) Error() string {
	return "runtime error: invalid memory address or nil pointer dereference"
}

func (memFault) RuntimeError() {}

func (memFault) Addr() uintptr { return 0x1000 }

func TestOnlyAMemoryFaultInASearchMarksTheIndexAndAnyOtherPanicPassesThrough(t *testing.T) {
	t.Run("a memory fault", func(t *testing.T) {
		publishListings(t, listingAssets(50))
		c := refreshed(t)
		c.current().index = stubIndex{indexIface: c.current().index, panicWith: memFault{}}

		_, err := c.Find(SearchOptions{Query: "Title", Page: 1})

		require.Error(t, err)
		assert.True(t, c.current().indexFault.Load())
		assert.True(t, storage.IndexMarkedStale())
	})
	t.Run("a bug", func(t *testing.T) {
		publishListings(t, listingAssets(50))
		c := refreshed(t)
		c.current().index = stubIndex{indexIface: c.current().index, panicWith: errors.New("a code bug")}

		assert.Panics(t, func() { _, _ = c.Find(SearchOptions{Query: "Title", Page: 1}) }, "left for the server to recover that one request")
		assert.False(t, c.current().indexFault.Load(), "one bad query must not shut search off")
		assert.False(t, storage.IndexMarkedStale())
		assert.Equal(t, 0, c.listingsMarks)
	})
}

func TestDamageReadFromARetiringDatasetDoesNotMarkTheFreshOne(t *testing.T) {
	publishListings(t, listingAssets(300))
	f, _, err := listings.Open(filepath.Join(storage.IndexPath(), listings.FileName))
	require.NoError(t, err)
	off := f.RecordOffset(100) + 12
	require.NoError(t, f.Close())
	damageListings(t, off)
	c := refreshed(t)
	old := c.current()
	oldFile := old.src.(*listings.File)
	_, done := c.view()
	republish(t, listingAssets(300))
	require.NoError(t, c.RefreshDataCache())
	fresh := c.current()
	require.NotSame(t, old, fresh)

	_, err = oldFile.Get([]int32{100})
	done()

	require.NoError(t, err)
	assert.True(t, old.damaged.Load())
	assert.False(t, fresh.damaged.Load(), "the fresh dataset is whole")
	assert.False(t, c.Uncacheable())
}

func TestAPlainIndexOpenErrorLeavesTheMarkerButATimeoutOrAMissingFileDoesNot(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		mark bool
	}{
		"a truncated segment": {errors.New("error opening segment: unexpected EOF"), true},
		"the lock is held":    {bolterrors.ErrTimeout, false},
		"no file":             {os.ErrNotExist, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DATA_DIR", t.TempDir())
			publishListings(t, listingAssets(300))
			withOpener(t, func(string, map[string]interface{}) (bleve.Index, error) { return nil, tc.err })

			c := NewCache(36)
			t.Cleanup(func() { _ = c.Close() })
			require.Error(t, c.RefreshDataCache())

			assert.Equal(t, tc.mark, storage.IndexMarkedStale())
			assert.False(t, storage.IndexStaleObsolete(), "it names the file that would not open")
		})
	}
}
