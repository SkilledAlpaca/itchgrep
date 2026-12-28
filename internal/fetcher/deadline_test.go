package fetcher

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withFreshLimiter swaps the shared limiter for one that nothing else has
// paused, and restores the original afterwards. A 429 test opens a pause on the
// shared limiter that would otherwise outlive it and stall every later test.
func withFreshLimiter(t *testing.T, rps int) {
	t.Helper()
	prev := limiter()
	sharedLimiter = newRateLimiter(rps)
	t.Cleanup(func() { sharedLimiter = prev })
}

func refusingServer(t *testing.T, retryAfter string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", retryAfter)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestADeadlineCutsShortTheWaitAfterA429(t *testing.T) {
	// Without it a page keeps retrying for about ten minutes, and a batch of
	// eight pages behind one fleet pause takes minutes more, so a phase fed
	// nothing but 429s runs for a day.
	withFreshLimiter(t, 1000)
	srv := refusingServer(t, "120")
	withBaseURL(t, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, outcome := FetchAssetPageCtx(ctx, Slice{Catalog: CatalogGames}, 1)

	assert.Equal(t, FetchAborted, outcome)
	assert.Less(t, time.Since(start), 5*time.Second, "the two-minute Retry-After must not be waited out")
}

func TestADeadlineCutsShortTheBackoffAfterAFailedRequest(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // connection refused from here on
	withFreshLimiter(t, 1000)
	withBaseURL(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, outcome := FetchAssetPageCtx(ctx, Slice{Catalog: CatalogGames}, 1)

	assert.Equal(t, FetchAborted, outcome)
	assert.Less(t, time.Since(start), 400*time.Millisecond, "the first backoff is at least half a second and is not slept out")
}

func TestACanceledContextStopsTheCatalogCount(t *testing.T) {
	withFreshLimiter(t, 1000)
	srv := refusingServer(t, "120")
	prev := countURL[CatalogGames]
	countURL[CatalogGames] = srv.URL
	t.Cleanup(func() { countURL[CatalogGames] = prev })
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := GetCatalogCountCtx(ctx, CatalogGames)

	require.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestAnEndedContextLeavesTheLimiterQueue(t *testing.T) {
	l := newRateLimiter(1000)
	// A pause opened by another worker's 429 after this caller took its slot:
	// the slot itself is due now, but the fleet is held off for a minute.
	l.mu.Lock()
	l.pausedUntil = time.Now().Add(time.Minute)
	l.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := l.acquireCtx(ctx)

	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second, "a caller with a deadline does not sleep the pause out")
}

func TestRequestsPerSecondIsTheLimitersRate(t *testing.T) {
	withFreshLimiter(t, 4)

	assert.Equal(t, 4, RequestsPerSecond())
}

func TestDiscoveryStopsAtItsRequestAllowance(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprintf(w, `<div class="game_count">(500 results)</div>
			<a href="/games/tag-a%[1]s">x</a><a href="/games/tag-b%[1]s">x</a><a href="/games/tag-c%[1]s">x</a>`, r.URL.Path)
	}))
	defer srv.Close()
	withFreshLimiter(t, 1000)
	withBaseURL(t, srv.URL)
	seed := []string{"first", "second", "third", "fourth", "fifth", "sixth", "seventh"}

	tags, used, err := DiscoverTagsCtx(context.Background(), CatalogGames, seed, 100, 4)

	require.NoError(t, err)
	assert.Equal(t, 4, used)
	assert.EqualValues(t, 4, requests.Load(), "every request counts, so the allowance is a hard cap")
	require.Len(t, tags, 4)
	got := map[string]bool{}
	for _, tag := range tags {
		got[tag.Slug] = true
	}
	for _, slug := range seed[:4] {
		assert.True(t, got[slug], "the seeds the directory lists first are visited first: %s", slug)
	}
}

func TestDiscoveryCountsFailedRequestsAgainstItsAllowance(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	withFreshLimiter(t, 1000)
	withBaseURL(t, srv.URL)

	tags, used, err := DiscoverTagsCtx(context.Background(), CatalogGames, []string{"a", "b", "c", "d", "e", "f"}, 100, 3)

	require.NoError(t, err)
	assert.Empty(t, tags)
	assert.Equal(t, 3, used, "a facet that 404s still cost a request")
	assert.EqualValues(t, 3, requests.Load())
}

