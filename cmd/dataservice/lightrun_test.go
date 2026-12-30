package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/spool"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lightWorld is a made-up site for a light run: what the light assets phase finds,
// what the games phase finds, what a page check answers.
type lightWorld struct {
	sighted      []models.Asset
	newGen       bool
	lightCalls   atomic.Int32
	partsSeen    []int
	marksSeen    []uint64
	gamesResumes []bool
	listing      func(link string) (fetcher.Listing, fetcher.ListingOutcome)
}

// fakeLight replaces the network steps of a light run. The light assets phase
// returns w.sighted as a full run; the games phase is gf (an error with none).
func fakeLight(t *testing.T, sighted []models.Asset, gf gamesFn) *lightWorld {
	t.Helper()
	w := &lightWorld{sighted: sighted}
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("LIGHT_CRAWL", "true")
	t.Setenv("LIGHT_CRAWL_WEEKS", "4")
	t.Setenv("GAME_TAGS_MAX_PAGES", "0")
	t.Setenv("DAILY_NEW", "false")
	gameTagsNotBefore.Store(0)
	lastCrawlPublished.Store(0)

	origLight, origSitemap, origListing := crawlLightPhase, lightSitemap, lightFetchListing
	origGames, origRates, origPublish := crawlGamesPhase, ratesSource, publishIndex
	t.Cleanup(func() {
		gameTagsNotBefore.Store(0)
		lastCrawlPublished.Store(0)
		activeCrawler.Store(nil)
		crawlLightPhase, lightSitemap, lightFetchListing = origLight, origSitemap, origListing
		crawlGamesPhase, ratesSource, publishIndex = origGames, origRates, origPublish
	})
	ratesSource = func() money.Rates { return money.Fallback() }

	crawlLightPhase = func(cfg crawlConfig, part int, mark uint64) (lightRun, error) {
		w.lightCalls.Add(1)
		w.partsSeen = append(w.partsSeen, part)
		w.marksSeen = append(w.marksSeen, mark)
		c := newLightCrawler(cfg, 36, int64(len(w.sighted)), 1, part, cfg.lightWeeks)
		c.runStart = time.Now()
		cp := append([]models.Asset(nil), w.sighted...)
		return lightRun{sighted: cp, rootDepth: 200, rootIDs: 7200, newestIDs: 7200, total: int64(len(cp)), slicesPlanned: 1, crawler: c}, nil
	}
	lightSitemap = func(context.Context, time.Time) bool { return w.newGen }
	lightFetchListing = func(_ context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		if w.listing == nil {
			return fetcher.Listing{}, fetcher.ListingGone
		}
		return w.listing(link)
	}
	crawlGamesPhase = func(cfg crawlConfig, resume bool) (gamesResult, error) {
		w.gamesResumes = append(w.gamesResumes, resume)
		if gf == nil {
			return gamesResult{}, errors.New("no games phase in this test")
		}
		return gf(cfg, resume)
	}
	return w
}

// gamesCollected is a games phase that collected these games, leaving the
// crawler a real phase leaves behind.
func gamesCollected(games []models.Asset) gamesFn {
	return func(cfg crawlConfig, _ bool) (gamesResult, error) {
		c := newCrawler(cfg, fetcher.CatalogGames, 36, 1000, 100, 1)
		c.record(games, nil, 0)
		c.doneSlices["root"] = struct{}{}
		activeCrawler.Store(c)
		return gamesResult{games: games, totalGames: 1000, pages: 7}, nil
	}
}

func lastRecord(t *testing.T) models.CrawlRecord {
	t.Helper()
	h, err := storage.GetHistory()
	require.NoError(t, err)
	require.NotEmpty(t, h)
	return h[len(h)-1]
}

func TestScheduledRun(t *testing.T) {
	fakePhases(t, nil, nil)
	same := func(a, b func() error) bool { return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer() }

	t.Run("light off with data: full", func(t *testing.T) {
		seedPublished(t, assetEntries("a", 2), nil)
		assert.True(t, same(scheduledRun(crawlConfig{lightCrawl: false}), fetchAndStoreAssets))
	})
	t.Run("light on with published assets: light", func(t *testing.T) {
		seedPublished(t, assetEntries("a", 2), nil)
		assert.True(t, same(scheduledRun(crawlConfig{lightCrawl: true}), fetchAndStoreLight))
	})
	t.Run("light on with only games published: full", func(t *testing.T) {
		seedPublished(t, nil, gameEntries("g", 3))
		assert.True(t, same(scheduledRun(crawlConfig{lightCrawl: true}), fetchAndStoreAssets))
	})
	t.Run("light on and nothing published: full", func(t *testing.T) {
		t.Setenv("DATA_DIR", t.TempDir())
		assert.True(t, same(scheduledRun(crawlConfig{lightCrawl: true}), fetchAndStoreAssets))
	})
}

func TestNextAfterCrawl(t *testing.T) {
	week := 7 * 24 * time.Hour

	failures, delay, retry := nextAfterCrawl(nil, 3, week)
	assert.Equal(t, 0, failures)
	assert.False(t, retry, "a good crawl goes on to the normal check")
	assert.Zero(t, delay)

	failures, delay, retry = nextAfterCrawl(fmt.Errorf("wrapped: %w", errCatalogBusy), 2, week)
	assert.Equal(t, 2, failures, "a scan holding the catalog is not a failure")
	assert.Equal(t, checkEvery, delay)
	assert.True(t, retry)

	failures, delay, retry = nextAfterCrawl(errors.New("boom"), 0, week)
	assert.Equal(t, 1, failures)
	assert.Equal(t, 15*time.Minute, delay, "a failure backs off as it always did")
	assert.True(t, retry)
}

