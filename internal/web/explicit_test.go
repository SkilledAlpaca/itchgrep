package web

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The explicit-listing filter, seen from the pages: what is hidden by default,
// what the choice changes, and what the search engine details say about each
// page. The data is small enough to count by hand and shaped like the cases that
// matter: an ordinary tag with explicit listings among its own, one the hidden
// listings pull under the indexing limit, the eight explicit tags, and searches
// whose matches are one explicit listing or only explicit ones.

type explicitFixture struct {
	assets   []models.Asset
	explicit int // how many of the assets are explicit
	plain    int
}

func explicitData() explicitFixture {
	var all []models.Asset
	next := 1
	add := func(n int, title string, tags ...string) {
		for i := 0; i < n; i++ {
			id := next
			next++
			all = append(all, models.Asset{
				GameId: fmt.Sprint(id), Title: fmt.Sprintf("%s %d", title, i+1), Author: "ana",
				Link: fmt.Sprintf("https://ana.itch.io/%d", id), Tags: append([]string(nil), tags...),
				ThumbUrl:      fmt.Sprintf("https://img.itch.zone/cover-%d.png", id),
				InvPopularity: int64(id), FirstSeen: time.Unix(1_800_000_000-int64(id), 0),
			})
		}
	}
	add(25, "Pixel Hero", "pixel-art")
	add(4, "Pixel Lewd", "pixel-art", "nsfw")
	add(18, "Border Plain", "borderline")
	add(4, "Border Lewd", "borderline", "adult")
	add(20, "Standalone Lewd", "nsfw")
	for _, tag := range models.ExplicitTags {
		add(3, "Explicit "+tag, tag)
	}
	add(1, "Quokka Plain", "pixel-art")
	add(1, "Quokka Lewd", "nsfw")
	add(3, "Zeppelin Garden", "hentai", "only-explicit")
	n := 0
	for _, a := range all {
		if a.Explicit() {
			n++
		}
	}
	return explicitFixture{assets: all, explicit: n, plain: len(all) - n}
}

func explicitRouter(t *testing.T, assets []models.Asset) (*chi.Mux, *handler) {
	t.Helper()
	h := NewHandler(loadedCacheOf(t, assets), 0, nil)
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/results", h.HandleResults)
	r.Get("/results/tags", h.HandleResultsTags)
	r.Get("/about", h.HandleAbout)
	r.Get("/privacy", h.HandlePrivacy)
	r.Get("/stats", h.HandleStats)
	r.Get("/new", h.HandleNew)
	r.Get("/feed", h.HandleFeed)
	r.Get("/tags", h.HandleTags)
	r.Get("/tag/{slug}", h.HandleTag)
	r.Get("/sitemap.xml", h.HandleSitemap)
	r.Get("/llms.txt", HandleLLMs)
	for _, p := range []string{"/favicon.svg", "/favicon.ico"} {
		r.Get(p, HandleFavicon)
		r.Head(p, HandleFavicon)
	}
	r.Get("/apple-touch-icon.png", HandleAppleTouchIcon)
	r.Head("/apple-touch-icon.png", HandleAppleTouchIcon)
	r.NotFound(h.HandleNotFound)
	return r, h
}

func head(t *testing.T, r *chi.Mux, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodHead, target, nil))
	return w
}

// served is the body of a page that must answer 200 as asked.
func served(t *testing.T, r *chi.Mux, target string) string {
	t.Helper()
	w := get(t, r, target)
	if w.Code == http.StatusFound {
		// To the canonical spelling of the same address (see redirectsTo).
		w = get(t, r, w.Header().Get("Location"))
	}
	require.Equal(t, http.StatusOK, w.Code, target)
	return w.Body.String()
}

func redirectsTo(t *testing.T, r *chi.Mux, target, want string) {
	t.Helper()
	w := get(t, r, target)
	require.Equal(t, http.StatusFound, w.Code, target)
	assert.Equal(t, want, w.Header().Get("Location"), target)
	again := get(t, r, want)
	assert.Equal(t, http.StatusOK, again.Code, "the canonical address is a fixed point: "+want)
}

