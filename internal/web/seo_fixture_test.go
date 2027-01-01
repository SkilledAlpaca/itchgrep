package web

import (
	"fmt"
	"testing"

	"itchgrep/internal/cache"
	"itchgrep/internal/storage"
	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

// tagged is n listings that each carry tag, first id onward. kind is
// models.KindGames for games and "" for assets.
func tagged(tag, kind string, first, n int) []models.Asset {
	out := make([]models.Asset, 0, n)
	for i := 0; i < n; i++ {
		id := first + i
		out = append(out, models.Asset{
			GameId: fmt.Sprint(id), Title: fmt.Sprintf("%s listing %d", tag, id), Author: "ana",
			Link: fmt.Sprintf("https://ana.itch.io/%d", id), Tags: []string{tag}, Kind: kind, InvPopularity: int64(id),
		})
	}
	return out
}

// loadedCacheOf loads a cache over exactly these listings, so a test can put a
// tag at, above, or below the indexing limit.
func loadedCacheOf(t *testing.T, assets []models.Asset) *cache.Cache {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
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

// seoAssets is a dataset with a tag in each situation the limit cares about:
// well above it (assets and games), exactly at it, one under it, far under it,
// only games, and one whose slug no page would accept.
func seoAssets() []models.Asset {
	limit := templates.MinIndexedListings
	var all []models.Asset
	next := 1
	add := func(tag, kind string, n int) {
		all = append(all, tagged(tag, kind, next, n)...)
		next += n
	}
	add("pixel-art", "", limit+5)
	add("pixel-art", models.KindGames, 7)
	add("at-limit", "", limit)
	add("under-limit", "", limit-1)
	add("thin", "", 3)
	add("only-games", models.KindGames, limit+2)
	add("2d", "", limit)
	add("Bad_Slug", "", limit+1)
	return all
}

func seoRouter(t *testing.T) (*chi.Mux, *handler) {
	t.Helper()
	h := NewHandler(loadedCacheOf(t, seoAssets()), 0, nil)
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/about", h.HandleAbout)
	r.Get("/privacy", h.HandlePrivacy)
	r.Get("/stats", h.HandleStats)
	r.Get("/new", h.HandleNew)
	r.Get("/saved", h.HandleSaved)
	r.Get("/tags", h.HandleTags)
	r.Head("/tags", h.HandleTags)
	r.Get("/trends", h.HandleTrends)
	r.Get("/help", h.HandleHelp)
	r.Get("/tag/{slug}", h.HandleTag)
	r.Get("/sitemap.xml", h.HandleSitemap)
	r.Get("/llms.txt", HandleLLMs)
	r.NotFound(h.HandleNotFound)
	return r, h
}
