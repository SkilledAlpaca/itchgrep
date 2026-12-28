package main

import (
	"errors"
	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestCrawler(total int64, cfg crawlConfig) *crawler {
	return &crawler{
		cfg:          cfg,
		catalog:      fetcher.CatalogAssets,
		itemsPerPage: 36,
		pageBudget:   cfg.maxPages,
		totalAssets:  total,
		seen:         make(map[string]struct{}),
		tagSets:      make(map[string]map[string]struct{}),
		collected:    make(map[string]int64),
		recency:      make(map[string]int64),
		doneSlices:   make(map[string]struct{}),
	}
}

func asset(id string) models.Asset { return models.Asset{GameId: id} }

// TestShutdownCheckpointsTheActiveCrawler exercises the mechanism
// cmd/dataservice's main uses on SIGINT/SIGTERM: activeCrawler.Load() finding
// the crawl in progress and forcing an out-of-band checkpoint, without
// waiting for checkpointInterval or a slice to finish.
func TestShutdownCheckpointsTheActiveCrawler(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())

	c := newTestCrawler(100, crawlConfig{})
	c.record([]models.Asset{asset("a"), asset("b")}, nil, 0)

	activeCrawler.Store(c)
	defer activeCrawler.Store(nil)

	found := activeCrawler.Load()
	require.NotNil(t, found)
	found.checkpoint(true) // force: skips checkpointInterval, which a real shutdown cannot wait out

	cp, _, err := storage.GetCheckpoint()
	require.NoError(t, err)
	assert.Len(t, cp.Assets, 2)
}

// TestNoActiveCrawlerMeansNothingToCheckpoint covers the far more common
// shutdown case: no crawl running, so activeCrawler.Load() must report that
// rather than pointing at a stale crawler from an earlier run.
func TestNoActiveCrawlerMeansNothingToCheckpoint(t *testing.T) {
	assert.Nil(t, activeCrawler.Load())
}

func TestRecordCountsOnlyUnseenAssets(t *testing.T) {
	// Assets carry ~9 tags each, so the same asset turns up in many slices.
	// Only the first sighting is new; the rest must not inflate the yield or
	// duplicate the asset into the index.
	c := newTestCrawler(100, crawlConfig{})

	assert.Equal(t, 3, c.record([]models.Asset{asset("a"), asset("b"), asset("c")}, nil, 0))
	assert.Equal(t, 1, c.record([]models.Asset{asset("b"), asset("c"), asset("d")}, nil, 0),
		"only the previously unseen asset counts")
	assert.Len(t, c.assets, 4, "duplicates must not be stored twice")
}

func TestRecordSkipsAssetsWithoutAnId(t *testing.T) {
	c := newTestCrawler(100, crawlConfig{})

	assert.Equal(t, 1, c.record([]models.Asset{asset(""), asset("a"), asset("")}, nil, 0))
	assert.Len(t, c.assets, 1)
}

func TestCoverageTargetStopsTheAssetPhase(t *testing.T) {
	c := newTestCrawler(100, crawlConfig{coverageTarget: 0.5})

	for i := 0; i < 49; i++ {
		c.record([]models.Asset{asset(string(rune('a' + i)))}, nil, 0)
	}
	assert.InDelta(t, 0.49, c.coverage(), 0.001)
	assert.False(t, 0.49 >= c.cfg.coverageTarget)

	c.record([]models.Asset{asset("extra")}, nil, 0)
	assert.True(t, c.coverage() >= c.cfg.coverageTarget,
		"the asset phase stops once the coverage target is met")
}

func TestAGamesEntryDoesNotCountTowardAssetCoverage(t *testing.T) {
	// The games catalog is ~20x the asset one, so games entries must not
	// inflate the asset coverage the publish gate reads.
	c := newTestCrawler(100, crawlConfig{coverageTarget: 0.5})
	c.totalGames = 1000

	g := models.Asset{GameId: "g1", Kind: models.KindGames}
	c.record([]models.Asset{g}, nil, 0)

	assert.InDelta(t, 0.0, c.coverage(), 0.001, "a games entry counts as zero assets")
}

func TestBudgetSpentRespectsThePageBudget(t *testing.T) {
	c := newTestCrawler(1000, crawlConfig{coverageTarget: 0.95, maxPages: 10})

	c.pagesFetched.Store(9)
	assert.False(t, c.budgetSpent())

	c.pagesFetched.Store(10)
	assert.True(t, c.budgetSpent(), "SCRAPE_MAX_PAGES must bound the whole crawl, not one view")
}

