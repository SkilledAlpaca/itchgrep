package cache

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
)

// textRequest is randomRequest with a text query, drawn from words the generated
// catalog's titles use, a typo and a phrase among them.
func textRequest(rng *rand.Rand, assets []models.Asset) SearchOptions {
	o := randomRequest(rng, assets)
	words := []string{"pixel", "sword", "forest", "tile", "icons", "robot", "castle", "zebra", "pixl", "music", "loop", "alpha", "qzxwv"}
	o.Query = words[rng.Intn(len(words))]
	for k := rng.Intn(3); k > 0; k-- {
		o.Query += " " + words[rng.Intn(len(words))]
	}
	if rng.Intn(8) == 0 {
		o.Query = `"` + o.Query + `"`
	}
	return o
}

// TestTextSearchIsAPlainBleveSearchToTheLastTie holds a text search to what one
// plain bleve search sorting by the index's own fields answers: the same ids in
// the same order, ties included, the same total and the same sidebar. The
// catalog has the ties real data has (a page of 36 shares a popularity, titles
// repeat, prices and stamps are shared), so everything past the sort key is the
// index's document order.
func TestTextSearchIsAPlainBleveSearchToTheLastTie(t *testing.T) {
	assets := parityAssets(77, 3000, false)
	c := newLoadedCacheFromAssets(t, 36, assets)
	rng := rand.New(rand.NewSource(5))
	var compared, tied int
	for n := 0; n < 2400; n++ {
		opts := textRequest(rng, assets)
		desc := fmt.Sprintf("#%d %+v", n, opts)
		got, err := c.Find(opts)
		require.NoError(t, err, desc)
		resolved := c.resolvePriceRange(opts, c.cur.hasPriceBands)
		want, err := c.referenceSearch(resolved)
		require.NoError(t, err, desc)

		assert.Equal(t, ids(want), ids(got), desc)
		assert.Equal(t, want.Total, got.Total, desc)
		assert.Equal(t, want.AnyWordFallback, got.AnyWordFallback, desc)
		assert.Equal(t, want.LikeTitle, got.LikeTitle, desc)
		if !opts.NoFacets {
			assert.Equal(t, tagList(want), tagList(got), "sidebar: "+desc)
		}
		if len(got.Assets) > 1 {
			compared++
			keys := sortKeys(got, opts.resolvedSort())
			for i := 1; i < len(keys); i++ {
				if keys[i] == keys[i-1] {
					tied++
					break
				}
			}
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	assert.Greater(t, compared, 300, "most requests must have answers to compare")
	assert.Greater(t, tied, 100, "and many of them must contain a tie, or this proves nothing about ties")
}

// TestTextSearchWithoutConvertedPricesOrFirstSeenSortsLikeTheIndexDid is the
// same over an index published before PriceUSD and FirstSeenUnix existed: the
// index sorted every document equal under those two orderings and left them in
// popularity order, and so does the cache, although it knows the prices.
func TestTextSearchWithoutConvertedPricesOrFirstSeenSortsLikeTheIndexDid(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := parityAssets(31, 800, false)
	require.NoError(t, storage.PutAssets(assets))
	legacyIndex(t, assets)
	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	require.False(t, c.HasPriceBands())
	require.False(t, c.HasKind())

	for _, sortKey := range []string{"", models.SortPopular, models.SortTitle, models.SortPrice, models.SortRecent, models.SortNew} {
		for _, q := range []string{"pixel", "sword forest", "robot castle tile", "zebra"} {
			for page := int64(1); page <= 3; page++ {
				opts := SearchOptions{Query: q, Sort: sortKey, Page: page}
				desc := fmt.Sprintf("%+v", opts)
				got, err := c.Find(opts)
				require.NoError(t, err, desc)
				want, err := c.referenceSearch(c.resolveForTest(opts))
				require.NoError(t, err, desc)
				assert.Equal(t, ids(want), ids(got), desc)
				assert.Equal(t, want.Total, got.Total, desc)
			}
		}
	}
}

// resolveForTest is the adjustment Find makes before choosing a path.
func (c *Cache) resolveForTest(opts SearchOptions) SearchOptions {
	v, done := c.view()
	defer done()
	return v.degraded(opts)
}

// segmentedIndex writes the published index in many small batches, so that it
// has many segments and document numbers that continue across them, with the
// segment format forced to version.
func segmentedIndex(t *testing.T, assets []models.Asset, version int) {
	t.Helper()
	require.NoError(t, os.RemoveAll(storage.IndexPath()))
	idx, err := bleve.NewUsing(storage.IndexPath(), storage.IndexMapping(), bleve.Config.DefaultIndexType, bleve.Config.DefaultKVStore,
		map[string]interface{}{"forceSegmentType": "zap", "forceSegmentVersion": version})
	require.NoError(t, err)
	for i := 0; i < len(assets); i += 40 {
		b := idx.NewBatch()
		for _, a := range assets[i:min(i+40, len(assets))] {
			require.NoError(t, b.Index(a.GameId, models.NewIndexedAsset(a, priceUSD(a))))
		}
		require.NoError(t, idx.Batch(b))
	}
	require.NoError(t, idx.Close())
}

func TestIndexesOfOlderSegmentFormatsAreMappedAndSearchedIdentically(t *testing.T) {
	for _, version := range []int{11, 13, 15} {
		t.Run(fmt.Sprint("zap v", version), func(t *testing.T) {
			t.Setenv("DATA_DIR", t.TempDir())
			assets := parityAssets(61, 700, false)
			require.NoError(t, storage.PutAssets(assets))
			segmentedIndex(t, assets, version)
			c := NewCache(36)
			t.Cleanup(func() { _ = c.Close() })
			require.NoError(t, c.RefreshDataCache(), "a read-only open reads an older format as the writable one did")

			for _, opts := range []SearchOptions{
				{Query: "pixel", Page: 1}, {Query: "sword forest", Sort: models.SortTitle, Page: 2},
				{Query: "robot", Sort: models.SortPrice, Page: 1}, {Query: "castle tile", Sort: models.SortNew, Page: 3},
			} {
				got, err := c.Find(opts)
				require.NoError(t, err)
				want, err := c.referenceSearch(opts)
				require.NoError(t, err)
				assert.Equal(t, ids(want), ids(got), "%+v", opts)
				assert.Equal(t, want.Total, got.Total)
				assert.Equal(t, tagList(want), tagList(got))
			}
		})
	}
}

// TestTheMappingHoldsForEveryDocumentOfAnIndexOfManySegments is the check an
// upgrade of bleve would trip if it changed what a document number is: every
// document of an index of many segments is found by the number the collector
// hook reports for it, at the asset its id names.
func TestTheMappingHoldsForEveryDocumentOfAnIndexOfManySegments(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := parityAssets(9, 1000, false)
	require.NoError(t, storage.PutAssets(assets))
	segmentedIndex(t, assets, 15)
	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())

	d := c.current()
	mapped := 0
	for _, p := range d.docs.pos {
		if p >= 0 {
			mapped++
		}
	}
	assert.Equal(t, len(assets), mapped, "every asset has its document")

	// And through a search, against the ids bleve itself reports: every document
	// matches the empty text filter below, and its position is the asset it names.
	v, done := c.view()
	defer done()
	got, err := v.collect(context.Background(), bleve.NewMatchAllQuery(), models.SortPopular, nil, len(assets), true, nil, false)
	require.NoError(t, err)
	assert.EqualValues(t, len(assets), got.total)
	plain, err := d.index.Search(bleve.NewSearchRequestOptions(bleve.NewMatchAllQuery(), len(assets), 0, false))
	require.NoError(t, err)
	want := map[string]bool{}
	for _, h := range plain.Hits {
		want[h.ID] = true
	}
	for _, p := range got.pos {
		assert.True(t, want[d.data[p].GameId], "%s", d.data[p].GameId)
		delete(want, d.data[p].GameId)
	}
	assert.Empty(t, want, "no document is left without a position")
}

func TestAMappingThatDisagreesWithTheIndexIsRefused(t *testing.T) {
	c := newLoadedCache(t, 36)
	d := c.current()
	require.NoError(t, d.docs.verify(d.index, d.data, d.dataMap, len(d.data)), "the real mapping passes")

	swapped := &docMap{pos: append([]int32(nil), d.docs.pos...)}
	swapped.pos[0], swapped.pos[1] = swapped.pos[1], swapped.pos[0]
	err := swapped.verify(d.index, d.data, d.dataMap, len(d.data))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "in the index but the mapping says")

	short := &docMap{pos: d.docs.pos[:2]}
	assert.Error(t, short.verify(d.index, d.data, d.dataMap, len(d.data)), "numbers past the mapping")

	dropped := &docMap{pos: append([]int32(nil), d.docs.pos...)}
	dropped.pos[0] = -1
	assert.ErrorContains(t, dropped.verify(d.index, d.data, d.dataMap, len(d.data)), "mapping dropped it", "a document with an asset must not be dropped")

	assert.ErrorContains(t, d.docs.verify(d.index, d.data, d.dataMap, len(d.data)+1), "saw", "a document the hook never reported")
}

