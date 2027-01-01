package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"itchgrep/internal/cache"
	"itchgrep/internal/metrics"
	"itchgrep/internal/web"
	"itchgrep/internal/web/static"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rateLimitedGroupMarkerPointer identifies web.RateLimitedGroupMarker among
// a route's middleware chain. Comparing func values directly is not legal in
// Go (func is not a comparable type); comparing their reflect.Value.Pointer
// is, and is reliable specifically because RateLimitedGroupMarker is a plain
// top-level function, not a method value or a closure - see its own doc
// comment in internal/web/ratelimit.go for why that distinction matters
// here.
func rateLimitedGroupMarkerPointer() uintptr {
	return reflect.ValueOf(web.RateLimitedGroupMarker).Pointer()
}

// TestEveryRateLimitedRouteHasABreakdownClassification is what
// docs/patterns.md promises a maintainer: adding a rate-limited route
// without a matching internal/metrics classification fails CI, not
// silently under-counts on /stats. The previous version of this test (see
// internal/metrics/metrics_test.go's git history) could not actually keep
// that promise - it asserted a hand-copied slice of route constants against
// itself, so it passed no matter what cmd/webserver/main.go's real router
// contained.
//
// This version builds the actual router newRouter produces - the same
// function main() calls - and walks it with chi.Walk, which is the one
// thing internal/metrics can never do: that package deliberately has no
// dependency on internal/web or chi (see its own package doc, "the
// dependency stays one-directional"), so a router-walking test cannot live
// there. It belongs here, one layer up, where chi and metrics are both
// already in scope.
func TestEveryRateLimitedRouteHasABreakdownClassification(t *testing.T) {
	h := web.NewHandler(cache.NewCache(36), 0, nil)
	limiter := web.NewLimiter()
	r := newRouter(h, metrics.New(), limiter)

	var rateLimitedRoutes []string
	err := chi.Walk(r, func(method, route string, handler http.Handler, mws ...func(http.Handler) http.Handler) error {
		for _, mw := range mws {
			if reflect.ValueOf(mw).Pointer() == rateLimitedGroupMarkerPointer() {
				rateLimitedRoutes = append(rateLimitedRoutes, route)
				break
			}
		}
		return nil
	})
	require.NoError(t, err)
	// A regression here means the marker itself stopped showing up in the
	// walk - chi.Walk's own contract changed, or RateLimitedGroupMarker was
	// dropped from the r.Group in newRouter - either way this test would
	// otherwise pass vacuously by finding nothing to check.
	require.NotEmpty(t, rateLimitedRoutes, "chi.Walk must find the rate-limited group's own routes")

	for _, route := range rateLimitedRoutes {
		c := metrics.New()
		c.RecordRequest(route, false, 200)
		snap := c.Snapshot()
		assert.EqualValues(t, 0, snap.Other, "%s is rate-limited in newRouter but has no metrics.go classification - it will silently under-count on /stats", route)
	}
}

// TestInfraAndNotFoundRoutesAreRateLimited is the regression test for idx
// 31: /sitemap.xml (a hand-built XML document with no edge-cache protection
// against a query-string cache-buster) and the 404 handler (a full templ
// render for literally any unmatched path) used to sit outside the
// rate-limited group entirely, alongside /robots.txt and /opensearch.xml.
// This drives real requests through the actual router and checks the
// limiter's own observable effect - a 429 on the second hit - rather than
// inspecting the middleware chain, so it is independent of
// TestEveryRateLimitedRouteHasABreakdownClassification's reflection-based
// approach above.
func TestInfraAndNotFoundRoutesAreRateLimited(t *testing.T) {
	t.Setenv("RATE_LIMIT_RPS", "1")
	t.Setenv("RATE_LIMIT_BURST", "1")
	h := web.NewHandler(cache.NewCache(36), 0, nil)
	limiter := web.NewLimiter()
	r := newRouter(h, metrics.New(), limiter)

	for i, path := range []string{"/robots.txt", "/opensearch.xml", "/sitemap.xml", "/no-such-page"} {
		// A distinct client per path: the limiter keys on the caller, not the
		// path, so reusing one address across iterations would have the
		// second path's very first request arrive against an already-spent
		// budget from the path before it.
		addr := fmt.Sprintf("10.0.0.%d:1111", i+1)

		first := httptest.NewRecorder()
		req1 := httptest.NewRequest(http.MethodGet, path, nil)
		req1.RemoteAddr = addr
		r.ServeHTTP(first, req1)
		require.NotEqual(t, http.StatusTooManyRequests, first.Code, "%s: the first request must not be limited", path)

		second := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodGet, path, nil)
		req2.RemoteAddr = addr
		r.ServeHTTP(second, req2)
		assert.Equal(t, http.StatusTooManyRequests, second.Code, "%s: a second request from the same client must now be rate limited", path)
	}
}