var (
	reResultsCount = regexp.MustCompile(`class="results-count">([\d,]+) `)
	reRating       = regexp.MustCompile(`<meta name="rating" content="adult"`)
	reLink         = regexp.MustCompile(`(?:href|hx-get|hx-push-url|action)="([^"]*)"`)
	reExplicitNote = regexp.MustCompile(`(?s)<p class="results-explicit" data-explicit-note>(.*?)</p>`)
)

func countOf(t *testing.T, body string) int {
	t.Helper()
	m := reResultsCount.FindStringSubmatch(body)
	require.NotNil(t, m, "a results count in the page")
	n, err := strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
	require.NoError(t, err)
	return n
}

func noteText(body string) string {
	m := reExplicitNote.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return strings.Join(strings.Fields(html.UnescapeString(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(m[1], " "))), " ")
}

func TestTheNumbersFollowTheChoiceOnEverySurface(t *testing.T) {
	fx := explicitData()
	r, _ := explicitRouter(t, fx.assets)

	// Search by text.
	hidden := served(t, r, "/?q=pixel")
	shown := served(t, r, "/?explicit=show&q=pixel")
	assert.Equal(t, 26, countOf(t, hidden), "25 Pixel Hero and the Quokka Plain tagged pixel-art")
	assert.Equal(t, 30, countOf(t, shown))
	assert.Equal(t, "4 explicit listings hidden Show explicit listings", noteText(hidden))
	assert.Equal(t, "Including 4 explicit listings Hide explicit listings", noteText(shown))
	assert.NotContains(t, hidden, "nsfw", "no explicit tag shows anywhere in a page that hides them")
	assert.NotContains(t, hidden, "cover-26.png", "no hidden listing's cover is in the page")
	assert.Contains(t, shown, "nsfw")

	// A tag page, and the tag list beside it: pixel-art counts what the page shows.
	hiddenTag := served(t, r, "/tag/pixel-art")
	shownTag := served(t, r, "/tag/pixel-art?explicit=show")
	assert.Equal(t, 26, countOf(t, hiddenTag))
	assert.Equal(t, 30, countOf(t, shownTag))
	assert.NotContains(t, hiddenTag, "nsfw")
	assert.Contains(t, hiddenTag, "26 game assets tagged Pixel art")
	assert.Contains(t, shownTag, "30 game assets tagged Pixel art")

	// The front page: the line is out of sight, the explicit text is not.
	front := served(t, r, "/")
	assert.Equal(t, fmt.Sprintf("%d explicit listings hidden Show explicit listings", fx.explicit), noteText(front))
	assert.NotContains(t, front, "nsfw")
	assert.Contains(t, served(t, r, "/?explicit=show"), fmt.Sprintf("Including %d explicit listings", fx.explicit))

	// The tab counts and the totals add up with the choice.
	assert.Equal(t, fx.plain, countOf(t, served(t, r, "/?sort=title")))
	assert.Equal(t, len(fx.assets), countOf(t, served(t, r, "/?explicit=show&sort=title")))
}

func TestOneExplicitMatchIsSingular(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	hidden := served(t, r, "/?q=quokka")
	assert.Equal(t, "1 explicit listing hidden Show explicit listings", noteText(hidden))
	shown := served(t, r, "/?explicit=show&q=quokka")
	assert.Equal(t, "Including 1 explicit listing Hide explicit listings", noteText(shown))
	assert.NotContains(t, hidden+shown, "1 explicit listings")
}

func TestNothingExplicitAmongTheMatchesSaysNothing(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	assert.Empty(t, noteText(served(t, r, "/?q=border+plain")))
	assert.Empty(t, noteText(served(t, r, "/?explicit=show&q=border+plain")))
}

func TestARequiredExplicitTagShowsEverythingAndSaysWhy(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	for _, target := range []string{"/?tags=nsfw", "/?tags=nsfw,pixel-art", "/tag/nsfw"} {
		body := served(t, r, target)
		assert.Equal(t, "Explicit tag, so nothing is hidden", noteText(body), target)
		assert.NotContains(t, body, `class="explicit-link"`, target)
		assert.Regexp(t, reRating, body, target)
	}
	assert.Equal(t, 4, countOf(t, served(t, r, "/?tags=nsfw,pixel-art")))
	// The choice has nothing to add there, so it leaves the address.
	redirectsTo(t, r, "/?explicit=show&tags=nsfw", "/?tags=nsfw")
	redirectsTo(t, r, "/tag/nsfw?explicit=show", "/tag/nsfw")
}

