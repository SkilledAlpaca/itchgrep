package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEveryHTMLResponseNamesItsType(t *testing.T) {
	h := NewHandler(loadedLikeCache(t), 0, nil)
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/results", h.HandleResults)
	r.Get("/results/tags", h.HandleResultsTags)
	r.Get("/about", h.HandleAbout)
	r.Get("/saved", h.HandleSaved)
	r.Get("/stats", h.HandleStats)
	r.Get("/new", h.HandleNew)
	r.Get("/tag/{slug}", h.HandleTag)
	r.NotFound(h.HandleNotFound)
	for _, target := range []string{"/", "/results", "/results?page=2", "/results?page=x", "/results/tags", "/about", "/saved", "/stats", "/new", "/tag/2d", "/tag/zzz", "/nope", "/?page=x"} {
		w := get(t, r, target)
		assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"), target)
	}
}

func TestNotReadyAnswersTellTheClientWhenToRetry(t *testing.T) {
	r, _ := newTestRouter()
	for _, target := range []string{"/", "/results", "/results/tags", "/new", "/feed"} {
		w := get(t, r, target)
		require.Equal(t, http.StatusServiceUnavailable, w.Code, target)
		assert.Equal(t, "30", w.Header().Get("Retry-After"), target)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"), target)
	}
}

func TestOtherStatusesCarryNoRetryAfter(t *testing.T) {
	r, _ := newTestRouter()
	for _, target := range []string{"/about", "/nope", "/results?page=x"} {
		assert.Empty(t, get(t, r, target).Header().Get("Retry-After"), target)
	}
}

func TestTagRedirectIsCachedLikeAPage(t *testing.T) {
	h := NewHandler(loadedLikeCache(t), 0, nil)
	r := chi.NewRouter()
	r.Get("/tag/{slug}", h.HandleTag)
	r.Get("/about", h.HandleAbout)

	redirect := get(t, r, "/tag/2D")
	require.Equal(t, http.StatusMovedPermanently, redirect.Code)
	page := get(t, r, "/about")
	// The same lifetimes as a page, but a moved address is not served stale.
	assert.Equal(t, "public, max-age=300, s-maxage=3600", redirect.Header().Get("Cache-Control"))
	assert.Equal(t, pageCache3600, policyOf(page))
	assert.True(t, strings.HasPrefix(redirect.Header().Get("Cache-Control"), "public"))
	assert.NotEmpty(t, redirect.Header().Get("Last-Modified"))
}