func TestLightRunBuildsTheIndexOnce(t *testing.T) {
	updated := assetEntries("old", 5)[0]
	updated.Title = "Old 0, renamed"
	updated.InvPopularity = 1
	fresh := models.Asset{GameId: "fresh0", Title: "Fresh", InvPopularity: 230, InvRecency: 1, Link: "https://f.itch.io/x"}
	w := fakeLight(t, []models.Asset{updated, fresh}, gamesCollected(gameEntries("n", 6)))
	seedPublished(t, assetEntries("old", 5), gameEntries("g", 4))
	built := builds(t)

	require.NoError(t, fetchAndStoreLight())

	assert.EqualValues(t, 1, built.Load(), "one index build for the assets and the games together")
	assets, games := publishedKinds(t)
	assert.ElementsMatch(t, []string{"old0", "old1", "old2", "old3", "old4", "fresh0"}, ids(assets), "the published assets and the new one")
	assert.ElementsMatch(t, []string{"n0", "n1", "n2", "n3", "n4", "n5"}, ids(games), "the games of this run replace the published ranked games")
	byid := byID(assets)
	assert.Equal(t, "Old 0, renamed", byid["old0"].Title)
	assert.Equal(t, "Pack old", byid["old1"].Title, "an asset the run did not sight is as it was")
	assert.True(t, indexHolds(t, "fresh0"))
	assert.True(t, indexHolds(t, "n5"))

	st, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 6, st.Indexed)
	assert.EqualValues(t, 6, st.GamesIndexed)
	rec := lastRecord(t)
	assert.Equal(t, models.CrawlModeLight, rec.Mode)
	assert.Equal(t, 0, rec.Part)
	assert.Equal(t, 4, rec.Parts)
	assert.EqualValues(t, 1, rec.NewAssets)
	assert.Equal(t, models.GamesStatusFresh, rec.GamesStatus, "never left pending, so a restart does not rerun the games")
	assert.EqualValues(t, 7, rec.GamesPages)

	_, _, err = storage.GetCheckpointFor(storage.PhaseLight)
	assert.Error(t, err, "the light checkpoint is gone")
	_, _, err = storage.GetCheckpoint()
	assert.Error(t, err, "so is the games checkpoint")
	assert.Equal(t, []bool{false}, w.gamesResumes)

	require.NoError(t, fetchAndStoreLight())
	assert.Equal(t, []int{0, 1}, w.partsSeen, "the next run reads the next part")
	assert.EqualValues(t, 1, lastRecord(t).Part)
}

func TestLightRunPassesTheNewestMarkOfThePublishedList(t *testing.T) {
	published := assetEntries("old", 5)
	for i := range published {
		published[i].GameId = fmt.Sprint(1000 + i*10)
	}
	published[1].InvRecency, published[2].InvRecency, published[3].InvRecency = 1, 1, 1
	w := fakeLight(t, nil, nil)
	t.Setenv("GAMES_MAX_PAGES", "0")
	seedPublished(t, published, nil)

	require.NoError(t, fetchAndStoreLight())

	assert.Equal(t, []uint64{1020}, w.marksSeen, "the median id of the assets that were on page 1 of the newest view")
}

func TestLightRunCarriesTheScannedGames(t *testing.T) {
	fakeLight(t, assetEntries("old", 2), gamesCollected(gameEntries("n", 6)))
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 4))
	seedCatalog(t, catSeed{id: "9000", ratings: 5}, catSeed{id: "9001", ratings: 3})

	require.NoError(t, fetchAndStoreLight())

	_, games := publishedKinds(t)
	assert.Contains(t, ids(games), "9000", "the scanned games ride along in the one publish")
	assert.Contains(t, ids(games), "9001")
	assert.Contains(t, ids(games), "n0")
}

func TestLightRunSkipsAnUnchangedPublish(t *testing.T) {
	t.Setenv("GAMES_MAX_PAGES", "0")
	w := fakeLight(t, nil, nil)
	seedPublished(t, assetEntries("old", 4), gameEntries("g", 2))
	published, err := storage.GetAssets()
	require.NoError(t, err)
	assets, _ := splitByKind(published)
	w.sighted = assets
	built := builds(t)
	before := publishedIDs(t)

	require.NoError(t, fetchAndStoreLight())

	assert.Zero(t, built.Load(), "nothing changed: no index build")
	assert.Equal(t, before, publishedIDs(t))
	rec := lastRecord(t)
	assert.Equal(t, models.CrawlModeLight, rec.Mode, "the history still moves on")
	assert.Equal(t, models.GamesStatusOff, rec.GamesStatus)
	st, err := storage.GetStats()
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), st.CrawledAt, time.Minute, "so does the crawl time, and with it the schedule")
	assert.NotZero(t, lastCrawlPublished.Load())
}

func TestLightRunPublishesWhenOnlyTheSitemapMoved(t *testing.T) {
	t.Setenv("GAMES_MAX_PAGES", "0")
	w := fakeLight(t, nil, nil)
	seedPublished(t, assetEntries("old", 4), nil)
	published, err := storage.GetAssets()
	require.NoError(t, err)
	w.sighted = published
	w.newGen = true
	built := builds(t)

	require.NoError(t, fetchAndStoreLight())

	assert.EqualValues(t, 1, built.Load(), "a new sitemap generation retires scanned games, which needs a publish")
}

func TestLightGamesFailureStillPublishesAssets(t *testing.T) {
	fresh := models.Asset{GameId: "fresh0", Title: "Fresh", InvPopularity: 230}
	fakeLight(t, []models.Asset{fresh}, func(crawlConfig, bool) (gamesResult, error) { return gamesResult{}, errors.New("blocked") })
	seedPublished(t, assetEntries("old", 3), gameEntries("g", 4))

	require.NoError(t, fetchAndStoreLight())

	assets, games := publishedKinds(t)
	assert.Contains(t, ids(assets), "fresh0")
	assert.ElementsMatch(t, []string{"g0", "g1", "g2", "g3"}, ids(games), "the published games stay")
	assert.Equal(t, models.GamesStatusFailed, lastRecord(t).GamesStatus)
}