func TestASearchWhoseMatchesAreAllExplicitSaysHowManyAndOffersThem(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	body := served(t, r, "/?q=zeppelin")
	assert.Regexp(t, `No [a-z]+ match “zeppelin”\.`, body)
	assert.Contains(t, body, "3 explicit listings match and are hidden.")
	assert.Regexp(t, `<a class="btn"[^>]*href="[^"]*explicit=show[^"]*"[^>]*rel="nofollow"[^>]*>Show explicit listings</a>|<a class="btn"[^>]*rel="nofollow"[^>]*href="[^"]*explicit=show[^"]*"[^>]*>Show explicit listings</a>`, body)
	assert.NotContains(t, body, "Check the spelling", "the usual advice would mislead: the matches exist")
	assert.NotContains(t, body, "Zeppelin Garden 1", "nothing is shown")

	shown := served(t, r, "/?explicit=show&q=zeppelin")
	assert.Equal(t, 3, countOf(t, shown))
	assert.Contains(t, shown, "Zeppelin Garden 1")
}

func TestTheChoiceIsCanonicalInTheAddress(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	redirectsTo(t, r, "/?q=pixel&explicit=bogus", "/?q=pixel")
	redirectsTo(t, r, "/?q=pixel&explicit=hide", "/?q=pixel")
	redirectsTo(t, r, "/?sort=title&q=pixel&explicit=show", "/?explicit=show&q=pixel&sort=title")
	redirectsTo(t, r, "/?explicit=", "/")
	for _, ok := range []string{"/", "/?explicit=show", "/?explicit=show&q=pixel&sort=title"} {
		assert.Equal(t, http.StatusOK, get(t, r, ok).Code, ok)
	}
}

var (
	reHeader      = regexp.MustCompile(`(?s)<header.*?</header>`)
	reExplicitA   = regexp.MustCompile(`(?s)<a class="explicit-link".*?</a>`)
	reFormTargets = regexp.MustCompile(`\s(?:action|hx-get)="(?:/|/results)"`)
)

// searchLinks is every address in the page that leads to a search: a filter, a
// page of results, a tab, a tag. Left out are the header (its logo is the way
// home), the Show or Hide link (the one that changes the choice, checked on its
// own), and the forms' own targets, which take the choice from a hidden field.
func searchLinks(body string) []string {
	body = reHeader.ReplaceAllString(body, "")
	body = reExplicitA.ReplaceAllString(body, "")
	body = reFormTargets.ReplaceAllString(body, "")
	var out []string
	for _, m := range reLink.FindAllStringSubmatch(body, -1) {
		u := html.UnescapeString(m[1])
		if strings.HasPrefix(u, "/?") || u == "/" || strings.HasPrefix(u, "/results") || strings.HasPrefix(u, "/tag/") {
			out = append(out, u)
		}
	}
	return out
}

func TestEveryLinkAndFormOfAPageCarriesTheChoice(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	for _, target := range []string{
		"/?explicit=show&q=pixel", "/?explicit=show&tags=pixel-art", "/tag/pixel-art?explicit=show",
		"/?explicit=show", "/?explicit=show&sort=title&price=free", "/results?explicit=show&q=pixel",
	} {
		body := served(t, r, target)
		links := searchLinks(body)
		require.NotEmpty(t, links, target)
		for _, l := range links {
			parsed, err := url.Parse(l)
			require.NoError(t, err, l)
			q := parsed.Query()
			explicitTag := strings.HasPrefix(parsed.Path, "/tag/") && models.IsExplicitTag(strings.TrimPrefix(parsed.Path, "/tag/")) ||
				models.HasExplicitTag(strings.Split(q.Get("tags"), ","))
			if explicitTag {
				assert.False(t, q.Has("explicit"), "%s: %s needs no choice, an explicit tag shows", target, l)
				continue
			}
			assert.Equal(t, "show", q.Get("explicit"), "%s: %s lost the choice", target, l)
		}
		if strings.HasPrefix(target, "/results") {
			continue
		}
		assert.Contains(t, body, `<input type="hidden" name="explicit" value="show">`, target+": the search form carries the choice")
	}

	for _, target := range []string{"/?q=pixel", "/tag/pixel-art", "/?tags=pixel-art", "/"} {
		body := served(t, r, target)
		for _, l := range searchLinks(body) {
			assert.NotContains(t, l, "explicit=", "%s: only the Show link carries the choice", target)
		}
		assert.NotContains(t, body, `name="explicit"`, target)
	}
}

