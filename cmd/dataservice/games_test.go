package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gamesFn is the shape of crawlGamesPhase, so a test can stand in for the
// games phase.
type gamesFn func(cfg crawlConfig, resume bool) (gamesResult, error)

// fakePhases replaces both network phases for one test. The assets phase
// returns the given assets as a fully covered crawl; the games phase is gf. It
// restores the real ones, and the rates and index-publish seams, afterwards.
func fakePhases(t *testing.T, assets []models.Asset, gf gamesFn) {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	gameTagsNotBefore.Store(0)
	lastCrawlPublished.Store(0)

	origAssets, origGames, origRates, origPublish := crawlAssetsPhase, crawlGamesPhase, ratesSource, publishIndex
	t.Cleanup(func() {
		gameTagsNotBefore.Store(0)
		lastCrawlPublished.Store(0)
		crawlAssetsPhase, crawlGamesPhase, ratesSource, publishIndex = origAssets, origGames, origRates, origPublish
	})
	ratesSource = func() money.Rates { return money.Fallback() }

	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) {
		c := newTestCrawler(int64(len(assets)), crawlConfig{})
		c.runStart = time.Now()
		cp := append([]models.Asset(nil), assets...)
		return crawlResult{assets: cp, coverage: 1, totalAssets: int64(len(assets)), crawler: c}, nil
	}
	crawlGamesPhase = func(cfg crawlConfig, resume bool) (gamesResult, error) {
		if gf == nil {
			return gamesResult{}, errors.New("no games phase in this test")
		}
		return gf(cfg, resume)
	}
}

func gameEntries(prefix string, n int) []models.Asset {
	out := make([]models.Asset, n)
	for i := range out {
		out[i] = models.Asset{GameId: fmt.Sprintf("%s%d", prefix, i), Title: "Game " + prefix, Kind: models.KindGames, Genre: "Action", InvPopularity: int64(300 + i)}
	}
	return out
}

func assetEntries(prefix string, n int) []models.Asset {
	out := make([]models.Asset, n)
	for i := range out {
		out[i] = models.Asset{GameId: fmt.Sprintf("%s%d", prefix, i), Title: "Pack " + prefix, InvPopularity: int64(1 + i)}
	}
	return out
}

// seedPublished writes a previous dataset - assets and games - to the data
// directory the way a past crawl would have.
func seedPublished(t *testing.T, assets, games []models.Asset) {
	t.Helper()
	require.NoError(t, storage.PutAssets(append(append([]models.Asset(nil), assets...), games...)))
}

// splitByKind separates a list into its assets and its games. An entry with no
// Kind is an asset: everything published before games were indexed came from the
// asset catalog.
func splitByKind(all []models.Asset) (assets, games []models.Asset) {
	for _, a := range all {
		if a.KindOrAsset() == models.KindGames {
			games = append(games, a)
		} else {
			assets = append(assets, a)
		}
	}
	return assets, games
}

func publishedKinds(t *testing.T) (assets, games []models.Asset) {
	t.Helper()
	all, err := storage.GetAssets()
	require.NoError(t, err)
	return splitByKind(all)
}

func ids(as []models.Asset) []string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = a.GameId
	}
	return out
}

// Decision: assets publish first, carrying the previous games over.

func TestAssetsPublishBeforeTheGamesPhaseStarts(t *testing.T) {
	var sawAssets, sawGames []string
	var sawStats models.Stats
	fakePhases(t, assetEntries("new", 3), func(crawlConfig, bool) (gamesResult, error) {
		a, g := publishedKinds(t)
		sawAssets, sawGames = ids(a), ids(g)
		sawStats, _ = storage.GetStats()
		return gamesResult{}, errors.New("stop here")
	})
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 4))

	require.NoError(t, fetchAndStoreAssets())

	assert.Equal(t, []string{"new0", "new1", "new2"}, sawAssets, "the fresh assets are live before the games phase begins")
	assert.Equal(t, []string{"g0", "g1", "g2", "g3"}, sawGames, "the previous games ride along in that publish")
	assert.EqualValues(t, 3, sawStats.Indexed)
	assert.EqualValues(t, 4, sawStats.GamesIndexed, "the stats describe what the publish actually holds")
}

func TestTheAssetsPublishIndexesTheCarriedOverGames(t *testing.T) {
	fakePhases(t, assetEntries("new", 3), nil)
	seedPublished(t, nil, gameEntries("g", 4))

	require.NoError(t, fetchAndStoreAssets())

	idx, err := bleve.Open(storage.IndexPath())
	require.NoError(t, err)
	defer idx.Close()
	count, err := idx.DocCount()
	require.NoError(t, err)
	assert.EqualValues(t, 7, count, "3 assets and 4 carried-over games are searchable straight away")
}