func TestLightGamesPanicIsContained(t *testing.T) {
	fakeLight(t, []models.Asset{{GameId: "fresh0", Title: "Fresh", InvPopularity: 230}}, func(crawlConfig, bool) (gamesResult, error) { panic("markup changed") })
	seedPublished(t, assetEntries("old", 3), gameEntries("g", 4))

	require.NoError(t, fetchAndStoreLight())

	assert.Equal(t, models.GamesStatusFailed, lastRecord(t).GamesStatus)
	assert.Contains(t, publishedIDs(t), "fresh0")
}

func TestLightThinGamesKeepThePublishedOnes(t *testing.T) {
	fakeLight(t, []models.Asset{{GameId: "fresh0", Title: "Fresh", InvPopularity: 230}}, gamesCollected(gameEntries("n", 1)))
	seedPublished(t, assetEntries("old", 3), gameEntries("g", 6))

	require.NoError(t, fetchAndStoreLight())

	_, games := publishedKinds(t)
	assert.ElementsMatch(t, []string{"g0", "g1", "g2", "g3", "g4", "g5"}, ids(games))
	assert.Equal(t, models.GamesStatusKept, lastRecord(t).GamesStatus)
}

func TestAnUnsightedAssetInTheGamesSampleBecomesAGame(t *testing.T) {
	t.Setenv("COVERAGE_FLOOR", "0")
	moved := models.Asset{GameId: "old1", Title: "Moved", Kind: models.KindGames, InvPopularity: 310}
	fakeLight(t, []models.Asset{{GameId: "old0", Title: "Pack old", InvPopularity: 1}}, gamesCollected(append(gameEntries("n", 5), moved)))
	seedPublished(t, assetEntries("old", 3), gameEntries("g", 4))

	require.NoError(t, fetchAndStoreLight())

	assets, games := publishedKinds(t)
	assert.ElementsMatch(t, []string{"old0", "old2"}, ids(assets))
	assert.Contains(t, ids(games), "old1")
}

func TestLightRunWaitsForAScan(t *testing.T) {
	w := fakeLight(t, assetEntries("old", 2), gamesCollected(gameEntries("n", 6)))
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 4))
	unlock, ok, err := storage.LockCatalogScan()
	require.NoError(t, err)
	require.True(t, ok)
	before := publishedIDs(t)

	err = fetchAndStoreLight()

	require.ErrorIs(t, err, errCatalogBusy)
	assert.Zero(t, w.lightCalls.Load(), "nothing is read while a scan holds the catalog")
	assert.Equal(t, before, publishedIDs(t))

	unlock()
	require.NoError(t, fetchAndStoreLight())
	assert.EqualValues(t, 1, w.lightCalls.Load(), "and the run goes ahead once the scan has let go")
	_, ok2, err := storage.LockCatalogScan()
	require.NoError(t, err)
	assert.True(t, ok2, "the run released the lock")
}

// droppedScannedWorld is a publish of three scanned games, one of which (9002)
// the sitemap has missed in its last two complete reads, and a light run that has
// a new asset to publish.
func droppedScannedWorld(t *testing.T) {
	t.Helper()
	fakeLight(t, []models.Asset{{GameId: "fresh0", Title: "Fresh", InvPopularity: 230, Link: "https://f.itch.io/x"}}, nil)
	var scanned []models.Asset
	var seeds []catSeed
	var listed []string
	for i := 0; i < 20; i++ {
		id := fmt.Sprint(9000 + i)
		scanned = append(scanned, models.Asset{GameId: id, Title: "Scanned " + id, Kind: models.KindGames, Link: catLink(id), InvPopularity: unrankedPopularityFor(5)})
		seeds = append(seeds, catSeed{id: id, ratings: 5})
		if i != 19 {
			listed = append(listed, catLink(id))
		}
	}
	seedPublished(t, assetEntries("old", 3), append(gameEntries("g", 2), scanned...))
	seedCatalog(t, seeds...)
	for gen := 2; gen <= 3; gen++ {
		require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
			links := listed
			if _, err := c.AddLinks(links, gen); err != nil {
				return err
			}
			_, err := c.FinishSitemap(gen, len(links), true, time.Now().Add(time.Duration(gen)*time.Hour))
			return err
		}))
	}
}

func TestLightKeepsTheScannedGamesTheSitemapDroppedWhileRemovalIsOff(t *testing.T) {
	droppedScannedWorld(t)
	t.Setenv("LIGHT_CRAWL_REMOVE", "false")
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	require.NoError(t, fetchAndStoreLight())

	_, games := publishedKinds(t)
	assert.Len(t, games, 22, "the two ranked games and all twenty scanned ones: the dropped game stays")
	assert.Contains(t, ids(games), "9019")
	assert.Contains(t, logs.String(), "1 published scanned games are missing from the last two complete sitemap reads; LIGHT_CRAWL_REMOVE is off, so they are kept")
}

func TestLightDropsTheScannedGamesTheSitemapDroppedWhenRemovalIsOn(t *testing.T) {
	droppedScannedWorld(t)
	t.Setenv("LIGHT_CRAWL_REMOVE", "true")
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	require.NoError(t, fetchAndStoreLight())

	_, games := publishedKinds(t)
	assert.Len(t, games, 21, "as before, the dropped game goes")
	assert.NotContains(t, ids(games), "9019")
	assert.Contains(t, logs.String(), "1 published scanned games are missing from the last two complete sitemap reads and are dropped")
}