func TestClearFiltersAndSimilarKeepTheChoice(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	body := served(t, r, "/?explicit=show&q=nomatchatall&tags=pixel-art")
	clear := regexp.MustCompile(`<a [^>]*clear-filters[^>]*>`).FindString(body)
	require.NotEmpty(t, clear, "Clear filters is offered")
	assert.Contains(t, clear, "explicit=show", "Clear filters keeps the choice")

	like := served(t, r, "/?explicit=show&like=1")
	for _, l := range searchLinks(like) {
		if strings.Contains(l, "like=") && !strings.Contains(l, "tags=nsfw") {
			assert.Contains(t, l, "explicit=show", l)
		}
	}
	assert.Contains(t, like, "Including")
}

func TestHTMXRequestsAnswerAndPushTheChoiceToo(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	hidden := get(t, r, "/results?q=pixel")
	require.Equal(t, http.StatusOK, hidden.Code)
	shown := get(t, r, "/results?explicit=show&q=pixel")
	require.Equal(t, http.StatusOK, shown.Code)
	assert.NotContains(t, hidden.Body.String(), "Pixel Lewd")
	assert.Contains(t, shown.Body.String(), "Pixel Lewd")
	assert.Equal(t, "/?q=pixel", hidden.Header().Get("HX-Push-Url"))
	assert.Equal(t, "/?explicit=show&q=pixel", shown.Header().Get("HX-Push-Url"))
	// Asked in either order, each gets its own body.
	assert.NotContains(t, get(t, r, "/results?q=pixel").Body.String(), "Pixel Lewd")

	for _, target := range []string{"/results/tags?q=pixel", "/results/tags?tags=pixel-art"} {
		w := get(t, r, target)
		if w.Code == http.StatusOK {
			assert.NotContains(t, w.Body.String(), "nsfw", target)
		}
	}
	w := get(t, r, "/results/tags?explicit=show&q=pixel")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "nsfw")
}

func TestShowingIsForcedInEitherModeByAnExplicitTagOrSource(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	for _, target := range []string{
		"/?explicit=show&like=26", "/?explicit=show&q=%23nsfw", "/results?explicit=show&q=%23nsfw",
		"/?q=%23nsfw+%23bogus", "/?explicit=show&q=%23nsfw+%23bogus", "/results?explicit=show&q=%23nsfw+%23bogus",
	} {
		w := get(t, r, target)
		if w.Code == http.StatusFound {
			w = get(t, r, w.Header().Get("Location"))
		}
		require.Equal(t, http.StatusOK, w.Code, target)
		body := w.Body.String()
		assert.Regexp(t, `Explicit (tag|listing), so nothing is hidden`, noteText(body), target)
		assert.NotContains(t, body, `class="explicit-link"`, target)
	}
}

func TestTheNewCountIsOfTheListingsOnThePage(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	reHidden := regexp.MustCompile(`(\d+) explicit listings hidden`)
	m := reHidden.FindStringSubmatch(served(t, r, "/new"))
	require.NotNil(t, m)
	// The newest 72 of the 100 listings hold 29 of the 56 explicit ones.
	assert.Equal(t, "29", m[1])

	shown := served(t, r, "/new?explicit=show")
	assert.Contains(t, noteText(shown), "Including 29 explicit listings")
}

func TestNewSaysNothingWhenNoneOfTheNewestAreExplicit(t *testing.T) {
	var plain []models.Asset
	for _, a := range explicitData().assets {
		if !a.Explicit() {
			plain = append(plain, a)
		}
	}
	r, _ := explicitRouter(t, plain)
	assert.Empty(t, noteText(served(t, r, "/new")))
}

func TestNotHidingAnExplicitTagCountsItInFull(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	w := get(t, r, "/results/tags?not=nsfw")
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotRegexp(t, `nsfw[^<]*<[^>]*>\s*0\b`, w.Body.String())
	body := served(t, r, "/?not=nsfw")
	assert.NotRegexp(t, `(?s)nsfw.{0,200}?tag-count">0<`, body)
}