func TestBudgetSpentIsUnboundedByDefault(t *testing.T) {
	c := newTestCrawler(1000, crawlConfig{coverageTarget: 0.95})
	c.record([]models.Asset{asset("a")}, nil, 0)

	assert.False(t, c.budgetSpent(), "unbounded unless SCRAPE_MAX_PAGES is set")
}

func TestCoverageIsZeroWhenTotalIsUnknown(t *testing.T) {
	c := newTestCrawler(0, crawlConfig{coverageTarget: 0.95})
	c.record([]models.Asset{asset("a")}, nil, 0)

	assert.Equal(t, 0.0, c.coverage(), "must not divide by zero")
}

func TestRankForKeepsRootRankingAheadOfSliceRanking(t *testing.T) {
	// InvPopularity drives search relevance. Root page numbers are a genuine
	// global popularity rank; page 3 of tag-fonts is not comparable to page 3
	// of tag-pixel-art, so slice-only assets must sort behind everything the
	// root view ranked.
	c := newTestCrawler(100, crawlConfig{})
	c.maxRootRank = 200

	assetRoot := fetcher.Slice{Catalog: fetcher.CatalogAssets}
	slice := fetcher.Slice{Catalog: fetcher.CatalogAssets, Tags: []string{"fonts"}}

	assert.EqualValues(t, 3, c.rankFor(assetRoot, 3), "root pages keep their true rank")
	assert.EqualValues(t, 203, c.rankFor(slice, 3), "slice pages rank after the whole root view")
	assert.Greater(t, c.rankFor(slice, 1), c.rankFor(assetRoot, 200),
		"the worst root-ranked asset still outranks the best slice-only one")
}

func TestSliceSpent(t *testing.T) {
	const window = 5
	threshold := 0.05 * 36 // SLICE_MIN_YIELD against a 36-item page

	tests := []struct {
		name   string
		yields []int
		want   bool
	}{
		{"window not yet full", []int{0, 0, 0}, false},
		{"productive slice", []int{36, 30, 28, 31, 20}, false},
		{"exhausted slice", []int{1, 0, 0, 1, 0}, true},
		{"marginal but above threshold", []int{2, 2, 2, 2, 2}, false},
		{"one dense page cannot rescue a spent slice", []int{8, 0, 0, 0, 0}, true},
		{"exactly at the threshold is not spent", []int{9, 0, 0, 0, 0}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, sliceSpent(tt.yields, window, threshold))
		})
	}
}

func TestLoadCrawlConfigDefaults(t *testing.T) {
	cfg := loadCrawlConfig()

	assert.Equal(t, 0.95, cfg.coverageTarget)
	assert.Equal(t, 0.05, cfg.minYield)
	assert.EqualValues(t, 0, cfg.maxPages, "unbounded unless SCRAPE_MAX_PAGES is set")

	// The floor has to sit below what a full crawl reaches, or the default
	// configuration rejects its own best result after six hours of work.
	assert.Less(t, cfg.coverageFloor, 0.89,
		"a full crawl reaches ~89%; a floor above that refuses every healthy run")
	assert.Equal(t, 0.75, cfg.coverageFloor)
}

func TestScrapeMaxPagesDisarmsThePublishFloor(t *testing.T) {
	// A deliberately truncated smoke-test run would otherwise always trip the
	// floor and refuse to store anything, which defeats its purpose.
	t.Setenv("SCRAPE_MAX_PAGES", "20")

	cfg := loadCrawlConfig()

	assert.EqualValues(t, 20, cfg.maxPages)
	assert.Equal(t, 0.0, cfg.coverageFloor)
}

func TestInvalidConfigFallsBackToDefaults(t *testing.T) {
	t.Setenv("COVERAGE_TARGET", "not-a-number")
	t.Setenv("TAG_CACHE_MAX_AGE", "yesterday")

	cfg := loadCrawlConfig()

	assert.Equal(t, 0.95, cfg.coverageTarget)
	assert.EqualValues(t, 168*60*60, int64(cfg.tagCacheMaxAge.Seconds()))
}

func TestRecordAccumulatesTagsAcrossSlices(t *testing.T) {
	// The whole point of item 1: an asset already collected under one tag must
	// still pick up the tags of every later slice it turns up in. The dedup
	// discards the asset, not the knowledge that it carries another tag.
	c := newTestCrawler(100, crawlConfig{})

	c.record([]models.Asset{asset("a"), asset("b")}, []string{"pixel-art"}, 0)
	c.record([]models.Asset{asset("a")}, []string{"sprites"}, 0)
	c.record([]models.Asset{asset("a")}, []string{"pixel-art"}, 0) // repeat, must not duplicate

	c.attachTags()

	var got models.Asset
	for _, a := range c.assets {
		if a.GameId == "a" {
			got = a
		}
	}
	assert.Equal(t, []string{"pixel-art", "sprites"}, got.Tags,
		"tags accumulate, deduplicate, and come out sorted")
}