func TestTheGamesPublishWritesTheIndexBeforeAssetsJSON(t *testing.T) {
	// The same order as publishCrawl, for the same reason (ADR 0005): the
	// webserver reloads on assets.json, so the index must already match it.
	// Both publishes are watched, and by id: assets.json holding six games at
	// the second one would not tell the previous games from the fresh ones.
	var sawGamesInAssetsJSON [][]string
	fakePhases(t, assetEntries("new", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 6), totalGames: 1000, pages: 7}, nil
	})
	publishIndex = func() error {
		_, g := publishedKinds(t)
		sawGamesInAssetsJSON = append(sawGamesInAssetsJSON, ids(g))
		return storage.PublishIndex()
	}
	seedPublished(t, assetEntries("new", 2), gameEntries("g", 6))

	require.NoError(t, fetchAndStoreAssets())

	previous := []string{"g0", "g1", "g2", "g3", "g4", "g5"}
	assert.Equal(t, [][]string{previous, previous}, sawGamesInAssetsJSON,
		"while either index is published assets.json still holds the previous games")
	_, g := publishedKinds(t)
	assert.Equal(t, []string{"n0", "n1", "n2", "n3", "n4", "n5"}, ids(g))
}

// Decision: the games phase is bounded and can be switched off.

func TestGamesMaxPagesDefaultsToFiveThousand(t *testing.T) {
	assert.EqualValues(t, 5000, loadCrawlConfig().gamesMaxPages)
}

func TestGamesMaxPagesZeroTurnsTheGamesPhaseOff(t *testing.T) {
	t.Setenv("GAMES_MAX_PAGES", "0")
	cfg := loadCrawlConfig()
	assert.EqualValues(t, 0, cfg.gamesMaxPages)
	assert.False(t, gamesEnabled(cfg))
	assert.EqualValues(t, 0, gamesPageBudget(cfg))
}

func TestGamesMaxPagesIgnoresJunk(t *testing.T) {
	for _, v := range []string{"-5", "many"} {
		t.Setenv("GAMES_MAX_PAGES", v)
		assert.EqualValues(t, 5000, loadCrawlConfig().gamesMaxPages, "GAMES_MAX_PAGES=%q", v)
	}
}

func TestScrapeMaxPagesCanOnlyLowerTheGamesBudget(t *testing.T) {
	assert.EqualValues(t, 5000, gamesPageBudget(crawlConfig{gamesMaxPages: 5000}))
	assert.EqualValues(t, 30, gamesPageBudget(crawlConfig{gamesMaxPages: 5000, maxPages: 30}), "the smoke-test cap lowers it")
	assert.EqualValues(t, 5000, gamesPageBudget(crawlConfig{gamesMaxPages: 5000, maxPages: 9000}), "and never raises it")
	assert.EqualValues(t, 0, gamesPageBudget(crawlConfig{gamesMaxPages: 0, maxPages: 30}), "it cannot switch games on")
}

func TestTheGamesBudgetBoundsTheGamesCrawler(t *testing.T) {
	c := newCrawler(crawlConfig{}, fetcher.CatalogGames, 36, 1_900_000, 5000, 100)
	c.pagesFetched.Store(4999)
	assert.False(t, c.budgetSpent())
	c.pagesFetched.Store(5000)
	assert.True(t, c.budgetSpent(), "the games phase stops at its own budget, whatever coverage says")

	assets := newCrawler(crawlConfig{maxPages: 40}, fetcher.CatalogAssets, 36, 100_000, 40, 100)
	assets.pagesFetched.Store(100)
	assert.True(t, assets.budgetSpent(), "SCRAPE_MAX_PAGES still bounds the assets phase")
	unbounded := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, 100_000, 0, 100)
	unbounded.pagesFetched.Store(1_000_000)
	assert.False(t, unbounded.budgetSpent())
}

func TestGamesOffPublishesNoGamesAndNeverRunsThePhase(t *testing.T) {
	t.Setenv("GAMES_MAX_PAGES", "0")
	ran := false
	fakePhases(t, assetEntries("new", 3), func(crawlConfig, bool) (gamesResult, error) {
		ran = true
		return gamesResult{games: gameEntries("n", 5)}, nil
	})
	t.Setenv("GAMES_MAX_PAGES", "0")
	seedPublished(t, assetEntries("old", 1), gameEntries("g", 4))

	require.NoError(t, fetchAndStoreAssets())

	assert.False(t, ran)
	a, g := publishedKinds(t)
	assert.Len(t, a, 3)
	assert.Empty(t, g, "with games off the publish holds no games, even ones carried from before")
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.Zero(t, stats.GamesIndexed)
	hist, _ := storage.GetHistory()
	require.Len(t, hist, 1)
	assert.Equal(t, models.GamesStatusOff, hist[0].GamesStatus)
}

