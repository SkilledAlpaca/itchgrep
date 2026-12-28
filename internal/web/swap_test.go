package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

// publishAt replaces the published dataset with assets, stamped at when, the way
// the dataservice does (a new index directory, then assets.json), and loads it.
func publishAt(t *testing.T, c *cache.Cache, assets []models.Asset, when time.Time) {
	t.Helper()
	require.NoError(t, storage.PutAssets(assets))
	require.NoError(t, os.RemoveAll(storage.IndexPath()))
	index, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	for _, a := range assets {
		require.NoError(t, index.Index(a.GameId, models.NewIndexedAsset(a, 0)))
	}
	require.NoError(t, index.Close())
	require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.DataFileName), when, when))
	require.NoError(t, c.RefreshDataCache())
}

func swapAssets(first string) []models.Asset {
	return []models.Asset{
		{GameId: "1", Title: first, Author: "ana", Link: "https://ana.itch.io/t", Tags: []string{"2d", "pixel-art"}, InvPopularity: 1},
		{GameId: "2", Title: "Pixel Icon Pack", Author: "bo", Link: "https://bo.itch.io/i", Tags: []string{"2d", "icons"}, InvPopularity: 2},
	}
}

// swapRouter serves a cache over the first of two datasets, published ten and
// then thirty minutes ago, with a handler old enough that the data times (and
// not the process start) are what Last-Modified follows.
func swapRouter(t *testing.T) (*chi.Mux, *cache.Cache, *handler, time.Time, time.Time) {
	t.Helper()
	c := loadedLikeCache(t)
	t.Cleanup(func() { _ = c.Close() })
	h := NewHandler(c, 0, nil)
	h.started = time.Now().Add(-24 * time.Hour)
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/results", h.HandleResults)
	r.Get("/results/tags", h.HandleResultsTags)
	r.Get("/new", h.HandleNew)
	older, newer := time.Now().Add(-30*time.Minute).Truncate(time.Second), time.Now().Add(-10*time.Minute).Truncate(time.Second)
	publishAt(t, c, swapAssets("Pixel Tileset"), older)
	return r, c, h, older, newer
}

// A refresh swaps the next dataset in whenever it finishes, which can be while a
// request is between reading its validator and writing its response. The page
// must then carry the validator of the dataset its content came from. With the
// newer one on the older page, every cache that stored it would answer 304 for
// the old page until the publish after.
func TestAPageBuiltFromTheOldDatasetIsNeverStampedWithTheNewOnesTime(t *testing.T) {
	for _, target := range []string{"/results?q=pixel", "/?q=pixel", "/results?tags=2d&sort=title", "/results/tags?q=pixel"} {
		t.Run(target, func(t *testing.T) {
			r, c, _, older, newer := swapRouter(t)
			before := get(t, r, target)
			require.Equal(t, http.StatusOK, before.Code)
			require.Equal(t, older.UTC().Format(http.TimeFormat), before.Header().Get("Last-Modified"))

			// Hold the only search slot: the request below has read its validator and
			// taken its dataset, and now waits for the index.
			c.SetSearchLimit(1, time.Minute)
			slot, err := c.AcquireSearchSlot(context.Background())
			require.NoError(t, err)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- get(t, r, target) }()
			time.Sleep(200 * time.Millisecond)

			publishAt(t, c, swapAssets("Pixel Mosaic"), newer)
			require.True(t, c.DataUpdatedTime().Equal(newer), "the swap landed while the request waited")
			slot()

			w := <-done
			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, older.UTC().Format(http.TimeFormat), w.Header().Get("Last-Modified"), "the validator is the one the request began with")
			assert.NotContains(t, w.Body.String(), "Mosaic", "and so is its content")

			// What a cache holding that page then does: revalidate with its validator.
			re := getWith(t, r, target, map[string]string{"If-Modified-Since": w.Header().Get("Last-Modified")})
			assert.Equal(t, http.StatusOK, re.Code, "the next dataset is newer than the copy, so it is fetched, not 304")
			assert.Equal(t, newer.UTC().Format(http.TimeFormat), re.Header().Get("Last-Modified"))
			if !strings.HasPrefix(target, "/results/tags") {
				assert.Contains(t, re.Body.String(), "Mosaic")
			}
		})
	}
}

func TestANotModifiedAnswerCarriesTheValidatorItWasDecidedWith(t *testing.T) {
	_, c, h, older, newer := swapRouter(t)
	stamp := h.lastModified()
	require.True(t, stamp.Equal(older))
	publishAt(t, c, swapAssets("Pixel Mosaic"), newer)
	require.True(t, h.lastModified().After(stamp))

	req := httptest.NewRequest(http.MethodGet, "/about", nil)
	req.Header.Set("If-Modified-Since", stamp.UTC().Format(http.TimeFormat))
	rec := httptest.NewRecorder()
	require.True(t, h.notModified(rec, req, stamp))
	assert.Equal(t, older.UTC().Format(http.TimeFormat), rec.Header().Get("Last-Modified"),
		"a 304 refreshes the validator a cache stores; it must not be one for data the client never received")
}

func TestThePageGenerationNamesTheDatasetItsResultsCameFrom(t *testing.T) {
	r, c, _, older, newer := swapRouter(t)
	c.SetSearchLimit(1, time.Minute)
	slot, err := c.AcquireSearchSlot(context.Background())
	require.NoError(t, err)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- get(t, r, "/results?q=pixel") }()
	time.Sleep(200 * time.Millisecond)
	publishAt(t, c, swapAssets("Pixel Mosaic"), newer)
	slot()
	w := <-done
	assert.Contains(t, w.Body.String(), "v="+generation(older), "the sidebar fragment asked for is the old dataset's, matching the page")
	assert.NotContains(t, w.Body.String(), "v="+generation(newer))
}
