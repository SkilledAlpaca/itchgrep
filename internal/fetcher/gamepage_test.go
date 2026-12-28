package fetcher

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
)

func page(rows string) string {
	return `<html><body><div class="formatted_description"><p>About</p></div>
<div class="game_info_panel_widget"><table><tbody>
<tr><td>Status</td><td><a href="https://itch.io/games/released">Released</a></td></tr>` + rows + `</tbody></table></div></body></html>`
}

func TestParseGamePageTagsAndGenres(t *testing.T) {
	html := page(`<tr><td>Genre</td><td><a href="https://itch.io/games/genre-puzzle">Puzzle</a>, <a href="/games/genre-visual-novel">Visual Novel</a></td></tr>
<tr><td>Tags</td><td><a href="https://itch.io/games/tag-pixel-art">Pixel Art</a>, <a href="https://itch.io/games/tag-2d">2D</a>, <a href="https://itch.io/games/tag-2d">2D</a></td></tr>`)
	assert.Equal(t, []string{"2d", "pixel-art", "puzzle", "visual-novel"}, ParseGamePage(strings.NewReader(html)))
}

func TestParseGamePageAttributeOrderAndEntities(t *testing.T) {
	html := page(`<tr><td>Tags</td><td><a class="x" data-a="1" href='https://itch.io/games/tag-8-bit?x=1&amp;y=2'>8&nbsp;bit &amp; more</a><a title="t" href="https://itch.io/games/tag-a&#45;b">A-B</a></td></tr>`)
	assert.Equal(t, []string{"8-bit", "a-b"}, ParseGamePage(strings.NewReader(html)))
}

func TestParseGamePageMissingRows(t *testing.T) {
	assert.Empty(t, ParseGamePage(strings.NewReader(page(""))))
	assert.Empty(t, ParseGamePage(strings.NewReader("<html></html>")))
	assert.Empty(t, ParseGamePage(strings.NewReader("")))
	only := page(`<tr><td>Genre</td><td><a href="/games/genre-action">Action</a></td></tr>`)
	assert.Equal(t, []string{"action"}, ParseGamePage(strings.NewReader(only)))
}

func TestParseGamePageIgnoresTheCreatorsOwnTable(t *testing.T) {
	html := `<div class="formatted_description"><div class="game_info_panel_widget"><table>
<tr><td>Tags</td><td><a href="/games/tag-fake">fake</a></td></tr></table></div></div>` +
		page(`<tr><td>Tags</td><td><a href="/games/tag-real">real</a></td></tr>`)
	assert.Equal(t, []string{"real"}, ParseGamePage(strings.NewReader(html)))
}

func TestParseGamePageIgnoresForeignAndMalformedLinks(t *testing.T) {
	html := page(`<tr><td>Tags</td><td>
<a href="https://evil.example/games/tag-evil">e</a>
<a href="/games/tag-UPPER">u</a>
<a href="/games/tag--lead">l</a>
<a href="/games/tag-` + strings.Repeat("a", 60) + `">long</a>
<a href="/games/tag-ok/extra">extra</a>
<a href="/games/tag-good">good</a>
<a href="javascript:alert(1)">js</a><a>nohref</a></td></tr>`)
	assert.Equal(t, []string{"good"}, ParseGamePage(strings.NewReader(html)))
}

func TestParseGamePageTruncatedAndHostileHTML(t *testing.T) {
	full := page(`<tr><td>Tags</td><td><a href="/games/tag-one">1</a><a href="/games/tag-two">2</a></td></tr>`)
	for cut := 0; cut < len(full); cut += 7 {
		assert.NotPanics(t, func() { ParseGamePage(strings.NewReader(full[:cut])) })
	}
	assert.NotPanics(t, func() {
		ParseGamePage(strings.NewReader(strings.Repeat("<div class=game_info_panel_widget><table><tr><td>Tags<td>", 5000)))
	})
	assert.NotPanics(t, func() { ParseGamePage(strings.NewReader("\x00\xff<<<>>>&#xFFFFFFF;")) })
	var many strings.Builder
	for i := 0; i < 500; i++ {
		many.WriteString(`<a href="/games/tag-t` + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + `">t</a>`)
	}
	got := ParseGamePage(strings.NewReader(page(`<tr><td>Tags</td><td>` + many.String() + `</td></tr>`)))
	assert.LessOrEqual(t, len(got), maxPageSlugs)
	assert.NotEmpty(t, got)
}