func TestTheAnyWordSentenceIsNotSaidOverNothing(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	body := served(t, r, "/?q=zeppelin+zebra")
	assert.Contains(t, body, "explicit listings match some of the words and are hidden.")
	status := regexp.MustCompile(`(?s)id="result-status"[^>]*>(.*?)<`).FindStringSubmatch(body)
	if status != nil {
		assert.NotContains(t, status[1], "Showing results that match any")
	}
}

func TestTheEmptyPageButtonsKeepTheChoiceAndOnlyOneIsFilled(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	body := served(t, r, "/?explicit=show&q=nomatchatall")
	assert.Contains(t, body, `href="/?explicit=show"`)
	assert.Contains(t, body, `href="/new?explicit=show"`)

	all := served(t, r, "/?q=zeppelin")
	assert.Regexp(t, `<a class="btn alt" href="/">Browse`, all)
	assert.Regexp(t, `class="btn"[^>]*>Show explicit listings`, strings.ReplaceAll(all, "\n", " "))
}

func TestTheTagFinderGetsTheExplicitSlugsFromTheServer(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	w := get(t, r, "/results/tags?q=pixel")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, strings.Join(models.ExplicitTags, " "), w.Header().Get("X-Itchgrep-Explicit-Tags"))

	// A page that hides explicit listings carries none of the words, not even in
	// an attribute, or a crawler would read them on every page.
	for _, target := range []string{"/", "/?q=pixel", "/tag/pixel-art", "/new"} {
		body := served(t, r, target)
		for _, word := range []string{"nsfw", "porn", "hentai", "futanari"} {
			assert.NotContains(t, strings.ToLower(body), word, target)
		}
	}
}

func TestNewCardLinksKeepTheChoice(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	body := served(t, r, "/new?explicit=show")
	links := searchLinks(body)
	require.NotEmpty(t, links)
	for _, l := range links {
		if strings.Contains(l, "tags=") && models.HasExplicitTag(strings.Split(regexp.MustCompile(`tags=([^&]*)`).FindStringSubmatch(l)[1], ",")) {
			continue
		}
		assert.Contains(t, l, "explicit=show", l)
	}
}

func TestAMoreTagsPageNeverListsTheTagsOfHiddenListings(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	body := served(t, r, "/?tags=pixel-art&more_tags=1")
	assert.NotContains(t, body, "nsfw")
	body = served(t, r, "/?explicit=show&tags=pixel-art&more_tags=1")
	assert.Contains(t, body, "nsfw")
}

func TestTheFeedHidesAndShowsWithoutMixingTheTwoBodies(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	for _, order := range [][]string{{"/feed", "/feed?explicit=show"}, {"/feed?explicit=show", "/feed"}} {
		r2, _ := explicitRouter(t, explicitData().assets)
		got := map[string]string{}
		for _, target := range order {
			w := get(t, r2, target)
			require.Equal(t, http.StatusOK, w.Code, target)
			got[target] = w.Body.String()
		}
		assert.NotContains(t, got["/feed"], "Lewd", order)
		assert.Contains(t, got["/feed?explicit=show"], "Lewd", order)
		again := get(t, r2, "/feed").Body.String()
		assert.Equal(t, got["/feed"], again, "a second ask is the same body")
	}
	_ = r
}

func TestNewHidesAndShowsAndOffersTheChoice(t *testing.T) {
	fx := explicitData()
	r, _ := explicitRouter(t, fx.assets)
	hidden := served(t, r, "/new")
	assert.NotContains(t, hidden, "Lewd")
	assert.Contains(t, hidden, "29 explicit listings hidden", "the newest 72 of the catalog hold 29 of them")
	assert.Contains(t, hidden, `href="/new?explicit=show"`)
	assert.Equal(t, "/new", first(reCanonicalPath, hidden))
	assert.NotRegexp(t, reRating, hidden)

	shown := served(t, r, "/new?explicit=show")
	assert.Contains(t, shown, "Lewd")
	assert.Contains(t, shown, "Including")
	assert.Contains(t, shown, `href="/new"`)
	assert.Equal(t, "noindex", first(reRobots, shown))
	assert.Empty(t, first(reCanonical, shown), "no canonical")
	assert.Regexp(t, reRating, shown)
	assert.Equal(t, http.StatusOK, get(t, r, "/new?explicit=nope").Code)
}

