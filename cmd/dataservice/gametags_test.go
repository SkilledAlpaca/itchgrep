package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func linkedGames(n int) []models.Asset {
	out := gameEntries("g", n)
	for i := range out {
		out[i].Link = fmt.Sprintf("https://dev.itch.io/g%d", i)
	}
	return out
}

func okPage(slugs ...string) fetcher.GamePage {
	return fetcher.GamePage{Slugs: slugs, Outcome: fetcher.GamePageOK}
}

func testEnv(fetch func(context.Context, string) fetcher.GamePage) (readEnv, *[]models.GameTagFile) {
	var saved []models.GameTagFile
	var mu sync.Mutex
	return readEnv{
		now:   func() time.Time { return time.Unix(1_000_000, 0) },
		fetch: fetch,
		save: func(f models.GameTagFile) error {
			mu.Lock()
			defer mu.Unlock()
			cp := models.NewGameTagFile()
			for k, v := range f.Games {
				cp.Games[k] = v
			}
			saved = append(saved, cp)
			return nil
		},
		flushPages: 3,
		flushEvery: time.Hour,
	}, &saved
}

func planIDs(p []gameRead) []string {
	out := make([]string, len(p))
	for i, g := range p {
		out[i] = g.id
	}
	return out
}

func TestPlanOrdersUnreadByPopularityThenRetriesThenRefreshes(t *testing.T) {
	now := time.Unix(1_000_000_000, 0)
	games := linkedGames(8)
	games[0].InvPopularity, games[1].InvPopularity, games[2].InvPopularity = 50, 10, 30
	f := models.NewGameTagFile()
	old := now.Add(-gameTagsRefreshAfter - time.Hour).Unix()
	f.Games["g3"] = models.GameTagReading{Outcome: models.GameTagFailed, Fails: 1, At: 200}
	f.Games["g4"] = models.GameTagReading{Outcome: models.GameTagFailed, Fails: 1, At: 100}
	f.Games["g5"] = models.GameTagReading{Outcome: models.GameTagFailed, Fails: gameTagsMaxFails, At: now.Unix()}
	f.Games["g6"] = models.GameTagReading{Outcome: models.GameTagOK, At: old}
	f.Games["g7"] = models.GameTagReading{Outcome: models.GameTagOK, At: now.Unix()}

	plan := planGameReads(games, f, now, 0)
	assert.Equal(t, []string{"g1", "g2", "g0", "g4", "g3", "g6"}, planIDs(plan))
}

func TestPlanBudgetCapsAndLimitsRetriesToATenth(t *testing.T) {
	now := time.Unix(1_000_000_000, 0)
	games := linkedGames(40)
	f := models.NewGameTagFile()
	for i := 0; i < 30; i++ {
		f.Games[fmt.Sprintf("g%d", i)] = models.GameTagReading{Outcome: models.GameTagFailed, Fails: 1, At: int64(i)}
	}
	plan := planGameReads(games, f, now, 20)
	assert.Len(t, plan, 12, "ten never read plus two retries, a tenth of the budget")
	assert.Equal(t, "g30", plan[0].id)
	assert.Len(t, planGameReads(games, f, now, 5), 5)
}

func TestPlanSkipsAssetsAndLinksThatMayNotBeRequested(t *testing.T) {
	games := linkedGames(3)
	games[0].Link = "https://example.com/g"
	games[1].Link = "https://dev.itch.io/embed/1"
	assets := append(assetEntries("a", 2), games...)
	assert.Equal(t, []string{"g2"}, planIDs(planGameReads(assets, models.NewGameTagFile(), time.Now(), 0)))
}