// Decision: a bad games phase never costs the site its games or its assets.

func TestAGamesFailureLeavesTheAssetsPublishStanding(t *testing.T) {
	fakePhases(t, assetEntries("new", 3), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{}, errors.New("itch.io refused: 429")
	})
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 4))

	require.NoError(t, fetchAndStoreAssets(), "a games failure must not fail the crawl, or the scheduler would back off and retry it")

	a, g := publishedKinds(t)
	assert.Equal(t, []string{"new0", "new1", "new2"}, ids(a), "the assets are live and fresh")
	assert.Len(t, g, 4, "and the previous games are still there")
	hist, err := storage.GetHistory()
	require.NoError(t, err)
	require.Len(t, hist, 1)
	assert.Equal(t, models.GamesStatusFailed, hist[0].GamesStatus)
	assert.EqualValues(t, 4, hist[0].GamesIndexed)
}

func TestAGamesPanicIsContained(t *testing.T) {
	fakePhases(t, assetEntries("new", 2), func(crawlConfig, bool) (gamesResult, error) {
		var m map[string]int
		m["boom"] = 1
		return gamesResult{}, nil
	})
	seedPublished(t, nil, gameEntries("g", 2))

	require.NotPanics(t, func() { require.NoError(t, fetchAndStoreAssets()) })

	a, g := publishedKinds(t)
	assert.Len(t, a, 2)
	assert.Len(t, g, 2)
}

func TestAGamesFailureDropsAnInterruptedCheckpointSoItCannotLoop(t *testing.T) {
	fakePhases(t, assetEntries("new", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{}, errors.New("empty pages")
	})
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseGames, Assets: gameEntries("g", 2)}))
	seedPublished(t, assetEntries("old", 1), nil)

	require.NoError(t, resumeGamesPhase())

	_, _, err := storage.GetCheckpoint()
	assert.Error(t, err, "a failed resume deletes its checkpoint, so a failure that repeats cannot rerun on every restart")
}

func TestKeepPreviousGamesBoundary(t *testing.T) {
	tests := []struct {
		previous, fresh int
		keep            bool
	}{
		{10, 4, true},
		{10, 5, false},
		{10, 0, true},
		{0, 0, true},
		{0, 3, false},
		{11, 5, true},
		{11, 6, false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.keep, keepPreviousGames(tt.previous, tt.fresh, 0), "previous %d, fresh %d", tt.previous, tt.fresh)
	}
}

func TestAThinGamesPhaseKeepsThePreviousGames(t *testing.T) {
	fakePhases(t, assetEntries("new", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 4), totalGames: 900, pages: 3}, nil
	})
	seedPublished(t, nil, gameEntries("g", 10))

	require.NoError(t, fetchAndStoreAssets())

	_, g := publishedKinds(t)
	assert.Len(t, g, 10)
	assert.Equal(t, "g0", g[0].GameId, "4 fresh games against 10 previous is under half: the previous 10 stay")
	hist, _ := storage.GetHistory()
	assert.Equal(t, models.GamesStatusKept, hist[0].GamesStatus)
}

func TestAGamesPhaseAtHalfReplacesThePreviousGames(t *testing.T) {
	fakePhases(t, assetEntries("new", 2), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 5), totalGames: 900, pages: 3}, nil
	})
	seedPublished(t, nil, gameEntries("g", 10))

	require.NoError(t, fetchAndStoreAssets())

	_, g := publishedKinds(t)
	require.Len(t, g, 5)
	assert.Equal(t, "n0", g[0].GameId)
	hist, _ := storage.GetHistory()
	assert.Equal(t, models.GamesStatusFresh, hist[0].GamesStatus)
}

// Decision: coverage is per catalog.