func TestAttachTagsLeavesUntaggedAssetsAlone(t *testing.T) {
	c := newTestCrawler(100, crawlConfig{})
	c.record([]models.Asset{asset("a")}, nil, 0)
	c.attachTags()

	assert.Empty(t, c.assets[0].Tags, "the root view carries no tag to attribute")
}

func TestRecordCountsOnlyFirstSightingWhileStillTakingTags(t *testing.T) {
	c := newTestCrawler(100, crawlConfig{})

	assert.Equal(t, 1, c.record([]models.Asset{asset("a")}, []string{"x"}, 0))
	assert.Equal(t, 0, c.record([]models.Asset{asset("a")}, []string{"y"}, 0),
		"a repeat sighting yields nothing new, or a spent slice would look productive")

	c.attachTags()
	assert.Equal(t, []string{"x", "y"}, c.assets[0].Tags)
}

func TestRecencyIsRecordedOnlyFromTheNewestRootView(t *testing.T) {
	// A page number means "how new" only in the untagged newest view. Page 3 of
	// the newest fonts and page 3 of the newest pixel-art describe two different
	// sets, so a rank taken from either would order assets by nothing.
	c := newTestCrawler(100, crawlConfig{})

	c.record([]models.Asset{asset("a")}, []string{"fonts"}, 0)
	assert.Empty(t, c.recency, "a tagged or differently-sorted slice says nothing about recency")

	c.record([]models.Asset{asset("a"), asset("b")}, nil, 4)
	assert.Equal(t, map[string]int64{"a": 4, "b": 4}, c.recency)
}

func TestAnEarlierRecencySightingWins(t *testing.T) {
	// The same asset can appear twice if the view shifts under a long crawl.
	// The lower page is the newer position, and taking the later one would
	// quietly demote it.
	c := newTestCrawler(100, crawlConfig{})

	c.record([]models.Asset{asset("a")}, nil, 9)
	c.record([]models.Asset{asset("a")}, nil, 2)
	assert.Equal(t, int64(2), c.recency["a"])

	c.record([]models.Asset{asset("a")}, nil, 6)
	assert.Equal(t, int64(2), c.recency["a"], "a later sighting must not push it back")
}

func TestStampFirstSeenMarksOnlyGenuineNewcomers(t *testing.T) {
	previous := []models.Asset{
		{GameId: "old-stamped", FirstSeen: time.Unix(1000, 0)},
		{GameId: "old-stock"}, // FirstSeen zero: predates the feature
	}
	publishedAt := time.Unix(5000, 0)
	current := []models.Asset{
		{GameId: "old-stamped"},
		{GameId: "old-stock"},
		{GameId: "brand-new"},
	}

	stampFirstSeen(nil, previous, current, publishedAt)

	byID := map[string]models.Asset{}
	for _, a := range current {
		byID[a.GameId] = a
	}
	assert.Equal(t, time.Unix(1000, 0), byID["old-stamped"].FirstSeen,
		"a non-zero FirstSeen must carry forward unchanged")
	assert.True(t, byID["old-stock"].FirstSeen.IsZero(),
		"old stock with no recorded FirstSeen must never be relabeled as new")
	assert.Equal(t, publishedAt, byID["brand-new"].FirstSeen,
		"only an id absent from the previous publish is a genuine newcomer")
}

func TestStampFirstSeenWithNoPreviousPublishMarksEverythingNew(t *testing.T) {
	// The very first publish has nothing to diff against.
	publishedAt := time.Unix(9000, 0)
	current := []models.Asset{{GameId: "a"}, {GameId: "b"}}

	stampFirstSeen(nil, nil, current, publishedAt)

	for _, a := range current {
		assert.Equal(t, publishedAt, a.FirstSeen)
	}
}

func TestAnAssetMissedByOneCrawlKeepsItsFirstSeen(t *testing.T) {
	original := time.Unix(1000, 0)
	crawl1 := []models.Asset{{GameId: "a"}, {GameId: "b"}}
	known := stampFirstSeen(nil, nil, crawl1, original)

	// Crawl 2 misses "a". The previous publish (crawl 1's assets) had it,
	// but crawl 3's previous publish (crawl 2's assets) will not.
	crawl2 := []models.Asset{{GameId: "b"}}
	known = stampFirstSeen(known, crawl1, crawl2, time.Unix(2000, 0))
	assert.Equal(t, 1, known["a"].Missed)

	crawl3 := []models.Asset{{GameId: "a"}, {GameId: "b"}}
	known = stampFirstSeen(known, crawl2, crawl3, time.Unix(3000, 0))

	assert.Equal(t, original, crawl3[0].FirstSeen, "seen again after one miss: not new")
	assert.Equal(t, 0, known["a"].Missed, "a sighting resets the count")
}

