package fetcher

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestARedirectLoopStopsAtFiveRedirects(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Redirect(w, r, r.URL.Path, http.StatusMovedPermanently)
	}))
	defer srv.Close()

	_, err := newHTTPClient().Get(srv.URL + "/games/tag-x?page=1&format=json")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "5 redirects")
	assert.LessOrEqual(t, requests.Load(), int64(6), "a small limit, not a loop that runs until the client timeout")
}

func TestTheQueryIsRestoredOnEveryHopThatLostIt(t *testing.T) {
	var final string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			http.Redirect(w, r, "/b", http.StatusMovedPermanently)
		case "/b":
			http.Redirect(w, r, "/c", http.StatusMovedPermanently)
		default:
			final = r.URL.RawQuery
		}
	}))
	defer srv.Close()

	resp, err := newHTTPClient().Get(srv.URL + "/a?page=3&format=json")
	require.NoError(t, err)
	resp.Body.Close()

	assert.Equal(t, "page=3&format=json", final, "the second canonicalizing hop loses the query just as the first does")
}

func TestARedirectKeepsTheQueryTheServerPutOnIt(t *testing.T) {
	var final string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a" {
			http.Redirect(w, r, "/b?page=9", http.StatusMovedPermanently)
			return
		}
		final = r.URL.RawQuery
	}))
	defer srv.Close()

	resp, err := newHTTPClient().Get(srv.URL + "/a?page=3")
	require.NoError(t, err)
	resp.Body.Close()

	assert.Equal(t, "page=9", final)
}

// itch.io answers /games/tag-action?format=json&page=2 with a redirect to
// /games/genre-action?page=2: the page survives and the format does not, so the
// followed request would come back as HTML.
func TestARedirectThatDropsOnlyTheFormatGetsItBack(t *testing.T) {
	var final url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/games/tag-action" {
			http.Redirect(w, r, "/games/genre-action?page="+r.URL.Query().Get("page"), http.StatusMovedPermanently)
			return
		}
		final = r.URL.Query()
	}))
	defer srv.Close()

	resp, err := newHTTPClient().Get(srv.URL + "/games/tag-action?format=json&page=2")
	require.NoError(t, err)
	resp.Body.Close()

	assert.Equal(t, url.Values{"format": {"json"}, "page": {"2"}}, final)
}

func TestTheQueryIsNeverCarriedToADifferentHost(t *testing.T) {
	var other string
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other = r.URL.RawQuery
	}))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/landing", http.StatusMovedPermanently)
	}))
	defer srv.Close()

	resp, err := newHTTPClient().Get(srv.URL + "/a?page=3&format=json")
	if err == nil {
		resp.Body.Close()
	}

	assert.Empty(t, other, "a redirect off itch.io must not receive the page parameters")
}