func TestReadingRecordsEveryOutcome(t *testing.T) {
	outcomes := map[string]fetcher.GamePage{
		"https://dev.itch.io/g0": okPage("b", "a"),
		"https://dev.itch.io/g1": {Outcome: fetcher.GamePageNoTags},
		"https://dev.itch.io/g2": {Outcome: fetcher.GamePageGone},
		"https://dev.itch.io/g3": {Outcome: fetcher.GamePageFailed},
		"https://dev.itch.io/g4": {Outcome: fetcher.GamePageRejected},
	}
	env, _ := testEnv(func(_ context.Context, l string) fetcher.GamePage { return outcomes[l] })
	f := models.NewGameTagFile()
	plan := planGameReads(linkedGames(5), f, time.Now(), 0)

	st := readGameTags(context.Background(), plan, &f, env)

	assert.Equal(t, 1, st.ok)
	assert.Equal(t, 1, st.none)
	assert.Equal(t, 1, st.gone)
	assert.Equal(t, 2, st.failed)
	assert.Equal(t, models.GameTagReading{Slugs: "a b", At: 1_000_000, Outcome: models.GameTagOK}, f.Games["g0"])
	assert.Equal(t, models.GameTagGone, f.Games["g2"].Outcome)
	assert.Equal(t, 1, f.Games["g3"].Fails)
	assert.Equal(t, gameTagsMaxFails, f.Games["g4"].Fails, "a rejected link is not retried")
}

func TestAFailedRetryCountsUpAndAFailedRefreshKeepsTheOldReading(t *testing.T) {
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage {
		return fetcher.GamePage{Outcome: fetcher.GamePageFailed}
	})
	f := models.NewGameTagFile()
	f.Games["g0"] = models.GameTagReading{Outcome: models.GameTagFailed, Fails: 1, At: 5}
	f.Games["g1"] = models.GameTagReading{Slugs: "keep", Outcome: models.GameTagOK, At: 5}
	readGameTags(context.Background(), []gameRead{{id: "g0", link: "x"}, {id: "g1", link: "y"}}, &f, env)
	assert.Equal(t, 2, f.Games["g0"].Fails)
	assert.Equal(t, "keep", f.Games["g1"].Slugs)
	assert.EqualValues(t, 1_000_000, f.Games["g1"].At, "and is not tried again until it is old")
}

func TestARefreshedGamePageGoneIsRecordedNotDeleted(t *testing.T) {
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage { return fetcher.GamePage{Outcome: fetcher.GamePageGone} })
	f := models.NewGameTagFile()
	f.Games["g0"] = models.GameTagReading{Slugs: "old", Outcome: models.GameTagOK, At: 5}
	readGameTags(context.Background(), []gameRead{{id: "g0", link: "x"}}, &f, env)
	assert.Equal(t, models.GameTagGone, f.Games["g0"].Outcome)
}

func TestSustainedRefusalsStopTheStageAndKeepWhatWasRead(t *testing.T) {
	var calls atomic.Int64
	env, saved := testEnv(func(context.Context, string) fetcher.GamePage {
		if calls.Add(1) <= 4 {
			return okPage("a")
		}
		return fetcher.GamePage{Outcome: fetcher.GamePageRefused}
	})
	f := models.NewGameTagFile()
	st := readGameTags(context.Background(), planGameReads(linkedGames(30), f, time.Now(), 0), &f, env)

	assert.Contains(t, st.stopped, "in a row")
	assert.EqualValues(t, 4+gameTagsSustainedRefusals, calls.Load(), "it stopped, it did not go on through the list")
	assert.Equal(t, 4, st.ok)
	assert.Len(t, f.Games, 4+gameTagsSustainedRefusals, "the pages that stopped the run are recorded as failed attempts")
	require.NotEmpty(t, *saved)
	assert.Len(t, (*saved)[len(*saved)-1].Games, 4+gameTagsSustainedRefusals, "and what was read is saved")
}

func TestARefusalFollowedByASuccessIsTheGamesOwnFailure(t *testing.T) {
	calls := 0
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage {
		calls++
		if calls == 1 {
			return fetcher.GamePage{Outcome: fetcher.GamePageRefused}
		}
		return okPage("a")
	})
	f := models.NewGameTagFile()
	readGameTags(context.Background(), []gameRead{{id: "g0", link: "x"}, {id: "g1", link: "y"}}, &f, env)
	assert.Equal(t, models.GameTagFailed, f.Games["g0"].Outcome)
	assert.Equal(t, 1, f.Games["g0"].Fails)
	assert.Equal(t, models.GameTagOK, f.Games["g1"].Outcome)
}