func TestValidGameLink(t *testing.T) {
	good := []string{"https://studio.itch.io/game", "https://a-b.itch.io/x?y=1", "https://studio.itch.io:443/game"}
	for _, l := range good {
		_, ok := ValidGameLink(l)
		assert.True(t, ok, l)
	}
	bad := []string{
		"http://studio.itch.io/game", "https://itch.io/game", "https://evil.example/game",
		"https://studio.itch.io.evil.example/game", "https://evil-itch.io/game", "https://studio.itch.io:8443/game",
		"https://user:pw@studio.itch.io/game", "https://127.0.0.1/game", "https://[::1]/game", "ftp://a.itch.io/x",
		"https://studio.itch.io/embed/1", "https://studio.itch.io/embed-upload/1", "https://studio.itch.io/search",
		"https://studio.itch.io/checkout/1", "https://studio.itch.io/game/download/1", "https://studio.itch.io/bundle/download/1",
		"https://studio.itch.io/register-for-purchase/1", "https://studio.itch.io/email-feedback/1",
		"https://studio.itch.io/a/../embed/1", "https://STUDIO.itch.io/EMBED/1", "", "not a url", "https://.itch.io/x",
	}
	for _, l := range bad {
		_, ok := ValidGameLink(l)
		assert.False(t, ok, l)
	}
}

// testGameClient routes every dial to srv, so the real host checks run against a
// test server standing in for any creator subdomain.
func testGameClient(t *testing.T, srv *httptest.Server) {
	t.Helper()
	addr := srv.Listener.Addr().String()
	prev := gamePageClient
	gamePageClient = newGamePageClient(&http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	})
	t.Cleanup(func() { gamePageClient = prev })
	withFreshLimiter(t, 1000)
}

func TestFetchGamePageReadsTheTable(t *testing.T) {
	var ua, host atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua.Store(r.UserAgent())
		host.Store(r.Host)
		w.Write([]byte(page(`<tr><td>Tags</td><td><a href="/games/tag-x">x</a></td></tr>`)))
	}))
	defer srv.Close()
	testGameClient(t, srv)

	got := FetchGamePage(context.Background(), "https://studio.itch.io/game")
	assert.Equal(t, GamePageOK, got.Outcome)
	assert.Equal(t, []string{"x"}, got.Slugs)
	assert.Equal(t, UserAgent, ua.Load())
	assert.Equal(t, "studio.itch.io", host.Load())
}

func TestFetchGamePageOutcomes(t *testing.T) {
	cases := map[int]GamePageOutcome{404: GamePageGone, 410: GamePageGone, 403: GamePageRefused, 500: GamePageUnavailable, 502: GamePageUnavailable, 418: GamePageFailed}
	for status, want := range cases {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
		testGameClient(t, srv)
		assert.Equal(t, want, FetchGamePage(context.Background(), "https://s.itch.io/g").Outcome, "status %d", status)
		srv.Close()
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(page(""))) }))
	defer srv.Close()
	testGameClient(t, srv)
	assert.Equal(t, GamePageNoTags, FetchGamePage(context.Background(), "https://s.itch.io/g").Outcome)
	assert.Equal(t, GamePageRejected, FetchGamePage(context.Background(), "https://evil.example/g").Outcome)
}

func TestFetchGamePageRetriesAndGivesUpOn429(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	testGameClient(t, srv)

	assert.Equal(t, GamePageRefused, FetchGamePage(context.Background(), "https://s.itch.io/g").Outcome)
	assert.EqualValues(t, gamePageAttempts, hits.Load())
	assert.Positive(t, Refusals())
}

