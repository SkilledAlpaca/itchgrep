package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain raises the request rate before anything touches the fetcher's shared
// limiter, which reads SCRAPE_RPS once: the tests below drive the real fetch
// path against a fake transport and would otherwise wait out two requests a
// second.
func TestMain(m *testing.M) {
	os.Setenv("SCRAPE_RPS", "1000")
	// The game details stage has its own tests; everywhere else it stays off so
	// a finished test never leaves one reading a deleted data directory.
	os.Setenv("GAME_TAGS_MAX_PAGES", "0")
	os.Exit(m.Run())
}

// roundTrip is an http.RoundTripper made of a function.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// fakeItch replaces the transport the fetcher's client uses for one test, so
// the real fetch path runs against a catalog the test controls.
func fakeItch(t *testing.T, f roundTrip) {
	t.Helper()
	orig := http.DefaultTransport
	http.DefaultTransport = f
	t.Cleanup(func() { http.DefaultTransport = orig })
}

func fakeResponse(r *http.Request, code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Status: strconv.Itoa(code), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// pageOfCells is a browse page's JSON envelope holding one game cell per id.
func pageOfCells(ids []string) string {
	var cells bytes.Buffer
	for _, id := range ids {
		fmt.Fprintf(&cells, `<div class=\"game_cell\" data-game_id=\"%s\"><a class=\"title\">t</a></div>`, id)
	}
	return fmt.Sprintf(`{"num_items":36,"page":1,"content":"%s"}`, cells.String())
}

// uniqueGamesPage answers the count page, and any browse page with 36 games
// that no other page has: every request adds new games, so only a limit ends a
// crawl.
func uniqueGamesPage(r *http.Request) *http.Response {
	if r.URL.Query().Get("format") != "json" {
		return fakeResponse(r, 200, `<div class="game_count">(1,900,000 results)</div>`)
	}
	ids := make([]string, 36)
	for i := range ids {
		ids[i] = strings.ReplaceAll(r.URL.Path, "/", "_") + "-" + r.URL.Query().Get("page") + "-" + strconv.Itoa(i)
	}
	return fakeResponse(r, 200, pageOfCells(ids))
}

// cachedGameTags stores a fresh games vocabulary of n large tags, so the games
// phase finds its tags in the cache and spends nothing discovering them.
func cachedGameTags(t *testing.T, n int) {
	t.Helper()
	now := time.Now().UTC()
	tags := make([]models.Tag, n)
	for i := range tags {
		tags[i] = models.Tag{Slug: fmt.Sprintf("tag%03d", i), Count: 600000 - int64(i), Catalog: models.KindGames, Updated: now}
	}
	require.NoError(t, storage.PutTags(tags))
}

func gamesCfg(budget int64) crawlConfig {
	return crawlConfig{gamesMaxPages: budget, checkpointMaxAge: time.Hour, tagCacheMaxAge: time.Hour, minYield: 0.05}
}

// shortGamesDeadline makes the games phase's wall-clock limit d, whatever its
// budget.
func shortGamesDeadline(t *testing.T, d time.Duration) {
	t.Helper()
	floor, factor := gamesDeadlineFloor, gamesDeadlineFactor
	gamesDeadlineFloor, gamesDeadlineFactor = d, 0
	t.Cleanup(func() { gamesDeadlineFloor, gamesDeadlineFactor = floor, factor })
}

// Item: the games phase is bounded in time as well as in pages.

func TestGamesDeadlineIsThreeTimesTheBudgetsDurationWithAThirtyMinuteFloor(t *testing.T) {
	assert.Equal(t, 125*time.Minute, gamesDeadline(5000, 2), "5,000 pages at 2 a second is 41.7 minutes; three times that")
	assert.Equal(t, 62*time.Minute+30*time.Second, gamesDeadline(5000, 4), "a faster rate shortens it")
	assert.Equal(t, 30*time.Minute, gamesDeadline(100, 2), "a small budget gets the floor")
	assert.Equal(t, 30*time.Minute, gamesDeadline(5000, 1000))
	assert.Equal(t, 3*5000*time.Second, gamesDeadline(5000, 1), "a rate of one a second: 4.2 hours")
}

func TestADeadlineEndsTheGamesPhaseInsideAPauseAndKeepsWhatItCollected(t *testing.T) {
	// Refused with a Retry-After longer than the deadline: the fetcher must give
	// up its pause and retries when the phase's time is up, not sleep them out.
	t.Setenv("DATA_DIR", t.TempDir())
	cachedGameTags(t, 3)
	var served atomic.Int64
	fakeItch(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("format") != "json" {
			return uniqueGamesPage(r), nil
		}
		if served.Add(1) <= 9 { // the first page probe, then one full batch of the root view
			return uniqueGamesPage(r), nil
		}
		refusal := fakeResponse(r, http.StatusTooManyRequests, "")
		refusal.Header.Set("Retry-After", "2")
		return refusal, nil
	})
	shortGamesDeadline(t, 700*time.Millisecond)

	start := time.Now()
	result, err := runGamesPhase(gamesCfg(400), false)

	require.NoError(t, err)
	assert.Less(t, time.Since(start), 8*time.Second, "21 attempts at a two-second pause would take most of a minute")
	assert.Greater(t, len(result.games), 0, "the pages fetched before the 429s are kept for the publish")
	assert.Less(t, len(result.games), 9*36)
}

