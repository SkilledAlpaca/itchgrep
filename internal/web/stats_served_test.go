package web

import (
	"net/http"
	"testing"
	"time"

	"itchgrep/internal/cache"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A catalog publish changes the served counts without a crawl, and only a crawl
// writes history.json. /stats adds one row for the served data, dated from the
// cache's own publish time, so the chart and the tables end where the headline
// figure does.
func TestStatsAddsARowForServedCountsThatNoCrawlRecorded(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := []models.Asset{{GameId: "1", Title: "Pixel Tileset"}}
	require.NoError(t, storage.PutAssets(assets))
	index, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	for _, a := range assets {
		require.NoError(t, index.Index(a.GameId, models.NewIndexedAsset(a, 0)))
	}
	require.NoError(t, index.Close())
	require.NoError(t, storage.PutHistory(models.CrawlRecord{
		When: time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC), Indexed: 1, GamesIndexed: 92282, GamesStatus: models.GamesStatusFresh,
	}))
	require.NoError(t, storage.PutStats(models.Stats{Indexed: 1, GamesIndexed: 838665}))

	c := cache.NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	h := NewHandler(c, 0, nil)
	r := chi.NewRouter()
	r.Get("/stats", h.HandleStats)

	w := get(t, r, "/stats")
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "Games added between updates")
	assert.Contains(t, body, `data-tip="`+c.DataUpdatedTime().UTC().Format("Jan 2, 2006")+`: 1 assets, 838,665 games"`)

	require.NoError(t, storage.PutHistory(models.CrawlRecord{
		When: time.Now().Add(time.Hour), Indexed: 1, GamesIndexed: 838665, GamesStatus: models.GamesStatusFresh,
	}))
	assert.NotContains(t, get(t, r, "/stats").Body.String(), "Games added between updates", "a crawl that records the counts replaces the derived row")
}