func TestFetchGamePageRecoversAfterOne503(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(page(`<tr><td>Tags</td><td><a href="/games/tag-x">x</a></td></tr>`)))
	}))
	defer srv.Close()
	testGameClient(t, srv)
	assert.Equal(t, GamePageOK, FetchGamePage(context.Background(), "https://s.itch.io/g").Outcome)
}

func TestFetchGamePageFollowsItchRedirectsOnly(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Host+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "https://other.itch.io/new", http.StatusMovedPermanently)
		case "/off":
			http.Redirect(w, r, "https://evil.example/x", http.StatusFound)
		case "/http":
			http.Redirect(w, r, "http://s.itch.io/x", http.StatusFound)
		case "/port":
			http.Redirect(w, r, "https://s.itch.io:8443/x", http.StatusFound)
		case "/ip":
			http.Redirect(w, r, "https://10.0.0.1/x", http.StatusFound)
		case "/robots":
			http.Redirect(w, r, "https://s.itch.io/embed/5", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		default:
			w.Write([]byte(page(`<tr><td>Tags</td><td><a href="/games/tag-y">y</a></td></tr>`)))
		}
	}))
	defer srv.Close()
	testGameClient(t, srv)

	assert.Equal(t, GamePageOK, FetchGamePage(context.Background(), "https://s.itch.io/moved").Outcome)
	for _, p := range []string{"/off", "/http", "/port", "/ip", "/robots", "/loop"} {
		assert.Equal(t, GamePageRejected, FetchGamePage(context.Background(), "https://s.itch.io"+p).Outcome, p)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range paths {
		assert.NotContains(t, p, "evil.example")
		assert.NotContains(t, p, "/embed/")
	}
}

func TestFetchGamePageCapsTheBody(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("<p>x</p>", 1<<20)))
	}))
	defer srv.Close()
	testGameClient(t, srv)
	assert.Equal(t, GamePageNoPanel, FetchGamePage(context.Background(), "https://s.itch.io/g").Outcome)
}

func TestAPageWithoutTheInfoPanelIsNotAnAnswer(t *testing.T) {
	for name, body := range map[string]string{
		"challenge":       "<html><body><h1>Just a moment...</h1></body></html>",
		"empty":           "",
		"panel in a post": `<div class="post_body"><div class="game_info_panel_widget"><table><tr><td>Tags</td><td><a href="/games/tag-x">x</a></td></tr></table></div></div>`,
	} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }))
		testGameClient(t, srv)
		got := FetchGamePage(context.Background(), "https://s.itch.io/g")
		srv.Close()
		assert.Equal(t, GamePageNoPanel, got.Outcome, name)
		assert.Empty(t, got.Slugs, name)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(page(""))) }))
	defer srv.Close()
	testGameClient(t, srv)
	assert.Equal(t, GamePageNoTags, FetchGamePage(context.Background(), "https://s.itch.io/g").Outcome, "a panel with no tag rows is a real, empty answer")
}

func TestFetchGamePageAbortsWithItsContext(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	testGameClient(t, srv)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Equal(t, GamePageAborted, FetchGamePage(ctx, "https://s.itch.io/g").Outcome)
}

func TestPublicDialRefusesPrivateAddresses(t *testing.T) {
	for _, a := range []string{"127.0.0.1:443", "10.1.2.3:443", "192.168.1.1:443", "169.254.1.1:443", "[::1]:443", "[fd00::1]:443", "0.0.0.0:443", "[::ffff:127.0.0.1]:443"} {
		assert.Error(t, publicDial("tcp", a, nil), a)
	}
	assert.NoError(t, publicDial("tcp", "104.18.1.1:443", nil))
}

func TestGamePageClientSharesTheJar(t *testing.T) {
	assert.Same(t, httpClient.Jar, newGamePageClient(nil).Jar)
}
