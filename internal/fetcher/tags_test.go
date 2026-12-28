package fetcher

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withBaseURL points browse requests at a test server for the duration of a
// test, restoring the real origin afterwards.
func withBaseURL(t *testing.T, url string) {
	t.Helper()
	prev := baseURL
	baseURL = url
	t.Cleanup(func() { baseURL = prev })
}

// withSeedURLs points both seed sources at a test server.
func withSeedURLs(t *testing.T, dir, sitemap string) {
	t.Helper()
	prevDir, prevMap := tagDirectoryURL, browseSitemapURL
	tagDirectoryURL, browseSitemapURL = dir, sitemap
	t.Cleanup(func() { tagDirectoryURL, browseSitemapURL = prevDir, prevMap })
}

func TestDiscoverySeedPrefersTheTagDirectory(t *testing.T) {
	// The directory is the only seed that reaches the long tail; the sitemap
	// carries ~39 facets against its ~607. Preferring it is the whole point.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tags/assets":
			fmt.Fprint(w, `<a href="/game-assets/tag-pixel-art">a</a>
				<a href="/game-assets/tag-isometric">b</a>`)
		case "/sitemaps/browse.xml":
			fmt.Fprint(w, `<loc>https://itch.io/game-assets/tag-sitemap-only</loc>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	withSeedURLs(t, srv.URL+"/tags/assets", srv.URL+"/sitemaps/browse.xml")

	seed, _, err := discoverySeed(context.Background(), CatalogAssets, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"pixel-art", "isometric"}, seed)
}

func TestDiscoverySeedFallsBackToTheSitemap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sitemaps/browse.xml" {
			fmt.Fprint(w, `<loc>https://itch.io/game-assets/tag-sitemap-only</loc>`)
			return
		}
		http.Error(w, "gone", http.StatusInternalServerError)
	}))
	defer srv.Close()
	withSeedURLs(t, srv.URL+"/tags/assets", srv.URL+"/sitemaps/browse.xml")

	seed, _, err := discoverySeed(context.Background(), CatalogAssets, 0)
	require.NoError(t, err, "a missing tag directory must degrade, not abort the crawl")
	assert.Equal(t, []string{"sitemap-only"}, seed)
}

func TestFetchAssetPageTreatsA404AsExhausted(t *testing.T) {
	// itch.io serves at most MaxPagesPerView pages per view and 404s past the
	// end. That is a slice terminating normally, not a failure, and must not
	// be reported as one.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"num_items":36,"page":1,"content":"<div class=\"game_cell\"></div>"}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)

	_, outcome := FetchAssetPage(Slice{}, 1)
	assert.Equal(t, FetchOK, outcome)

	_, outcome = FetchAssetPage(Slice{}, 2)
	assert.Equal(t, FetchExhausted, outcome, "past the end of a view is exhaustion, not failure")
}

func TestFetchAssetPageReportsRealFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)

	_, outcome := FetchAssetPage(Slice{}, 1)
	assert.Equal(t, FetchFailed, outcome, "a 500 must stay distinguishable from exhaustion")
}

