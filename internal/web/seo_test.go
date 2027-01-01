package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/cache"
	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	reTitle       = regexp.MustCompile(`(?s)<title>(.*?)</title>`)
	reDescription = regexp.MustCompile(`<meta name="description" content="([^"]*)"`)
	reRobots      = regexp.MustCompile(`<meta name="robots" content="([^"]*)"`)
	reCanonical   = regexp.MustCompile(`<link rel="canonical" href="([^"]*)"`)
	reLDJSON      = regexp.MustCompile(`(?s)<script type="application/ld\+json">(.*?)</script>`)
)

func first(re *regexp.Regexp, body string) string {
	if m := re.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

func TestEveryIndexablePageHasItsOwnTitleDescriptionAndCanonical(t *testing.T) {
	r, _ := seoRouter(t)
	titles, descriptions := map[string]string{}, map[string]string{}
	for _, path := range []string{"/", "/tags", "/new", "/about", "/privacy", "/stats", "/trends", "/help", "/tag/pixel-art", "/tag/at-limit", "/tag/only-games"} {
		w := get(t, r, path)
		require.Equal(t, http.StatusOK, w.Code, path)
		body := w.Body.String()

		title, description := first(reTitle, body), first(reDescription, body)
		assert.NotEmpty(t, title, path)
		assert.NotEmpty(t, description, path)
		assert.NotEqual(t, "Full-text search over itch.io games and game assets, by title, author, description, and tag.", description, path+" must not carry the site-wide line")
		assert.Empty(t, first(reRobots, body), path+" is indexable")
		assert.Equal(t, "https://itchgrep.com"+path, first(reCanonical, body), path)

		if other, dup := titles[title]; dup {
			t.Errorf("%s and %s share the title %q", path, other, title)
		}
		if other, dup := descriptions[description]; dup {
			t.Errorf("%s and %s share the description %q", path, other, description)
		}
		titles[title], descriptions[description] = path, path
	}
	assert.Equal(t, "/", titles["itchgrep — Search itch.io Games and Game Assets"], "the front page title")
}

func TestHomeIsIndexableOnlyAsTheBareAddress(t *testing.T) {
	r, _ := seoRouter(t)

	home := get(t, r, "/").Body.String()
	assert.Equal(t, "https://itchgrep.com/", first(reCanonical, home))
	assert.Empty(t, first(reRobots, home))
	assert.Contains(t, home, `<meta property="og:title" content="itchgrep — Search itch.io Games and Game Assets">`)

	for _, target := range []string{"/?q=knight", "/?tags=pixel-art", "/?kind=games", "/?q=%3Cscript%3E", "/?alltags=1", "/?page=2"} {
		w := get(t, r, target)
		body := w.Body.String()
		if w.Code == http.StatusFound {
			continue
		}
		assert.Equal(t, "noindex", first(reRobots, body), target)
		assert.Empty(t, first(reCanonical, body), target+": a page that says noindex names no canonical")
		assert.Empty(t, reLDJSON.FindString(body), target)
		assert.NotContains(t, body, `property="og:image"`, target)
	}
}

func TestSearchResultsAreNoindexAndNeverEchoTheQueryUnescaped(t *testing.T) {
	r, _ := seoRouter(t)
	w := get(t, r, `/?q=%22%3E%3Cscript%3Ealert(1)%3C/script%3E`)
	if w.Code == http.StatusFound {
		w = get(t, r, w.Header().Get("Location"))
	}
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()

	assert.Equal(t, "noindex", first(reRobots, body))
	assert.NotContains(t, body, "<script>alert(1)")
	assert.NotContains(t, first(reTitle, body), "<")
	assert.NotContains(t, first(reDescription, body), "<", "the description is the site's, not the visitor's words")
}

func TestOnlyTheFixedPagesBelowTheLimitFlipNoindex(t *testing.T) {
	r, _ := seoRouter(t)

	cases := []struct {
		path    string
		indexed bool
	}{
		{"/tag/at-limit", true},
		{"/tag/under-limit", false},
		{"/tag/thin", false},
		{"/tag/pixel-art", true},
		{"/tag/only-games", true},
		{"/tag/pixel-art?page=2", false},
		{"/tag/pixel-art?alltags=1", false},
	}
	for _, c := range cases {
		w := get(t, r, c.path)
		require.Equal(t, http.StatusOK, w.Code, c.path)
		body := w.Body.String()
		if c.indexed {
			assert.Empty(t, first(reRobots, body), c.path)
			assert.Equal(t, "https://itchgrep.com"+strings.SplitN(c.path, "?", 2)[0], first(reCanonical, body), c.path)
			assert.NotEmpty(t, reLDJSON.FindString(body), c.path)
			continue
		}
		assert.Equal(t, "noindex, follow", first(reRobots, body), c.path+": noindex keeps follow so the listings and related tags are still crawled")
		assert.Empty(t, first(reCanonical, body), c.path)
		assert.Empty(t, reLDJSON.FindString(body), c.path)
	}
}

func TestATagBelowTheLimitIsNotBlockedFromCrawling(t *testing.T) {
	assert.NotContains(t, robotsTxt, "Disallow: /tag", "a noindex tag must stay crawlable or the tag is never seen")
	assert.Contains(t, robotsTxt, "Disallow: /*?*", "the query-string rule stays as it was")
	assert.Contains(t, robotsTxt, "Disallow: /results")
}

func TestTagPageTitleAndDescriptionStateTheLiveCounts(t *testing.T) {
	r, _ := seoRouter(t)
	limit := templates.MinIndexedListings

	mixed := get(t, r, "/tag/pixel-art").Body.String()
	assert.Equal(t, "Pixel art Game Assets and Games on itch.io — itchgrep", first(reTitle, mixed))
	assert.Contains(t, first(reDescription, mixed), "32 listings tagged Pixel art on itch.io: 25 game assets and 7 games")
	assert.Contains(t, mixed, `<p class="tag-lede">32 listings tagged Pixel art: 25 game assets and 7 games, most popular first.</p>`)

	assetsOnly := get(t, r, "/tag/at-limit").Body.String()
	assert.Equal(t, "At limit Game Assets on itch.io — itchgrep", first(reTitle, assetsOnly))
	assert.Contains(t, first(reDescription, assetsOnly), "20 game assets tagged At limit on itch.io")
	assert.NotContains(t, first(reDescription, assetsOnly), " games")
	assert.Equal(t, limit, 20, "the spec's limit")

	gamesOnly := get(t, r, "/tag/only-games").Body.String()
	assert.Equal(t, "Only games Games on itch.io — itchgrep", first(reTitle, gamesOnly))
	assert.Contains(t, first(reDescription, gamesOnly), "22 games tagged Only games on itch.io")
	assert.NotContains(t, first(reDescription, gamesOnly), "game assets")
}

func TestTagPageCountsFollowTheLoadedData(t *testing.T) {
	// The same page over a bigger dataset says the bigger number: nothing in the
	// text is fixed, so a data update changes what a cached copy says, and
	// Last-Modified moves with it (see TestTagPageValidatorMovesWithTheData).
	c := loadedCacheOf(t, tagged("pixel-art", "", 1, 21))
	h := NewHandler(c, 0, nil)
	body := serve(t, h.HandleTag, "/tag/pixel-art")
	assert.Contains(t, first(reDescription, body), "21 game assets tagged Pixel art")

	c2 := loadedCacheOf(t, tagged("pixel-art", "", 1, 40))
	body = serve(t, NewHandler(c2, 0, nil).HandleTag, "/tag/pixel-art")
	assert.Contains(t, first(reDescription, body), "40 game assets tagged Pixel art")
}

// serve runs a handler for a path with the route parameter filled in.
func serve(t *testing.T, fn http.HandlerFunc, target string) string {
	t.Helper()
	r, _ := newTestRouter()
	r.Get("/tag-direct/{slug}", fn)
	w := get(t, r, strings.Replace(target, "/tag/", "/tag-direct/", 1))
	require.Equal(t, http.StatusOK, w.Code, target)
	return w.Body.String()
}

func TestAnEmptyDatasetStillGivesEveryPageItsMetaAndNoTags(t *testing.T) {
	c := loadedCacheOf(t, []models.Asset{{GameId: "1", Title: "Untagged", Author: "ana", Link: "https://ana.itch.io/1"}})
	h := NewHandler(c, 0, nil)
	r := chi.NewRouter()
	r.Get("/tags", h.HandleTags)
	tagsPage := get(t, r, "/tags")
	require.Equal(t, http.StatusOK, tagsPage.Code)
	body := tagsPage.Body.String()
	assert.Contains(t, body, "No tag has 20 listings in the index yet.")
	assert.NotContains(t, body, `class="tagindex-jumps"`)
	assert.Equal(t, "https://itchgrep.com/tags", first(reCanonical, body))

	sm := httptest.NewRecorder()
	h.HandleSitemap(sm, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	assert.NotContains(t, sm.Body.String(), "/tag/")
}

func TestTagPageForATagWithNoListingsIsNoindexWithAnHonestLine(t *testing.T) {
	r := tagRouter(t)
	w := get(t, r, "/tag/unreleased")
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Equal(t, "noindex, follow", first(reRobots, body))
	assert.Equal(t, "No listings tagged Unreleased are in the itchgrep index right now.", first(reDescription, body))
	assert.Equal(t, "Unreleased Game Assets and Games on itch.io — itchgrep", first(reTitle, body))
}

func TestErrorAndPrivatePagesSayNoindex(t *testing.T) {
	r, _ := seoRouter(t)
	for name, path := range map[string]string{"404": "/no-such-page", "unknown tag": "/tag/no-such-tag", "saved": "/saved", "bad page": "/tag/pixel-art?page=abc"} {
		w := get(t, r, path)
		body := w.Body.String()
		assert.Equal(t, "noindex", first(reRobots, body), name)
		assert.Empty(t, first(reCanonical, body), name)
		assert.Empty(t, reLDJSON.FindString(body), name)
	}
	assert.Equal(t, http.StatusBadRequest, get(t, r, "/tag/pixel-art?page=abc").Code)
	assert.Equal(t, http.StatusNotFound, get(t, r, "/tag/no-such-tag").Code)
}

func TestJSONLDOnTheHomePageIsAWebSiteWithoutASearchAction(t *testing.T) {
	r, _ := seoRouter(t)
	body := get(t, r, "/").Body.String()
	block := first(reLDJSON, body)
	require.NotEmpty(t, block)

	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(block), &doc))
	assert.Equal(t, "https://schema.org", doc["@context"])
	assert.Equal(t, "WebSite", doc["@type"])
	assert.Equal(t, "itchgrep", doc["name"])
	assert.Equal(t, "https://itchgrep.com/", doc["url"])
	assert.NotContains(t, block, "SearchAction")
	for _, claim := range []string{"aggregateRating", "offers", "price", "review"} {
		assert.NotContains(t, block, claim)
	}
}

