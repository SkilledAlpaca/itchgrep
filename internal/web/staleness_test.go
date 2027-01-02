package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pageCache3600 is the policy of a cacheable page at the default edge lifetime,
// as policyOf shows it: the Cache-Control a browser reads, then the
// Cloudflare-CDN-Cache-Control only the edge reads.
const pageCache3600 = "public, max-age=300 | public, max-age=3600, stale-while-revalidate=86400, stale-if-error=604800"

// policyOf is both cache headers of a response in one string.
func policyOf(w *httptest.ResponseRecorder) string {
	return w.Header().Get("Cache-Control") + " | " + w.Header().Get("Cloudflare-CDN-Cache-Control")
}

func TestCacheablePagesMayBeServedStale(t *testing.T) {
	r, _ := perfRouter(t)
	for _, target := range []string{"/", "/tag/tag-00", "/new", "/about", "/saved", "/results?q=pixel"} {
		w := get(t, r, target)
		require.Equal(t, http.StatusOK, w.Code, target)
		assert.Equal(t, pageCache3600, policyOf(w), target)
	}
	// Stats is short-lived on purpose and stays so.
	assert.Equal(t, "public, max-age=60", get(t, r, "/stats").Header().Get("Cache-Control"))
}

func TestStaleDirectivesStayOffEverythingElse(t *testing.T) {
	r, _, h := perfRouterHandler(t)
	r.NotFound(h.HandleNotFound)
	for target, want := range map[string]int{
		"/no-such-page":     http.StatusNotFound,
		"/tag/TAG-00":       http.StatusMovedPermanently,
		"/?page=99999":      0, // past the end: whatever it answers, it is short-lived
		"/results?page=999": 0,
	} {
		w := get(t, r, target)
		if want != 0 {
			require.Equal(t, want, w.Code, target)
		}
		assert.NotContains(t, w.Header().Get("Cache-Control"), "stale-", target)
		assert.Empty(t, w.Header().Get("Cloudflare-CDN-Cache-Control"), target)
	}
}

func TestTheEdgeLifetimeFollowsTheSetting(t *testing.T) {
	r, _, h := perfRouterHandler(t)
	h.SetEdgeTTL(86400)
	want := "public, max-age=300 | public, max-age=86400, stale-while-revalidate=86400, stale-if-error=604800"
	assert.Equal(t, want, policyOf(get(t, r, "/")))
	assert.Equal(t, want, policyOf(get(t, r, "/tag/tag-00")))

	// A 304 repeats the policy of the 200 it stands for.
	full := get(t, r, "/about")
	w := getWith(t, r, "/about", map[string]string{"If-Modified-Since": full.Header().Get("Last-Modified")})
	require.Equal(t, http.StatusNotModified, w.Code)
	assert.Equal(t, want, policyOf(w), "both headers are repeated on the 304")

	// The redirect keeps the lifetime, without the stale directives.
	red := get(t, r, "/tag/TAG-00")
	assert.Equal(t, "public, max-age=300, s-maxage=86400", red.Header().Get("Cache-Control"))
	assert.Empty(t, red.Header().Get("Cloudflare-CDN-Cache-Control"), "a redirect has no stale directives and gains no CDN header")
}

func TestSearchesKeepTheDefaultEdgeLifetime(t *testing.T) {
	r, _, h := perfRouterHandler(t)
	h.SetEdgeTTL(86400)
	long := "public, max-age=300 | public, max-age=86400, stale-while-revalidate=86400, stale-if-error=604800"
	for _, target := range []string{"/", "/?page=2", "/results?page=2", "/tag/tag-00", "/tag/tag-00?q=x", "/new", "/about"} {
		assert.Equal(t, long, policyOf(get(t, r, target)), target)
	}
	// Narrowed first pages are searches, counted at the origin, so the edge
	// holds them no longer than before; they still get the stale directives.
	for _, target := range []string{"/?q=pixel", "/?tags=tag-00", "/results?q=pixel", "/results?tags=tag-00&sort=title"} {
		w := get(t, r, target)
		require.Equal(t, http.StatusOK, w.Code, target)
		assert.Equal(t, pageCache3600, policyOf(w), target)

		nm := getWith(t, r, target, map[string]string{"If-Modified-Since": w.Header().Get("Last-Modified")})
		require.Equal(t, http.StatusNotModified, nm.Code, target)
		assert.Equal(t, pageCache3600, policyOf(nm), target+" (304)")
	}
}

func TestParseEdgeTTL(t *testing.T) {
	for in, want := range map[string]int{"": 3600, "  ": 3600, "3600": 3600, "86400": 86400, " 120 ": 120, "60": 60, "2592000": 2592000} {
		n, err := ParseEdgeTTL(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, n, in)
	}
	for _, in := range []string{"abc", "59", "0", "-5", "2592001", "1h", "1.5"} {
		n, err := ParseEdgeTTL(in)
		assert.Error(t, err, in)
		assert.Equal(t, 3600, n, "%q keeps the default", in)
	}
}

func TestTheEdgeLifetimeOfASearchDependsOnTheURLAlone(t *testing.T) {
	r, _, h := perfRouterHandler(t)
	h.SetEdgeTTL(86400)
	// Cloudflare's cache key has the URL and no header, so one URL has one policy.
	for _, target := range []string{"/?q=pixel", "/results?q=pixel", "/results?tags=tag-00", "/", "/results", "/new"} {
		plain := get(t, r, target)
		require.Equal(t, http.StatusOK, plain.Code, target)
		for _, cur := range []string{"/?q=pixel", "/?q=other", "/about", "/"} {
			hx := getWith(t, r, target, map[string]string{"HX-Request": "true", "HX-Current-URL": "http://example.test" + cur})
			assert.Equal(t, policyOf(plain), policyOf(hx), "%s with HX-Current-URL %s", target, cur)
		}
	}
	// A narrowed first page is on the default lifetime, the plain page on the setting.
	assert.Equal(t, pageCache3600, policyOf(get(t, r, "/results?q=pixel")))
	assert.Contains(t, policyOf(get(t, r, "/results")), "max-age=86400")
}

func TestCDNHeaderOnlyAccompaniesThePagePolicy(t *testing.T) {
	r, _, h := perfRouterHandler(t)
	r.NotFound(h.HandleNotFound)
	for _, target := range []string{"/", "/?q=pixel", "/results?q=pixel", "/results?page=2", "/tag/tag-00", "/tag/TAG-00", "/new", "/about", "/saved", "/stats", "/no-such-page", "/?page=99999"} {
		w := get(t, r, target)
		if w.Header().Get("Cloudflare-CDN-Cache-Control") != "" {
			assert.Equal(t, "public, max-age=300", w.Header().Get("Cache-Control"), target)
			assert.NotContains(t, w.Header().Get("Cache-Control"), "s-maxage", target)
		}
	}
}

func TestExampleHeadersOfATagPageAndASearch(t *testing.T) {
	r, _ := perfRouter(t)
	for _, target := range []string{"/tag/tag-00", "/?q=pixel"} {
		w := get(t, r, target)
		t.Logf("%s -> Cache-Control: %s | Cloudflare-CDN-Cache-Control: %s", target, w.Header().Get("Cache-Control"), w.Header().Get("Cloudflare-CDN-Cache-Control"))
	}
}