// lyingCount is an index that reports more documents than it holds.
type lyingCount struct{ indexAPI }

func (l lyingCount) DocCount() (uint64, error) {
	n, err := l.indexAPI.DocCount()
	return n + 1, err
}

func TestADatasetWhoseDocumentNumbersCannotBeTrustedIsNotLoaded(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	before := c.DataUpdatedTime()
	real := openIndex
	spy := make(chan *closeSpy, 1)
	withOpener(t, func(path string, cfg map[string]interface{}) (bleve.Index, error) {
		idx, err := real(path, cfg)
		if err != nil {
			return nil, err
		}
		s := &closeSpy{indexAPI: lyingCount{idx}}
		spy <- s
		return s, nil
	})
	assets := fixtures()
	assets[1].Title = "Giraffe Sprite Pack"
	require.NoError(t, storage.PutAssets(assets))
	replaceIndexDir(t, assets)
	touchAssets(t, time.Now().Add(time.Minute))

	err := c.RefreshDataCache()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the index says it has")
	assert.EqualValues(t, 1, (<-spy).closed.Load(), "the index that was opened for it is closed again")
	assert.True(t, c.DataUpdatedTime().Equal(before), "what was loaded keeps serving")
	got, err := c.Find(SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ids(got))
}

func TestTheIndexIsOpenedReadOnlyWithALockTimeout(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := fixtures()
	require.NoError(t, storage.PutAssets(assets))
	replaceIndexDir(t, assets)
	real := openIndex
	var cfg map[string]interface{}
	withOpener(t, func(path string, c map[string]interface{}) (bleve.Index, error) {
		cfg = c
		return real(path, c)
	})
	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	assert.Equal(t, true, cfg["read_only"])
	assert.Equal(t, indexOpenTimeout, cfg["bolt_timeout"])
}