func TestParseGameCount(t *testing.T) {
	tests := []struct {
		name string
		html string
		want int64
	}{
		{"div form", `<div class="game_count">108,578 results</div>`, 108578},
		{"nobr parenthesized form", `<nobr class="game_count"> (36,324 results)</nobr>`, 36324},
		{"no separators", `<div class="game_count">405 results</div>`, 405},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseGameCount(tt.html)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseGameCountErrorsWhenAbsent(t *testing.T) {
	_, err := parseGameCount(`<div class="something_else">nope</div>`)
	assert.Error(t, err)
}

func TestUniqueTagSlugs(t *testing.T) {
	doc := `
		<a href="/game-assets/tag-pixel-art">pixel art</a>
		<a href="/game-assets/tag-16x16">16x16</a>
		<a href="/game-assets/tag-pixel-art">pixel art again</a>
		<a href="/game-assets/newest">not a tag</a>
		<a href="/games/tag-horror">different classification</a>
	`
	assert.Equal(t, []string{"pixel-art", "16x16"}, uniqueTagSlugs(linkPatternFor(CatalogAssets), doc))
}

func TestDiscoverTagsWalksCoTagsFromASeed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/game-assets/tag-pixel-art":
			fmt.Fprint(w, `<div class="game_count">36,324 results</div>
				<a href="/game-assets/tag-sprites">sprites</a>`)
		case "/game-assets/tag-sprites":
			fmt.Fprint(w, `<div class="game_count">15,486 results</div>
				<a href="/game-assets/tag-pixel-art">back-link</a>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)

	tags, err := DiscoverTags(CatalogAssets, []string{"pixel-art"}, 0)
	require.NoError(t, err)

	// Seeded with one tag, it should discover the co-tag and not loop on the
	// back-link.
	require.Len(t, tags, 2)
	assert.Equal(t, "pixel-art", tags[0].Slug, "tags come back largest first")
	assert.EqualValues(t, 36324, tags[0].Count)
	assert.Equal(t, "sprites", tags[1].Slug)
	assert.EqualValues(t, 15486, tags[1].Count)
}

func TestDiscoverTagsSurvivesAnUnreachableFacet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/game-assets/tag-good" {
			fmt.Fprint(w, `<div class="game_count">100 results</div>`)
			return
		}
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)

	tags, err := DiscoverTags(CatalogAssets, []string{"broken", "good"}, 0)
	require.NoError(t, err, "one bad facet must not discard a discovery pass costing hundreds of requests")
	require.Len(t, tags, 1)
	assert.Equal(t, "good", tags[0].Slug)
}

func TestDiscoverTagsRejectsAnEmptySeed(t *testing.T) {
	_, err := DiscoverTags(CatalogAssets, []string{}, 0)
	assert.Error(t, err)
}

func TestUniqueTagSlugsCollapsesGenreAndTagForms(t *testing.T) {
	// itch.io renders genre facets in the genre- form and facet co-links in the
	// tag- form; both are the same slug, and a tag-<genre-slug> request is
	// 301'd to the genre- page. One bare slug is the identity.
	doc := `
		<a href="/games/genre-action">action</a>
		<a href="/games/tag-action">action again</a>
		<a href="/games/tag-horror">horror</a>
	`
	assert.Equal(t, []string{"action", "horror"}, uniqueTagSlugs(linkPatternFor(CatalogGames), doc))
}

func TestDiscoverTagsStampsTheGamesCatalog(t *testing.T) {
	// Both vocabularies live in one tags.json, and Tag.Catalog is the only
	// thing that keeps a games slug from being served as an asset slug.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/games/tag-pixel-art":
			fmt.Fprint(w, `<div class="game_count">36,324 results</div>
				<a href="/games/tag-sprites">sprites</a>`)
		case "/games/tag-sprites":
			fmt.Fprint(w, `<div class="game_count">15,486 results</div>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)

	tags, err := DiscoverTags(CatalogGames, []string{"pixel-art"}, 0)
	require.NoError(t, err)
	require.Len(t, tags, 2)
	assert.Equal(t, "games", tags[0].Catalog)
	assert.Equal(t, "pixel-art", tags[0].Slug)
	assert.Equal(t, "sprites", tags[1].Slug)
}

func TestDiscoverySeedForGamesReadsEveryVocabulary(t *testing.T) {
	// Genres are the canonical taxonomy and carry the ~49 genre slugs; the
	// other directories carry the long tail the BFS widens from. A directory
	// that fails must degrade to the remaining ones, not abort seeding.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tags/genres":
			fmt.Fprint(w, `<a href="/games/genre-action">action</a>
				<a href="/games/genre-puzzle">puzzle</a>`)
		case "/tags/platforms":
			fmt.Fprint(w, `<a href="/games/tag-linux">linux</a>`)
		case "/tags/styles":
			http.Error(w, "gone", http.StatusInternalServerError)
		case "/tags/tools":
			fmt.Fprint(w, `<a href="/games/tag-unity">unity</a>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)
	prev := gameSeedURLs
	gameSeedURLs = []string{srv.URL + "/tags/genres", srv.URL + "/tags/platforms", srv.URL + "/tags/styles", srv.URL + "/tags/tools"}
	t.Cleanup(func() { gameSeedURLs = prev })

	seed, _, err := discoverySeed(context.Background(), CatalogGames, 0)
	require.NoError(t, err, "one dead directory must degrade, not abort the crawl")
	assert.Equal(t, []string{"action", "puzzle", "linux", "unity"}, seed)
}

func TestDiscoverTagsFullNamesTheFacetsItCouldNotRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/game-assets/tag-good" {
			fmt.Fprint(w, `<div class="game_count">100 results</div>`)
			return
		}
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)

	d, err := DiscoverTagsFull(context.Background(), CatalogAssets, []string{"broken", "good"}, 0, 0)
	require.NoError(t, err)
	require.Len(t, d.Tags, 1)
	assert.Equal(t, []string{"broken"}, d.Failed)
	assert.Equal(t, 2, d.Requests)
}

func TestARedirectHopThatWouldWaitPastTheClientTimeoutIsNotSentAndFailsAsPaused(t *testing.T) {
	withFreshLimiter(t, 1000)
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/a" {
			l := limiter()
			l.mu.Lock()
			l.pausedUntil = time.Now().Add(6 * time.Second)
			l.mu.Unlock()
			http.Redirect(w, r, "/b", http.StatusMovedPermanently)
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	client := newHTTPClient()
	client.Timeout = 500 * time.Millisecond

	start := time.Now()
	_, _, err := doGetClient(context.Background(), client, srv.URL+"/a")

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrHopPaused)
	assert.Less(t, time.Since(start), 2*time.Second, "it does not sleep the pause out only to time out")
	assert.EqualValues(t, 1, hits.Load(), "the hop was not sent")
}

func TestTagDiscoveryAsksAgainAfterAPausedHopAndOnlyAFewTimes(t *testing.T) {
	withFreshLimiter(t, 1000)
	var firstHops atomic.Int64
	var always atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			fmt.Fprint(w, `<span class="game_count">(10 results)</span>`)
			return
		}
		if firstHops.Add(1) == 1 || always.Load() {
			l := limiter()
			l.mu.Lock()
			l.pausedUntil = time.Now().Add(400 * time.Millisecond)
			l.mu.Unlock()
		}
		http.Redirect(w, r, "/final", http.StatusMovedPermanently)
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)
	prev := httpClient
	httpClient = newHTTPClient()
	httpClient.Timeout = 250 * time.Millisecond
	t.Cleanup(func() { httpClient = prev })

	d, err := DiscoverTagsFull(context.Background(), CatalogGames, []string{"action"}, 5, 0)
	require.NoError(t, err)
	require.Len(t, d.Tags, 1, "the first try was held back and the second read the page")
	assert.Equal(t, int64(10), d.Tags[0].Count)
	assert.Empty(t, d.Failed)
	assert.Equal(t, 2, d.Requests)

	firstHops.Store(0)
	always.Store(true)
	d, err = DiscoverTagsFull(context.Background(), CatalogGames, []string{"action"}, 5, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"action"}, d.Failed, "a pause that never lifts ends as an unread page")
	assert.Equal(t, 1+maxPausedTagRetries, d.Requests, "after a bounded number of tries")
}