func TestReadingsAreSavedInBatchesAndAStopInTheMiddleResumes(t *testing.T) {
	games := linkedGames(10)
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int64
	seen := map[string]int{}
	fetch := func(c context.Context, l string) fetcher.GamePage {
		seen[l]++
		if calls.Add(1) == 5 {
			cancel()
			return fetcher.GamePage{Outcome: fetcher.GamePageAborted}
		}
		return okPage("a")
	}
	env, saved := testEnv(fetch)
	env.now = time.Now
	f := models.NewGameTagFile()
	st := readGameTags(ctx, planGameReads(games, f, time.Now(), 0), &f, env)

	assert.Equal(t, "interrupted", st.stopped)
	assert.Equal(t, 4, st.ok)
	require.GreaterOrEqual(t, len(*saved), 2)
	assert.Len(t, (*saved)[0].Games, 3, "the first batch was on disk after three pages")
	assert.Len(t, (*saved)[len(*saved)-1].Games, 4, "the stop saves the rest")

	loaded := (*saved)[len(*saved)-1]
	st2 := readGameTags(context.Background(), planGameReads(games, loaded, time.Now(), 0), &loaded, env)
	assert.Equal(t, 6, st2.ok)
	assert.Len(t, loaded.Games, 10)
	for l, n := range seen {
		assert.Equal(t, 1, n-boolInt(l == "https://dev.itch.io/g4"), "%s was read once (the aborted one twice)", l)
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestTheStageYieldsToACrawl(t *testing.T) {
	var running atomic.Bool
	calls := 0
	env, saved := testEnv(func(context.Context, string) fetcher.GamePage {
		calls++
		if calls == 2 {
			running.Store(true)
		}
		return okPage("a")
	})
	env.yield = running.Load
	f := models.NewGameTagFile()
	st := readGameTags(context.Background(), planGameReads(linkedGames(20), f, time.Now(), 0), &f, env)
	assert.Equal(t, "a crawl started", st.stopped)
	assert.Equal(t, 2, calls)
	assert.Len(t, (*saved)[len(*saved)-1].Games, 2)
}

// publishedWithLinks seeds a published dataset of linked games and assets.
func publishedWithLinks(t *testing.T, games int) {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	gameTagsNotBefore.Store(0)
	t.Cleanup(func() { gameTagsNotBefore.Store(0) })
	seedPublished(t, assetEntries("a", 2), linkedGames(games))
	require.NoError(t, storage.PutTags([]models.Tag{{Slug: "pixel-art", Catalog: models.KindGames}}))
}

func fakePages(t *testing.T, f func(link string) fetcher.GamePage) *atomic.Int64 {
	t.Helper()
	orig := gamePageFetch
	t.Cleanup(func() { gamePageFetch = orig })
	var n atomic.Int64
	gamePageFetch = func(_ context.Context, link string) fetcher.GamePage {
		n.Add(1)
		return f(link)
	}
	return &n
}

func TestTheStageMergesRebuildsAndRecordsTheCount(t *testing.T) {
	publishedWithLinks(t, 6)
	n := fakePages(t, func(string) fetcher.GamePage { return okPage("pixel-art", "private-label") })

	st := runGameTagsStage(context.Background(), gameTagsOptions{pages: 4, rebuild: true, guard: true})

	assert.EqualValues(t, 4, n.Load(), "the budget bounds the pages")
	assert.Equal(t, 4, st.ok)
	_, games := publishedKinds(t)
	withTag := 0
	for _, g := range games {
		if len(g.Tags) > 0 && g.Tags[0] == "action" && containsStr(g.Tags, "pixel-art") {
			withTag++
			assert.NotContains(t, g.Tags, "private-label", "not in the vocabulary and shared by too few")
		}
	}
	assert.Equal(t, 4, withTag)
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 4, stats.GamesRead)
	assert.EqualValues(t, 2+6, indexedDocuments(t))
	assert.False(t, scrapeInProgress.Load(), "the crawl guard is released")
}

func containsStr(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestTheStageFinishesTheBacklogOverTwoRuns(t *testing.T) {
	publishedWithLinks(t, 6)
	n := fakePages(t, func(string) fetcher.GamePage { return okPage("pixel-art") })
	runGameTagsStage(context.Background(), gameTagsOptions{pages: 4, rebuild: true, guard: true})
	runGameTagsStage(context.Background(), gameTagsOptions{pages: 4, rebuild: true, guard: true})
	assert.EqualValues(t, 6, n.Load(), "no game is read twice")
	assert.Len(t, storage.GetGameTags().Games, 6)
}

func TestTheStageStepsAsideForACrawlAndLeavesTheIndexAlone(t *testing.T) {
	publishedWithLinks(t, 6)
	before, err := os.Stat(filepath.Join(storage.Dir(), storage.DataFileName))
	require.NoError(t, err)
	var calls atomic.Int64
	fakePages(t, func(string) fetcher.GamePage {
		if calls.Add(1) == 2 {
			scrapeInProgress.Store(true)
		}
		return okPage("pixel-art")
	})
	t.Cleanup(func() { scrapeInProgress.Store(false) })

	st := runGameTagsStage(context.Background(), gameTagsOptions{pages: 6, rebuild: true, guard: true})

	assert.Equal(t, "a crawl started", st.stopped)
	assert.Len(t, storage.GetGameTags().Games, 2, "what it read is kept")
	after, err := os.Stat(filepath.Join(storage.Dir(), storage.DataFileName))
	require.NoError(t, err)
	assert.Equal(t, before.ModTime(), after.ModTime(), "nothing was republished under the crawl")
}

func TestTheStageDoesNotHoldTheCrawlGuardWhileReading(t *testing.T) {
	publishedWithLinks(t, 3)
	var held atomic.Bool
	fakePages(t, func(string) fetcher.GamePage {
		if scrapeInProgress.Load() {
			held.Store(true)
		}
		return okPage("pixel-art")
	})
	runGameTagsStage(context.Background(), gameTagsOptions{pages: 3, rebuild: true, guard: true})
	assert.False(t, held.Load())
}

func TestACorruptReadingsFileNeverStopsAPublishOrTheStage(t *testing.T) {
	publishedWithLinks(t, 3)
	require.NoError(t, os.WriteFile(filepath.Join(storage.Dir(), storage.GameTagsFileName), []byte("}{"), 0o644))
	require.NoError(t, storage.PutAssets(linkedGames(3)), "a publish with a corrupt readings file")
	fakePages(t, func(string) fetcher.GamePage { return okPage("pixel-art") })

	st := runGameTagsStage(context.Background(), gameTagsOptions{pages: 3, rebuild: true, guard: true})

	assert.Equal(t, 3, st.ok)
	assert.Len(t, storage.GetGameTags().Games, 3)
}

func TestTheStageDropsReadingsOfGamesGoneFromTheIndexAfterThreePublishes(t *testing.T) {
	publishedWithLinks(t, 2)
	f := models.NewGameTagFile()
	f.Games["old"] = models.GameTagReading{Outcome: models.GameTagOK, At: time.Now().Unix()}
	f.Games["g0"] = models.GameTagReading{Outcome: models.GameTagOK, At: time.Now().Unix()}
	f.Games["g1"] = models.GameTagReading{Outcome: models.GameTagOK, At: time.Now().Unix()}
	require.NoError(t, storage.PutGameTags(f))
	fakePages(t, func(string) fetcher.GamePage { return okPage("x") })

	for i := 0; i < models.GameTagMaxMissing; i++ {
		runGameTagsStage(context.Background(), gameTagsOptions{rebuild: false})
		future := time.Now().Add(time.Duration(i+1) * time.Hour)
		require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.DataFileName), future, future))
	}
	got := storage.GetGameTags().Games
	assert.NotContains(t, got, "old")
	assert.Contains(t, got, "g0")
}