func TestJSONLDOnATagPageIsACollectionWithABreadcrumb(t *testing.T) {
	r, _ := seoRouter(t)
	body := get(t, r, "/tag/pixel-art").Body.String()
	block := first(reLDJSON, body)
	require.NotEmpty(t, block)

	var doc struct {
		Type        string `json:"@type"`
		Name        string `json:"name"`
		URL         string `json:"url"`
		Description string `json:"description"`
		Breadcrumb  struct {
			Type  string `json:"@type"`
			Items []struct {
				Type     string `json:"@type"`
				Position int    `json:"position"`
				Name     string `json:"name"`
				Item     string `json:"item"`
			} `json:"itemListElement"`
		} `json:"breadcrumb"`
	}
	require.NoError(t, json.Unmarshal([]byte(block), &doc), "the block parses")
	assert.Equal(t, "CollectionPage", doc.Type)
	assert.Equal(t, "https://itchgrep.com/tag/pixel-art", doc.URL)
	assert.Equal(t, "Pixel art Game Assets and Games on itch.io", doc.Name)
	assert.Equal(t, first(reDescription, body), doc.Description, "the structured data says what the page says")
	assert.Equal(t, "BreadcrumbList", doc.Breadcrumb.Type)
	require.Len(t, doc.Breadcrumb.Items, 3)
	assert.Equal(t, "https://itchgrep.com/", doc.Breadcrumb.Items[0].Item)
	assert.Equal(t, "https://itchgrep.com/tags", doc.Breadcrumb.Items[1].Item)
	assert.Equal(t, "https://itchgrep.com/tag/pixel-art", doc.Breadcrumb.Items[2].Item)
	for i, item := range doc.Breadcrumb.Items {
		assert.Equal(t, i+1, item.Position)
		assert.Equal(t, "ListItem", item.Type)
	}
	assert.Contains(t, body, `<a href="/tags">All Tags</a>`, "the trail the data states is the one the page shows")
}

