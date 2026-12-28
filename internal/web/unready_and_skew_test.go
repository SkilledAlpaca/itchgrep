package web

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTagRedirectKeepsTheQueryString(t *testing.T) {
	c := loadedLikeCache(t)
	h := NewHandler(c, 0, nil)
	r := chi.NewRouter()
	r.Get("/tag/{slug}", h.HandleTag)

	w := get(t, r, "/tag/2D?page=2&sort=title")
	require.Equal(t, http.StatusMovedPermanently, w.Code)
	assert.Equal(t, "/tag/2d?page=2&sort=title", w.Header().Get("Location"))

	w = get(t, r, "/tag/2D")
	assert.Equal(t, "/tag/2d", w.Header().Get("Location"))
}

func TestPagesAreNotCacheableUntilDataIsLoaded(t *testing.T) {
	r, _ := newTestRouter()
	for _, target := range []string{"/about", "/sitemap.xml"} {
		w := get(t, r, target)
		require.Equal(t, http.StatusOK, w.Code, target)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"), target)
		assert.Empty(t, w.Header().Get("Last-Modified"), target)
	}
}

func TestPagesAreCacheableOnceDataIsLoaded(t *testing.T) {
	h := NewHandler(loadedLikeCache(t), 0, nil)
	r := chi.NewRouter()
	r.Get("/about", h.HandleAbout)
	r.Get("/sitemap.xml", h.HandleSitemap)
	assert.Contains(t, get(t, r, "/about").Header().Get("Cache-Control"), "public")
	assert.Contains(t, get(t, r, "/sitemap.xml").Header().Get("Cache-Control"), "public")
}

func TestAFutureDataTimeNeverReachesLastModifiedOrTheShownDates(t *testing.T) {
	c := loadedLikeCache(t)
	h := NewHandler(c, 0, nil)
	r := chi.NewRouter()
	r.Get("/about", h.HandleAbout)

	future := time.Now().Add(72 * time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(os.Getenv("DATA_DIR"), "assets.json"), future, future))
	require.NoError(t, c.RefreshDataCache())
	require.True(t, c.DataUpdatedTime().After(time.Now().Add(48*time.Hour)))

	w := get(t, r, "/about")
	lm, err := http.ParseTime(w.Header().Get("Last-Modified"))
	require.NoError(t, err)
	assert.False(t, lm.After(time.Now()), "Last-Modified %v is in the future", lm)

	assert.False(t, h.freshness().Updated.After(time.Now()), "the shown index date is in the future")

	ims := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	assert.Equal(t, http.StatusNotModified, getWith(t, r, "/about", map[string]string{"If-Modified-Since": ims}).Code)
}