func TestFiveBatchesInARowThatFailOnEveryPageEndTheGamesPhase(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	cachedGameTags(t, 3)
	var jsonRequests atomic.Int64
	fakeItch(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("format") != "json" {
			return uniqueGamesPage(r), nil
		}
		// The first page probe and three good batches of the root view, then
		// itch.io answers 500 to everything.
		if jsonRequests.Add(1) <= 1+3*8 {
			return uniqueGamesPage(r), nil
		}
		return fakeResponse(r, http.StatusInternalServerError, ""), nil
	})

	result, err := runGamesPhase(gamesCfg(2000), false)

	require.NoError(t, err)
	assert.EqualValues(t, 1+3*8+5*8, jsonRequests.Load(), "three good batches, then five failed ones, then it stops")
	assert.Len(t, result.games, 3*8*36, "what the good batches collected is kept")
}

func TestAGoodBatchResetsTheRunOfFailedBatches(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	cachedGameTags(t, 3)
	var page atomic.Int64
	fakeItch(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("format") != "json" {
			return uniqueGamesPage(r), nil
		}
		// Four failed batches, one that works, four more failed ones: never five
		// in a row, so the phase carries on to its budget.
		n := page.Add(1) - 1 // 0 is the first page probe
		batch := (n - 1) / 8
		if n > 0 && batch != 4 {
			return fakeResponse(r, http.StatusInternalServerError, ""), nil
		}
		return uniqueGamesPage(r), nil
	})

	_, err := runGamesPhase(gamesCfg(120), false)

	require.NoError(t, err)
	assert.Greater(t, page.Load(), int64(1+9*8), "the phase did not stop after the failed batches that came before the good one")
}

func TestTheGamesPhaseNeverMakesMoreRequestsThanItsBudget(t *testing.T) {
	// More tag views than the budget can read, each with new games on every
	// page, so only the budget stops the crawl. Every request counts: the
	// catalog count, the first-page probe, and each page.
	t.Setenv("DATA_DIR", t.TempDir())
	cachedGameTags(t, 300)
	var requests atomic.Int64
	fakeItch(t, func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return uniqueGamesPage(r), nil
	})

	result, err := runGamesPhase(gamesCfg(400), false)

	require.NoError(t, err)
	assert.EqualValues(t, 400, requests.Load(), "exactly the budget, even though the last batch could not be whole")
	assert.EqualValues(t, 400, result.pages)
	assert.EqualValues(t, 400*36, result.reach)
}

func TestAResumedGamesPhaseStopsAtTheBudgetInTheMiddleOfABatch(t *testing.T) {
	// 155 pages already spent leaves 243 of the 400, 3 of them a batch short of
	// the 8 a view's next batch would ask for.
	t.Setenv("DATA_DIR", t.TempDir())
	cachedGameTags(t, 3)
	var requests atomic.Int64
	fakeItch(t, func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return uniqueGamesPage(r), nil
	})
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseGames, PagesFetched: 155, Assets: gameEntries("g", 40)}))

	result, err := runGamesPhase(gamesCfg(400), true)
	t.Cleanup(func() { activeCrawler.Store(nil) })

	require.NoError(t, err)
	assert.EqualValues(t, 400-155, requests.Load(), "the last batch is cut to the pages the budget has left")
	assert.EqualValues(t, 400, result.pages)
}