func TestLinkPreviewTagsNameAnAbsoluteFingerprintedImageWithItsSize(t *testing.T) {
	r, _ := seoRouter(t)
	body := get(t, r, "/tag/pixel-art").Body.String()

	image := regexp.MustCompile(`<meta property="og:image" content="(https://itchgrep.com/static/og-image\.[0-9a-f]{12}\.png)"`).FindStringSubmatch(body)
	require.NotNil(t, image, "an absolute, fingerprinted address")
	assert.Contains(t, body, `<meta name="twitter:image" content="`+image[1]+`">`)
	for _, want := range []string{
		`<meta property="og:image:width" content="1200">`,
		`<meta property="og:image:height" content="630">`,
		`<meta property="og:image:type" content="image/png">`,
		`<meta name="twitter:card" content="summary_large_image">`,
		`<meta property="og:type" content="website">`,
		`<meta property="og:site_name" content="itchgrep">`,
		`<meta property="og:url" content="https://itchgrep.com/tag/pixel-art">`,
		`<meta property="og:image:alt" content="`,
		`<meta name="twitter:image:alt" content="`,
		`<meta property="og:description" content="` + first(reDescription, body) + `">`,
	} {
		assert.Contains(t, body, want)
	}
	assert.Contains(t, body, `<meta property="og:title" content="`+first(reTitle, body)+`">`)
}