func TestTheStageSkipsWhenAnotherRunHoldsTheLock(t *testing.T) {
	publishedWithLinks(t, 3)
	unlock, ok, err := storage.LockGameTags()
	require.NoError(t, err)
	require.True(t, ok)
	defer unlock()
	n := fakePages(t, func(string) fetcher.GamePage { return okPage("x") })
	runGameTagsStage(context.Background(), gameTagsOptions{})
	assert.Zero(t, n.Load())
}

func TestTheStageIsOffAtZeroPages(t *testing.T) {
	publishedWithLinks(t, 3)
	n := fakePages(t, func(string) fetcher.GamePage { return okPage("x") })
	t.Setenv("GAME_TAGS_MAX_PAGES", "0")
	requestGameTags(loadCrawlConfig())
	assert.False(t, gameTagsDue.Load())
	assert.False(t, startGameTags(loadCrawlConfig(), 0))
	assert.Zero(t, n.Load())
}

func TestTheDefaultBudget(t *testing.T) {
	t.Setenv("GAME_TAGS_MAX_PAGES", "")
	assert.EqualValues(t, DefaultGameTagsMaxPages, loadCrawlConfig().gameTagsMaxPages)
}

func waitForStage(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return !gameTagsRunning.Load() && !gameTagsDue.Load() }, 15*time.Second, 5*time.Millisecond)
}