// TestHashedStaticFilesAreNotRateLimited is the regression test for the shell
// loading about eleven static files on a first visit: two quick first visits
// behind one address drained the shared bucket and the stylesheet got a 429.
// Fingerprinted files are immutable and served from memory, so they draw no
// token; every other route, including a bare or stale static name, still does.
func TestHashedStaticFilesAreNotRateLimited(t *testing.T) {
	t.Setenv("RATE_LIMIT_RPS", "1")
	t.Setenv("RATE_LIMIT_BURST", "1")
	h := web.NewHandler(cache.NewCache(36), 0, nil)
	r := newRouter(h, metrics.New(), web.NewLimiter())

	hashed := static.URL("app.css")
	for i := 0; i < 30; i++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, hashed, nil)
		req.RemoteAddr = "10.1.0.1:1111"
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "request %d for %s", i, hashed)
	}

	// The same client is still limited everywhere else: the static files drew nothing,
	// so the first request passes and the second is refused.
	for i, want := range []int{http.StatusNotFound, http.StatusTooManyRequests} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/no-such-page", nil)
		req.RemoteAddr = "10.1.0.2:1111"
		r.ServeHTTP(w, req)
		require.Equal(t, want, w.Code, "non-static request %d", i)
	}

	bare := "/static/app.css"
	var codes []int
	for i := 0; i < 3; i++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, bare, nil)
		req.RemoteAddr = "10.1.0.3:1111"
		r.ServeHTTP(w, req)
		codes = append(codes, w.Code)
	}
	assert.Contains(t, codes, http.StatusTooManyRequests, "the unversioned name keeps the limit")
}

// hammer sends n requests from one client and returns the status codes.
func hammer(r http.Handler, method, target, remote string, n int) []int {
	var codes []int
	for i := 0; i < n; i++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, target, nil)
		req.RemoteAddr = remote
		r.ServeHTTP(w, req)
		codes = append(codes, w.Code)
	}
	return codes
}

// TestStaticExemptionOnlyCoversRealHashedFilesRoutedAsStatic closes the
// bypasses: the exemption must agree with the router about what a path is, and
// only a path that resolves to an embedded hashed file may skip the limit.
func TestStaticExemptionOnlyCoversRealHashedFilesRoutedAsStatic(t *testing.T) {
	t.Setenv("RATE_LIMIT_RPS", "1")
	t.Setenv("RATE_LIMIT_BURST", "1")
	h := web.NewHandler(cache.NewCache(36), 0, nil)
	r := newRouter(h, metrics.New(), web.NewLimiter())
	hashed := static.URL("app.css")

	encoded := "/%73tatic" + strings.TrimPrefix(hashed, "/static")
	assert.Contains(t, hammer(r, http.MethodGet, encoded, "10.2.0.1:1", 5), http.StatusTooManyRequests,
		"an encoded /static prefix is routed elsewhere, so it keeps the limit")

	assert.Contains(t, hammer(r, http.MethodGet, "/static/does-not-exist.css", "10.2.0.2:1", 5), http.StatusTooManyRequests,
		"a miss under /static stays limited")

	for _, code := range hammer(r, http.MethodGet, hashed, "10.2.0.3:1", 20) {
		assert.Equal(t, http.StatusOK, code)
	}

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		assert.Contains(t, hammer(r, method, hashed, "10.2.0.4:1", 5), http.StatusTooManyRequests,
			method+" on a static path is limited")
	}
}

// TestNewSearchEnginePagesAreRoutedLimitedAndCountedAsOther: /tags and
// /llms.txt answer GET and HEAD, share the limiter's budget, and are not page
// views of a named bucket, so /stats keeps its breakdown as it is.
func TestTagsAndLLMsRoutesAreLimitedAndCountedAsOther(t *testing.T) {
	t.Setenv("RATE_LIMIT_RPS", "1")
	t.Setenv("RATE_LIMIT_BURST", "1")
	m := metrics.New()
	h := web.NewHandler(cache.NewCache(36), 0, nil)
	r := newRouter(h, m, web.NewLimiter())

	for i, path := range []string{"/tags", "/llms.txt"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			addr := fmt.Sprintf("10.3.%d.%d:1", i, len(method))
			codes := hammer(r, method, path, addr, 2)
			assert.NotEqual(t, http.StatusNotFound, codes[0], method+" "+path+" is a route")
			assert.NotEqual(t, http.StatusMethodNotAllowed, codes[0], method+" "+path)
			assert.Equal(t, http.StatusTooManyRequests, codes[1], method+" "+path+" is limited")
		}
	}

	marked := map[string]bool{}
	require.NoError(t, chi.Walk(r, func(method, route string, _ http.Handler, mws ...func(http.Handler) http.Handler) error {
		for _, mw := range mws {
			if reflect.ValueOf(mw).Pointer() == rateLimitedGroupMarkerPointer() {
				marked[route] = true
			}
		}
		return nil
	}))
	assert.False(t, marked["/tags"], "/tags has no bucket of its own")
	assert.False(t, marked["/llms.txt"])

	c := metrics.New()
	c.RecordRequest("/tags", false, 200)
	assert.EqualValues(t, 1, c.Snapshot().Other, "a /tags view is counted under other")
}

