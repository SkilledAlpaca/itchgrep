package web

import (
	"fmt"
	"strings"
	"testing"

	"itchgrep/internal/cache"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func deepCache(t *testing.T, n int) *cache.Cache {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	assets := make([]models.Asset, n)
	for i := range assets {
		assets[i] = models.Asset{GameId: fmt.Sprint(i + 1), Title: fmt.Sprintf("Pixel Pack %d", i+1), Author: "ana", Link: "https://ana.itch.io/a", InvPopularity: int64(i + 1)}
	}
	require.NoError(t, storage.PutAssets(assets))
	index, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	batch := index.NewBatch()
	for _, a := range assets {
		require.NoError(t, batch.Index(a.GameId, models.NewIndexedAsset(a, 0)))
	}
	require.NoError(t, index.Batch(batch))
	require.NoError(t, index.Close())
	c := cache.NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	return c
}

func TestADeepSearchListStopsAtTheCapWithAnExplanation(t *testing.T) {
	r := chi.NewRouter()
	h := NewHandler(deepCache(t, cache.MaxIndexResults+100), 0, nil)
	r.Get("/", h.HandleIndex)
	r.Get("/results", h.HandleResults)

	last := (cache.MaxIndexResults + 35) / 36
	for _, target := range []string{"/", "/results"} {
		w := get(t, r, fmt.Sprintf("%s?page=%d&q=pixel", target, last))
		require.Equal(t, 200, w.Code, target)
		body := w.Body.String()
		assert.Contains(t, body, "Only the first 10,000 results are shown", target)
		assert.NotContains(t, body, "load-more", target)
	}

	before := get(t, r, fmt.Sprintf("/results?page=%d&q=pixel", last-1)).Body.String()
	assert.Contains(t, before, "load-more", "the page before the cap still offers the next")
	assert.Contains(t, before, fmt.Sprintf("Showing %s of 10,100", "9,972"))

	past := get(t, r, fmt.Sprintf("/results?page=%d&q=pixel", last+1))
	assert.Equal(t, 200, past.Code)
	assert.Contains(t, past.Body.String(), "past the end")
	assert.False(t, strings.Contains(past.Body.String(), "card"), "no cards past the cap")
}

func TestMaxPageFollowsThePageSize(t *testing.T) {
	assert.Equal(t, int64(8889), maxPageFor(36))
	assert.Equal(t, int64(320000), maxPageFor(1))
	assert.Less(t, maxPageFor(36), int64(10000))
}
