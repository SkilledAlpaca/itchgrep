package web

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFeedAndSitemapCarryTheDataTimeAndAnswer304(t *testing.T) {
	h := NewHandler(manyTagsCache(t), 0, nil)
	r := chi.NewRouter()
	r.Get("/feed", h.HandleFeed)
	r.Get("/sitemap.xml", h.HandleSitemap)
	for target, maxAge := range map[string]int{"/feed": feedMaxAge, "/feed?tags=tag-00": feedMaxAge, "/sitemap.xml": sitemapMaxAge} {
		full := get(t, r, target)
		require.Equal(t, http.StatusOK, full.Code, target)
		want := fmt.Sprintf("public, max-age=%d", maxAge)
		assert.Equal(t, want, full.Header().Get("Cache-Control"), target)
		lm := full.Header().Get("Last-Modified")
		require.NotEmpty(t, lm, target)
		parsed, err := http.ParseTime(lm)
		require.NoError(t, err, target)
		assert.False(t, parsed.After(time.Now()), target)

		w := getWith(t, r, target, map[string]string{"If-Modified-Since": lm})
		assert.Equal(t, http.StatusNotModified, w.Code, target)
		assert.Empty(t, w.Body.String(), target)
		assert.Equal(t, want, w.Header().Get("Cache-Control"), target)
		assert.Equal(t, lm, w.Header().Get("Last-Modified"), target)

		// A copy older than the data, a bad date, and an If-None-Match (no ETag is
		// sent) all get the document.
		old := parsed.Add(-time.Hour).UTC().Format(http.TimeFormat)
		assert.Equal(t, http.StatusOK, getWith(t, r, target, map[string]string{"If-Modified-Since": old}).Code, target)
		assert.Equal(t, http.StatusOK, getWith(t, r, target, map[string]string{"If-Modified-Since": "soon"}).Code, target)
		assert.Equal(t, http.StatusOK, getWith(t, r, target, map[string]string{"If-Modified-Since": lm, "If-None-Match": `"x"`}).Code, target)
	}
}