func TestALightPublishIsAskedToHaveRoomForTheCatalog(t *testing.T) {
	fakeLight(t, []models.Asset{{GameId: "fresh0", Title: "Fresh", InvPopularity: 230, Link: "https://f.itch.io/x"}}, nil)
	seedPublished(t, assetEntries("old", 3), gameEntries("g", 2))
	seedCatalog(t, catSeed{id: "1000", ratings: 5})
	require.NoError(t, os.Truncate(storage.CatalogPath(), 10<<30))
	restore := spool.SetFreeBytesForTest(func(string) (uint64, error) { return 4 << 30, nil })
	t.Cleanup(restore)
	before := publishedIDs(t)
	built := builds(t)

	err := fetchAndStoreLight()

	require.ErrorIs(t, err, spool.ErrNoSpace, "the games feed reads the catalog, which a 10 GiB file needs 6 GiB of temporary files to merge")
	assert.Zero(t, built.Load())
	assert.Equal(t, before, publishedIDs(t))
}

func ageThePublishedData(t *testing.T, age time.Duration) {
	t.Helper()
	old := time.Now().Add(-age)
	require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.DataFileName), old, old))
}

func TestTheSchedulerRunsTheLightRunWhenLightIsOn(t *testing.T) {
	quickScheduler(t)
	w := fakeLight(t, assetEntries("old", 2), gamesCollected(gameEntries("n", 6)))
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 4))
	ageThePublishedData(t, 48*time.Hour)
	origAssets := crawlAssetsPhase
	t.Cleanup(func() { crawlAssetsPhase = origAssets })
	var full atomic.Int32
	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) {
		full.Add(1)
		return crawlResult{}, errors.New("a full crawl must not run")
	}

	stop := runScheduler(t, time.Hour)
	defer stop()

	require.Eventually(t, func() bool { return w.lightCalls.Load() == 1 }, 10*time.Second, 5*time.Millisecond, "the scheduler never started the light run")
	waitForIdle(t)
	assert.Zero(t, full.Load(), "the scheduler asks scheduledRun for the run, not for a full crawl")
	assert.Equal(t, models.CrawlModeLight, lastRecord(t).Mode)
}

func TestTheSchedulerWaitsForAScanButRunsTheGameDetails(t *testing.T) {
	quickScheduler(t)
	w := fakeLight(t, assetEntries("old", 2), gamesCollected(gameEntries("n", 6)))
	t.Setenv("GAME_TAGS_MAX_PAGES", "100")
	seedPublished(t, assetEntries("old", 2), linkedGames(3))
	require.NoError(t, storage.PutTags([]models.Tag{{Slug: "pixel-art", Catalog: models.KindGames}}))
	ageThePublishedData(t, 48*time.Hour)
	origAssets := crawlAssetsPhase
	t.Cleanup(func() { crawlAssetsPhase = origAssets })
	var full atomic.Int32
	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) {
		full.Add(1)
		return crawlResult{}, errors.New("a full crawl must not run")
	}
	pages := fakePages(t, func(string) fetcher.GamePage { return okPage("pixel-art") })
	unlock, ok, err := storage.LockCatalogScan()
	require.NoError(t, err)
	require.True(t, ok)
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	stop := runScheduler(t, time.Hour)
	require.Eventually(t, func() bool { return pages.Load() >= 3 }, 10*time.Second, 5*time.Millisecond, "the game details did not run while the light run waited")
	time.Sleep(100 * time.Millisecond)
	stop()
	unlock()

	assert.Zero(t, w.lightCalls.Load(), "nothing is crawled while the scan holds the catalog")
	assert.Zero(t, full.Load(), "and no full crawl takes the light run's place")
	assert.Equal(t, 1, strings.Count(logs.String(), "waits for it"), "the wait is warned about once, not at every check")
}

func TestBusyNotice(t *testing.T) {
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	var b busyNotice
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	week := 7 * 24 * time.Hour
	count := func(s string) int { return strings.Count(logs.String(), s) }

	b.note(start, 6*24*time.Hour, week)
	b.note(start.Add(15*time.Minute), 6*24*time.Hour, week)
	b.note(start.Add(5*time.Hour), 6*24*time.Hour, week)
	assert.Equal(t, 1, count("waits for it"), "one warning when the wait starts, then none for six hours")

	b.note(start.Add(6*time.Hour), 6*24*time.Hour, week)
	assert.Equal(t, 2, count("waits for it"), "and one every six hours")
	assert.Zero(t, count("over two crawl intervals"), "the data is not yet two intervals old")

	b.note(start.Add(7*time.Hour), 15*24*time.Hour, week)
	b.note(start.Add(8*time.Hour), 15*24*time.Hour, week)
	assert.Equal(t, 1, count("over two crawl intervals"), "once, when the published data is older than two intervals")

	b.clear()
	b.note(start.Add(30*time.Hour), 15*24*time.Hour, week)
	assert.Equal(t, 3, count("waits for it"), "a new wait warns again")
	assert.Equal(t, 2, count("over two crawl intervals"))
}

func TestLightRunFallsBackToAFullCrawlWithNothingPublished(t *testing.T) {
	w := fakeLight(t, assetEntries("x", 2), nil)
	origAssets := crawlAssetsPhase
	t.Cleanup(func() { crawlAssetsPhase = origAssets })
	var full atomic.Int32
	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) {
		full.Add(1)
		c := newTestCrawler(2, crawlConfig{})
		c.runStart = time.Now()
		return crawlResult{assets: assetEntries("x", 2), coverage: 1, totalAssets: 2, crawler: c}, nil
	}

	require.NoError(t, fetchAndStoreLight())

	assert.EqualValues(t, 1, full.Load())
	assert.Zero(t, w.lightCalls.Load())
	_, ok, err := storage.LockCatalogScan()
	require.NoError(t, err)
	assert.True(t, ok, "the scan lock is not held through the full crawl")
}

