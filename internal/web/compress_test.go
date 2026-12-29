package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"itchgrep/internal/metrics"
	"itchgrep/internal/web/static"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rawResponse is a response as it came off the wire: the client never
// decompresses on its own, so the test sees exactly what a proxy would.
type rawResponse struct {
	*http.Response
	Body []byte
}

func rawDo(t *testing.T, srv *httptest.Server, method, target string, header map[string]string) rawResponse {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+target, nil)
	require.NoError(t, err)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	client := &http.Client{
		Transport:     &http.Transport{DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return rawResponse{resp, body}
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	require.NoError(t, err)
	out, err := io.ReadAll(zr)
	require.NoError(t, err)
	return out
}

var gz = map[string]string{"Accept-Encoding": "gzip"}

// compressServer mounts Compress behind RequestLogger exactly as newRouter
// does, over handlers that cover each shape of response the site sends.
func compressServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	lines := captureEvents(t)
	page := strings.Repeat(`<li class="result"><a href="/asset/1">Pixel Asset</a></li>`+"\n", 2000)
	r := chi.NewRouter()
	r.Use(RequestLogger(false, nil, metrics.New()))
	r.Use(Compress())
	html := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "public, max-age=300")
			w.Header().Set("X-Itchgrep-Build", "abc")
			w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
			io.WriteString(w, body)
		}
	}
	r.Get("/page", html(page))
	r.Head("/page", html(page))
	r.Get("/small", html("ok"))
	r.Get("/empty", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	})
	r.Get("/sized", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", "4000")
		io.WriteString(w, strings.Repeat("a", 4000))
	})
	r.Get("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/page", http.StatusFound)
	})
	r.Get("/bare-redirect", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/page")
		w.WriteHeader(http.StatusFound)
	})
	r.Get("/notmodified", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.WriteHeader(http.StatusNotModified)
	})
	r.Get("/notmodified-typed", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotModified)
	})
	r.Get("/missing", http.NotFound)
	r.Get("/busy", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Retry-After", "2")
		w.Header().Set("X-Itchgrep-Build", "abc")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, strings.Repeat("<p>busy</p>", 100))
	})
	r.Get("/limited", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Cache-Control", "no-store")
		tooManyRequests(w, r)
	})
	r.Get("/image", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(bytes.Repeat([]byte{0}, 4000))
	})
	r.Get("/stream", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<p>first</p>")
		w.(http.Flusher).Flush()
		io.WriteString(w, "<p>second</p>")
	})
	r.Get("/early-flush", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.(http.Flusher).Flush()
		io.WriteString(w, "<p>late</p>")
	})
	r.Get("/robots.txt", HandleRobots)
	r.Get("/opensearch.xml", HandleOpenSearch)
	r.Get("/favicon.ico", HandleFavicon)
	r.Handle("/static/*", StaticHandler())

	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv, lines
}

func TestCompressSendsGzipToClientsThatAcceptIt(t *testing.T) {
	srv, _ := compressServer(t)
	plain := rawDo(t, srv, "GET", "/page", nil)
	require.Equal(t, 200, plain.StatusCode)
	require.Greater(t, len(plain.Body), 100000)

	got := rawDo(t, srv, "GET", "/page", gz)
	assert.Equal(t, 200, got.StatusCode)
	assert.Equal(t, "gzip", got.Header.Get("Content-Encoding"))
	assert.Contains(t, got.Header.Values("Vary"), "Accept-Encoding")
	assert.Less(t, len(got.Body), len(plain.Body)/5)
	assert.Equal(t, plain.Body, gunzip(t, got.Body), "the body decompresses to exactly the plain one")
	if cl := got.Header.Get("Content-Length"); cl != "" {
		assert.Equal(t, int64(len(got.Body)), got.ContentLength, "any Content-Length describes the compressed body")
	}
	assert.Equal(t, "public, max-age=300", got.Header.Get("Cache-Control"))
	assert.Equal(t, "abc", got.Header.Get(buildHeader))
	assert.Equal(t, "Mon, 02 Jan 2006 15:04:05 GMT", got.Header.Get("Last-Modified"))
	assert.Equal(t, "text/html; charset=utf-8", got.Header.Get("Content-Type"))

	assert.Empty(t, plain.Header.Get("Content-Encoding"))
	no := rawDo(t, srv, "GET", "/page", map[string]string{"Accept-Encoding": "identity"})
	assert.Empty(t, no.Header.Get("Content-Encoding"))
	assert.Equal(t, plain.Body, no.Body)
}