func TestTheGamesCrawlerIsTheActiveCrawlerWhileItRuns(t *testing.T) {
	// The shutdown handler checkpoints whatever activeCrawler points at; a games
	// phase that is not there loses its progress to a SIGTERM.
	t.Setenv("DATA_DIR", t.TempDir())
	cachedGameTags(t, 3)
	var active atomic.Pointer[crawler]
	fakeItch(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("page") == "2" {
			active.CompareAndSwap(nil, activeCrawler.Load())
		}
		return uniqueGamesPage(r), nil
	})

	_, err := runGamesPhase(gamesCfg(60), false)
	t.Cleanup(func() { activeCrawler.Store(nil) })

	require.NoError(t, err)
	require.NotNil(t, active.Load(), "no crawler was published for the shutdown handler to find")
	assert.Equal(t, fetcher.CatalogGames, active.Load().catalog)
}

// Item: tag discovery is inside the budget.

func TestGamesTagDiscoverySpendsAtMostAFifthOfTheBudgetAndItCounts(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	var allowance int
	orig := discoverTags
	t.Cleanup(func() { discoverTags = orig })
	discoverTags = func(_ context.Context, c fetcher.Catalog, _ []string, _, maxRequests int) (fetcher.TagDiscovery, error) {
		allowance = maxRequests
		return fetcher.TagDiscovery{Tags: []models.Tag{{Slug: "action", Count: 90000, Catalog: c.Kind()}}, Requests: maxRequests}, nil
	}
	var requests atomic.Int64
	fakeItch(t, func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return uniqueGamesPage(r), nil
	})

	result, err := runGamesPhase(gamesCfg(1000), false)

	require.NoError(t, err)
	assert.Equal(t, 200, allowance, "a fifth of GAMES_MAX_PAGES")
	assert.EqualValues(t, 200, result.pages-requests.Load(), "the 200 discovery requests are charged to the phase's pages on top of the requests it made itself")
}

// Item: a resume does not get a fresh budget.

func TestAResumedGamesPhaseKeepsTheBudgetItAlreadySpent(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	cachedGameTags(t, 300)
	var requests atomic.Int64
	fakeItch(t, func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return uniqueGamesPage(r), nil
	})
	first, err := runGamesPhase(gamesCfg(400), false)
	require.NoError(t, err)
	require.EqualValues(t, 400, first.pages)
	before := requests.Load()

	activeCrawler.Load().checkpoint(true) // what the SIGTERM handler does
	second, err := runGamesPhase(gamesCfg(400), true)
	t.Cleanup(func() { activeCrawler.Store(nil) })

	require.NoError(t, err)
	assert.LessOrEqual(t, requests.Load()-before, int64(3), "a resume of a spent budget fetches no pages beyond the setup requests")
	assert.Len(t, second.games, len(first.games), "and keeps every game the first run collected")
	cp, _, err := storage.GetCheckpoint()
	require.NoError(t, err)
	assert.EqualValues(t, 400, cp.PagesFetched, "the checkpoint says how many pages were spent")
}

func TestAResumeEstimatesThePagesSpentWhenTheCheckpointDoesNotSayAndSoSpendsNoFreshBudget(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	cachedGameTags(t, 300)
	var requests atomic.Int64
	fakeItch(t, func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return uniqueGamesPage(r), nil
	})
	// A checkpoint from before the figure was kept: 14,400 games, so at least 400
	// pages.
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseGames, Assets: gameEntries("g", 14400), DoneSlices: []string{"games/root"}}))

	result, err := runGamesPhase(gamesCfg(400), true)
	t.Cleanup(func() { activeCrawler.Store(nil) })

	require.NoError(t, err)
	assert.LessOrEqual(t, requests.Load(), int64(3), "the estimate already uses up the budget")
	assert.Len(t, result.games, 14400)
}