func TestCoverageIsRecordedPerCatalog(t *testing.T) {
	assets := assetEntries("new", 3)
	assets[0].Price = "$5"
	fakePhases(t, assets, func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 8), totalGames: 1_900_000, pages: 11}, nil
	})
	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) {
		c := newTestCrawler(100, crawlConfig{})
		c.runStart = time.Now()
		return crawlResult{assets: assets, coverage: 1, totalAssets: 108_000, crawler: c}, nil
	}

	require.NoError(t, fetchAndStoreAssets())

	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 3, stats.Indexed, "Indexed counts assets only")
	assert.EqualValues(t, 108_000, stats.Catalog, "Catalog is the asset catalog, not asset plus games")
	assert.EqualValues(t, 8, stats.GamesIndexed)
	assert.EqualValues(t, 1_900_000, stats.GamesCatalog)

	hist, err := storage.GetHistory()
	require.NoError(t, err)
	require.Len(t, hist, 1, "the games phase amends the crawl's record rather than adding a second")
	h := hist[0]
	assert.EqualValues(t, 3, h.Indexed)
	assert.EqualValues(t, 108_000, h.Catalog)
	assert.EqualValues(t, 2, h.FreeAssets, "free counts assets only")
	assert.EqualValues(t, 8, h.GamesIndexed)
	assert.EqualValues(t, 1_900_000, h.GamesCatalog)
	assert.EqualValues(t, 11, h.GamesPages)
	assert.Equal(t, models.GamesStatusFresh, h.GamesStatus)
}

func TestNewAndRemovedCountsIgnoreGames(t *testing.T) {
	fakePhases(t, assetEntries("a", 3), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 5)}, nil
	})
	seedPublished(t, assetEntries("a", 2), gameEntries("g", 5))

	require.NoError(t, fetchAndStoreAssets())

	hist, _ := storage.GetHistory()
	require.Len(t, hist, 1)
	assert.EqualValues(t, 1, hist[0].NewAssets, "only a2 is new; the games are not counted")
	assert.EqualValues(t, 0, hist[0].RemovedAssets, "and the games leaving the sample are not removals")
}

// Decision: new stays assets-only.

func TestGamesNeverCarryAFirstSeen(t *testing.T) {
	fakePhases(t, assetEntries("new", 2), func(crawlConfig, bool) (gamesResult, error) {
		games := gameEntries("n", 5)
		games[0].FirstSeen = time.Unix(5000, 0)
		return gamesResult{games: games}, nil
	})
	stamped := gameEntries("g", 4)
	for i := range stamped {
		stamped[i].FirstSeen = time.Unix(1000, 0)
	}
	seedPublished(t, nil, stamped)

	require.NoError(t, fetchAndStoreAssets())

	a, g := publishedKinds(t)
	require.Len(t, g, 5)
	for _, game := range g {
		assert.True(t, game.FirstSeen.IsZero(), "%s must stay out of /new and the feed", game.GameId)
	}
	for _, asset := range a {
		assert.False(t, asset.FirstSeen.IsZero(), "assets are still stamped")
	}
	known, err := storage.GetFirstSeen()
	require.NoError(t, err)
	assert.Len(t, known, 2, "firstseen.json holds the two assets and no game")
}

func TestTheCarryOverClearsFirstSeenOnGamesAnEarlierBuildStamped(t *testing.T) {
	fakePhases(t, assetEntries("new", 1), nil)
	stamped := gameEntries("g", 3)
	for i := range stamped {
		stamped[i].FirstSeen = time.Unix(1000, 0)
	}
	seedPublished(t, nil, stamped)

	require.NoError(t, fetchAndStoreAssets())

	_, g := publishedKinds(t)
	require.Len(t, g, 3)
	for _, game := range g {
		assert.True(t, game.FirstSeen.IsZero())
	}
}

func TestStampFirstSeenLeavesGamesOutOfTheMap(t *testing.T) {
	previous := []models.Asset{
		{GameId: "a1", FirstSeen: time.Unix(1000, 0)},
		{GameId: "g1", Kind: models.KindGames, FirstSeen: time.Unix(1000, 0)},
	}
	known := storage.FirstSeenMap{"g1": {FirstSeen: time.Unix(1000, 0)}, "g2": {FirstSeen: time.Unix(1000, 0)}}
	current := []models.Asset{
		{GameId: "a1"},
		{GameId: "g2", Kind: models.KindGames, FirstSeen: time.Unix(7, 0)},
		{GameId: "g3", Kind: models.KindGames},
		{GameId: "a2"},
	}

	m := stampFirstSeen(known, previous, current, time.Unix(9000, 0))

	assert.Contains(t, m, "a1")
	assert.Contains(t, m, "a2")
	for _, g := range []string{"g1", "g2", "g3"} {
		assert.NotContains(t, m, g, "a game must not get, or keep, a record")
	}
	assert.True(t, current[1].FirstSeen.IsZero())
	assert.True(t, current[2].FirstSeen.IsZero())
	assert.Equal(t, time.Unix(9000, 0), current[3].FirstSeen)
}

// Decision: crash safety.