func TestCompressDropsAStaleContentLength(t *testing.T) {
	srv, _ := compressServer(t)
	plain := rawDo(t, srv, "GET", "/sized", nil)
	assert.Equal(t, int64(4000), plain.ContentLength)
	got := rawDo(t, srv, "GET", "/sized", gz)
	assert.Equal(t, "gzip", got.Header.Get("Content-Encoding"))
	assert.NotEqual(t, "4000", got.Header.Get("Content-Length"))
	assert.Equal(t, plain.Body, gunzip(t, got.Body))
}

func TestCompressLeavesResponsesWithoutABodyAlone(t *testing.T) {
	srv, _ := compressServer(t)
	for _, tt := range []struct {
		name, method, target string
		status               int
	}{
		{"HEAD", "HEAD", "/page", 200},
		{"empty 200", "GET", "/empty", 200},
		{"bare 302", "GET", "/bare-redirect", 302},
		{"304", "GET", "/notmodified", 304},
		{"304 with a type set", "GET", "/notmodified-typed", 304},
	} {
		got := rawDo(t, srv, tt.method, tt.target, gz)
		assert.Equal(t, tt.status, got.StatusCode, tt.name)
		assert.Empty(t, got.Body, tt.name)
		assert.Empty(t, got.Header.Get("Content-Encoding"), "%s: a gzip header on an empty body", tt.name)
	}
}

func TestCompressKeepsStatusAndHeadersOnErrorsAndRedirects(t *testing.T) {
	srv, _ := compressServer(t)

	red := rawDo(t, srv, "GET", "/redirect", gz)
	assert.Equal(t, 302, red.StatusCode)
	assert.Equal(t, "/page", red.Header.Get("Location"))
	if red.Header.Get("Content-Encoding") == "gzip" {
		assert.Contains(t, string(gunzip(t, red.Body)), "/page")
	} else {
		assert.Contains(t, string(red.Body), "/page")
	}

	nf := rawDo(t, srv, "GET", "/missing", gz)
	assert.Equal(t, 404, nf.StatusCode)
	body := nf.Body
	if nf.Header.Get("Content-Encoding") == "gzip" {
		body = gunzip(t, body)
	}
	assert.Contains(t, string(body), "404 page not found")

	busy := rawDo(t, srv, "GET", "/busy", gz)
	assert.Equal(t, 503, busy.StatusCode)
	assert.Equal(t, "2", busy.Header.Get("Retry-After"))
	assert.Equal(t, "abc", busy.Header.Get(buildHeader))
	assert.Equal(t, "gzip", busy.Header.Get("Content-Encoding"))
	assert.Contains(t, string(gunzip(t, busy.Body)), "<p>busy</p>")

	for _, accept := range []string{"text/html", "*/*"} {
		lim := rawDo(t, srv, "GET", "/limited", map[string]string{"Accept-Encoding": "gzip", "Accept": accept})
		assert.Equal(t, 429, lim.StatusCode)
		assert.Equal(t, "1", lim.Header.Get("Retry-After"))
		assert.Equal(t, "no-store", lim.Header.Get("Cache-Control"))
		body := lim.Body
		if lim.Header.Get("Content-Encoding") == "gzip" {
			body = gunzip(t, body)
		}
		assert.NotEmpty(t, body, accept)
	}
	hx := rawDo(t, srv, "GET", "/limited", map[string]string{"Accept-Encoding": "gzip", "HX-Request": "true"})
	assert.Equal(t, 429, hx.StatusCode)
	assert.Equal(t, "1", hx.Header.Get("Retry-After"))
	assert.Equal(t, "gzip", hx.Header.Get("Content-Encoding"))
	assert.NotEmpty(t, gunzip(t, hx.Body))
}