func TestLightThinRootOrNewestPublishesNothing(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("LIGHT_CRAWL", "true")
	t.Setenv("LIGHT_CRAWL_WEEKS", "4")
	t.Setenv("GAMES_MAX_PAGES", "0")
	seedTags(t, "fonts")
	fakeProbe(t, 150000, 36)
	fakeLight(t, nil, nil)
	t.Setenv("DATA_DIR", t.TempDir())
	seedTags(t, "fonts")
	crawlLightPhase = runLightAssetsPhase
	withRankedPages(t, func(s fetcher.Slice, page int64) []uint64 {
		if s.IsNewestRoot() {
			return worldPage(s, page)[:10]
		}
		return worldPage(s, page)
	})
	seedPublished(t, assetEntries("old", 3), gameEntries("g", 2))
	before := publishedIDs(t)
	built := builds(t)

	err := fetchAndStoreLight()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "newest")
	assert.Zero(t, built.Load())
	assert.Equal(t, before, publishedIDs(t))
	_, _, cerr := storage.GetCheckpointFor(storage.PhaseLight)
	assert.Error(t, cerr, "the thin run's checkpoint is dropped, so the retry reads the views again")
}

func TestLightThinViewsAreNotJudgedWithTheFloorOff(t *testing.T) {
	t.Setenv("COVERAGE_FLOOR", "0")
	w := fakeLight(t, assetEntries("old", 2), gamesCollected(gameEntries("n", 6)))
	seedPublished(t, assetEntries("old", 3), gameEntries("g", 2))
	crawlLightPhase = func(cfg crawlConfig, part int, mark uint64) (lightRun, error) {
		w.lightCalls.Add(1)
		c := newLightCrawler(cfg, 36, 10, 1, part, cfg.lightWeeks)
		return lightRun{sighted: assetEntries("old", 2), rootDepth: 2, rootIDs: 2, newestIDs: 0, crawler: c}, nil
	}

	require.NoError(t, fetchAndStoreLight())
}

// shrinkWorld is a published list of 100 assets whose sitemap links have been
// listed three times, ten of them only in the first: dropped, as far as the
// sitemap can tell. A page check says gone for every asset but the first.
func shrinkWorld(t *testing.T, dropped int) (w *lightWorld) {
	t.Helper()
	sighted := []models.Asset{{GameId: "0", Title: "Zero", Link: "https://a0.itch.io/p", InvPopularity: 1}}
	w = fakeLight(t, sighted, nil)
	t.Setenv("GAMES_MAX_PAGES", "0")
	var published []models.Asset
	for i := 0; i < 100; i++ {
		a := linkedAsset(fmt.Sprint(i), time.Time{})
		a.InvPopularity = int64(300 + i)
		published = append(published, a)
	}
	require.NoError(t, storage.PutAssets(published))

	prev := storage.CatalogMinFirstGenLinks
	storage.CatalogMinFirstGenLinks = 1
	t.Cleanup(func() { storage.CatalogMinFirstGenLinks = prev })
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		for gen := 1; gen <= 3; gen++ {
			var links []string
			for i, a := range published {
				if gen == 1 || i < 100-dropped {
					links = append(links, a.Link)
				}
			}
			if _, err := c.AddLinks(links, gen); err != nil {
				return err
			}
			if _, err := c.FinishSitemap(gen, len(links), true, time.Now().Add(time.Duration(gen)*time.Hour)); err != nil {
				return err
			}
		}
		return nil
	}))
	w.listing = func(link string) (fetcher.Listing, fetcher.ListingOutcome) {
		if link == "https://a0.itch.io/p" {
			return fetcher.Listing{ID: "0", Category: "game-assets", CategoryFound: true}, fetcher.ListingOK
		}
		return fetcher.Listing{}, fetcher.ListingGone
	}
	return w
}

func TestLightRefusesALargeShrink(t *testing.T) {
	shrinkWorld(t, 10)
	t.Setenv("LIGHT_CRAWL_REMOVE", "true")
	before := publishedIDs(t)
	built := builds(t)

	err := fetchAndStoreLight()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "under 95%")
	assert.Zero(t, built.Load())
	assert.Equal(t, before, publishedIDs(t), "ten assets of a hundred gone is more than a light run may remove")
}

func TestLightRemovesTheAssetsAPageShowsGoneWhenTheSettingIsOn(t *testing.T) {
	shrinkWorld(t, 4)
	t.Setenv("LIGHT_CRAWL_REMOVE", "true")

	require.NoError(t, fetchAndStoreLight())

	got := publishedIDs(t)
	assert.Len(t, got, 96)
	for i := 96; i < 100; i++ {
		assert.NotContains(t, got, fmt.Sprint(i))
	}
	assert.EqualValues(t, 4, lastRecord(t).RemovedAssets)
}

func TestLightRemoveOffLogsAndRemovesNothing(t *testing.T) {
	shrinkWorld(t, 10)
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	before := publishedIDs(t)

	require.NoError(t, fetchAndStoreLight())

	assert.Len(t, publishedIDs(t), len(before), "LIGHT_CRAWL_REMOVE is off: every asset stays")
	assert.Zero(t, lastRecord(t).RemovedAssets)
	assert.Equal(t, 10, bytes.Count(logs.Bytes(), []byte("Light crawl: nominated ")), "each nomination is logged with what the page answered")
	assert.Contains(t, logs.String(), "page answered gone")
	assert.Contains(t, logs.String(), "10 nominated for removal", "and counted in the summary")
}

func TestLightRemovalsGiveUpWhenTheSiteRefuses(t *testing.T) {
	w := shrinkWorld(t, 10)
	t.Setenv("LIGHT_CRAWL_REMOVE", "true")
	w.listing = func(string) (fetcher.Listing, fetcher.ListingOutcome) {
		return fetcher.Listing{}, fetcher.ListingRefused
	}

	require.NoError(t, fetchAndStoreLight())

	assert.Len(t, publishedIDs(t), 100, "a site that refuses the known page removes nothing this week")
}