func TestARestartInTheGamesPhaseDoesNotRecrawlTheAssets(t *testing.T) {
	assetsRan := false
	var resumed bool
	fakePhases(t, nil, func(cfg crawlConfig, resume bool) (gamesResult, error) {
		resumed = resume
		return gamesResult{games: gameEntries("n", 6), totalGames: 1000, pages: 9}, nil
	})
	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) {
		assetsRan = true
		return crawlResult{}, errors.New("must not run")
	}
	seedPublished(t, assetEntries("a", 3), gameEntries("g", 6))
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseGames, Assets: gameEntries("n", 2), DoneSlices: []string{"games/root"}}))

	require.NoError(t, resumeGamesPhase())

	assert.False(t, assetsRan)
	assert.True(t, resumed, "the games phase is told to pick the checkpoint up")
	a, g := publishedKinds(t)
	assert.Equal(t, []string{"a0", "a1", "a2"}, ids(a), "the published assets are untouched")
	assert.Len(t, g, 6)
	assert.Equal(t, "n0", g[0].GameId, "and the resumed games are published")
	_, _, err := storage.GetCheckpoint()
	assert.Error(t, err, "the checkpoint is gone once the phase has published")
}

func TestARestartInTheGamesPhaseDoesNotBlockTheNextScheduledCrawl(t *testing.T) {
	// The publish that preceded the interrupted games phase is fresh, so no
	// crawl is due now. The games checkpoint must still neither stall the
	// schedule nor leave the crawl guard held: the scheduler resumes the games
	// from it, and once the data has aged past the interval the next crawl
	// starts. Without the checkpoint nothing resumes, which is what the first
	// wait below depends on.
	quickScheduler(t)
	var resumes, assetCrawls atomic.Int64
	fakePhases(t, assetEntries("a", 1), func(cfg crawlConfig, resume bool) (gamesResult, error) {
		if resume {
			resumes.Add(1)
		}
		return gamesResult{games: gameEntries("n", 2)}, nil
	})
	fakeAssets := crawlAssetsPhase
	crawlAssetsPhase = func(cfg crawlConfig) (crawlResult, error) {
		assetCrawls.Add(1)
		return fakeAssets(cfg)
	}
	seedPublished(t, assetEntries("a", 1), gameEntries("g", 2))
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseGames, Assets: gameEntries("n", 2)}))

	stop := runScheduler(t, time.Hour)
	defer stop()
	require.Eventually(t, func() bool { return resumes.Load() == 1 }, 10*time.Second, 5*time.Millisecond)
	waitForIdle(t)
	require.Zero(t, assetCrawls.Load())

	aged := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(storage.Dir()+"/"+storage.DataFileName, aged, aged))

	require.Eventually(t, func() bool { return assetCrawls.Load() >= 1 }, 10*time.Second, 5*time.Millisecond, "the next scheduled crawl never started")
}

func TestGamesResumeDue(t *testing.T) {
	games := storage.Checkpoint{Phase: storage.PhaseGames, Assets: gameEntries("g", 1)}
	assets := storage.Checkpoint{Assets: assetEntries("a", 1)}
	day := 24 * time.Hour

	assert.True(t, gamesResumeDue(games, time.Hour, day))
	assert.True(t, gamesResumeDue(games, day, day), "exactly at the limit still counts")
	assert.False(t, gamesResumeDue(games, day+time.Minute, day), "an old games checkpoint is dropped")
	assert.False(t, gamesResumeDue(assets, time.Hour, day), "an assets checkpoint is not this resume's business")
	assert.False(t, gamesResumeDue(storage.Checkpoint{Phase: storage.PhaseGames}, time.Hour, day), "nothing collected, nothing to resume")
}

func TestRecoverGamesPhaseStartsOnlyAFreshGamesCheckpoint(t *testing.T) {
	started := make(chan bool, 1)
	fakePhases(t, assetEntries("a", 1), func(cfg crawlConfig, resume bool) (gamesResult, error) {
		started <- resume
		return gamesResult{games: gameEntries("n", 2)}, nil
	})
	seedPublished(t, assetEntries("a", 1), gameEntries("g", 2))
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseGames, Assets: gameEntries("n", 2)}))

	recoverGamesPhase(loadCrawlConfig())

	select {
	case resume := <-started:
		assert.True(t, resume)
	case <-time.After(10 * time.Second):
		t.Fatal("the games resume never started")
	}
	require.Eventually(t, func() bool { return !scrapeInProgress.Load() }, 10*time.Second, 10*time.Millisecond)
}