func TestCompressSkipsContentThatIsAlreadyCompressed(t *testing.T) {
	srv, _ := compressServer(t)
	got := rawDo(t, srv, "GET", "/image", gz)
	assert.Empty(t, got.Header.Get("Content-Encoding"))
	assert.Len(t, got.Body, 4000)

	for _, name := range []string{"apple-touch-icon.png", "vendor/fleeceforge-chrome/fleeceforge-logo-v2-150.png"} {
		got := rawDo(t, srv, "GET", "/static/"+name, gz)
		require.Equal(t, 200, got.StatusCode, name)
		assert.Empty(t, got.Header.Get("Content-Encoding"), name)
	}
}

func TestCompressCoversEveryTextFormatTheSiteServes(t *testing.T) {
	srv, _ := compressServer(t)
	for _, tt := range []struct{ target, contentType string }{
		{"/robots.txt", "text/plain"},
		{"/opensearch.xml", "application/opensearchdescription+xml"},
		{"/favicon.ico", "image/svg+xml"},
		{"/static/" + static.URL("app.css")[len("/static/"):], "text/css"},
		{"/static/app.js", "text/javascript"},
		{"/static/vendor/fleeceforge-chrome/manifest.json", "application/json"},
	} {
		plain := rawDo(t, srv, "GET", tt.target, nil)
		require.Equal(t, 200, plain.StatusCode, tt.target)
		assert.Contains(t, plain.Header.Get("Content-Type"), tt.contentType, tt.target)
		got := rawDo(t, srv, "GET", tt.target, gz)
		assert.Equal(t, "gzip", got.Header.Get("Content-Encoding"), tt.target)
		assert.Equal(t, plain.Body, gunzip(t, got.Body), tt.target)
	}
}