func TestAFinishedGamesPhaseStartsTheStageAfterTheGuardIsReleased(t *testing.T) {
	t.Setenv("GAME_TAGS_MAX_PAGES", "100")
	fakePhases(t, assetEntries("a", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: linkedGames(5), totalGames: 100, pages: 3}, nil
	})
	require.NoError(t, storage.PutTags([]models.Tag{{Slug: "pixel-art", Catalog: models.KindGames}}))
	n := fakePages(t, func(string) fetcher.GamePage { return okPage("pixel-art") })

	require.True(t, startScrape(nil))
	require.Eventually(t, func() bool { return n.Load() == 5 }, 15*time.Second, 5*time.Millisecond)
	waitForStage(t)
	waitForIdle(t)

	_, games := publishedKinds(t)
	for _, g := range games {
		assert.Contains(t, g.Tags, "pixel-art")
	}
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 5, stats.GamesRead)
}

func TestTheGamesPublishMergesStoredReadings(t *testing.T) {
	fakePhases(t, assetEntries("a", 1), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: linkedGames(3), totalGames: 100, pages: 3}, nil
	})
	require.NoError(t, storage.PutTags([]models.Tag{{Slug: "pixel-art", Catalog: models.KindGames}}))
	f := models.NewGameTagFile()
	f.Games["g1"] = models.GameTagReading{Slugs: "pixel-art", Outcome: models.GameTagOK}
	require.NoError(t, storage.PutGameTags(f))

	require.NoError(t, fetchAndStoreAssets())

	_, games := publishedKinds(t)
	require.Len(t, games, 3)
	assert.Contains(t, games[1].Tags, "pixel-art")
	assert.NotContains(t, games[0].Tags, "pixel-art")
}

// First launch over data that has never had a games phase.

func legacyPublished(t *testing.T) {
	t.Helper()
	seedPublished(t, assetEntries("a", 3), nil)
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().UTC(), Indexed: 3}))
}

func TestAStartupOverDataThatNeverHadGamesRunsTheGamesPhaseAlone(t *testing.T) {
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
	legacyPublished(t)

	recoverGamesPhase(loadCrawlConfig())
	waitForIdle(t)

	assert.False(t, assetsRan)
	assert.True(t, resumed.Load())
	a, g := publishedKinds(t)
	assert.Len(t, a, 3)
	assert.Len(t, g, 6)
	status, _, _ := latestGamesStatus()
	assert.Equal(t, models.GamesStatusFresh, status)
}