func TestAnAssetIsForgottenOnlyAfterSixConsecutiveMisses(t *testing.T) {
	known := stampFirstSeen(nil, nil, []models.Asset{{GameId: "a"}, {GameId: "b"}}, time.Unix(1000, 0))
	for i := 1; i <= firstSeenForgetAfter; i++ {
		known = stampFirstSeen(known, nil, []models.Asset{{GameId: "b"}}, time.Unix(1000+int64(i), 0))
		if i < firstSeenForgetAfter {
			assert.Contains(t, known, "a", "still remembered after %d misses", i)
		}
	}
	assert.NotContains(t, known, "a")
	assert.Contains(t, known, "b")
}

func TestACorruptMapDoesNotRestampTheCatalog(t *testing.T) {
	// A map that failed to parse reaches stampFirstSeen as nil; assets.json
	// still carries every FirstSeen, so nothing existing becomes new.
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, os.WriteFile(filepath.Join(storage.Dir(), storage.FirstSeenFileName), []byte("{not json"), 0o644))

	known, err := storage.GetFirstSeen()
	require.Error(t, err)
	assert.Nil(t, known)
	matches, _ := filepath.Glob(filepath.Join(storage.Dir(), storage.FirstSeenFileName+".corrupt-*"))
	assert.Len(t, matches, 1, "the damaged file is kept for inspection")

	previous := []models.Asset{{GameId: "a", FirstSeen: time.Unix(1000, 0)}, {GameId: "b", FirstSeen: time.Unix(1500, 0)}}
	current := []models.Asset{{GameId: "a"}, {GameId: "b"}, {GameId: "c"}}
	stampFirstSeen(known, previous, current, time.Unix(9000, 0))

	assert.Equal(t, time.Unix(1000, 0), current[0].FirstSeen)
	assert.Equal(t, time.Unix(1500, 0), current[1].FirstSeen)
	assert.Equal(t, time.Unix(9000, 0), current[2].FirstSeen, "only the real newcomer is stamped")
}

func TestFirstSeenMapRoundTripsAndKeepsZeroStamps(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	_, err := storage.GetFirstSeen()
	require.ErrorIs(t, err, os.ErrNotExist)

	m := storage.FirstSeenMap{"a": {FirstSeen: time.Unix(1000, 0)}, "old": {}}
	require.NoError(t, storage.PutFirstSeen(m))
	got, err := storage.GetFirstSeen()
	require.NoError(t, err)
	assert.True(t, got["old"].FirstSeen.IsZero(), "old stock stays unknown")
	assert.True(t, got["a"].FirstSeen.Equal(time.Unix(1000, 0)))
}

func TestRecencyIsStampedOntoAssetsAtTheEnd(t *testing.T) {
	// Held in a side map during the crawl, exactly like tags, because most
	// sightings are duplicates and rewriting the asset each time is wasted work.
	c := newTestCrawler(100, crawlConfig{})
	c.record([]models.Asset{asset("a"), asset("b")}, nil, 0)
	c.record([]models.Asset{asset("b")}, nil, 3)

	c.attachRecency()

	assert.Equal(t, int64(0), c.assets[0].InvRecency)
	assert.Equal(t, int64(3), c.assets[1].InvRecency)
	// An asset with no rank must sort after every asset that has one.
	assert.Greater(t, c.assets[0].RecencyRank(), c.assets[1].RecencyRank())
}

func TestDecideCrawlActionStartsTheFirstCrawlWithNoData(t *testing.T) {
	// hasData is false exactly when publishedAge found no assets.json on a
	// fresh DATA_DIR - previously this left the first crawl to a separate
	// bootstrap sidecar; startScrape's CompareAndSwap guard already prevents
	// two crawls racing for the index directory, so scheduleCrawls can just
	// start it itself regardless of age or interval.
	assert.Equal(t, actionCrawl, decideCrawlAction(false, 0, time.Hour))
	assert.Equal(t, actionCrawl, decideCrawlAction(false, 999*time.Hour, time.Hour))
}