func TestCompressedAndPlainStaticRangesAreCorrect(t *testing.T) {
	srv, _ := compressServer(t)
	full := rawDo(t, srv, "GET", "/static/app.js", nil)
	require.Equal(t, 200, full.StatusCode)

	part := rawDo(t, srv, "GET", "/static/app.js", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=10-109"})
	assert.Equal(t, 206, part.StatusCode)
	assert.Empty(t, part.Header.Get("Content-Encoding"), "a range is counted in plain bytes, so it is never compressed")
	assert.Equal(t, "bytes 10-109/"+itoa(len(full.Body)), part.Header.Get("Content-Range"))
	assert.Equal(t, full.Body[10:110], part.Body)

	bad := rawDo(t, srv, "GET", "/static/app.js", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=999999999-"})
	assert.Equal(t, 416, bad.StatusCode)
	assert.Empty(t, bad.Header.Get("Content-Encoding"))

	head := rawDo(t, srv, "HEAD", "/static/app.js", gz)
	assert.Equal(t, 200, head.StatusCode)
	assert.Empty(t, head.Header.Get("Content-Encoding"))
	assert.Equal(t, int64(len(full.Body)), head.ContentLength)
	assert.Empty(t, head.Body)

	cond := rawDo(t, srv, "GET", "/static/app.js", map[string]string{"Accept-Encoding": "gzip", "If-Modified-Since": "Mon, 02 Jan 2090 15:04:05 GMT"})
	assert.Equal(t, 200, cond.StatusCode, "embedded files carry no validator, so a conditional request is a full response")
	assert.Equal(t, full.Body, gunzip(t, cond.Body))
	cond = rawDo(t, srv, "GET", "/static/app.js", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": `"x"`})
	assert.Equal(t, 200, cond.StatusCode)
	assert.Equal(t, full.Body, gunzip(t, cond.Body))
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestCompressKeepsStreamingWorking(t *testing.T) {
	srv, _ := compressServer(t)
	for _, target := range []string{"/stream", "/early-flush"} {
		plain := rawDo(t, srv, "GET", target, nil)
		got := rawDo(t, srv, "GET", target, gz)
		assert.Equal(t, 200, got.StatusCode, target)
		assert.Equal(t, "gzip", got.Header.Get("Content-Encoding"), target)
		assert.Equal(t, plain.Body, gunzip(t, got.Body), target)
	}
}

func TestAccessLogCountsTheBytesSent(t *testing.T) {
	srv, lines := compressServer(t)
	plain := rawDo(t, srv, "GET", "/page", nil)
	got := rawDo(t, srv, "GET", "/page", gz)
	missing := rawDo(t, srv, "GET", "/missing", gz)
	head := rawDo(t, srv, "HEAD", "/page", gz)
	nm := rawDo(t, srv, "GET", "/notmodified", gz)

	var recs []accessRecord
	for _, l := range *lines {
		var rec accessRecord
		require.NoError(t, json.Unmarshal([]byte(l), &rec))
		recs = append(recs, rec)
	}
	require.Len(t, recs, 5)
	assert.Equal(t, 200, recs[0].Status)
	assert.Equal(t, len(plain.Body), recs[0].Bytes)
	assert.Equal(t, 200, recs[1].Status)
	assert.Equal(t, len(got.Body), recs[1].Bytes, "the logged bytes are the compressed size")
	assert.Less(t, recs[1].Bytes, recs[0].Bytes)
	assert.Equal(t, 404, recs[2].Status)
	assert.Equal(t, len(missing.Body), recs[2].Bytes)
	assert.Equal(t, 200, recs[3].Status)
	assert.Empty(t, head.Body)
	assert.Equal(t, 304, recs[4].Status)
	assert.Zero(t, recs[4].Bytes)
	assert.Empty(t, nm.Body)
}

func TestCompressOverRealPagesRoundTrips(t *testing.T) {
	r, _ := perfRouter(t)
	srv := httptest.NewServer(Compress()(r))
	t.Cleanup(srv.Close)
	for _, target := range []string{"/", "/?q=pixel", "/results?q=pixel", "/tag/tag-00", "/new", "/about", "/stats", "/no-such-page"} {
		plain := rawDo(t, srv, "GET", target, nil)
		got := rawDo(t, srv, "GET", target, gz)
		assert.Equal(t, plain.StatusCode, got.StatusCode, target)
		assert.Empty(t, plain.Header.Get("Content-Encoding"), target)
		assert.Equal(t, "gzip", got.Header.Get("Content-Encoding"), target)
		assert.Contains(t, got.Header.Values("Vary"), "Accept-Encoding", target)
		assert.Equal(t, plain.Body, gunzip(t, got.Body), target)
		assert.Equal(t, plain.Header.Get(buildHeader), got.Header.Get(buildHeader), target)
		assert.Equal(t, plain.Header.Get("Cache-Control"), got.Header.Get("Cache-Control"), target)
		assert.Equal(t, plain.Header.Get("Last-Modified"), got.Header.Get("Last-Modified"), target)
	}

	lm := rawDo(t, srv, "GET", "/", gz).Header.Get("Last-Modified")
	require.NotEmpty(t, lm)
	nm := rawDo(t, srv, "GET", "/", map[string]string{"Accept-Encoding": "gzip", "If-Modified-Since": lm})
	assert.Equal(t, 304, nm.StatusCode)
	assert.Empty(t, nm.Body)
	assert.Empty(t, nm.Header.Get("Content-Encoding"))
	assert.NotEmpty(t, nm.Header.Get("Cache-Control"))

	head := rawDo(t, srv, "HEAD", "/results?q=pixel", gz)
	assert.Equal(t, 200, head.StatusCode)
	assert.Empty(t, head.Body)
	assert.Empty(t, head.Header.Get("Content-Encoding"))
}