func TestRecoverGamesPhaseDropsAStaleOrDisabledCheckpoint(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T){
		"stale": func(t *testing.T) {
			old := time.Now().Add(-48 * time.Hour)
			require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.CheckpointFileName), old, old))
		},
		"games off": func(t *testing.T) { t.Setenv("GAMES_MAX_PAGES", "0") },
	} {
		t.Run(name, func(t *testing.T) {
			fakePhases(t, nil, func(crawlConfig, bool) (gamesResult, error) {
				t.Error("the games phase must not start")
				return gamesResult{}, nil
			})
			seedPublished(t, assetEntries("a", 1), nil)
			require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseGames, Assets: gameEntries("g", 1)}))
			setup(t)

			recoverGamesPhase(loadCrawlConfig())

			_, _, err := storage.GetCheckpoint()
			assert.Error(t, err, "the checkpoint is deleted rather than left to linger")
			assert.False(t, scrapeInProgress.Load())
		})
	}
}

func TestAnAssetsCheckpointIsNotAGamesResume(t *testing.T) {
	fakePhases(t, nil, func(crawlConfig, bool) (gamesResult, error) {
		t.Error("an assets checkpoint must not start a games phase")
		return gamesResult{}, nil
	})
	seedPublished(t, assetEntries("a", 1), nil)
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Assets: assetEntries("a", 3)}))

	recoverGamesPhase(loadCrawlConfig())

	_, _, err := storage.GetCheckpoint()
	assert.NoError(t, err, "and it is left for the next assets crawl")
}

func TestACheckpointFromTheOlderBuildStillResumesAsAssets(t *testing.T) {
	// Version 3 predates Kind and Phase altogether.
	t.Setenv("DATA_DIR", t.TempDir())
	raw := `{"Version":3,"Assets":[{"GameId":"1","Title":"Old pack","Price":"$5"}],"DoneSlices":["root","tag-fonts"],"MaxRootRank":200,"TotalAssets":100,"Recency":{"1":4}}`
	require.NoError(t, os.WriteFile(filepath.Join(storage.Dir(), storage.CheckpointFileName), []byte(raw), 0o644))
	c := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, 100, 0, 10)

	c.resume(time.Hour)

	assert.True(t, c.resumed)
	require.Len(t, c.assets, 1)
	assert.Equal(t, "Old pack", c.assets[0].Title)
	assert.Contains(t, c.doneSlices, "tag-fonts")
	assert.EqualValues(t, 4, c.recency["1"])
}

func TestAnAssetsCrawlResumesWhenTheCatalogMovedALittle(t *testing.T) {
	for _, tc := range []struct {
		name      string
		then, now int64
		resumed   bool
	}{
		{"a day of new assets", 176_000, 177_500, true},
		{"a few removed", 176_000, 175_900, true},
		{"2 percent more", 100_000, 102_000, true},
		{"over 2 percent more", 100_000, 102_001, false},
		{"over 2 percent fewer", 100_000, 97_999, false},
		{"size not recorded", 0, 176_000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DATA_DIR", t.TempDir())
			require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{
				Assets: assetEntries("a", 2), DoneSlices: []string{"root"}, TotalAssets: tc.then,
			}))
			c := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, tc.now, 0, 10)

			c.resume(time.Hour)

			assert.Equal(t, tc.resumed, c.resumed)
		})
	}
}

func TestAnAssetsCrawlDropsTheGamesAnOlderBuildCheckpointed(t *testing.T) {
	// The build before the phased crawl walked both catalogs in one run, so its
	// checkpoint holds games and "games/..." slice labels. An assets run keeps
	// the assets and the asset slices and leaves the rest to the games phase.
	t.Setenv("DATA_DIR", t.TempDir())
	mixed := append(assetEntries("a", 2), gameEntries("g", 3)...)
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{
		Assets: mixed, DoneSlices: []string{"root", "games/root", "tag-fonts", "games/tag-fonts"}, TotalAssets: 100,
	}))
	c := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, 100, 0, 10)

	c.resume(time.Hour)

	assert.Len(t, c.assets, 2, "the checkpointed games are not assets")
	assert.EqualValues(t, 0, c.collected[models.KindGames])
	assert.Contains(t, c.doneSlices, "tag-fonts")
	assert.NotContains(t, c.doneSlices, "games/root", "a games slice is not done for the assets crawl")
}

func TestAnAssetsCrawlIgnoresAGamesCheckpoint(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	// TotalAssets matches the crawler's, so only the phase can rule it out.
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseGames, TotalAssets: 100, Assets: gameEntries("g", 3), DoneSlices: []string{"games/root"}}))
	c := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, 100, 0, 10)

	c.resume(time.Hour)

	assert.False(t, c.resumed)
	assert.Empty(t, c.assets)
}

