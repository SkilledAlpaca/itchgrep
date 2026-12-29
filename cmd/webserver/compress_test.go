package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"itchgrep/internal/cache"
	"itchgrep/internal/metrics"
	"itchgrep/internal/web"
	"itchgrep/internal/web/static"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRouterCompressesText checks that newRouter mounts the compression
// middleware, and that what it compresses decompresses to what a client
// without gzip gets.
func TestRouterCompressesText(t *testing.T) {
	h := web.NewHandler(cache.NewCache(36), 0, nil)
	r := newRouter(h, metrics.New(), web.NewLimiter())

	do := func(target string, header map[string]string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.RemoteAddr = "10.2.0.1:1111"
		for k, v := range header {
			req.Header.Set(k, v)
		}
		r.ServeHTTP(w, req)
		return w
	}

	for _, target := range []string{"/robots.txt", "/opensearch.xml", static.URL("app.css"), static.URL("app.js")} {
		plain := do(target, nil)
		require.Equal(t, http.StatusOK, plain.Code, target)
		assert.Empty(t, plain.Header().Get("Content-Encoding"), target)

		got := do(target, map[string]string{"Accept-Encoding": "gzip"})
		require.Equal(t, http.StatusOK, got.Code, target)
		assert.Equal(t, "gzip", got.Header().Get("Content-Encoding"), target)
		assert.Contains(t, got.Header().Values("Vary"), "Accept-Encoding", target)
		zr, err := gzip.NewReader(bytes.NewReader(got.Body.Bytes()))
		require.NoError(t, err, target)
		body, err := io.ReadAll(zr)
		require.NoError(t, err, target)
		assert.Equal(t, plain.Body.Bytes(), body, target)
	}

	png := do(static.URL("apple-touch-icon.png"), map[string]string{"Accept-Encoding": "gzip"})
	assert.Equal(t, http.StatusOK, png.Code)
	assert.Empty(t, png.Header().Get("Content-Encoding"))

	part := do(static.URL("app.js"), map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-9"})
	assert.Equal(t, http.StatusPartialContent, part.Code)
	assert.Empty(t, part.Header().Get("Content-Encoding"))
	assert.Equal(t, 10, part.Body.Len())
}
