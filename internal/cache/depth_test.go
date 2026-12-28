package cache

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func deepFixture(n int) []models.Asset {
	assets := make([]models.Asset, n)
	for i := range assets {
		assets[i] = models.Asset{GameId: fmt.Sprint(i + 1), Title: fmt.Sprintf("Pixel Pack %d", i+1), InvPopularity: int64(i + 1)}
	}
	return assets
}

// spyIndex counts the searches that reach the index.
type indexAPI = bleve.Index

type spyIndex struct {
	indexAPI
	searches atomic.Int64
}

func (s *spyIndex) Search(req *bleve.SearchRequest) (*bleve.SearchResult, error) {
	s.searches.Add(1)
	return s.indexAPI.Search(req)
}

func (s *spyIndex) SearchInContext(ctx context.Context, req *bleve.SearchRequest) (*bleve.SearchResult, error) {
	s.searches.Add(1)
	return s.indexAPI.SearchInContext(ctx, req)
}

func TestIndexAnswersStopAtTheDepthCap(t *testing.T) {
	const total = MaxIndexResults + 100
	c := newLoadedCacheFromAssets(t, 36, deepFixture(total))
	quiet(c)

	// The last page that holds anything is cut to the cap, not to a full page.
	lastPage := int64((MaxIndexResults + 35) / 36)
	res, err := c.Find(SearchOptions{Query: "pixel", Page: lastPage})
	require.NoError(t, err)
	assert.Equal(t, int64(total), res.Total, "the total stays the real count")
	assert.Len(t, res.Assets, MaxIndexResults-int(lastPage-1)*36, "from plus size never passes the cap")
	assert.True(t, res.IndexAnswered)

	// Sorted by title it skips the hit cache and still stops at the cap.
	res, err = c.Find(SearchOptions{Query: "pixel", Sort: models.SortTitle, Page: lastPage})
	require.NoError(t, err)
	assert.Len(t, res.Assets, MaxIndexResults-int(lastPage-1)*36)

	// Past it, the index is not asked at all.
	spy := &spyIndex{indexAPI: c.cur.index}
	c.cur.index = spy
	for _, page := range []int64{lastPage + 1, 5000, 8000} {
		res, err = c.Find(SearchOptions{Query: "pixel", Page: page})
		require.NoError(t, err, "page %d", page)
		assert.Empty(t, res.Assets)
	}
	assert.Zero(t, spy.searches.Load())
}

func TestInMemoryPagesAreNotBoundByTheIndexCap(t *testing.T) {
	const total = MaxIndexResults + 100
	c := newLoadedCacheFromAssets(t, 36, deepFixture(total))
	quiet(c)
	res, err := c.Find(SearchOptions{Sort: models.SortTitle, Page: int64(total/36) + 1})
	require.NoError(t, err)
	assert.NotEmpty(t, res.Assets, "no text query means no index and no cap")
	assert.False(t, res.IndexAnswered)
}

func quiet(c *Cache) {
	c.expiryCheckMu.Lock()
	c.lastExpiryCheck = time.Now()
	c.expiryCheckMu.Unlock()
}