func TestAGamesCrawlResumesItsCheckpointWithoutComparingCatalogSizes(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{
		Phase: storage.PhaseGames, CatalogTotal: 1_850_000, TotalAssets: 0,
		Assets: gameEntries("g", 3), DoneSlices: []string{"games/root", "root"}, MaxRootRank: 200,
	}))
	// The catalog has grown since the checkpoint was written; that must not
	// void a games checkpoint.
	c := newCrawler(crawlConfig{}, fetcher.CatalogGames, 36, 1_900_000, 5000, 10)

	c.resume(time.Hour)

	assert.True(t, c.resumed)
	assert.Len(t, c.assets, 3)
	assert.EqualValues(t, 3, c.collected[models.KindGames])
	assert.Contains(t, c.doneSlices, "games/root")
	assert.NotContains(t, c.doneSlices, "root", "an asset slice label is not done for the games crawl")
	assert.EqualValues(t, 200, c.maxRootRank)
}

func TestAGamesCrawlCheckpointsItsPhaseAndCatalogSize(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	c := newCrawler(crawlConfig{}, fetcher.CatalogGames, 36, 1_900_000, 5000, 10)
	c.record(gameEntries("g", 2), nil, 0)

	c.checkpoint(true)

	cp, _, err := storage.GetCheckpoint()
	require.NoError(t, err)
	assert.Equal(t, storage.PhaseGames, cp.PhaseOrAssets())
	assert.EqualValues(t, 1_900_000, cp.CatalogTotal)
	assert.Len(t, cp.Assets, 2)

	assetsCrawler := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, 100, 0, 10)
	assetsCrawler.checkpoint(true)
	cp, _, err = storage.GetCheckpoint()
	require.NoError(t, err)
	assert.Equal(t, storage.PhaseAssets, cp.PhaseOrAssets())
}

// Review focus: the tag cache, the ETA, memory, ranks, selfheal.

func fakeDiscovery(t *testing.T) *[]fetcher.Catalog {
	t.Helper()
	var calls []fetcher.Catalog
	orig := discoverTags
	t.Cleanup(func() { discoverTags = orig })
	discoverTags = func(_ context.Context, c fetcher.Catalog, _ []string, _, _ int) (fetcher.TagDiscovery, error) {
		calls = append(calls, c)
		return fetcher.TagDiscovery{Tags: []models.Tag{{Slug: "x-" + c.Kind(), Count: 10, Catalog: c.Kind()}}, Requests: 1}, nil
	}
	return &calls
}

func TestRewritingOneCatalogsTagsDoesNotMakeTheOthersLookFresh(t *testing.T) {
	// One file holds both vocabularies, so its modification time moves with
	// every write. A week-old asset vocabulary must still read as a week old
	// after the games vocabulary is rediscovered into the same file.
	t.Setenv("DATA_DIR", t.TempDir())
	calls := fakeDiscovery(t)
	require.NoError(t, storage.PutTags([]models.Tag{{Slug: "pixel-art", Count: 36000}, {Slug: "fonts", Count: 400}}))
	old := time.Now().Add(-10 * 24 * time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.TagsFileName), old, old))
	cfg := crawlConfig{tagCacheMaxAge: 7 * 24 * time.Hour}

	_, err := loadOrDiscoverTags(cfg, fetcher.CatalogGames)
	require.NoError(t, err)
	require.Equal(t, []fetcher.Catalog{fetcher.CatalogGames}, *calls)

	_, err = loadOrDiscoverTags(cfg, fetcher.CatalogAssets)
	require.NoError(t, err)
	assert.Equal(t, []fetcher.Catalog{fetcher.CatalogGames, fetcher.CatalogAssets}, *calls,
		"the asset tags are still ten days old, so they are rediscovered even though the file was just written")
}

func TestAFreshCatalogsTagsAreReusedWhileTheOtherIsStale(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	calls := fakeDiscovery(t)
	cfg := crawlConfig{tagCacheMaxAge: 7 * 24 * time.Hour}
	now := time.Now().UTC()
	stale := now.Add(-10 * 24 * time.Hour)
	require.NoError(t, storage.PutTags([]models.Tag{
		{Slug: "pixel-art", Count: 1, Catalog: models.KindAssets, Updated: stale},
		{Slug: "action", Count: 2, Catalog: models.KindGames, Updated: now},
	}))

	games, err := loadOrDiscoverTags(cfg, fetcher.CatalogGames)
	require.NoError(t, err)
	assert.Equal(t, "action", games[0].Slug)
	assert.Empty(t, *calls, "fresh games tags come from the cache")

	_, err = loadOrDiscoverTags(cfg, fetcher.CatalogAssets)
	require.NoError(t, err)
	assert.Equal(t, []fetcher.Catalog{fetcher.CatalogAssets}, *calls, "stale asset tags are rediscovered")
}