// TestSharedCollectionRoutesAreLimitedAndCountedAsOther: the shell and the
// lookup answer, share the limiter's budget (a POST draws a token like a GET),
// and are not a named /stats bucket.
func TestSharedCollectionRoutesAreLimitedAndCountedAsOther(t *testing.T) {
	t.Setenv("RATE_LIMIT_RPS", "1")
	t.Setenv("RATE_LIMIT_BURST", "1")
	h := web.NewHandler(cache.NewCache(36), 0, nil)
	r := newRouter(h, metrics.New(), web.NewLimiter())

	do := func(method, target, addr string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, target, strings.NewReader(`{"ids":["1"]}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = addr
		r.ServeHTTP(w, req)
		return w.Code
	}
	assert.NotEqual(t, http.StatusTooManyRequests, do(http.MethodPost, "/shared/listings", "10.5.0.1:1"))
	assert.Equal(t, http.StatusTooManyRequests, do(http.MethodPost, "/shared/listings", "10.5.0.1:1"), "a lookup is limited")
	assert.NotEqual(t, http.StatusNotFound, do(http.MethodGet, "/shared", "10.5.0.2:1"))
	assert.Equal(t, http.StatusTooManyRequests, do(http.MethodGet, "/shared", "10.5.0.2:1"), "the page is limited")
	assert.Equal(t, http.StatusMethodNotAllowed, do(http.MethodGet, "/shared/listings", "10.5.0.3:1"), "ids are not read from an address")

	marked := map[string]bool{}
	require.NoError(t, chi.Walk(r, func(method, route string, _ http.Handler, mws ...func(http.Handler) http.Handler) error {
		for _, mw := range mws {
			if reflect.ValueOf(mw).Pointer() == rateLimitedGroupMarkerPointer() {
				marked[route] = true
			}
		}
		return nil
	}))
	assert.False(t, marked["/shared"])
	assert.False(t, marked["/shared/listings"])
}

// TestWWWIsRedirectedByTheRealRouterButProbesAreNot drives the whole stack:
// the www host is sent to the canonical origin, every other host and the two
// probes are not.
func TestWWWIsRedirectedByTheRealRouterButProbesAreNot(t *testing.T) {
	h := web.NewHandler(cache.NewCache(36), 0, nil)
	r := newRouter(h, metrics.New(), web.NewLimiter())

	do := func(method, host, target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, target, nil)
		req.Host = host
		req.RemoteAddr = "10.4.0.1:1"
		r.ServeHTTP(w, req)
		return w
	}

	w := do(http.MethodGet, "www.itchgrep.com", "/tag/pixel-art?page=2")
	assert.Equal(t, http.StatusMovedPermanently, w.Code)
	assert.Equal(t, "https://itchgrep.com/tag/pixel-art?page=2", w.Header().Get("Location"))
	assert.Equal(t, http.StatusMovedPermanently, do(http.MethodHead, "WWW.ITCHGREP.COM:443", "/").Code)

	assert.Equal(t, http.StatusOK, do(http.MethodGet, "www.itchgrep.com", "/healthz").Code)
	assert.Equal(t, http.StatusOK, do(http.MethodGet, "127.0.0.1:8080", "/healthz").Code)
	assert.NotEqual(t, http.StatusMovedPermanently, do(http.MethodGet, "itchgrep.com", "/about").Code)
	assert.NotEqual(t, http.StatusMovedPermanently, do(http.MethodGet, "127.0.0.1:8080", "/about").Code)
	assert.NotEqual(t, http.StatusMovedPermanently, do(http.MethodGet, "localhost", "/tag/pixel-art").Code)
	assert.NotEqual(t, http.StatusMovedPermanently, do(http.MethodGet, "www.itchgrep.com", "/readyz").Code, "readiness is answered on any host")
	assert.Equal(t, http.StatusNotFound, do(http.MethodGet, "www.itchgrep.com", "/wp-login.php").Code, "a scanner on the www name is still a probe")
}