// A light run against a made-up site, with the real light assets phase.

func TestLightPublishFailureKeepsBothCheckpointsAndTheRetryResumesThem(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("LIGHT_CRAWL", "true")
	t.Setenv("LIGHT_CRAWL_WEEKS", "4")
	t.Setenv("GAME_TAGS_MAX_PAGES", "0")
	seedTags(t, "fonts")
	fakeProbe(t, 150000, 36)
	pages := withRankedPages(t, worldPage)
	w := fakeLight(t, nil, gamesCollected(gameEntries("n", 6)))
	t.Setenv("DATA_DIR", t.TempDir())
	seedTags(t, "fonts")
	crawlLightPhase = runLightAssetsPhase
	seedPublished(t, assetEntries("old", 5), gameEntries("g", 4))
	failing := true
	publishIndex = func() error {
		if failing {
			return errors.New("disk full")
		}
		return storage.PublishIndex()
	}
	before := publishedIDs(t)

	err := fetchAndStoreLight()

	require.Error(t, err)
	assert.Equal(t, before, publishedIDs(t), "the published data is as it was")
	cp, _, cerr := storage.GetCheckpointFor(storage.PhaseLight)
	require.NoError(t, cerr, "the light checkpoint stays")
	assert.Greater(t, len(cp.Assets), 7000)
	games, _, gerr := storage.GetCheckpoint()
	require.NoError(t, gerr, "and so does the games checkpoint")
	assert.Equal(t, storage.PhaseGames, games.PhaseOrAssets())
	readFirst := pages.Load()
	require.NotZero(t, readFirst)

	failing = false
	require.NoError(t, fetchAndStoreLight())

	assert.Equal(t, readFirst, pages.Load(), "the retry reads no browse page again")
	assert.Equal(t, []bool{false, true}, w.gamesResumes, "and resumes the games phase")
	_, _, cerr = storage.GetCheckpointFor(storage.PhaseLight)
	assert.Error(t, cerr)
	_, _, gerr = storage.GetCheckpoint()
	assert.Error(t, gerr, "both are gone after a publish")
	assert.Contains(t, publishedIDs(t), "n0")
	assert.EqualValues(t, 0, lastRecord(t).Part, "the retry is the same part")
}

func TestLightRunResumesInTheGamesPhase(t *testing.T) {
	t.Setenv("LIGHT_CRAWL", "true")
	w := fakeLight(t, assetEntries("old", 2), gamesCollected(gameEntries("n", 6)))
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 4))
	cfg := loadCrawlConfig()
	c := newLightCrawler(cfg, 36, 100, 1, 0, 4)
	c.record(assetEntries("old", 2), nil, 0)
	c.checkpoint(true)
	crawlLightPhase = func(cfg crawlConfig, part int, mark uint64) (lightRun, error) {
		w.lightCalls.Add(1)
		l := newLightCrawler(cfg, 36, 100, 1, part, cfg.lightWeeks)
		l.resume(cfg.checkpointMaxAge)
		return lightRun{sighted: l.assets, rootDepth: 200, rootIDs: 7200, newestIDs: 7200, total: 100, crawler: l}, nil
	}

	require.NoError(t, fetchAndStoreLight())

	assert.Equal(t, []bool{true}, w.gamesResumes, "a resumed light phase resumes the games phase too")
	assert.True(t, lastRecord(t).Resumed)
}

// resumingPhase is a light assets phase that restores the light checkpoint as the
// real one does, and writes it again.
func resumingPhase(w *lightWorld) func(crawlConfig, int, uint64) (lightRun, error) {
	return func(cfg crawlConfig, part int, mark uint64) (lightRun, error) {
		w.lightCalls.Add(1)
		c := newLightCrawler(cfg, 36, int64(len(w.sighted)), 1, part, cfg.lightWeeks)
		c.runStart = time.Now()
		c.resume(cfg.checkpointMaxAge)
		c.record(w.sighted, nil, 0)
		c.checkpoint(true)
		return lightRun{sighted: c.assets, rootDepth: 200, rootIDs: 7200, newestIDs: 7200, total: int64(len(c.assets)), slicesPlanned: 1, crawler: c}, nil
	}
}

func TestALightRetryAfterAFailedPublishDoesNotCheckThePagesAgain(t *testing.T) {
	w := shrinkWorld(t, 4)
	t.Setenv("LIGHT_CRAWL_REMOVE", "true")
	crawlLightPhase = resumingPhase(w)
	var asked atomic.Int32
	answer := w.listing
	w.listing = func(link string) (fetcher.Listing, fetcher.ListingOutcome) {
		asked.Add(1)
		return answer(link)
	}
	failing := true
	publishIndex = func() error {
		if failing {
			return errors.New("disk full")
		}
		return storage.PublishIndex()
	}

	require.Error(t, fetchAndStoreLight())
	firstRead := asked.Load()
	require.NotZero(t, firstRead)
	cp, _, err := storage.GetCheckpointFor(storage.PhaseLight)
	require.NoError(t, err)
	require.NotNil(t, cp.Removals, "the page checks are in the light checkpoint")
	assert.Len(t, cp.Removals.Nominated, 4)

	failing = false
	require.NoError(t, fetchAndStoreLight())

	assert.Equal(t, firstRead, asked.Load(), "the retry reads no page again")
	assert.Len(t, publishedIDs(t), 96, "and removes what the first attempt found")
}