func TestTagsMeasuredAtUsesTheOldestEntryAndFallsBackToTheFileTime(t *testing.T) {
	file := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	older := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

	assert.Equal(t, file, tagsMeasuredAt([]models.Tag{{Slug: "a"}}, file), "no stamp: the file time stands in")
	assert.Equal(t, older, tagsMeasuredAt([]models.Tag{{Slug: "a", Updated: file}, {Slug: "b", Updated: older}}, file), "a half-refreshed set reads as stale")
}

func TestTheETAOfTheGamesPhaseIsBoundedByItsPageBudget(t *testing.T) {
	// The games plan is hundreds of slices of up to 200 pages: read as a
	// plain sum it promises hundreds of hours for a phase that stops at 5,000
	// pages.
	c := newCrawler(crawlConfig{}, fetcher.CatalogGames, 36, 1_900_000, 5000, 400)
	c.plannedPages = 80_000
	c.pagesFetched.Store(1000)
	c.runStart = time.Now().Add(-1000 * time.Second) // 1 page per second

	assert.EqualValues(t, 5000, c.expectedPages())
	assert.Equal(t, "roughly an hour left", c.etaLabel(), "4,000 pages left at one a second is about 67 minutes")

	unbounded := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, 100_000, 0, 400)
	unbounded.plannedPages = 80_000
	assert.EqualValues(t, 80_000, unbounded.expectedPages(), "a phase with no budget keeps the plan's own figure")
}

func TestPhaseCrawlersAreSizedFromWhatThePhaseCanCollect(t *testing.T) {
	assert.EqualValues(t, 180_000, expectedEntries(1_900_000, 5000, 36), "5,000 pages of 36 bound the games phase, not the 1.9M catalog")
	assert.EqualValues(t, 100_000, expectedEntries(100_000, 0, 36), "an unbounded phase is sized by its catalog")
	assert.EqualValues(t, 1000, expectedEntries(1000, 5000, 36), "a catalog smaller than the budget's reach wins")
	assert.EqualValues(t, 180_000, expectedEntries(0, 5000, 36), "an unsized catalog falls back to the budget")
	assert.EqualValues(t, 0, expectedEntries(0, 0, 36))
}

func TestGamesRankBehindTheAssetRootAndKeepTheirOwnRootOrder(t *testing.T) {
	c := newCrawler(crawlConfig{}, fetcher.CatalogGames, 36, 1_900_000, 5000, 10)
	gameRoot := fetcher.Slice{Catalog: fetcher.CatalogGames}
	gameTag := fetcher.Slice{Catalog: fetcher.CatalogGames, Tags: []string{"horror"}}

	assert.EqualValues(t, fetcher.MaxPagesPerView+1, c.rankFor(gameRoot, 1), "the first games page ranks behind the asset root's last page")

	c.maxRootRank = 200
	assert.Greater(t, c.rankFor(gameTag, 1), c.rankFor(gameRoot, 200), "slice-only games rank behind the games root, as slice-only assets do")
	assert.Greater(t, c.rankFor(gameRoot, 1), int64(fetcher.MaxPagesPerView), "no game outranks an asset-root page")
}

func TestSelfHealRebuildKeepsThePublishedGames(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	all := append(assetEntries("a", 3), gameEntries("g", 4)...)
	require.NoError(t, storage.PutAssets(all))
	require.NoError(t, storage.PutRates(money.Fallback()))

	require.NoError(t, selfHealIndexFormat())

	idx, err := bleve.Open(storage.IndexPath())
	require.NoError(t, err)
	defer idx.Close()
	tq := bleve.NewTermQuery(models.KindGames)
	tq.SetField("Kind")
	res, err := idx.Search(bleve.NewSearchRequest(tq))
	require.NoError(t, err)
	assert.EqualValues(t, 4, res.Total, "a rebuilt index still holds every game the site was serving")
}

func TestSplitByKindReadsAnEmptyKindAsAnAsset(t *testing.T) {
	a, g := splitByKind([]models.Asset{{GameId: "1"}, {GameId: "2", Kind: models.KindAssets}, {GameId: "3", Kind: models.KindGames}})
	assert.Equal(t, []string{"1", "2"}, ids(a))
	assert.Equal(t, []string{"3"}, ids(g))
}
