package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"itchgrep/internal/cache"
	"itchgrep/internal/listings"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// publishedListings publishes assets the way the dataservice does, with a
// listings.dat, and returns a loaded cache. damage, when it is not negative, is
// the position of a listing whose record is damaged before the cache opens it.
func publishedListings(t *testing.T, assets []models.Asset, damage int) *cache.Cache {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	_, err := storage.BuildIndex(assets, money.Fallback())
	require.NoError(t, err)
	require.NoError(t, storage.PublishIndex())
	require.NoError(t, storage.PutAssets(assets))
	if damage >= 0 {
		path := filepath.Join(storage.IndexPath(), listings.FileName)
		f, _, err := listings.Open(path)
		require.NoError(t, err)
		off := f.RecordOffset(damage) + 12
		require.NoError(t, f.Close())
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		b[off] ^= 0xff
		require.NoError(t, os.WriteFile(path, b, 0o644))
	}
	c := cache.NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	return c
}

func TestWithTheDetailsOffEveryPageIsNoStoreAndAFilterSaysWhy(t *testing.T) {
	assets := tagged("pixel-art", "", 1, 80)
	c := publishedListings(t, assets, -1)
	h := NewHandler(c, 0, nil)
	r := chi.NewRouter()
	r.Get("/results", h.HandleResults)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/results?platform=linux", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Cache-Control"), "public", "a good dataset with no details file is not a fault")
	assert.NotContains(t, w.Body.String(), DetailsOffNote)

	require.NoError(t, os.WriteFile(filepath.Join(storage.IndexPath(), listings.DetailsFileName), []byte("not a details file"), 0o644))
	require.NoError(t, storage.PutAssets(assets))
	now := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.DataFileName), now, now))
	c2 := cache.NewCache(36)
	t.Cleanup(func() { _ = c2.Close() })
	require.NoError(t, c2.RefreshDataCache())
	h = NewHandler(c2, 0, nil)
	r = chi.NewRouter()
	r.Get("/results", h.HandleResults)

	for _, path := range []string{"/results?platform=linux", "/results?sort=gems", "/results"} {
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, w.Code, path)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"), path)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/results?platform=linux", nil))
	assert.Contains(t, w.Body.String(), DetailsOffNote)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/results", nil))
	assert.NotContains(t, w.Body.String(), DetailsOffNote, "only a page that asked for a detail filter says so")
}

// detailsOffCache loads a dataset whose details.dat is there and unusable.
func detailsOffCache(t *testing.T, assets []models.Asset) *cache.Cache {
	t.Helper()
	publishedListings(t, assets, -1)
	require.NoError(t, os.WriteFile(filepath.Join(storage.IndexPath(), listings.DetailsFileName), []byte("not a details file"), 0o644))
	require.NoError(t, storage.PutAssets(assets))
	now := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.DataFileName), now, now))
	c := cache.NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	require.True(t, c.DetailsOff())
	return c
}

func fullPages(c *cache.Cache) http.Handler {
	h := NewHandler(c, 0, nil)
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/results", h.HandleResults)
	return r
}

func TestWhileTheDetailsAreOffAFullPageRendersInPlaceWithTheNoteAndIsNotRedirected(t *testing.T) {
	r := fullPages(detailsOffCache(t, tagged("pixel-art", "", 1, 80)))
	for _, path := range []string{"/?platform=linux", "/?sort=gems"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, w.Code, path)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"), path)
		if path == "/?platform=linux" {
			assert.Contains(t, w.Body.String(), DetailsOffNote, path)
		}
	}
}

func TestAHealthyPruningRedirectIsShortLivedAtTheEdgeToo(t *testing.T) {
	r := fullPages(publishedListings(t, tagged("pixel-art", "", 1, 80), -1))
	for _, path := range []string{"/?platform=linux", "/?sort=gems"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusFound, w.Code, path)
		assert.Equal(t, "public, max-age=60, s-maxage=60", w.Header().Get("Cache-Control"), path)
	}
}

func TestWhileDamagedARedirectIsNoStoreAndAPageThatSkippedNothingIsCachedBriefly(t *testing.T) {
	r := fullPages(publishedListings(t, tagged("pixel-art", "", 1, 80), 5))

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"), "this page left a record out")

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/?page=1", nil))
	require.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/?platform=linux", nil))
	require.Equal(t, http.StatusOK, w.Code, "not redirected while the data is short")

	prev := cache.DamageWindow
	cache.DamageWindow = 0
	t.Cleanup(func() { cache.DamageWindow = prev })
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "public, max-age=60, s-maxage=60", w.Header().Get("Cache-Control"), "the edge still absorbs the load")
}

func TestAPageThatLeftADamagedListingOutIsNoStoreEverywhere(t *testing.T) {
	assets := tagged("pixel-art", "", 1, 80)
	for name, damage := range map[string]int{"whole": -1, "damaged": 5} {
		c := publishedListings(t, assets, damage)
		h := NewHandler(c, 0, nil)
		r := chi.NewRouter()
		r.Get("/", h.HandleIndex)
		r.Get("/results", h.HandleResults)
		r.Get("/feed", h.HandleFeed)
		for _, path := range []string{"/", "/results?page=1", "/feed"} {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			require.Equal(t, http.StatusOK, w.Code, "%s %s", name, path)
			cc := w.Header().Get("Cache-Control")
			if damage < 0 {
				assert.Contains(t, cc, "public", "%s %s", name, path)
			} else {
				assert.Equal(t, "no-store", cc, "%s %s", name, path)
			}
		}
	}
}