func TestThePreviewImageIsServedImmutableAndInSize(t *testing.T) {
	w := httptest.NewRecorder()
	StaticHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, strings.TrimPrefix(templates.ImageURL(), templates.BaseURL), nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, immutableCache, w.Header().Get("Cache-Control"))
	assert.Equal(t, "image/png", w.Header().Get("Content-Type"))
	body := w.Body.Bytes()
	assert.Less(t, len(body), 300*1024, "under 300 KB")
	require.Greater(t, len(body), 24)
	assert.Equal(t, "\x89PNG\r\n\x1a\n", string(body[:8]))
	width := int(body[16])<<24 | int(body[17])<<16 | int(body[18])<<8 | int(body[19])
	height := int(body[20])<<24 | int(body[21])<<16 | int(body[22])<<8 | int(body[23])
	assert.Equal(t, 1200, width)
	assert.Equal(t, 630, height)
}

func TestTheContentSecurityPolicyNeedsNoAllowanceForADataBlock(t *testing.T) {
	// A <script> whose type is not a script type is never run, and the policy
	// governs what runs. It stays as narrow as it was: no unsafe-inline, no hash.
	assert.Contains(t, contentSecurityPolicy, "script-src 'self' https://static.cloudflareinsights.com;")
	assert.NotContains(t, contentSecurityPolicy, "unsafe-inline")
	assert.NotContains(t, contentSecurityPolicy, "sha256-")
	assert.NotContains(t, contentSecurityPolicy, "nonce-")
}