func TestTheDirectoriesCountAgainstTheDiscoveryAllowanceToo(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprintf(w, `<a href="/games/genre-action">a</a><a href="/games/tag-%s">b</a>`, r.URL.Path[1:])
	}))
	defer srv.Close()
	withFreshLimiter(t, 1000)
	prev := gameSeedURLs
	gameSeedURLs = []string{srv.URL + "/g1", srv.URL + "/g2", srv.URL + "/g3", srv.URL + "/g4"}
	t.Cleanup(func() { gameSeedURLs = prev })

	_, used, err := discoverySeed(context.Background(), CatalogGames, 2)

	require.NoError(t, err)
	assert.Equal(t, 2, used)
	assert.EqualValues(t, 2, requests.Load())
}

func TestGamesPlanIsTheRootThenPopularTagViewsLargestFirst(t *testing.T) {
	tags := []models.Tag{
		{Slug: "small", Count: 900},
		{Slug: "huge", Count: 700000},
		{Slug: "empty", Count: 0},
		{Slug: "", Count: 5},
		{Slug: "mid", Count: 40000},
	}

	plan := PlanGamesSlices(tags, 36, 5000)

	require.Len(t, plan, 4, "the root and the three usable tags")
	assert.True(t, plan[0].IsRoot())
	assert.Equal(t, CatalogGames, plan[0].Catalog)
	assert.EqualValues(t, MaxPagesPerView, plan[0].PagesToFetch(36), "the root is read to its ceiling")
	assert.Equal(t, []string{"huge"}, plan[1].Tags)
	assert.Equal(t, []string{"mid"}, plan[2].Tags)
	assert.Equal(t, []string{"small"}, plan[3].Tags)
	for _, s := range plan {
		assert.True(t, s.Valid(), s.Label())
		assert.Equal(t, SortDefault, s.Sort, "popularity order only: %s", s.Label())
		assert.Equal(t, FilterNone, s.Filter, "no free, store, recency or genre views: %s", s.Label())
		assert.LessOrEqual(t, len(s.Tags), 1, "no tag pairs: %s", s.Label())
	}
}

func TestGamesPlanSpreadsTheBudgetOverManyTagsInsteadOfExhaustingAFew(t *testing.T) {
	var tags []models.Tag
	for i := 0; i < 600; i++ {
		tags = append(tags, models.Tag{Slug: fmt.Sprintf("tag-%03d", i), Count: int64(100000 - i*100)})
	}

	plan := PlanGamesSlices(tags, 36, 5000)

	var pages int64
	for _, s := range plan {
		pages += s.PagesToFetch(36)
	}
	assert.LessOrEqual(t, pages, int64(5000), "the plan itself fits the budget")
	assert.Equal(t, int64(8), plan[1].PagesToFetch(36), "4,800 pages over 600 tags: eight each, not 200 for the first 24")
	assert.Equal(t, plan[1].PagesToFetch(36), plan[len(plan)-1].PagesToFetch(36), "every tag view reads to the same depth")
}

func TestGamesViewDepthIsCappedAndNeverBelowOne(t *testing.T) {
	assert.EqualValues(t, GamesViewDepthCap, GamesViewDepth(4800, 3), "a handful of tags is not read deeper than the cap")
	assert.EqualValues(t, 8, GamesViewDepth(4800, 600))
	assert.EqualValues(t, 1, GamesViewDepth(4800, 9000), "more tags than pages: one page each, largest tags first")
	assert.EqualValues(t, 0, GamesViewDepth(0, 10), "no budget left after the root")
	assert.EqualValues(t, 0, GamesViewDepth(100, 0), "no tags")
}

func TestGamesPlanWithASmallBudgetIsTheRootAlone(t *testing.T) {
	plan := PlanGamesSlices([]models.Tag{{Slug: "action", Count: 90000}}, 36, 30)

	require.Len(t, plan, 1)
	assert.EqualValues(t, 30, plan[0].PagesToFetch(36), "a smoke-test budget is spent on the most popular games")
}

func TestPageCapLowersPagesToFetchButNeverRaisesIt(t *testing.T) {
	assert.EqualValues(t, 5, Slice{Count: 36 * 100, PageCap: 5}.PagesToFetch(36))
	assert.EqualValues(t, 2, Slice{Count: 36 * 2, PageCap: 5}.PagesToFetch(36), "a tag smaller than the cap has fewer pages")
	assert.EqualValues(t, MaxPagesPerView, Slice{Count: 1_000_000, PageCap: 0}.PagesToFetch(36), "no cap is no change")
}