func TestTheLegacyGamesPhaseIsRestartedAtMostThreeTimes(t *testing.T) {
	var runs atomic.Int64
	fakePhases(t, nil, func(crawlConfig, bool) (gamesResult, error) {
		runs.Add(1)
		panic("the process dies here")
	})
	legacyPublished(t)
	for i := 0; i < 6; i++ {
		func() {
			defer func() { recover() }()
			storageMarkPendingLikeARestart(t)
			recoverGamesPhase(loadCrawlConfig())
			waitForIdle(t)
		}()
	}
	assert.LessOrEqual(t, runs.Load(), int64(maxGamesStartupAttempts))
}

// storageMarkPendingLikeARestart puts the record back to pending without
// clearing the attempts, as a process dying inside the phase leaves it.
func storageMarkPendingLikeARestart(t *testing.T) {
	t.Helper()
	require.NoError(t, storage.UpdateLatestHistory(func(r *models.CrawlRecord) {
		if r.GamesStatus == models.GamesStatusFailed && r.GamesAttempts < maxGamesStartupAttempts {
			r.GamesStatus = models.GamesStatusPending
		}
	}))
}

func TestAStartupWithGamesOffRunsNothingOverLegacyData(t *testing.T) {
	t.Setenv("GAMES_MAX_PAGES", "0")
	fakePhases(t, nil, func(crawlConfig, bool) (gamesResult, error) {
		t.Error("games are off")
		return gamesResult{}, nil
	})
	t.Setenv("GAMES_MAX_PAGES", "0")
	legacyPublished(t)
	recoverGamesPhase(loadCrawlConfig())
	assert.False(t, scrapeInProgress.Load())
	status, _, _ := latestGamesStatus()
	assert.Empty(t, status, "the record is left as it was")
}

func TestARecordWithAGamesStatusKeepsToday(t *testing.T) {
	for _, status := range []string{models.GamesStatusOff, models.GamesStatusFresh, models.GamesStatusKept, models.GamesStatusFailed} {
		fakePhases(t, nil, func(crawlConfig, bool) (gamesResult, error) {
			t.Errorf("status %q must not start the games phase", status)
			return gamesResult{}, nil
		})
		seedPublished(t, assetEntries("a", 3), nil)
		require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().UTC(), GamesStatus: status}))
		recoverGamesPhase(loadCrawlConfig())
		assert.False(t, scrapeInProgress.Load(), status)
	}
}

func TestADueCrawlWinsOverTheLegacyGamesPhase(t *testing.T) {
	quickScheduler(t)
	var gamesRuns, assetCrawls atomic.Int64
	fakePhases(t, assetEntries("a", 3), func(crawlConfig, bool) (gamesResult, error) {
		gamesRuns.Add(1)
		return gamesResult{games: gameEntries("n", 2), totalGames: 10, pages: 1}, nil
	})
	fakeAssets := crawlAssetsPhase
	crawlAssetsPhase = func(cfg crawlConfig) (crawlResult, error) {
		assetCrawls.Add(1)
		return fakeAssets(cfg)
	}
	legacyPublished(t)
	old := time.Now().Add(-48 * time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.DataFileName), old, old))
	require.NoError(t, storage.UpdateLatestHistory(func(r *models.CrawlRecord) { r.When = old }))

	stop := runScheduler(t, time.Hour)
	require.Eventually(t, func() bool { return assetCrawls.Load() == 1 && gamesRuns.Load() >= 1 }, 10*time.Second, 5*time.Millisecond)
	waitForIdle(t)
	stop()

	assert.EqualValues(t, 1, gamesRuns.Load(), "the games phase ran once, inside the crawl")
	assert.EqualValues(t, 1, assetCrawls.Load())
}

func TestTheSchedulerRunsTheLegacyGamesPhaseWithNoCrawlInterval(t *testing.T) {
	quickScheduler(t)
	var runs atomic.Int64
	fakePhases(t, nil, func(crawlConfig, bool) (gamesResult, error) {
		runs.Add(1)
		return gamesResult{games: gameEntries("n", 2), totalGames: 10, pages: 1}, nil
	})
	legacyPublished(t)
	stop := runScheduler(t, 0)
	defer stop()
	require.Eventually(t, func() bool { return runs.Load() == 1 }, 10*time.Second, 5*time.Millisecond)
}

