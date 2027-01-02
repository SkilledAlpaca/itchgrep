package web

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"itchgrep/internal/web/templates"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hintRouter mounts EarlyHints ahead of the routes, as newRouter does.
func hintRouter(t *testing.T) *chi.Mux {
	t.Helper()
	h := NewHandler(manyTagsCache(t), 0, nil)
	r := chi.NewRouter()
	r.Use(EarlyHints())
	r.Get("/", h.HandleIndex)
	r.Get("/results", h.HandleResults)
	r.Get("/new", h.HandleNew)
	r.Get("/about", h.HandleAbout)
	r.Head("/about", h.HandleAbout)
	r.Get("/saved", h.HandleSaved)
	r.Get("/stats", h.HandleStats)
	r.Get("/tag/{slug}", h.HandleTag)
	r.NotFound(h.HandleNotFound)
	return r
}

var reStylesheetLink = regexp.MustCompile(`<link href="([^"]+)" rel="stylesheet">`)

func TestPagesNameTheirStylesheetsInALinkHeader(t *testing.T) {
	r := hintRouter(t)
	for _, target := range []string{"/", "/?q=pixel", "/new", "/tag/tag-00", "/about", "/saved", "/stats"} {
		w := get(t, r, target)
		require.Equal(t, http.StatusOK, w.Code, target)
		link := w.Header().Get("Link")
		require.NotEmpty(t, link, target)

		// Every stylesheet the page links, in order, and nothing else preloaded.
		var preloads []string
		for _, part := range strings.Split(link, ", ") {
			if strings.HasSuffix(part, "; rel=preload; as=style") {
				preloads = append(preloads, strings.TrimSuffix(strings.TrimPrefix(part, "<"), ">; rel=preload; as=style"))
			}
		}
		var linked []string
		for _, m := range reStylesheetLink.FindAllStringSubmatch(w.Body.String(), -1) {
			linked = append(linked, m[1])
		}
		assert.Equal(t, linked, preloads, target)
		assert.Equal(t, templates.StylesheetURLs(), preloads, target)
		for _, u := range preloads {
			assert.Regexp(t, `^/static/.*\.[0-9a-f]{12}\.css$`, u, target+": the hashed address")
		}
	}
}

func TestOnlyPagesWithCoversPreconnectToTheImageHost(t *testing.T) {
	r := hintRouter(t)
	preconnect := "<" + templates.ImageHost + ">; rel=preconnect"
	for target, want := range map[string]bool{"/": true, "/?q=pixel": true, "/new": true, "/tag/tag-00": true, "/about": false, "/saved": false, "/stats": false} {
		link := get(t, r, target).Header().Get("Link")
		assert.Equal(t, want, strings.Contains(link, preconnect), target)
	}
	// The layout's own tag names the same host.
	assert.Contains(t, get(t, r, "/").Body.String(), `<link rel="preconnect" href="`+templates.ImageHost+`">`)
}

func TestNoLinkHeaderOnFragmentsErrorsRedirectsOrNotModified(t *testing.T) {
	r := hintRouter(t)
	assert.Empty(t, get(t, r, "/results?q=pixel").Header().Get("Link"), "a fragment")
	assert.Empty(t, getWith(t, r, "/", map[string]string{"HX-Request": "true"}).Header().Get("Link"), "an htmx request")

	nf := get(t, r, "/no-such-page")
	require.Equal(t, http.StatusNotFound, nf.Code)
	assert.Empty(t, nf.Header().Get("Link"))

	red := get(t, r, "/tag/TAG-00")
	require.Equal(t, http.StatusMovedPermanently, red.Code)
	assert.Empty(t, red.Header().Get("Link"))

	full := get(t, r, "/about")
	nm := getWith(t, r, "/about", map[string]string{"If-Modified-Since": full.Header().Get("Last-Modified")})
	require.Equal(t, http.StatusNotModified, nm.Code)
	assert.Empty(t, nm.Header().Get("Link"))
}

func TestHeadGetsTheSameLinkHeader(t *testing.T) {
	r := hintRouter(t)
	want := get(t, r, "/about").Header().Get("Link")
	require.NotEmpty(t, want)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/about", nil))
	assert.Equal(t, want, w.Header().Get("Link"))
}