func TestALightCheckpointIsAsOldAsItsRunNotAsItsLastWrite(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	cfg := crawlConfig{checkpointMaxAge: 24 * time.Hour, lightWeeks: 4}
	old := newLightCrawler(cfg, 36, 100, 1, 0, 4)
	old.lightStarted = time.Now().Add(-48 * time.Hour)
	old.record(assetEntries("a", 2), nil, 0)
	old.checkpoint(true)

	again := newLightCrawler(cfg, 36, 100, 1, 0, 4)
	again.resume(cfg.checkpointMaxAge)

	assert.False(t, again.resumed, "the file was just written, but the run began two days ago")

	young := newLightCrawler(cfg, 36, 100, 1, 0, 4)
	young.lightStarted = time.Now().Add(-time.Hour)
	young.record(assetEntries("a", 2), nil, 0)
	young.checkpoint(true)
	resumed := newLightCrawler(cfg, 36, 100, 1, 0, 4)
	resumed.resume(cfg.checkpointMaxAge)
	resumed.checkpoint(true)

	assert.True(t, resumed.resumed)
	cp, _, err := storage.GetCheckpointFor(storage.PhaseLight)
	require.NoError(t, err)
	assert.WithinDuration(t, young.lightStarted, cp.Started, time.Second, "a rewrite keeps the time the run began")
}

func TestStartupResumesOfALightRunAreLimited(t *testing.T) {
	waitIdle := func(t *testing.T) {
		require.Eventually(t, func() bool { return !scrapeInProgress.Load() }, 20*time.Second, 5*time.Millisecond)
	}
	w := fakeLight(t, assetEntries("old", 2), nil)
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 4))
	crawlLightPhase = func(crawlConfig, int, uint64) (lightRun, error) {
		w.lightCalls.Add(1)
		return lightRun{}, errors.New("blocked")
	}
	c := newLightCrawler(loadCrawlConfig(), 36, 100, 1, 0, 4)
	c.record(assetEntries("old", 2), nil, 0)
	c.checkpoint(true)

	for attempt := 1; attempt <= maxGamesStartupAttempts; attempt++ {
		require.True(t, resumeLightRun(loadCrawlConfig()), "attempt %d", attempt)
		waitIdle(t)
		cp, _, err := storage.GetCheckpointFor(storage.PhaseLight)
		require.NoError(t, err, "the failed run leaves its checkpoint")
		assert.Equal(t, attempt, cp.Attempts)
	}

	assert.False(t, resumeLightRun(loadCrawlConfig()), "the fourth restart gives up")
	assert.EqualValues(t, maxGamesStartupAttempts, w.lightCalls.Load())
	_, _, err := storage.GetCheckpointFor(storage.PhaseLight)
	assert.Error(t, err, "and drops the checkpoint")
}

func TestResumeLightRun(t *testing.T) {
	fresh := func(t *testing.T) *lightWorld {
		w := fakeLight(t, assetEntries("old", 2), gamesCollected(gameEntries("n", 6)))
		seedPublished(t, assetEntries("old", 2), gameEntries("g", 4))
		c := newLightCrawler(loadCrawlConfig(), 36, 100, 1, 0, 4)
		c.record(assetEntries("old", 2), nil, 0)
		c.checkpoint(true)
		return w
	}
	waitIdle := func(t *testing.T) {
		require.Eventually(t, func() bool { return !scrapeInProgress.Load() }, 20*time.Second, 5*time.Millisecond)
	}

	t.Run("a young checkpoint with light on starts the run", func(t *testing.T) {
		w := fresh(t)

		assert.True(t, resumeLightRun(loadCrawlConfig()))
		waitIdle(t)

		assert.EqualValues(t, 1, w.lightCalls.Load())
	})
	t.Run("light off drops it", func(t *testing.T) {
		w := fresh(t)
		t.Setenv("LIGHT_CRAWL", "false")

		assert.False(t, resumeLightRun(loadCrawlConfig()))

		assert.Zero(t, w.lightCalls.Load())
		_, _, err := storage.GetCheckpointFor(storage.PhaseLight)
		assert.Error(t, err)
	})
	t.Run("an old one is dropped", func(t *testing.T) {
		w := fresh(t)
		t.Setenv("CHECKPOINT_MAX_AGE", "1ns")

		assert.False(t, resumeLightRun(loadCrawlConfig()))

		assert.Zero(t, w.lightCalls.Load())
		_, _, err := storage.GetCheckpointFor(storage.PhaseLight)
		assert.Error(t, err)
	})
	t.Run("none is nothing to do", func(t *testing.T) {
		w := fakeLight(t, nil, nil)
		assert.False(t, resumeLightRun(loadCrawlConfig()))
		assert.Zero(t, w.lightCalls.Load())
	})
	t.Run("recoverGamesPhase goes there first", func(t *testing.T) {
		w := fresh(t)

		recoverGamesPhase(loadCrawlConfig())
		waitIdle(t)

		assert.EqualValues(t, 1, w.lightCalls.Load())
		assert.Empty(t, w.gamesResumes[:0], "it did not start the games-only resume")
	})
}