func TestDecideCrawlActionRebuildsOnlyOnceStale(t *testing.T) {
	assert.Equal(t, actionNone, decideCrawlAction(true, 30*time.Minute, time.Hour),
		"an index younger than the interval must not trigger a rebuild")
	assert.Equal(t, actionCrawl, decideCrawlAction(true, time.Hour, time.Hour),
		"age equal to the interval is due, not merely close")
	assert.Equal(t, actionCrawl, decideCrawlAction(true, 2*time.Hour, time.Hour))
}

func TestBackoffDelayProgression(t *testing.T) {
	const interval = 168 * time.Hour

	assert.Equal(t, 15*time.Minute, backoffDelay(1, interval))
	assert.Equal(t, time.Hour, backoffDelay(2, interval))
	assert.Equal(t, 6*time.Hour, backoffDelay(3, interval))
	assert.Equal(t, interval, backoffDelay(4, interval),
		"a failure this persistent falls back to the normal crawl cadence")
	assert.Equal(t, interval, backoffDelay(5, interval),
		"it must not keep growing past the crawl interval")
}

func TestCheckCoverageFloorRejectsBelowFloor(t *testing.T) {
	err := checkCoverageFloor(0.74, 0.75)
	require.Error(t, err, "a run that stalled must not replace a good index with a worse one")
	assert.Contains(t, err.Error(), "74.0%")
	assert.Contains(t, err.Error(), "75.0%")
}

func TestCheckCoverageFloorAllowsAtOrAboveFloor(t *testing.T) {
	assert.NoError(t, checkCoverageFloor(0.75, 0.75), "exactly at the floor must proceed, not just above it")
	assert.NoError(t, checkCoverageFloor(0.89, 0.75))
}

func TestBackoffDelayNeverExceedsAShortInterval(t *testing.T) {
	// A short CRAWL_INTERVAL configured for testing must not be defeated by a
	// backoff step longer than the interval itself.
	const interval = 5 * time.Minute

	assert.Equal(t, interval, backoffDelay(1, interval))
	assert.Equal(t, interval, backoffDelay(3, interval))
	assert.Equal(t, interval, backoffDelay(4, interval))
}

func TestFirstSeenHistoryLostIsFlaggedOnlyWhenAnIndexWasAlreadyPublished(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assert.False(t, firstSeenHistoryLost(nil, nil), "no index yet: a genuine first run")

	require.NoError(t, os.MkdirAll(storage.IndexPath(), 0o755))
	assert.True(t, firstSeenHistoryLost(nil, nil), "an index but no history anywhere")
	assert.False(t, firstSeenHistoryLost(storage.FirstSeenMap{"a": {}}, nil), "the map survived")
	assert.False(t, firstSeenHistoryLost(nil, []models.Asset{{GameId: "a"}}), "assets.json survived")
}

// TestRatesArePublishedOnlyWithTheIndexTheyPriced pins the order of a publish.
// The webserver prices its in-memory orderings from rates.json and opens the
// index the crawl built, so a crawl whose publish fails must leave the old
// rates in place, and one that succeeds must have replaced them by the time
// assets.json (the reload trigger) is written.
func TestRatesArePublishedOnlyWithTheIndexTheyPriced(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	oldRates := money.Fallback()
	oldRates.Date = "2020-01-01"
	require.NoError(t, storage.PutRates(oldRates))
	newRates := money.Fallback()
	newRates.Date = "2026-10-31"

	origSource, origPublish := ratesSource, publishIndex
	t.Cleanup(func() { ratesSource, publishIndex = origSource, origPublish })
	ratesSource = func() money.Rates { return newRates }

	assets := []models.Asset{{GameId: "1", Title: "A", Price: "$3", InvPopularity: 1}}

	publishIndex = func() error { return errors.New("rename failed") }
	require.Error(t, publishCrawl(assets, nil, nil))
	got, err := storage.GetRates()
	require.NoError(t, err)
	assert.Equal(t, "2020-01-01", got.Date, "a failed publish leaves the old index's rates")
	_, err = os.Stat(storage.IndexPath())
	assert.True(t, os.IsNotExist(err))

	publishIndex = func() error {
		// By now the new rates must not be stored yet, and are by the time
		// assets.json is written.
		mid, err := storage.GetRates()
		require.NoError(t, err)
		assert.Equal(t, "2020-01-01", mid.Date, "rates are not stored before the index is published")
		return storage.PublishIndex()
	}
	require.NoError(t, publishCrawl(assets, nil, nil))
	got, err = storage.GetRates()
	require.NoError(t, err)
	assert.Equal(t, "2026-10-31", got.Date)
	_, err = os.Stat(filepath.Join(os.Getenv("DATA_DIR"), storage.DataFileName))
	assert.NoError(t, err, "assets.json is written after the rates")
}
