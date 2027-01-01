package web

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shellPage is one response that must render the shared page shell.
type shellPage struct {
	name string
	path string
	code int
	// current is the nav label that must carry aria-current="page", or "" for a
	// page that is not in the nav.
	current string
	h1      string
}

// shellRouter serves every page type from a loaded index, plus the saved page.
func shellRouter(t *testing.T) *chi.Mux {
	t.Helper()
	h := NewHandler(loadedTagCache(t), 0, nil)
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/about", h.HandleAbout)
	r.Get("/privacy", h.HandlePrivacy)
	r.Get("/stats", h.HandleStats)
	r.Get("/new", h.HandleNew)
	r.Get("/saved", h.HandleSaved)
	r.Get("/tag/{slug}", h.HandleTag)
	r.NotFound(h.HandleNotFound)
	return r
}

func shellPages() []shellPage {
	return []shellPage{
		{"home", "/", 200, "Search", "Search itch.io"},
		{"search", "/?q=pixel", 200, "Search", "Search Results"},
		{"tag", "/tag/pixel-art", 200, "Search", "Pixel art"},
		{"new", "/new", 200, "New", "New Assets"},
		{"saved", "/saved", 200, "Saved", "Saved"},
		{"about", "/about", 200, "About", "About itchgrep"},
		{"stats", "/stats", 200, "", "Stats"},
		{"privacy", "/privacy", 200, "", "Privacy Policy"},
		{"404", "/nope", 404, "", "This page has wandered off"},
		{"bad page", "/?page=zzz", 400, "", "That page number is not valid"},
	}
}

var (
	reH1      = regexp.MustCompile(`(?s)<h1[ >].*?</h1>`)
	reCurrent = regexp.MustCompile(`aria-current="page"`)
	reNav     = regexp.MustCompile(`(?s)<nav class="nav".*?</nav>`)
	reScript  = regexp.MustCompile(`<script\b[^>]*>`)
)

