package fetcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBrowseRedirectHopsArePacedLikeRequests(t *testing.T) {
	withFreshLimiter(t, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			http.Redirect(w, r, "/b", http.StatusMovedPermanently)
		case "/b":
			http.Redirect(w, r, "/c", http.StatusMovedPermanently)
		case "/c":
			http.Redirect(w, r, "/d", http.StatusMovedPermanently)
		}
	}))
	defer srv.Close()

	start := time.Now()
	resp, _, err := doGet(srv.URL + "/a")
	require.NoError(t, err)
	resp.Body.Close()

	assert.GreaterOrEqual(t, time.Since(start), 280*time.Millisecond, "four requests at ten a second, one slot each")
}

func TestAPauseOpenedMeanwhileHoldsABrowseHopBack(t *testing.T) {
	withFreshLimiter(t, 1000)
	var bAt atomic.Int64
	var aAt time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			aAt = time.Now()
			l := limiter()
			l.mu.Lock()
			epoch := l.epoch
			l.mu.Unlock()
			l.pause(epoch, 400*time.Millisecond)
			http.Redirect(w, r, "/b", http.StatusMovedPermanently)
		case "/b":
			bAt.Store(time.Now().UnixNano())
		}
	}))
	defer srv.Close()

	resp, _, err := doGet(srv.URL + "/a")
	require.NoError(t, err)
	resp.Body.Close()

	assert.GreaterOrEqual(t, time.Duration(bAt.Load()-aAt.UnixNano()), 350*time.Millisecond, "the hop waits out the pause")
}

func TestGamePageRedirectHopsArePacedAndHonorAPause(t *testing.T) {
	var aAt time.Time
	var bAt atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/moved":
			aAt = time.Now()
			l := limiter()
			l.mu.Lock()
			epoch := l.epoch
			l.mu.Unlock()
			l.pause(epoch, 400*time.Millisecond)
			http.Redirect(w, r, "https://other.itch.io/new", http.StatusMovedPermanently)
		case "/new":
			bAt.Store(time.Now().UnixNano())
			w.Write([]byte(page(`<tr><td>Tags</td><td><a href="/games/tag-y">y</a></td></tr>`)))
		}
	}))
	defer srv.Close()
	testGameClient(t, srv)

	got := FetchGamePage(context.Background(), "https://s.itch.io/moved")

	assert.Equal(t, GamePageOK, got.Outcome)
	assert.GreaterOrEqual(t, time.Duration(bAt.Load()-aAt.UnixNano()), 350*time.Millisecond)
}

func TestBrowseRedirectsStayOnItchOverHTTPS(t *testing.T) {
	first := mustURL(t, "https://itch.io/games/tag-x?page=1")
	allowed := []string{
		"https://itch.io/games/genre-x", "https://www.itch.io/x", "https://studio.itch.io/g", "https://studio.itch.io:443/g",
	}
	refused := []string{
		"http://itch.io/x", "https://evil.example/x", "https://itch.io.evil.example/x", "https://studio.itch.io:8443/x",
		"https://user:pw@itch.io/x", "https://10.0.0.1/x", "http://127.0.0.1:80/x", "https://evilitch.io/x",
	}
	for _, u := range allowed {
		assert.True(t, hopStaysOnItch(first, mustURL(t, u)), u)
	}
	for _, u := range refused {
		assert.False(t, hopStaysOnItch(first, mustURL(t, u)), u)
	}
}

func TestABrowseRedirectOffItchIsNotFollowed(t *testing.T) {
	var hits atomic.Int64
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/x", http.StatusFound)
	}))
	defer srv.Close()
	withFreshLimiter(t, 1000)

	_, _, err := doGet(srv.URL + "/a")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect refused")
	assert.Zero(t, hits.Load())
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u
}

func withBodyLimit(t *testing.T, n int64) {
	t.Helper()
	prev := maxBrowseBodyBytes
	maxBrowseBodyBytes = n
	t.Cleanup(func() { maxBrowseBodyBytes = prev })
}

func TestAJSONPageOverTheBodyLimitIsAFailedPage(t *testing.T) {
	withBodyLimit(t, 2000)
	withFreshLimiter(t, 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"num_items":1,"page":1,"content":"` + strings.Repeat("x", 5000) + `"}`))
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)

	_, outcome := FetchAssetPage(Slice{Catalog: CatalogGames}, 1)

	assert.Equal(t, FetchFailed, outcome)
}

func TestAJSONPageUnderTheBodyLimitStillReads(t *testing.T) {
	withBodyLimit(t, 2000)
	withFreshLimiter(t, 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"num_items":1,"page":1,"content":"` + strings.Repeat("x", 1500) + `"}`))
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)

	got, outcome := FetchAssetPage(Slice{Catalog: CatalogGames}, 1)

	assert.Equal(t, FetchOK, outcome)
	assert.EqualValues(t, 1, got.NumItems)
}

func TestACountPageOverTheBodyLimitIsAnError(t *testing.T) {
	withBodyLimit(t, 2000)
	withFreshLimiter(t, 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<div class="game_count">(5 results)</div>` + strings.Repeat("<p>x</p>", 1000)))
	}))
	defer srv.Close()
	prev := countURL[CatalogGames]
	countURL[CatalogGames] = srv.URL
	t.Cleanup(func() { countURL[CatalogGames] = prev })

	_, err := GetCatalogCount(CatalogGames)

	require.Error(t, err)
	assert.ErrorIs(t, err, errBodyTooLarge)
}

func TestATagDocumentOverTheBodyLimitIsAnError(t *testing.T) {
	withBodyLimit(t, 2000)
	withFreshLimiter(t, 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat(`<a href="/games/tag-x">x</a>`, 500)))
	}))
	defer srv.Close()

	_, err := fetchTagLinks(context.Background(), CatalogGames, srv.URL)
	require.ErrorIs(t, err, errBodyTooLarge)

	withBaseURL(t, srv.URL)
	_, _, err = fetchTagPage(context.Background(), CatalogGames, "x")
	require.ErrorIs(t, err, errBodyTooLarge)
}

func TestAGamePageThatNeverAnswersIsUnavailableNotFailed(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	testGameClient(t, srv)
	srv.Close()

	got := FetchGamePage(context.Background(), "https://s.itch.io/g")

	assert.Equal(t, GamePageUnavailable, got.Outcome)
}