func TestARestartWithABacklogStartsTheStageWithoutACrawl(t *testing.T) {
	quickScheduler(t)
	t.Setenv("GAME_TAGS_MAX_PAGES", "4")
	publishedWithLinks(t, 6)
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().UTC(), Indexed: 2, GamesStatus: models.GamesStatusFresh}))
	n := fakePages(t, func(string) fetcher.GamePage { return okPage("pixel-art") })
	fakeAssets := crawlAssetsPhase
	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) { t.Error("no crawl is due"); return fakeAssets(crawlConfig{}) }
	t.Cleanup(func() { crawlAssetsPhase = fakeAssets })

	stop := runScheduler(t, 7*24*time.Hour)
	require.Eventually(t, func() bool { return n.Load() == 4 }, 15*time.Second, 5*time.Millisecond)
	waitForStage(t)
	stop()

	assert.Len(t, storage.GetGameTags().Games, 4, "within its budget")

	t.Run("a second restart soon after waits", func(t *testing.T) {
		stop := runScheduler(t, 7*24*time.Hour)
		time.Sleep(300 * time.Millisecond)
		stop()
		waitForStage(t)
		assert.EqualValues(t, 4, n.Load())
	})
}

func TestARestartWithNothingToReadDoesNotRebuild(t *testing.T) {
	t.Setenv("GAME_TAGS_MAX_PAGES", "10")
	publishedWithLinks(t, 2)
	f := models.NewGameTagFile()
	for _, id := range []string{"g0", "g1"} {
		f.Games[id] = models.GameTagReading{Outcome: models.GameTagOK, At: time.Now().Unix()}
	}
	require.NoError(t, storage.PutGameTags(f))
	before, _ := os.Stat(filepath.Join(storage.Dir(), storage.DataFileName))
	n := fakePages(t, func(string) fetcher.GamePage { return okPage("x") })
	runGameTagsStage(context.Background(), gameTagsOptions{pages: 10, rebuild: true, guard: true})
	after, _ := os.Stat(filepath.Join(storage.Dir(), storage.DataFileName))
	assert.Zero(t, n.Load())
	assert.Equal(t, before.ModTime(), after.ModTime())
}

func TestPagesThatStoppedARunAreRecordedSoTheNextRunDoesNotPlanThemFirstAgain(t *testing.T) {
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage {
		return fetcher.GamePage{Outcome: fetcher.GamePageUnavailable}
	})
	env.now = time.Now
	games := linkedGames(30)
	f := models.NewGameTagFile()

	firstOf := func() []string {
		return planIDs(planGameReads(games, f, time.Now(), 0))[:gameTagsSustainedRefusals]
	}
	seen := map[string]bool{}
	for run := 0; run < 3; run++ {
		head := firstOf()
		for _, id := range head {
			assert.False(t, seen[id], "run %d plans %s first again", run, id)
			seen[id] = true
		}
		st := readGameTags(context.Background(), planGameReads(games, f, time.Now(), 0), &f, env)
		require.Contains(t, st.stopped, "in a row")
		for _, id := range head {
			assert.Equal(t, models.GameTagFailed, f.Games[id].Outcome)
		}
	}
	assert.False(t, f.Unpublished, "failed readings carry no tags, so they make no rebuild due")
}

func TestAnOldGameTagsFileLoadsAndPlansAsBefore(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	old := `{"v":1,"r":5,"d":4,"g":{"g0":{"t":10,"o":"failed","f":1},"g1":{"s":"a b","t":10,"o":"ok"}}}`
	require.NoError(t, os.WriteFile(filepath.Join(storage.Dir(), storage.GameTagsFileName), []byte(old), 0o644))

	f := storage.GetGameTags()

	assert.Equal(t, 1, f.Games["g0"].Fails)
	assert.Equal(t, "a b", f.Games["g1"].Slugs)
}