// assertShell checks everything the frame promises, so one helper covers every
// page type, error pages included.
func assertShell(t *testing.T, name, body string) {
	t.Helper()

	// One dark header band with the kit's toggle, with the kit's ids and icons.
	assert.Equal(t, 1, strings.Count(body, `class="site-head`), name+": one header band")
	assert.NotContains(t, body, "strip-brand", name+": the FleeceForge strip is gone")
	assert.NotContains(t, body, `class="masthead`, name+": the masthead is gone")
	for _, want := range []string{
		`<button id="theme-toggle" class="theme-toggle" type="button" aria-pressed="false">`,
		`<span class="visually-hidden">Dark theme</span>`,
		`class="i-sun"`, `class="i-moon"`,
	} {
		assert.Contains(t, body, want, name)
	}
	assert.Equal(t, 1, strings.Count(body, `id="theme-toggle"`), name)

	// Head: both theme colors, edge-to-edge viewport, icons.
	assert.Contains(t, body, `viewport-fit=cover`, name)
	assert.Contains(t, body, `name="theme-color" content="#1f1612" media="(prefers-color-scheme: light)"`, name)
	assert.Contains(t, body, `name="theme-color" content="#130f0d" media="(prefers-color-scheme: dark)"`, name)
	assert.Contains(t, body, `<link rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png">`, name)
	assert.Contains(t, body, `<link rel="icon" type="image/svg+xml" href="/favicon.svg">`, name)
	assert.Contains(t, body, `<link rel="icon" type="image/png" sizes="180x180" href="/apple-touch-icon.png">`, name)
	assert.NotContains(t, body, `href="data:`, name+": no inline icon")
	assert.Regexp(t, `<img class="brand-logo" src="/static/logo\.[0-9a-f]{12}\.svg" alt="" width="44" height="44">`, body, name)

	// The skip link is the first thing in the body, and <main id="main"> exists
	// exactly once so the 404 and every other page can be skipped to.
	assert.Contains(t, body, `<body><a class="ff-skip" href="#`, name)
	assert.Equal(t, 1, strings.Count(body, `<main id="main"`), name)
	assert.Equal(t, 1, strings.Count(body, `<header`), name+": one banner landmark")

	// Footer (D9).
	for _, want := range []string{
		`<footer class="foot">`, `Stats</a>`, `Accessibility`, `Source (GPLv3)`,
		`Fleece<span class="forge">Forge</span>`, `Originally created by`, `<aside class="note" aria-label="About this index">`,
	} {
		assert.Contains(t, body, want, name)
	}

	// Exactly one h1.
	assert.Len(t, reH1.FindAllString(body, -1), 1, name+": exactly one h1")

	// Scripts: the kit's theme.js blocks in <head> ahead of the stylesheets and
	// every deferred script, then width.js blocks too; htmx, toggle.js and app.js
	// are deferred in that order. No inline script, no inline style, no style attribute.
	// The one inline script allowed is a data block (type="application/ld+json"):
	// the browser never runs it, so it needs nothing from the policy.
	var scripts []string
	for _, s := range reScript.FindAllString(body, -1) {
		if strings.Contains(s, `type="application/ld+json"`) {
			continue
		}
		scripts = append(scripts, s)
	}
	require.Len(t, scripts, 6, name)
	assert.Contains(t, scripts[0], "/vendor/fleeceforge-chrome/theme.", name)
	assert.NotContains(t, scripts[0], "defer", name+": theme.js must block")
	assert.NotContains(t, scripts[0], "async", name)
	assert.Contains(t, scripts[1], "width.", name)
	assert.NotContains(t, scripts[1], "defer", name+": width.js must block")
	assert.Contains(t, scripts[2], "htmx.min.", name)
	assert.Contains(t, scripts[3], "/vendor/fleeceforge-chrome/toggle.", name)
	assert.Contains(t, scripts[4], "app.", name)
	assert.Contains(t, scripts[5], "collections.", name)
	for _, s := range scripts[2:] {
		assert.Contains(t, s, "defer", name)
	}
	for _, s := range scripts {
		assert.Contains(t, s, "src=", name+": no inline script")
	}
	themeAt := strings.Index(body, "/vendor/fleeceforge-chrome/theme.")
	firstSheet := strings.Index(body, `rel="stylesheet"`)
	headEnd := strings.Index(body, "</head>")
	assert.True(t, themeAt > 0 && themeAt < firstSheet && firstSheet < headEnd, name+": theme.js precedes the stylesheets, inside <head>")
	widthAt := strings.Index(body, "/width.")
	assert.True(t, widthAt > themeAt && widthAt < firstSheet, name+": width.js blocks before the stylesheets, after theme.js")

	// The header's full-width button sits just before the theme toggle, with
	// an accessible name and a pressed state; the back-to-top button is on
	// every page, hidden until app.js shows it.
	assert.Regexp(t, `(?s)<button type="button" class="width-toggle js-only" data-width-toggle aria-pressed="false">\s*<span class="visually-hidden">Full width</span>.*?</button>\s*<button id="theme-toggle"`, body, name)
	assert.Contains(t, body, `class="to-top" data-to-top hidden><svg`, name)
	assert.Contains(t, body, `class="note"`, name+": the disclaimer")
	assert.NotContains(t, body, "<style", name+": no inline style element")
	assert.NotRegexp(t, `\sstyle=`, body, name+": no style attribute")
	assert.NotRegexp(t, `\son[a-z]+=`, body, name+": no inline event handler")
}

func TestEveryPageTypeRendersTheShell(t *testing.T) {
	r := shellRouter(t)
	for _, p := range shellPages() {
		w := get(t, r, p.path)
		require.Equal(t, p.code, w.Code, p.name)
		body := w.Body.String()
		assertShell(t, p.name, body)

		h1 := reH1.FindString(body)
		assert.Contains(t, h1, p.h1, p.name+": the h1 names the page")

		nav := reNav.FindString(body)
		require.NotEmpty(t, nav, p.name)
		got := reCurrent.FindAllString(nav, -1)
		if p.current == "" {
			assert.Empty(t, got, p.name+": not a nav page, so no nav item is current")
			continue
		}
		require.Len(t, got, 1, p.name+": exactly one current nav item")
		assert.Regexp(t, `<a href="[^"]*" aria-current="page">`+regexp.QuoteMeta(p.current), nav, p.name)
	}
}

func TestEverySearchPageHasOneHiddenH1AndNoHero(t *testing.T) {
	r := shellRouter(t)
	home := get(t, r, "/").Body.String()
	assert.Contains(t, home, `<h1 class="visually-hidden">Search itch.io</h1>`)
	assert.Contains(t, home, `class="search-page is-home"`)
	assert.NotContains(t, home, "hero")

	for _, path := range []string{"/?q=pixel", "/about", "/new", "/nope"} {
		body := get(t, r, path).Body.String()
		assert.NotContains(t, body, "hero-title", path)
		assert.NotContains(t, body, "search-page is-home", path)
	}
	assert.Contains(t, get(t, r, "/?q=pixel").Body.String(), `<h1 class="visually-hidden">Search Results</h1>`)
}