// Item: the thin-phase rule compares with what the budget can reach.

func TestKeepPreviousGamesComparesWithWhatTheBudgetCanReach(t *testing.T) {
	tests := []struct {
		name            string
		previous, fresh int
		reach           int64
		keep            bool
	}{
		{"a lowered budget that fills itself replaces the larger sample", 180000, 36000, 36000, false},
		{"half of what it reaches is enough", 180000, 18000, 36000, false},
		{"under half of what it reaches is thin", 180000, 17999, 36000, true},
		{"a budget above the previous count changes nothing", 10, 4, 1000, true},
		{"the previous count still bounds a generous budget", 10, 5, 1000, false},
		{"nothing collected is always thin", 10, 0, 36000, true},
		{"unknown reach falls back to the previous count", 10, 4, 0, true},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.keep, keepPreviousGames(tt.previous, tt.fresh, tt.reach), tt.name)
	}
}

func TestALoweredGamesBudgetReplacesTheOldSample(t *testing.T) {
	fakePhases(t, assetEntries("new", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 4), totalGames: 900, pages: 3, reach: 5}, nil
	})
	seedPublished(t, nil, gameEntries("g", 20))

	require.NoError(t, fetchAndStoreAssets())

	_, g := publishedKinds(t)
	assert.Equal(t, []string{"n0", "n1", "n2", "n3"}, ids(g), "4 games is most of the 5 this budget reaches, so the 20 old ones go")
	hist, _ := storage.GetHistory()
	assert.Equal(t, models.GamesStatusFresh, hist[0].GamesStatus)
}

// Item: an id belongs to one dataset side.

func TestAGameWhoseIdIsNowAnAssetIsDroppedFromTheCarryOver(t *testing.T) {
	fresh := append(assetEntries("new", 2), models.Asset{GameId: "moved", Title: "now an asset pack", InvPopularity: 5})
	fakePhases(t, fresh, func(crawlConfig, bool) (gamesResult, error) { return gamesResult{}, fmt.Errorf("fail") })
	seedPublished(t, nil, []models.Asset{{GameId: "moved", Title: "was a game", Kind: models.KindGames, InvPopularity: 201}, {GameId: "g2", Kind: models.KindGames, InvPopularity: 202}})

	require.NoError(t, fetchAndStoreAssets())

	a, g := publishedKinds(t)
	assert.Equal(t, []string{"new0", "new1", "moved"}, ids(a))
	assert.Equal(t, []string{"g2"}, ids(g), "the id is an asset now, and only that")
	assert.EqualValues(t, 3+1, indexedDocuments(t), "one index document per assets.json entry")
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 1, stats.GamesIndexed, "and the stats count the games the publish holds")
}

func TestAGameWhoseIdIsAnAssetIsDroppedFromTheGamesPublish(t *testing.T) {
	fakePhases(t, assetEntries("a", 3), func(crawlConfig, bool) (gamesResult, error) {
		games := append(gameEntries("n", 4), models.Asset{GameId: "a1", Kind: models.KindGames, Title: "collides with an asset"})
		return gamesResult{games: games, totalGames: 900, pages: 3}, nil
	})
	seedPublished(t, nil, gameEntries("g", 4))

	require.NoError(t, fetchAndStoreAssets())

	all, err := storage.GetAssets()
	require.NoError(t, err)
	seen := map[string]int{}
	for _, a := range all {
		seen[a.GameId]++
	}
	assert.Equal(t, 1, seen["a1"], "a1 is listed once")
	_, g := publishedKinds(t)
	assert.Equal(t, []string{"n0", "n1", "n2", "n3"}, ids(g))
	assert.EqualValues(t, len(all), indexedDocuments(t))
}

func TestGamesCarryNoRecencyRank(t *testing.T) {
	games := gameEntries("n", 4)
	games[0].InvRecency = 7
	fakePhases(t, assetEntries("a", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: games, totalGames: 900, pages: 3}, nil
	})
	stamped := gameEntries("g", 2)
	stamped[0].InvRecency = 9
	seedPublished(t, nil, stamped)

	require.NoError(t, fetchAndStoreAssets())

	_, g := publishedKinds(t)
	require.Len(t, g, 4)
	for _, game := range g {
		assert.Zero(t, game.InvRecency, "a game's page in the newest view is not comparable with an asset's: %s", game.GameId)
	}
}