var reCanonicalPath = regexp.MustCompile(`<link rel="canonical" href="` + regexp.QuoteMeta(templates.BaseURL) + `([^"]*)"`)

func TestNewWithOnlyExplicitArrivalsSaysSoAndOffersThem(t *testing.T) {
	var only []models.Asset
	for _, a := range explicitData().assets {
		if a.Explicit() {
			only = append(only, a)
		}
	}
	r, _ := explicitRouter(t, only)
	body := served(t, r, "/new")
	assert.Contains(t, body, fmt.Sprintf("%d explicit listings match and are hidden.", len(only)))
	assert.Contains(t, body, "Show explicit listings")
	assert.Contains(t, body, `href="/new?explicit=show"`)
	assert.NotContains(t, body, "Standalone Lewd")
}

func TestARatingOfAdultIsOnTheExplicitPagesAndNowhereElse(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	rated := []string{
		"/?tags=nsfw", "/?explicit=show", "/?explicit=show&q=pixel", "/new?explicit=show",
		"/tag/pixel-art?explicit=show",
	}
	for _, tag := range models.ExplicitTags {
		rated = append(rated, "/tag/"+tag)
	}
	for _, target := range rated {
		assert.Regexp(t, reRating, served(t, r, target), target)
	}
	for _, target := range []string{
		"/", "/?q=pixel", "/?tags=pixel-art", "/tag/pixel-art", "/tag/borderline", "/new", "/tags", "/about", "/privacy",
		"/stats", "/?q=zeppelin", "/feed",
	} {
		assert.NotRegexp(t, reRating, served(t, r, target), target)
	}
}

func TestExplicitTagPagesKeepTheSiteImageAndNeverACover(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	for _, tag := range append([]string{"pixel-art"}, models.ExplicitTags...) {
		body := served(t, r, "/tag/"+tag)
		headEnd := strings.Index(body, "</head>")
		require.Positive(t, headEnd)
		head := body[:headEnd]
		if first(reCanonical, body) != "" {
			assert.Contains(t, head, `<meta property="og:image" content="`+templates.ImageURL()+`"`, tag)
			assert.Contains(t, head, `<meta name="twitter:image" content="`+templates.ImageURL()+`"`, tag)
		}
		assert.NotContains(t, head, "cover-", tag+": no listing cover in the head")
	}
}

func TestExplicitShownPagesAreNoindexWithoutACanonical(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	for _, target := range []string{"/?explicit=show", "/?explicit=show&q=pixel", "/tag/pixel-art?explicit=show", "/new?explicit=show"} {
		body := served(t, r, target)
		assert.Contains(t, first(reRobots, body), "noindex", target)
		assert.Empty(t, first(reCanonical, body), target)
	}
	home := served(t, r, "/")
	assert.Equal(t, templates.BaseURL+"/", first(reCanonical, home), "the front page stays indexable")
	assert.Empty(t, first(reRobots, home))
}

func sitemapPaths(t *testing.T, body string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(`<loc>([^<]+)</loc>`).FindAllStringSubmatch(body, -1) {
		out[strings.TrimPrefix(m[1], templates.BaseURL)] = true
	}
	return out
}