func TestHeadersStayCacheableAndTheValidatorMovesWithTheDataAndTheDeploy(t *testing.T) {
	r, h := seoRouter(t)
	for _, path := range []string{"/tags", "/tag/pixel-art", "/tag/thin"} {
		w := get(t, r, path)
		require.Equal(t, http.StatusOK, w.Code, path)
		assert.Equal(t, "public, max-age=300, s-maxage=3600", w.Header().Get("Cache-Control"), path)
		stamp := w.Header().Get("Last-Modified")
		require.NotEmpty(t, stamp, path)
		parsed, err := http.ParseTime(stamp)
		require.NoError(t, err)
		assert.False(t, parsed.Before(h.started.Truncate(time.Second)), path+": a deploy moves the validator, so changed text is never answered 304")

		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("If-Modified-Since", stamp)
		again := httptest.NewRecorder()
		r.ServeHTTP(again, req)
		assert.Equal(t, http.StatusNotModified, again.Code, path)
		assert.Equal(t, "public, max-age=300, s-maxage=3600", again.Header().Get("Cache-Control"), path)

		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("If-Modified-Since", parsed.Add(-time.Second).UTC().Format(http.TimeFormat))
		stale := httptest.NewRecorder()
		r.ServeHTTP(stale, req)
		assert.Equal(t, http.StatusOK, stale.Code, path+": an older copy is refreshed")
	}
}

func TestAFreshProcessNeverAnswers304ToACopyFromBeforeItStarted(t *testing.T) {
	r, h := seoRouter(t)
	old := h.started.Add(-time.Hour).UTC().Format(http.TimeFormat)
	req := httptest.NewRequest(http.MethodGet, "/tags", nil)
	req.Header.Set("If-Modified-Since", old)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code, "the page text can change with a deploy")
}

func TestTagsPageBeforeTheCacheLoadsIs503AndNeverCached(t *testing.T) {
	r, _ := newTestRouter()
	h := NewHandler(cache.NewCache(36), 0, nil)
	r.Get("/tags", h.HandleTags)
	w := get(t, r, "/tags")
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "noindex", first(reRobots, w.Body.String()))
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
}

func TestTagsRendersFromCountsWithoutASearchPerRequest(t *testing.T) {
	r, h := seoRouter(t)
	get(t, r, "/tags")
	entries, _ := h.bodies.size()
	require.Equal(t, 1, entries, "the list is kept for the generation")

	// With every search slot taken, a search would be refused; the page is not.
	for i := 0; i < 64; i++ {
		release, err := h.cache.AcquireSearchSlot(context.Background())
		if err != nil {
			break
		}
		defer release()
	}
	assert.Equal(t, http.StatusOK, get(t, r, "/tags").Code)
	entries, _ = h.bodies.size()
	assert.Equal(t, 1, entries)
}