// Item: a failed assets.json write after the index was published.

func TestAFailedAssetsWriteRestoresTheIndexFromThePublishedData(t *testing.T) {
	fakePhases(t, assetEntries("a", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 4), totalGames: 900, pages: 3}, nil
	})
	seedPublished(t, nil, gameEntries("g", 4))
	orig := putAssets
	t.Cleanup(func() { putAssets = orig })
	putAssets = func(storage.AssetSource) error { return fmt.Errorf("disk full") }

	require.NoError(t, fetchAndStoreAssets())

	_, g := publishedKinds(t)
	assert.Equal(t, []string{"g0", "g1", "g2", "g3"}, ids(g), "assets.json still holds the previous games")
	assert.True(t, indexHolds(t, "g0"), "and the index is back to matching it")
	assert.False(t, indexHolds(t, "n0"), "without the games that never reached assets.json")
	assert.EqualValues(t, 2+4, indexedDocuments(t))
	assert.False(t, storage.IndexMarkedStale(), "the repair worked, so nothing is left for the next start")
	hist, _ := storage.GetHistory()
	assert.Equal(t, models.GamesStatusFailed, hist[0].GamesStatus)
}

func TestWhenTheRepairFailsTooTheNextStartRepairsTheIndex(t *testing.T) {
	fakePhases(t, assetEntries("a", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 4), totalGames: 900, pages: 3}, nil
	})
	seedPublished(t, nil, gameEntries("g", 4))
	origPut, origRebuild := putAssets, rebuildIndex
	t.Cleanup(func() { putAssets, rebuildIndex = origPut, origRebuild })
	putAssets = func(storage.AssetSource) error { return fmt.Errorf("disk full") }
	rebuildIndex = func() error { return fmt.Errorf("still full") }

	require.NoError(t, fetchAndStoreAssets())

	assert.True(t, storage.IndexMarkedStale(), "enough state is kept for the next start to know")
	assert.True(t, indexHolds(t, "n0"), "the index and assets.json do disagree for now")

	rebuildIndex = origRebuild
	require.NoError(t, selfHealIndexFormat())

	assert.False(t, storage.IndexMarkedStale(), "the repair clears its marker")
	assert.False(t, indexHolds(t, "n0"))
	assert.True(t, indexHolds(t, "g0"))
	assert.EqualValues(t, 2+4, indexedDocuments(t))
}

// Item: a restart in the gap between the two publishes.

// pendingAfterAssetsPublish is the state a restart finds when the process died
// after the assets publish and before the games phase's first checkpoint: a
// fresh dataset, a history record still saying the games are pending, and no
// checkpoint.
func pendingAfterAssetsPublish(t *testing.T) {
	t.Helper()
	seedPublished(t, assetEntries("a", 2), gameEntries("g", 4))
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().UTC(), Indexed: 2, GamesIndexed: 4, GamesStatus: models.GamesStatusPending}))
}

func waitForIdle(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return !scrapeInProgress.Load() }, 10*time.Second, 5*time.Millisecond)
	waitForGameTags(t)
}

// waitForGameTags waits for the game details stage to finish, and for any stage
// it asked to be started after itself. The scheduler starts one in the
// background (startGameTagsIfDue), and a test that returned while it ran left it
// reading pages through the fakes, and writing the readings, of the test that
// came next.
func waitForGameTags(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool {
		gameTagsMu.Lock()
		done := gameTagsDone
		gameTagsMu.Unlock()
		if done != nil {
			select {
			case <-done:
			default:
				return false
			}
		}
		return !gameTagsRunning.Load() && !scrapeInProgress.Load()
	}, 10*time.Second, 5*time.Millisecond, "the game details stage is still running")
}