// For every tag, the sitemap, the All Tags page, the count the tag page states
// and the page's own robots value must tell one story.
func TestSitemapTagsPageAndRobotsAgreeForEveryTag(t *testing.T) {
	r, h := explicitRouter(t, explicitData().assets)
	inSitemap := sitemapPaths(t, served(t, r, "/sitemap.xml"))
	tagsPage := served(t, r, "/tags")
	listings := h.cache.TagListings(0)
	require.GreaterOrEqual(t, len(listings), 11, "ordinary and explicit tags alike")
	var below, indexed int
	for _, l := range listings {
		page := "/tag/" + l.Slug
		body := served(t, r, page)
		want := l.Total >= templates.MinIndexedListings
		robots := first(reRobots, body)

		assert.Equal(t, want, inSitemap[page], "%s in the sitemap", l.Slug)
		assert.Equal(t, want, strings.Contains(tagsPage, `href="`+page+`"`), "%s on the All Tags page", l.Slug)
		if want {
			indexed++
			assert.Empty(t, robots, "%s is indexable", l.Slug)
			assert.Equal(t, templates.BaseURL+page, first(reCanonical, body), l.Slug)
			assert.Contains(t, tagsPage, fmt.Sprintf(`title="%d listings"`, l.Total), l.Slug)
		} else {
			below++
			assert.Equal(t, "noindex, follow", robots, "%s is below the limit", l.Slug)
			assert.Empty(t, first(reCanonical, body), l.Slug)
		}
		if l.Total > 0 {
			assert.Equal(t, int(l.Total), countOf(t, body), "%s: the page states the count the lists use", l.Slug)
		}
	}
	assert.Positive(t, below)
	assert.Positive(t, indexed)

	// The cases that motivate it: pixel-art has 26 visible listings, borderline
	// has 18 visible and 22 in all, and nsfw is explicit so every one counts.
	counts := map[string]int64{}
	for _, l := range listings {
		counts[l.Slug] = l.Total
	}
	assert.EqualValues(t, 26, counts["pixel-art"])
	assert.EqualValues(t, 18, counts["borderline"])
	assert.False(t, inSitemap["/tag/borderline"], "hidden listings do not lift an ordinary tag over the limit")
	assert.EqualValues(t, 20+4+3+1, counts["nsfw"])
	assert.True(t, inSitemap["/tag/nsfw"])
	assert.False(t, inSitemap["/tag/adult"], "adult has 7 listings in all")
	assert.Equal(t, "noindex, follow", first(reRobots, served(t, r, "/tag/adult")))
}

func TestIconRoutesServeGetAndHead(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	for _, p := range []string{"/favicon.svg", "/favicon.ico"} {
		g := get(t, r, p)
		require.Equal(t, http.StatusOK, g.Code, p)
		assert.Equal(t, "image/svg+xml", g.Header().Get("Content-Type"), p)
		assert.Contains(t, g.Header().Get("Cache-Control"), "max-age=2592000", p)
		etag := g.Header().Get("ETag")
		require.NotEmpty(t, etag, p)
		assert.True(t, strings.HasPrefix(g.Body.String(), "<svg "), p)
		assert.Equal(t, templates.FaviconSVG, g.Body.String(), p)

		h := head(t, r, p)
		assert.Equal(t, http.StatusOK, h.Code, p)
		assert.Equal(t, etag, h.Header().Get("ETag"), p)

		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("If-None-Match", etag)
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotModified, w.Code, p)
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/apple-touch-icon.png", nil))
		assert.Equal(t, http.StatusOK, w.Code, method)
		assert.Equal(t, "image/png", w.Header().Get("Content-Type"), method)
		assert.NotEmpty(t, w.Header().Get("ETag"), method)
	}
}

func TestPagesLinkTheIconAtItsAddress(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	body := served(t, r, "/")
	assert.Contains(t, body, `<link rel="icon" type="image/svg+xml" href="/favicon.svg">`)
	assert.Contains(t, body, `<link rel="icon" type="image/png" sizes="180x180" href="/apple-touch-icon.png">`)
	assert.NotContains(t, body, `href="data:`)
}

func ldDocs(t *testing.T, body string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range reLDJSON.FindAllStringSubmatch(body, -1) {
		var doc map[string]any
		require.NoError(t, json.Unmarshal([]byte(m[1]), &doc), "structured data parses")
		out = append(out, doc)
	}
	return out
}

