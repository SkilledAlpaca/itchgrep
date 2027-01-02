package web

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"itchgrep/internal/web/static"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func staticServer(t *testing.T) *httptest.Server {
	t.Helper()
	r := chi.NewRouter()
	r.Use(Compress())
	r.Handle("/static/*", StaticHandler())
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

func TestStaticServesPrecompressedCopy(t *testing.T) {
	srv := staticServer(t)
	url := static.URL("app.css")

	plain, err := static.FS.ReadFile("app.css")
	require.NoError(t, err)

	got := rawDo(t, srv, http.MethodGet, url, gz)
	assert.Equal(t, http.StatusOK, got.StatusCode)
	assert.Equal(t, "gzip", got.Header.Get("Content-Encoding"))
	assert.Equal(t, []string{"Accept-Encoding"}, got.Header.Values("Vary"))
	assert.Equal(t, strconv.Itoa(len(got.Body)), got.Header.Get("Content-Length"))
	assert.Contains(t, got.Header.Get("Content-Type"), "text/css")
	assert.Equal(t, immutableCache, got.Header.Get("Cache-Control"))
	assert.Equal(t, string(plain), string(gunzip(t, got.Body)))
	assert.Less(t, len(got.Body), len(plain)/3, "level 9 should shrink the stylesheet well")

	// Level 9 is smaller than what the middleware would have made.
	want, ok := static.Gzipped("app.css")
	require.True(t, ok)
	assert.Equal(t, want, got.Body)

	// No gzip: the plain bytes, still varying on the encoding.
	for _, ae := range []string{"", "identity", "br"} {
		hdr := map[string]string{}
		if ae != "" {
			hdr["Accept-Encoding"] = ae
		}
		pl := rawDo(t, srv, http.MethodGet, url, hdr)
		assert.Empty(t, pl.Header.Get("Content-Encoding"), ae)
		assert.Equal(t, string(plain), string(pl.Body), ae)
		assert.Contains(t, pl.Header.Values("Vary"), "Accept-Encoding", ae)
	}
}

func TestStaticGzipLeavesHeadAndRangeAlone(t *testing.T) {
	srv := staticServer(t)
	url := static.URL("app.js")

	head := rawDo(t, srv, http.MethodHead, url, gz)
	assert.Empty(t, head.Header.Get("Content-Encoding"))
	assert.Empty(t, head.Body)

	part := rawDo(t, srv, http.MethodGet, url, map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-9"})
	assert.Equal(t, http.StatusPartialContent, part.StatusCode)
	assert.Empty(t, part.Header.Get("Content-Encoding"))
	assert.Len(t, part.Body, 10)
}

func TestStaticGzipSkipsImages(t *testing.T) {
	_, ok := static.Gzipped("og-image.png")
	assert.False(t, ok)
	srv := staticServer(t)
	got := rawDo(t, srv, http.MethodGet, static.URL("og-image.png"), gz)
	assert.Empty(t, got.Header.Get("Content-Encoding"))
	assert.Empty(t, got.Header.Values("Vary"))
}

func TestAcceptsGzip(t *testing.T) {
	for ae, want := range map[string]bool{
		"gzip": true, "GZIP": true, "br, gzip;q=0.5": true, "gzip; q=0": false,
		"gzip;q=0.0": false, "deflate": false, "": false, "gzip;q=junk": false,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if ae != "" {
			r.Header.Set("Accept-Encoding", ae)
		}
		assert.Equal(t, want, acceptsGzip(r), ae)
	}
}