// The dataservice opens the published index read-write, with a timeout, to find
// out whether it can be opened, and takes a timeout to mean the webserver holds
// it (cmd/dataservice/selfheal.go). The webserver's read-only open holds the
// same file lock for as long as it is open, so the answer is the same.
func TestTheDataservicesCheckStillTimesOutOnTheWebserversOpenIndex(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	_ = c
	_, err := bleve.OpenUsing(storage.IndexPath(), map[string]interface{}{"bolt_timeout": "300ms"})
	require.Error(t, err)
	assert.ErrorIs(t, err, bolt.ErrTimeout)

	// Another reader is not kept out: the lock is shared.
	second, err := bleve.OpenUsing(storage.IndexPath(), map[string]interface{}{"bolt_timeout": "300ms", "read_only": true})
	require.NoError(t, err)
	require.NoError(t, second.Close())
}

// damage rewrites root.bolt in the published index in one of the ways a disk
// fault or a killed write leaves it.
func damage(t *testing.T, mode string) {
	t.Helper()
	path := filepath.Join(storage.IndexPath(), "store", "root.bolt")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	switch mode {
	case "garbage":
		raw = []byte(strings.Repeat("not a bolt file ", 600))
	case "empty":
		raw = nil
	case "truncated":
		raw = raw[:len(raw)/2]
	case "meta":
		for i := 16; i < 64; i++ {
			raw[i] ^= 0xff
		}
	}
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

// outcome is what an open of the damaged index does: it returns an index, an
// error, or panics.
func outcome(t *testing.T, cfg map[string]interface{}) (kind string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			kind = "panic"
		}
	}()
	idx, err := bleve.OpenUsing(storage.IndexPath(), cfg)
	if err != nil {
		return "error"
	}
	_ = idx.Close()
	return "opens"
}

func TestADamagedIndexIsRefusedTheSameWayReadOnlyAsReadWrite(t *testing.T) {
	for _, mode := range []string{"garbage", "empty", "truncated", "meta"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("DATA_DIR", t.TempDir())
			assets := parityAssets(2, 300, true)
			require.NoError(t, storage.PutAssets(assets))
			segmentedIndex(t, assets, 15)
			damage(t, mode)

			rw := outcome(t, map[string]interface{}{"bolt_timeout": "2s"})
			ro := outcome(t, map[string]interface{}{"bolt_timeout": "2s", "read_only": true})
			t.Logf("%s: read-write %s, read-only %s", mode, rw, ro)

			// Through the cache: whatever the open does, the refresh reports an
			// error, does not panic, and a panic leaves the marker the dataservice
			// repairs from.
			c := NewCache(36)
			t.Cleanup(func() { _ = c.Close() })
			require.NotPanics(t, func() { _ = c.RefreshDataCache() })
			if ro == "opens" {
				// Damage in pages a search never reads: the dataset must still be
				// complete or refused by the document check, never wrong.
				if c.Ready() {
					got, err := c.Find(SearchOptions{Query: "pixel", Page: 1})
					if err == nil {
						want, werr := c.referenceSearch(SearchOptions{Query: "pixel", Page: 1})
						require.NoError(t, werr)
						assert.Equal(t, ids(want), ids(got))
					}
				}
				return
			}
			assert.False(t, c.Ready())
			if ro == "panic" {
				assert.True(t, storage.IndexMarkedStale())
			}
		})
	}
}