func TestTagsPageListsEveryTagAtOrAboveTheLimitGroupedByLetter(t *testing.T) {
	r, _ := seoRouter(t)
	w := get(t, r, "/tags")
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()

	links := regexp.MustCompile(`<a class="tag-pick" href="(/tag/[^"]+)"`).FindAllStringSubmatch(body, -1)
	var got []string
	for _, m := range links {
		got = append(got, m[1])
	}
	assert.ElementsMatch(t, []string{"/tag/2d", "/tag/at-limit", "/tag/only-games", "/tag/pixel-art"}, got)
	assert.NotContains(t, body, "/tag/under-limit")
	assert.NotContains(t, body, "/tag/thin")
	assert.NotContains(t, body, "Bad_Slug")

	assert.Contains(t, body, `<a href="#tags-0-9">0–9</a>`)
	assert.Contains(t, body, `<a href="#tags-a">A</a>`)
	assert.Contains(t, body, `<a href="#tags-o">O</a>`)
	assert.Contains(t, body, `<a href="#tags-p">P</a>`)
	assert.NotContains(t, body, `href="#tags-b"`, "no jump to a letter with no tags")
	assert.Regexp(t, `(?s)<section class="tagindex-group" aria-labelledby="tags-0-9"><h2 id="tags-0-9"[^>]*>0–9</h2>.*?/tag/2d.*?</section>`, body)
	assert.Contains(t, body, `title="32 listings"`, "the exact count is on each link")
	assert.Contains(t, body, "4 tags have at least 20 listings.")
	assert.Equal(t, 1, strings.Count(body, "<h1"))
	assert.NotContains(t, body, "hx-get", "plain links, nothing that needs a script")
	assert.Equal(t, "All itch.io Tags, A to Z — itchgrep", first(reTitle, body))
}

func TestEveryLinkOnTheTagsPageReturns200(t *testing.T) {
	r, _ := seoRouter(t)
	body := get(t, r, "/tags").Body.String()
	seen := 0
	for _, m := range regexp.MustCompile(`href="(/tag/[^"]+)"`).FindAllStringSubmatch(body, -1) {
		seen++
		assert.Equal(t, http.StatusOK, get(t, r, m[1]).Code, m[1])
	}
	assert.Equal(t, 4, seen)
}

func TestTagsPageHeadMatchesGet(t *testing.T) {
	r, _ := seoRouter(t)
	req := httptest.NewRequest(http.MethodHead, "/tags", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, get(t, r, "/tags").Header().Get("Cache-Control"), w.Header().Get("Cache-Control"))
}

func TestTheTagsPageHandlesThousandsOfTags(t *testing.T) {
	tags := make([]string, 0, 4000)
	for i := 0; i < 4000; i++ {
		tags = append(tags, "t"+strings.Repeat("x", i%5)+string(rune('a'+i%26))+strconv.Itoa(i))
	}
	assets := tagged("seed", "", 1, templates.MinIndexedListings)
	for i := range assets {
		assets[i].Tags = tags
	}
	h := NewHandler(loadedCacheOf(t, assets), 0, nil)
	r, _ := newTestRouter()
	r.Get("/tags", h.HandleTags)
	w := get(t, r, "/tags")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 4000, strings.Count(w.Body.String(), `class="tag-pick"`))
	assert.Less(t, w.Body.Len(), 2<<20, "a page of four thousand tags stays under 2 MB before compression")
}

func TestLLMsTxtIsPlainMarkdownWithNothingThatGoesStale(t *testing.T) {
	r, _ := seoRouter(t)
	w := get(t, r, "/llms.txt")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "text/plain; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Equal(t, "public, max-age=86400", w.Header().Get("Cache-Control"))
	body := w.Body.String()

	assert.True(t, strings.HasPrefix(body, "# itchgrep\n\n> "), "title, then the summary quote")
	assert.Contains(t, body, "not affiliated with itch.io")
	assert.Contains(t, body, "belongs to itch.io and to the creator")
	for _, want := range []string{"## Main pages", "## Addresses", "## Access",
		"https://itchgrep.com/tags", "https://itchgrep.com/tag/{slug}", "https://itchgrep.com/feed", "https://itchgrep.com/sitemap.xml",
		"about once a week", "checked for bots", "fewer than 20 listings"} {
		assert.Contains(t, body, want)
	}
	assert.NotRegexp(t, `\d{1,3},\d{3}`, body, "no live counts")
	assert.NotRegexp(t, `20\d\d-\d\d-\d\d`, body, "no dates")
	assert.NotContains(t, body, "<")
}