func TestAStartupFindingAPendingGamesPhaseRunsIt(t *testing.T) {
	var resumed atomic.Bool
	fakePhases(t, nil, func(cfg crawlConfig, resume bool) (gamesResult, error) {
		resumed.Store(resume)
		return gamesResult{games: gameEntries("n", 6), totalGames: 900, pages: 3}, nil
	})
	assetsRan := false
	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) {
		assetsRan = true
		return crawlResult{}, fmt.Errorf("must not run")
	}
	pendingAfterAssetsPublish(t)

	recoverGamesPhase(loadCrawlConfig())
	waitForIdle(t)

	assert.False(t, assetsRan)
	assert.True(t, resumed.Load())
	_, g := publishedKinds(t)
	assert.Equal(t, "n0", g[0].GameId, "the games were published")
	hist, _ := storage.GetHistory()
	assert.Equal(t, models.GamesStatusFresh, hist[0].GamesStatus)
	assert.Equal(t, 1, hist[0].GamesAttempts, "the restart is counted in the record")
}

func TestAPendingGamesPhaseIsRestartedAtMostThreeTimes(t *testing.T) {
	runs := 0
	fakePhases(t, nil, func(cfg crawlConfig, resume bool) (gamesResult, error) {
		runs++
		return gamesResult{}, fmt.Errorf("the process died here")
	})
	pendingAfterAssetsPublish(t)

	// Each pass is one process start that finds the phase still pending; the run
	// does not get to record an outcome, as a killed process would not.
	for start := 0; start < 6; start++ {
		recoverGamesPhase(loadCrawlConfig())
		waitForIdle(t)
		require.NoError(t, storage.UpdateLatestHistory(func(r *models.CrawlRecord) { r.GamesStatus = models.GamesStatusPending }))
	}

	assert.Equal(t, 3, runs, "the count lives in the history record, so it survives the restarts it counts")
	hist, _ := storage.GetHistory()
	assert.Equal(t, 3, hist[0].GamesAttempts)
}

func TestAGivenUpGamesPhaseIsRecordedAsFailedSoItCannotLoop(t *testing.T) {
	fakePhases(t, nil, func(cfg crawlConfig, resume bool) (gamesResult, error) {
		t.Error("the games phase must not start again")
		return gamesResult{}, nil
	})
	pendingAfterAssetsPublish(t)
	require.NoError(t, storage.UpdateLatestHistory(func(r *models.CrawlRecord) { r.GamesAttempts = maxGamesStartupAttempts }))

	recoverGamesPhase(loadCrawlConfig())
	waitForIdle(t)

	hist, _ := storage.GetHistory()
	assert.Equal(t, models.GamesStatusFailed, hist[0].GamesStatus)
	_, g := publishedKinds(t)
	assert.Len(t, g, 4, "the previous games stay live")
}

func TestAStartupWithGamesOffLeavesAPendingRecordAlone(t *testing.T) {
	t.Setenv("GAMES_MAX_PAGES", "0")
	fakePhases(t, nil, func(cfg crawlConfig, resume bool) (gamesResult, error) {
		t.Error("games are off")
		return gamesResult{}, nil
	})
	t.Setenv("GAMES_MAX_PAGES", "0")
	pendingAfterAssetsPublish(t)

	recoverGamesPhase(loadCrawlConfig())

	assert.False(t, scrapeInProgress.Load())
}

// Item: scheduleCrawls itself runs the recovery.

func quickScheduler(t *testing.T) {
	t.Helper()
	orig := checkEvery
	checkEvery = 20 * time.Millisecond
	lastCrawlPublished.Store(0)
	t.Cleanup(func() {
		stopGameTags(10 * time.Second)
		waitForGameTags(t)
		checkEvery = orig
		lastCrawlPublished.Store(0)
	})
}

func TestTheSchedulerFinishesAnInterruptedGamesPhaseWithoutRecrawlingTheAssets(t *testing.T) {
	quickScheduler(t)
	var resumed atomic.Bool
	fakePhases(t, assetEntries("a", 1), func(cfg crawlConfig, resume bool) (gamesResult, error) {
		resumed.Store(resume)
		return gamesResult{games: gameEntries("n", 2)}, nil
	})
	var assetCrawls atomic.Int64
	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) {
		assetCrawls.Add(1)
		return crawlResult{}, fmt.Errorf("must not run")
	}
	seedPublished(t, assetEntries("a", 1), gameEntries("g", 2))
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseGames, Assets: gameEntries("n", 2)}))

	stop := runScheduler(t, time.Hour)
	defer stop()

	require.Eventually(t, resumed.Load, 10*time.Second, 5*time.Millisecond, "the scheduler never ran the interrupted games phase")
	assert.Zero(t, assetCrawls.Load(), "the dataset is fresh, so the assets are not recrawled")
}

