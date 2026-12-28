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

// loadedMixedCache holds one stamped asset, one stamped game (as a dataset
// written by an earlier build would carry), and one unstamped game.
func loadedMixedCache(t *testing.T) *cache.Cache {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	assets := []models.Asset{
		{GameId: "a1", Title: "Fresh Tileset", Author: "ana", Link: "https://ana.itch.io/a", InvPopularity: 1, FirstSeen: time.Unix(1_700_000_100, 0)},
		{GameId: "g1", Title: "Stamped Game", Author: "bo", Link: "https://bo.itch.io/g", Kind: models.KindGames, InvPopularity: 2, FirstSeen: time.Unix(1_700_000_200, 0)},
		{GameId: "g2", Title: "Plain Game", Author: "cy", Link: "https://cy.itch.io/g", Kind: models.KindGames, InvPopularity: 3},
	}
	require.NoError(t, storage.PutAssets(assets))
	index, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	for _, a := range assets {
		require.NoError(t, index.Index(a.GameId, models.NewIndexedAsset(a, 0)))
	}
	require.NoError(t, index.Close())
	c := cache.NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	return c
}

func TestNewAndTheFeedListAssetsNeverGames(t *testing.T) {
	// Games enter and leave a popularity-bounded sample, so a FirstSeen on one
	// would mislead. Even a dataset that carries one (an earlier build stamped
	// them) must keep games off /new and out of the feed.
	h := NewHandler(loadedMixedCache(t), 0, nil)
	r := chi.NewRouter()
	r.Get("/new", h.HandleNew)
	r.Get("/feed", h.HandleFeed)

	for _, path := range []string{"/new", "/feed"} {
		w := get(t, r, path)
		require.Equal(t, http.StatusOK, w.Code, path)
		assert.Contains(t, w.Body.String(), "Fresh Tileset", path)
		assert.NotContains(t, w.Body.String(), "Stamped Game", "%s must not list a game", path)
		assert.NotContains(t, w.Body.String(), "Plain Game", path)
	}
}