func TestShellOnStatsMarksTheFooterLinkCurrent(t *testing.T) {
	body := get(t, shellRouter(t), "/stats").Body.String()
	assert.Contains(t, body, `<a href="/stats" aria-current="page">Stats</a>`)
}

func TestNotReadyPageUsesTheShell(t *testing.T) {
	// An empty cache answers 503 with the search box and a notice, inside the
	// same frame, with one h1 of its own.
	r, _ := newTestRouter()
	w := get(t, r, "/")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	body := w.Body.String()
	assertShell(t, "not ready", body)
	assert.Contains(t, body, "Index Not Ready Yet")
	assert.Contains(t, body, `id="query-input"`, "the search box is still there to retry from")
	assert.Contains(t, body, `<h2 id="results" tabindex="-1">`, "the skip link has a target")

	w = get(t, r, "/?q=pixel")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assertShell(t, "not ready with a query", w.Body.String())
}

func TestTooManyRequestsPageUsesTheShell(t *testing.T) {
	l := testLimiter(0.001, 1, false, nil)
	h := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))

	serve := func(accept, hx string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/about", nil)
		req.RemoteAddr = "9.9.9.9:1"
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if hx != "" {
			req.Header.Set("HX-Request", hx)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, http.StatusOK, serve("text/html", "").Code, "the first request spends the burst")

	w := serve("text/html,application/xhtml+xml", "")
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "1", w.Header().Get("Retry-After"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assertShell(t, "429", w.Body.String())
	assert.Contains(t, w.Body.String(), "Too Many Requests")

	frag := serve("", "true")
	assert.Equal(t, http.StatusTooManyRequests, frag.Code)
	assert.NotContains(t, frag.Body.String(), "<html", "an htmx request gets the notice, not a page")
	assert.Contains(t, frag.Body.String(), "Too Many Requests")

	plain := serve("*/*", "")
	assert.Equal(t, http.StatusTooManyRequests, plain.Code)
	assert.Equal(t, "Too many requests\n", plain.Body.String(), "non-page clients keep the plain text")
}

func TestAppleTouchIconIsServed(t *testing.T) {
	w := httptest.NewRecorder()
	HandleAppleTouchIcon(w, httptest.NewRequest(http.MethodGet, "/apple-touch-icon.png", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "image/png", w.Header().Get("Content-Type"))
	assert.Equal(t, iconMaxAge, w.Header().Get("Cache-Control"))
	assert.NotEmpty(t, w.Header().Get("ETag"), "a validator")
	b := w.Body.Bytes()
	require.Greater(t, len(b), 24)
	assert.Equal(t, []byte("\x89PNG\r\n\x1a\n"), b[:8])
	// IHDR width and height are the two big-endian words after the chunk tag.
	width := int(b[16])<<24 | int(b[17])<<16 | int(b[18])<<8 | int(b[19])
	height := int(b[20])<<24 | int(b[21])<<16 | int(b[22])<<8 | int(b[23])
	assert.Equal(t, 180, width)
	assert.Equal(t, 180, height)
}

func TestFaviconIsTheSimplifiedSearchLens(t *testing.T) {
	assert.Contains(t, faviconSVG, `viewBox="0 0 440 440"`)
	assert.Contains(t, faviconSVG, "#e8793f", "the lens handle and the caret")
	assert.Contains(t, faviconSVG, "#2b1510", "the dark outline")
	assert.NotContains(t, faviconSVG, "#1f1612", "the old square")
	assert.NotContains(t, faviconSVG, "#ffb27a", "the full logo's ring, which small sizes drop")
	assert.NotContains(t, faviconSVG, `viewBox="0 0 32 32"`, "the old G drawing")
}

func TestStaticServesTheVendoredKitThroughHashedPaths(t *testing.T) {
	r, _ := newTestRouter()
	r.Handle("/static/*", StaticHandler())
	body := get(t, r, "/about").Body.String()
	for _, name := range []string{"ff-tokens", "ff-base", "ff-header", "ff-toggle", "theme", "toggle"} {
		m := regexp.MustCompile(`/static/vendor/fleeceforge-chrome/` + name + `\.[0-9a-f]{12}\.(css|js)`).FindString(body)
		require.NotEmpty(t, m, name)
		w := get(t, r, m)
		assert.Equal(t, http.StatusOK, w.Code, m)
		assert.Equal(t, immutableCache, w.Header().Get("Cache-Control"), m)
	}
}

func TestSavedPageHasTheSavedCountSlotHidden(t *testing.T) {
	body := get(t, shellRouter(t), "/saved").Body.String()
	assert.Contains(t, body, `<span class="nav-count" data-saved-count hidden></span>`)
}
