package web

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func canonicalHostServer() http.Handler {
	return CanonicalHost(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Reached", "yes")
		w.WriteHeader(http.StatusOK)
	}))
}

func hostRequest(method, host, target string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	req.Host = host
	return req
}

func TestWWWIsRedirectedToTheCanonicalOriginWithPathAndQuery(t *testing.T) {
	for _, c := range []struct{ host, target, want string }{
		{"www.itchgrep.com", "/", "https://itchgrep.com/"},
		{"www.itchgrep.com", "/tag/pixel-art", "https://itchgrep.com/tag/pixel-art"},
		{"www.itchgrep.com", "/?q=knight&tags=2d", "https://itchgrep.com/?q=knight&tags=2d"},
		{"www.itchgrep.com", "/tag/pixel-art?page=2", "https://itchgrep.com/tag/pixel-art?page=2"},
		{"WWW.ITCHGREP.COM", "/about", "https://itchgrep.com/about"},
		{"Www.ItchGrep.Com", "/about", "https://itchgrep.com/about"},
		{"www.itchgrep.com:443", "/about", "https://itchgrep.com/about"},
		{"www.itchgrep.com:8080", "/about", "https://itchgrep.com/about"},
		{"www.itchgrep.com", "/sitemap.xml", "https://itchgrep.com/sitemap.xml"},
		{"www.itchgrep.com", "/static/app.0123456789ab.css", "https://itchgrep.com/static/app.0123456789ab.css"},
		{"www.itchgrep.com", "/q?x=%20y%2F", "https://itchgrep.com/q?x=%20y%2F"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := httptest.NewRecorder()
			canonicalHostServer().ServeHTTP(w, hostRequest(method, c.host, c.target))
			assert.Equal(t, http.StatusMovedPermanently, w.Code, c.host+c.target)
			assert.Equal(t, c.want, w.Header().Get("Location"), method+" "+c.host+c.target)
			assert.Empty(t, w.Header().Get("X-Reached"), "the page behind is never run")
			if method == http.MethodHead {
				assert.Empty(t, w.Body.String())
			}
		}
	}
}

func TestRedirectIsCacheableForADayAndVariesOnHost(t *testing.T) {
	w := httptest.NewRecorder()
	canonicalHostServer().ServeHTTP(w, hostRequest(http.MethodGet, "www.itchgrep.com", "/"))
	assert.Equal(t, "public, max-age=86400", w.Header().Get("Cache-Control"))
	assert.Contains(t, w.Header().Values("Vary"), "Host")
}

func TestOtherHostsAreNeverRedirected(t *testing.T) {
	for _, host := range []string{
		"itchgrep.com", "ITCHGREP.COM", "127.0.0.1:8080", "localhost:8080", "localhost", "",
		"www.itchgrep.com.evil.example", "evil-www.itchgrep.com", "xwww.itchgrep.com", "www.itchgrep.com.", "wwww.itchgrep.com",
		"sub.www.itchgrep.com", "www.itchgrep.org", "itchgrep.com.www.itchgrep.com", "[::1]:8080", "app.itchgrep.com",
	} {
		w := httptest.NewRecorder()
		canonicalHostServer().ServeHTTP(w, hostRequest(http.MethodGet, host, "/tag/x"))
		assert.Equal(t, http.StatusOK, w.Code, "host "+host)
		assert.Equal(t, "yes", w.Header().Get("X-Reached"), "host "+host)
		assert.Empty(t, w.Header().Get("Location"), "host "+host)
	}
}

func TestHealthAndReadinessProbesAreAnsweredOnTheWWWHost(t *testing.T) {
	for _, path := range []string{"/healthz", "/readyz"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := httptest.NewRecorder()
			canonicalHostServer().ServeHTTP(w, hostRequest(method, "www.itchgrep.com", path))
			assert.Equal(t, http.StatusOK, w.Code, method+" "+path)
			assert.Equal(t, "yes", w.Header().Get("X-Reached"), path)
		}
	}
}

func TestOnlyGETAndHEADAreRedirected(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions, http.MethodPatch} {
		w := httptest.NewRecorder()
		canonicalHostServer().ServeHTTP(w, hostRequest(method, "www.itchgrep.com", "/results"))
		assert.Equal(t, http.StatusOK, w.Code, method)
		assert.Equal(t, "yes", w.Header().Get("X-Reached"), method)
	}
}

func TestRedirectCannotBeTurnedIntoAnOpenRedirect(t *testing.T) {
	for _, target := range []string{
		"//evil.example",
		"//evil.example/path",
		"///evil.example",
		"/%2F%2Fevil.example",
		"/%2f%2fevil.example",
		"/\\evil.example",
		"/\\\\evil.example",
		"/%5Cevil.example",
		"/../evil.example",
		"/.//evil.example",
		"/?next=//evil.example",
		"/@evil.example",
		"/:@evil.example",
		"/%0d%0aLocation:%20https://evil.example",
		"/%00",
		"/tag/..%2f..%2fevil.example",
	} {
		w := httptest.NewRecorder()
		req := hostRequest(http.MethodGet, "www.itchgrep.com", "/")
		parsed, err := url.ParseRequestURI(target)
		if err != nil {
			continue
		}
		req.URL = parsed
		req.RequestURI = target
		canonicalHostServer().ServeHTTP(w, req)

		loc := w.Header().Get("Location")
		require.NotEmpty(t, loc, target)
		got, err := url.Parse(loc)
		require.NoError(t, err, target)
		assert.Equal(t, "https", got.Scheme, target)
		assert.Equal(t, "itchgrep.com", got.Host, "the host is always the canonical one: "+target)
		assert.Empty(t, got.User.String(), target)
		assert.False(t, strings.ContainsAny(loc, "\r\n"), target)
		assert.True(t, strings.HasPrefix(loc, "https://itchgrep.com/"), target)
	}
}

func TestRedirectOverARealServerKeepsAnEvilPathOnTheCanonicalHost(t *testing.T) {
	srv := httptest.NewServer(canonicalHostServer())
	defer srv.Close()

	for _, target := range []string{"//evil.example/x", "///evil.example", "/\\evil.example", "/%2F%2Fevil.example"} {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		require.NoError(t, err)
		_, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: www.itchgrep.com\r\nConnection: close\r\n\r\n", target)
		require.NoError(t, err)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		require.NoError(t, err, target)
		resp.Body.Close()
		conn.Close()
		require.Equal(t, http.StatusMovedPermanently, resp.StatusCode, target)
		loc, err := url.Parse(resp.Header.Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, "itchgrep.com", loc.Host, target)
		assert.Equal(t, "https", loc.Scheme, target)
	}
}