func TestTheSchedulerRunsAPendingGamesPhaseEvenWithNoCrawlInterval(t *testing.T) {
	var resumed atomic.Bool
	fakePhases(t, nil, func(cfg crawlConfig, resume bool) (gamesResult, error) {
		resumed.Store(true)
		return gamesResult{games: gameEntries("n", 2)}, nil
	})
	pendingAfterAssetsPublish(t)

	scheduleCrawls(context.Background(), 0)

	require.Eventually(t, resumed.Load, 10*time.Second, 5*time.Millisecond, "CRAWL_INTERVAL=0 returned before looking for an unfinished games phase")
	waitForIdle(t)
}

// runScheduler runs scheduleCrawls in the background and returns the function
// that stops it and waits for it to return.
func runScheduler(t *testing.T, interval time.Duration) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		scheduleCrawls(ctx, interval)
	}()
	return func() {
		cancel()
		<-done
		waitForIdle(t)
	}
}

// indexedDocuments is how many documents the published index holds.
func indexedDocuments(t *testing.T) uint64 {
	t.Helper()
	idx, err := bleve.Open(storage.IndexPath())
	require.NoError(t, err)
	defer idx.Close()
	n, err := idx.DocCount()
	require.NoError(t, err)
	return n
}

// indexHolds reports whether the published index has a document with that id.
func indexHolds(t *testing.T, id string) bool {
	t.Helper()
	idx, err := bleve.Open(storage.IndexPath())
	require.NoError(t, err)
	defer idx.Close()
	doc, err := idx.Document(id)
	require.NoError(t, err)
	return doc != nil
}

func TestAnImportAfterAPendingCrawlDoesNotHideOrTakeItsGamesPhase(t *testing.T) {
	fakePhases(t, nil, func(cfg crawlConfig, resume bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 6), totalGames: 900, pages: 3}, nil
	})
	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) {
		return crawlResult{}, fmt.Errorf("must not run")
	}
	seedPublished(t, assetEntries("a", 2), gameEntries("g", 4))
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().UTC().Add(-48 * time.Hour), Indexed: 2, GamesIndexed: 4, GamesStatus: models.GamesStatusPending}))
	// A catalog import on a later day, marked fresh as catalog publishes write it.
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().UTC(), Indexed: 2, GamesIndexed: 40, GamesStatus: models.GamesStatusFresh, Source: models.RecordSourceCatalog}))

	status, _, ok := latestGamesStatus()
	require.True(t, ok)
	assert.Equal(t, models.GamesStatusPending, status, "the crawl's status, not the import's")

	recoverGamesPhase(loadCrawlConfig())
	waitForIdle(t)

	hist, err := storage.GetHistory()
	require.NoError(t, err)
	require.Len(t, hist, 2)
	assert.Equal(t, models.GamesStatusFresh, hist[0].GamesStatus, "the crawl's record got the outcome")
	assert.Equal(t, 1, hist[0].GamesAttempts)
	assert.EqualValues(t, 3, hist[0].GamesPages)
	assert.True(t, hist[1].IsImport())
	assert.EqualValues(t, 40, hist[1].GamesIndexed, "the import's counts are untouched")
	assert.EqualValues(t, 0, hist[1].GamesPages)
	assert.Zero(t, hist[1].GamesAttempts)
}

func TestWithOnlyImportRecordsThereIsNoGamesPhaseToFinish(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().UTC(), Source: models.RecordSourceCatalog}))
	_, _, ok := latestGamesStatus()
	assert.False(t, ok)
	require.NoError(t, storage.UpdateLatestCrawlHistory(func(r *models.CrawlRecord) { r.GamesStatus = "x" }))
	hist, _ := storage.GetHistory()
	assert.Empty(t, hist[0].GamesStatus)
}