func TestStructuredDataParsesAndNamesOnlyWhatThePageShows(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)

	home := ldDocs(t, served(t, r, "/"))
	require.Len(t, home, 1)
	assert.Equal(t, "itchgrep.com", home[0]["alternateName"])
	pub, _ := home[0]["publisher"].(map[string]any)
	assert.Equal(t, "Organization", pub["@type"])
	assert.Equal(t, "FleeceForge", pub["name"])
	assert.Equal(t, "https://fleeceforge.com", pub["url"])

	for _, tc := range []struct{ path, name string }{
		{"/new", "New Assets"}, {"/about", "About itchgrep"}, {"/stats", "Stats"}, {"/privacy", "Privacy Policy"},
	} {
		body := served(t, r, tc.path)
		docs := ldDocs(t, body)
		require.Len(t, docs, 1, tc.path)
		assert.Equal(t, "BreadcrumbList", docs[0]["@type"], tc.path)
		items, _ := docs[0]["itemListElement"].([]any)
		require.Len(t, items, 2, tc.path)
		for i, it := range items {
			m := it.(map[string]any)
			assert.EqualValues(t, i+1, m["position"], tc.path)
			name, _ := m["name"].(string)
			if i == 0 {
				// The site's name is the wordmark in the header, a link named so.
				assert.Equal(t, "itchgrep", name, tc.path)
				assert.Contains(t, body, `<span>ITCH</span><span class="mark-grep">GREP</span>`, tc.path)
				continue
			}
			assert.Contains(t, body, ">"+name+"<", "%s: %q is a name the page shows", tc.path, name)
		}
		last := items[1].(map[string]any)
		assert.Equal(t, tc.name, last["name"], tc.path)
		assert.Equal(t, templates.BaseURL+tc.path, last["item"], tc.path)
	}

	tags := served(t, r, "/tags")
	docs := ldDocs(t, tags)
	require.Len(t, docs, 1)
	assert.Equal(t, "CollectionPage", docs[0]["@type"])
	crumb, _ := docs[0]["breadcrumb"].(map[string]any)
	assert.Equal(t, "BreadcrumbList", crumb["@type"])
	assert.Contains(t, tags, `<h1 class="page-title">All Tags</h1>`)

	assert.Empty(t, ldDocs(t, served(t, r, "/?q=pixel")), "a search page has none")
}

func TestPageTitlesNameWhatThePageHolds(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	for path, title := range map[string]string{
		"/tags":  "All itch.io Tags, A to Z — itchgrep",
		"/new":   "New itch.io Game Assets — itchgrep",
		"/stats": "itch.io Index Stats — itchgrep",
	} {
		body := served(t, r, path)
		assert.Equal(t, title, first(reTitle, body), path)
	}
	assert.Contains(t, served(t, r, "/new"), `<h1 class="page-title">New Assets</h1>`)
	assert.Contains(t, served(t, r, "/stats"), `<h1 class="page-title">Stats</h1>`)
}

func TestLLMsTextSaysHowTheChoiceWorks(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	body := served(t, r, "/llms.txt")
	assert.Contains(t, body, "explicit=show")
	assert.Contains(t, body, "hidden by default")
	for _, tag := range models.ExplicitTags {
		assert.Contains(t, body, tag)
	}
}

func TestTypingAnExplicitTagStillFindsIt(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	body := served(t, r, "/?q=%23nsfw")
	assert.Equal(t, "Explicit tag, so nothing is hidden", noteText(body))
}

// A dataset with no tags cannot say what is explicit: it answers as it always
// did, never with an error page and never with text about hidden listings.
func TestADatasetWithNoTagsShowsOrdinaryResults(t *testing.T) {
	var assets []models.Asset
	for i := 1; i <= 5; i++ {
		assets = append(assets, models.Asset{GameId: fmt.Sprint(i), Title: fmt.Sprintf("Plain %d", i), Author: "ana", Link: "https://ana.itch.io/x", InvPopularity: int64(i), FirstSeen: time.Unix(1_800_000_000, 0)})
	}
	r, _ := explicitRouter(t, assets)
	for _, target := range []string{"/", "/?q=plain", "/?explicit=show", "/new", "/new?explicit=show", "/feed"} {
		w := get(t, r, target)
		require.Equal(t, http.StatusOK, w.Code, target)
		assert.NotContains(t, w.Body.String(), "explicit listing", target)
	}
	assert.Equal(t, 5, countOf(t, served(t, r, "/?q=plain")))
}

func TestEveryHeadingStillNamesOneH1OnTheNewPages(t *testing.T) {
	r, _ := explicitRouter(t, explicitData().assets)
	for _, target := range []string{"/new", "/new?explicit=show", "/?q=zeppelin", "/?explicit=show&q=zeppelin", "/tag/nsfw", "/tag/pixel-art"} {
		assert.Equal(t, 1, strings.Count(served(t, r, target), "<h1"), target)
	}
}