func TestTheTriggerIsAFullCrawlUnlessLightIsAskedFor(t *testing.T) {
	post := func(url string) int {
		rec := httptest.NewRecorder()
		handleFetchTrigger(rec, httptest.NewRequest(http.MethodPost, url, nil))
		return rec.Code
	}
	waitIdle := func() {
		require.Eventually(t, func() bool { return !scrapeInProgress.Load() }, 20*time.Second, 5*time.Millisecond)
	}

	t.Run("mode=light with light off is refused", func(t *testing.T) {
		w := fakeLight(t, assetEntries("old", 2), nil)
		t.Setenv("LIGHT_CRAWL", "false")
		seedPublished(t, assetEntries("old", 2), nil)

		assert.Equal(t, http.StatusBadRequest, post("/trigger-fetch?mode=light"))

		assert.False(t, scrapeInProgress.Load())
		assert.Zero(t, w.lightCalls.Load())
	})
	t.Run("another mode is refused", func(t *testing.T) {
		fakeLight(t, nil, nil)
		assert.Equal(t, http.StatusBadRequest, post("/trigger-fetch?mode=weekly"))
		assert.False(t, scrapeInProgress.Load())
	})
	t.Run("mode=light with light on starts a light run", func(t *testing.T) {
		w := fakeLight(t, assetEntries("old", 2), gamesCollected(gameEntries("n", 6)))
		seedPublished(t, assetEntries("old", 2), gameEntries("g", 4))

		assert.Equal(t, http.StatusOK, post("/trigger-fetch?mode=light"))
		waitIdle()

		assert.EqualValues(t, 1, w.lightCalls.Load())
	})
	t.Run("a plain trigger is a full crawl even with light on", func(t *testing.T) {
		w := fakeLight(t, assetEntries("old", 2), nil)
		seedPublished(t, assetEntries("old", 2), nil)
		var full atomic.Int32
		orig := crawlAssetsPhase
		t.Cleanup(func() { crawlAssetsPhase = orig })
		crawlAssetsPhase = func(crawlConfig) (crawlResult, error) {
			full.Add(1)
			c := newTestCrawler(2, crawlConfig{})
			c.runStart = time.Now()
			return crawlResult{assets: assetEntries("x", 2), coverage: 1, totalAssets: 2, crawler: c}, nil
		}

		assert.Equal(t, http.StatusOK, post("/trigger-fetch"))
		waitIdle()

		assert.EqualValues(t, 1, full.Load())
		assert.Zero(t, w.lightCalls.Load())
	})
}

func TestWithLightOffAFullCrawlIsWhatItWas(t *testing.T) {
	t.Setenv("LIGHT_CRAWL", "false")
	fakePhases(t, assetEntries("new", 3), func(crawlConfig, bool) (gamesResult, error) {
		return gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 3}, nil
	})
	t.Setenv("LIGHT_CRAWL", "false")
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 4))
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseLight, Assets: assetEntries("stale", 1)}))
	built := builds(t)

	require.NoError(t, fetchAndStoreAssets())

	assert.EqualValues(t, 2, built.Load(), "the assets publish and the games publish, as ever")
	rec := lastRecord(t)
	assert.Empty(t, rec.Mode)
	assert.Zero(t, rec.Part+rec.Parts)
	assert.Equal(t, models.GamesStatusFresh, rec.GamesStatus)
	_, _, err := storage.GetCheckpointFor(storage.PhaseLight)
	assert.Error(t, err, "a full crawl leaves no light checkpoint behind it")
}

func TestGameDetailsDoesNotRebuildInLightMode(t *testing.T) {
	for _, tc := range []struct {
		light string
		want  int32
	}{{"false", 1}, {"true", 0}} {
		t.Run("LIGHT_CRAWL="+tc.light, func(t *testing.T) {
			publishedWithLinks(t, 3)
			t.Setenv("LIGHT_CRAWL", tc.light)
			t.Setenv("GAME_TAGS_MAX_PAGES", "100")
			fakePages(t, func(string) fetcher.GamePage { return okPage("pixel-art") })
			built := builds(t)

			require.True(t, startGameTags(loadCrawlConfig(), 0))
			waitForStage(t)

			assert.Len(t, storage.GetGameTags().Games, 3, "the readings are kept either way")
			assert.Equal(t, tc.want, built.Load())
		})
	}
}

func TestRemovalsAllowed(t *testing.T) {
	for _, tc := range []struct {
		name string
		meta storage.CatalogMeta
		want bool
	}{
		{"no generation", storage.CatalogMeta{}, false},
		{"generation 1", storage.CatalogMeta{Gen: 1}, false},
		{"generation 2", storage.CatalogMeta{Gen: 2}, true},
		{"generation 3", storage.CatalogMeta{Gen: 3}, true},
		{"files of the first read failed", storage.CatalogMeta{Gen: 3, SitemapFailed: []string{"games_5.xml"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok, why := removalsAllowed(tc.meta)
			assert.Equal(t, tc.want, ok)
			assert.Equal(t, !tc.want, why != "")
		})
	}
}

func TestLightChecksNoRemovalBeforeTheSitemapHasBeenReadTwice(t *testing.T) {
	w := fakeLight(t, []models.Asset{{GameId: "0", Title: "Zero", Link: "https://a0.itch.io/p", InvPopularity: 1}}, nil)
	t.Setenv("GAMES_MAX_PAGES", "0")
	t.Setenv("LIGHT_CRAWL_REMOVE", "true")
	var published []models.Asset
	gone := ""
	for i := 0; i < 100; i++ {
		a := linkedAsset(fmt.Sprint(i), time.Time{})
		a.InvPopularity = int64(300 + i)
		published = append(published, a)
		if gone == "" && i > 0 && fetcher.LightPart(a.GameId, 4) == 0 {
			gone = a.GameId
		}
	}
	require.NotEmpty(t, gone)
	require.NoError(t, storage.PutAssets(published))
	seedCatalog(t, catSeed{id: "9000"})
	var asked atomic.Int32
	w.listing = func(link string) (fetcher.Listing, fetcher.ListingOutcome) {
		asked.Add(1)
		if link == "https://a"+gone+".itch.io/p" {
			return fetcher.Listing{}, fetcher.ListingGone
		}
		id := link[len("https://a") : len(link)-len(".itch.io/p")]
		return fetcher.Listing{ID: id, Category: "game-assets", CategoryFound: true}, fetcher.ListingOK
	}

	require.NoError(t, fetchAndStoreLight())

	assert.Contains(t, publishedIDs(t), gone, "a sitemap read once cannot say what is gone")
	assert.Zero(t, asked.Load(), "and no page is read for it")
}
