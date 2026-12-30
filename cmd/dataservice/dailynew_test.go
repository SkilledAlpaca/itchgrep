package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assetBase keeps the ids of the asset view apart from the games', since a test
// serves both views and the catalog is keyed by link.
const assetBase = 500_000_000

// dailyWorld is a made-up site for the daily read: the data directory, the probe
// of a browse page, and the browse pages of each newest view, served by ids.
type dailyWorld struct {
	mu    sync.Mutex
	asked map[fetcher.Catalog][]int64
	calls atomic.Int64
	fail  func(cat fetcher.Catalog, page int64) bool
	ids   func(cat fetcher.Catalog, page int64) []uint64
}

func newDailyWorld(t *testing.T) *dailyWorld {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("LIGHT_CRAWL", "true")
	t.Setenv("DAILY_NEW", "true")
	t.Setenv("GAME_TAGS_MAX_PAGES", "0")
	w := &dailyWorld{asked: map[fetcher.Catalog][]int64{}}
	w.ids = func(cat fetcher.Catalog, page int64) []uint64 {
		return shifted(cat, descending(10_000_000-100*uint64(page)))
	}

	origProbe := lightProbe
	lightProbe = func(context.Context) (int64, int64, error) { return 1_000_000, 36, nil }
	prevTimeout := storage.CatalogOpenTimeout
	t.Cleanup(func() {
		lightProbe = origProbe
		storage.CatalogOpenTimeout = prevTimeout
	})
	withBrowsePages(t, func(s fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome) {
		w.calls.Add(1)
		w.mu.Lock()
		w.asked[s.Catalog] = append(w.asked[s.Catalog], page)
		w.mu.Unlock()
		if w.fail != nil && w.fail(s.Catalog, page) {
			return nil, fetcher.FetchFailed
		}
		return numbered(w.ids(s.Catalog, page)...), fetcher.FetchOK
	})
	return w
}

// shifted moves the ids of the asset view above the games'.
func shifted(cat fetcher.Catalog, ids []uint64) []uint64 {
	if cat != fetcher.CatalogAssets {
		return ids
	}
	out := make([]uint64, len(ids))
	for i, id := range ids {
		out[i] = id + assetBase
	}
	return out
}

func (w *dailyWorld) pagesAsked(cat fetcher.Catalog) []int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]int64(nil), w.asked[cat]...)
}

func setDailyState(t *testing.T, s storage.DailyState) {
	t.Helper()
	require.NoError(t, storage.PutDaily(s))
}

func dailyState(t *testing.T) storage.DailyState {
	t.Helper()
	s, err := storage.GetDaily()
	require.NoError(t, err)
	return s
}

func catalogRecords(t *testing.T) map[string]storage.CatalogRecord {
	t.Helper()
	out := map[string]storage.CatalogRecord{}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		return c.EachRecord(func(rec storage.CatalogRecord, _ bool) error {
			out[rec.ID] = rec
			return nil
		})
	}))
	return out
}

var dailyNow = time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)

func TestADailyReadStopsAtTheMarkWithLateDraftsOnTop(t *testing.T) {
	w := newDailyWorld(t)
	drafts := []uint64{12, 14, 15, 17, 21, 22, 23, 25, 26, 28}
	w.ids = func(cat fetcher.Catalog, page int64) []uint64 {
		ids := descending(20000 - 100*uint64(page))
		if page == 1 {
			copy(ids[:10], drafts)
		}
		return shifted(cat, ids)
	}
	setDailyState(t, storage.DailyState{Views: map[string]storage.DailyView{
		"games":       {Mark: 19300, At: dailyNow.Add(-24 * time.Hour)},
		"game-assets": {Mark: 19300 + assetBase, At: dailyNow.Add(-24 * time.Hour)},
	}})

	res := realDailyRead(dailyNow)

	assert.ElementsMatch(t, []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, w.pagesAsked(fetcher.CatalogGames), "page 1's drafts do not stop it; the first batch whose median is under the mark is pages 7 and 8, and pages 9 and 10 are the second in a row")
	assert.ElementsMatch(t, []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, w.pagesAsked(fetcher.CatalogAssets))
	assert.True(t, res.complete())
	assert.Len(t, catalogRecords(t), 2*10*36, "every listing of both views is stored, the batches that stopped it included")
}

func TestADailyReadWithNoMarkReadsAllTwoHundredPages(t *testing.T) {
	w := newDailyWorld(t)

	realDailyRead(dailyNow)

	assert.Len(t, w.pagesAsked(fetcher.CatalogGames), fetcher.MaxPagesPerView)
	assert.Len(t, w.pagesAsked(fetcher.CatalogAssets), fetcher.MaxPagesPerView)
}

func TestADailyReadSavesTheMedianOfPageOneAndTheTime(t *testing.T) {
	w := newDailyWorld(t)
	w.ids = func(cat fetcher.Catalog, page int64) []uint64 {
		if page == 1 {
			return shifted(cat, []uint64{100, 101, 102, 103, 104})
		}
		return nil
	}

	res := realDailyRead(dailyNow)

	s := dailyState(t)
	assert.True(t, res.complete())
	assert.EqualValues(t, 102, s.Views["games"].Mark)
	assert.EqualValues(t, 102+assetBase, s.Views["game-assets"].Mark)
	assert.True(t, dailyNow.Equal(s.Views["games"].At))
	assert.True(t, dailyNow.Equal(s.TriedAt))
}

func TestAFailedViewKeepsItsMarkAndTheOtherViewMoves(t *testing.T) {
	w := newDailyWorld(t)
	w.ids = func(cat fetcher.Catalog, page int64) []uint64 {
		return shifted(cat, descending(20000-100*uint64(page)))
	}
	w.fail = func(cat fetcher.Catalog, page int64) bool { return cat == fetcher.CatalogGames && page == 3 }
	old := dailyNow.Add(-24 * time.Hour)
	setDailyState(t, storage.DailyState{Views: map[string]storage.DailyView{"games": {Mark: 19300, At: old}, "game-assets": {Mark: 19300 + assetBase, At: old}}})

	res := realDailyRead(dailyNow)

	s := dailyState(t)
	assert.False(t, res.complete())
	assert.EqualValues(t, 19300, s.Views["games"].Mark, "a view with a page that did not read keeps its mark, so the next read covers the gap")
	assert.True(t, old.Equal(s.Views["games"].At))
	assert.Greater(t, s.Views["game-assets"].Mark, uint64(19300+assetBase), "the other view moved")
	assert.True(t, dailyNow.Equal(s.Views["game-assets"].At))
	assert.Len(t, catalogRecords(t), 2*10*36-36, "what the failed view did read is stored")
}

func TestRepeatedFailuresStopADailyReadAndMoveNothing(t *testing.T) {
	w := newDailyWorld(t)
	w.fail = func(fetcher.Catalog, int64) bool { return true }
	old := dailyNow.Add(-24 * time.Hour)
	setDailyState(t, storage.DailyState{Views: map[string]storage.DailyView{"games": {Mark: 77, At: old}, "game-assets": {Mark: 88, At: old}}})

	res := realDailyRead(dailyNow)

	assert.EqualValues(t, 2*maxFailedBatches*newestBatch, w.calls.Load(), "five batches of two pages for each view, as a light run gives up")
	assert.False(t, res.complete())
	s := dailyState(t)
	assert.EqualValues(t, 77, s.Views["games"].Mark)
	assert.EqualValues(t, 88, s.Views["game-assets"].Mark)
	assert.True(t, dailyNow.Equal(s.TriedAt), "the attempt is kept, so it is not tried again at the next check")
	assert.Empty(t, catalogRecords(t))
}

func TestTheMarksMoveOnlyAfterTheListingsAreStored(t *testing.T) {
	w := newDailyWorld(t)
	_ = w
	storage.CatalogOpenTimeout = 100 * time.Millisecond
	held, err := storage.OpenCatalog()
	require.NoError(t, err)
	old := dailyNow.Add(-24 * time.Hour)
	setDailyState(t, storage.DailyState{Views: map[string]storage.DailyView{"games": {Mark: 77, At: old}, "game-assets": {Mark: 88, At: old}}})

	res := realDailyRead(dailyNow)

	assert.False(t, res.complete(), "the catalog is locked, so nothing could be stored")
	s := dailyState(t)
	assert.EqualValues(t, 77, s.Views["games"].Mark)
	assert.EqualValues(t, 88, s.Views["game-assets"].Mark)
	assert.True(t, old.Equal(s.Views["games"].At))

	require.NoError(t, held.Close())
	res = realDailyRead(dailyNow.Add(time.Hour))

	assert.True(t, res.complete())
	assert.NotEmpty(t, catalogRecords(t))
	assert.NotEqual(t, uint64(77), dailyState(t).Views["games"].Mark)
}

func TestADailyReadThatNeverPassesItsMarkWarns(t *testing.T) {
	newDailyWorld(t)
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	setDailyState(t, storage.DailyState{Views: map[string]storage.DailyView{"games": {Mark: 1, At: dailyNow.Add(-24 * time.Hour)}}})

	realDailyRead(dailyNow)

	assert.Equal(t, 1, strings.Count(logs.String(), "page 200 was reached without passing the mark 1"), "the games view has a mark it never passed, the asset view has none and reads all pages by design")
	assert.Contains(t, logs.String(), "listings may have been missed")
}

func TestADailyReadStoresNewListingsAsFoundWithoutTags(t *testing.T) {
	w := newDailyWorld(t)
	w.ids = func(cat fetcher.Catalog, page int64) []uint64 {
		if page == 1 {
			return shifted(cat, []uint64{5001, 5002, 5003})
		}
		return nil
	}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, _, err := c.PutSighted([]storage.CatalogRecord{{Link: "https://a5001.itch.io/p", ID: "5001", Title: "Pack 5001", Category: "games", Slugs: "rpg"}}, dailyNow.Add(-time.Hour))
		return err
	}))

	realDailyRead(dailyNow)

	recs := catalogRecords(t)
	assert.Equal(t, "rpg", recs["5001"].Slugs, "a root newest view gives no tags and the stored ones stay")
	assert.True(t, recs["5002"].IsFound())
	assert.Equal(t, "games", recs["5002"].Category)
	assert.Equal(t, "game-assets", recs[fmt.Sprint(uint64(5002+assetBase))].Category)
}

func TestADailyReadNeverReplacesAPageReading(t *testing.T) {
	w := newDailyWorld(t)
	w.ids = func(cat fetcher.Catalog, page int64) []uint64 {
		if page == 1 {
			return shifted(cat, []uint64{5001})
		}
		return nil
	}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		return c.SaveResults([]storage.CatalogResult{{Link: "https://a5001.itch.io/p", Rec: storage.CatalogRecord{ID: "5001", Title: "Read from its page", Category: "games", Outcome: storage.CatalogOK, Ratings: 9}}})
	}))

	realDailyRead(dailyNow)

	rec := catalogRecords(t)["5001"]
	assert.Equal(t, "Read from its page", rec.Title)
	assert.Equal(t, 9, rec.Ratings)
	assert.Equal(t, storage.CatalogSourcePage, rec.Source)
	assert.True(t, rec.IsFound(), "only the mark is set")
}

func TestADailyReadPublishesNothing(t *testing.T) {
	w := newDailyWorld(t)
	_ = w
	seedPublished(t, assetEntries("old", 3), gameEntries("g", 2))
	before, err := os.ReadFile(filepath.Join(storage.Dir(), storage.DataFileName))
	require.NoError(t, err)
	origPublish := publishIndex
	t.Cleanup(func() { publishIndex = origPublish })
	publishIndex = func() error { t.Error("a daily read must not publish an index"); return nil }
	origBuild := buildIndex
	t.Cleanup(func() { buildIndex = origBuild })
	buildIndex = func(storage.AssetSource, money.Rates) (int, error) {
		t.Error("a daily read must not build an index")
		return 0, nil
	}

	require.NoError(t, fetchAndStoreDaily())

	after, err := os.ReadFile(filepath.Join(storage.Dir(), storage.DataFileName))
	require.NoError(t, err)
	assert.Equal(t, before, after)
	history, _ := storage.GetHistory()
	assert.Empty(t, history, "no crawl record either")
	assert.NotEmpty(t, catalogRecords(t))
}

func TestABusyCatalogIsNoFailureForADailyRead(t *testing.T) {
	w := newDailyWorld(t)
	unlock, ok, err := storage.LockCatalogScan()
	require.NoError(t, err)
	require.True(t, ok)
	defer unlock()
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	err = fetchAndStoreDaily()

	assert.ErrorIs(t, err, errCatalogBusy)
	assert.Zero(t, w.calls.Load(), "nothing is requested while a scan holds the catalog")
	failures, _, retry := nextAfterCrawl(err, 0, time.Hour)
	assert.Zero(t, failures)
	assert.True(t, retry)

	var busyLogged time.Time
	runScheduledDaily(&busyLogged)
	runScheduledDaily(&busyLogged)
	waitForIdle(t)
	assert.NotContains(t, logs.String(), "Daily read failed")
	assert.Equal(t, 1, strings.Count(logs.String(), "Daily read: a catalog scan holds the catalog"), "said once, not at every check")
}

func TestWeeklyGoesBeforeDailyWhenBothAreDue(t *testing.T) {
	week := 7 * 24 * time.Hour
	assert.Equal(t, actionCrawl, decideTickAction(true, 8*24*time.Hour, week, true), "the weekly run is due, so it runs and does the daily read as its first step")
	assert.Equal(t, actionDaily, decideTickAction(true, 2*24*time.Hour, week, true))
	assert.Equal(t, actionNone, decideTickAction(true, 2*24*time.Hour, week, false))
	assert.Equal(t, actionCrawl, decideTickAction(false, 0, week, true), "no data: the first crawl, never a daily read")
}

func TestWhenADailyReadIsDue(t *testing.T) {
	keys := dailyViewKeys()
	both := func(at time.Time) map[string]storage.DailyView {
		return map[string]storage.DailyView{keys[0]: {At: at}, keys[1]: {At: at}}
	}
	assert.True(t, dailyDue(storage.DailyState{}, dailyNow), "never read")
	assert.False(t, dailyDue(storage.DailyState{Views: both(dailyNow.Add(-23 * time.Hour))}, dailyNow))
	assert.True(t, dailyDue(storage.DailyState{Views: both(dailyNow.Add(-24 * time.Hour))}, dailyNow))
	oneOld := both(dailyNow.Add(-time.Hour))
	oneOld[keys[1]] = storage.DailyView{At: dailyNow.Add(-30 * time.Hour)}
	assert.True(t, dailyDue(storage.DailyState{Views: oneOld}, dailyNow), "the oldest view counts")
	assert.False(t, dailyDue(storage.DailyState{Views: oneOld, TriedAt: dailyNow.Add(-time.Hour)}, dailyNow), "a read that did not complete waits six hours")
	assert.True(t, dailyDue(storage.DailyState{Views: oneOld, TriedAt: dailyNow.Add(-7 * time.Hour)}, dailyNow))
}

func TestEverythingIsOffWhileLightCrawlIsOff(t *testing.T) {
	w := newDailyWorld(t)
	t.Setenv("LIGHT_CRAWL", "false")
	t.Setenv("DAILY_NEW", "true")
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 2))
	quickScheduler(t)
	origLight := lightDaily
	t.Cleanup(func() { lightDaily = origLight })
	lightDaily = func(time.Time) dailyResult { t.Error("the daily read ran with LIGHT_CRAWL off"); return dailyResult{} }

	cfg := loadCrawlConfig()
	assert.False(t, dailyEnabled(cfg))
	assert.False(t, dailyIsDue(cfg, dailyNow), "no daily read is due, whatever the state")
	stop := runScheduler(t, time.Hour)
	time.Sleep(200 * time.Millisecond)
	stop()

	assert.Zero(t, w.calls.Load(), "the scheduler made no request")
	_, err := os.Stat(filepath.Join(storage.Dir(), storage.DailyFileName))
	assert.True(t, os.IsNotExist(err), "and kept no daily state")
	_, err = os.Stat(storage.CatalogPath())
	assert.True(t, os.IsNotExist(err), "and made no catalog")
}

func TestDailyNewDefaultsOnAndNeedsLightCrawl(t *testing.T) {
	t.Setenv("LIGHT_CRAWL", "")
	t.Setenv("DAILY_NEW", "")
	cfg := loadCrawlConfig()
	assert.True(t, cfg.dailyNew)
	assert.False(t, dailyEnabled(cfg), "LIGHT_CRAWL is off by default")

	t.Setenv("LIGHT_CRAWL", "true")
	assert.True(t, dailyEnabled(loadCrawlConfig()), "LIGHT_CRAWL alone turns both on")

	t.Setenv("DAILY_NEW", "false")
	assert.False(t, dailyEnabled(loadCrawlConfig()))
}

func TestTheSchedulerRunsADueDailyReadAlone(t *testing.T) {
	quickScheduler(t)
	w := newDailyWorld(t)
	t.Setenv("GAME_TAGS_MAX_PAGES", "0")
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 2))
	origAssets := crawlAssetsPhase
	t.Cleanup(func() { crawlAssetsPhase = origAssets })
	crawlAssetsPhase = func(crawlConfig) (crawlResult, error) { return crawlResult{}, fmt.Errorf("no crawl is due") }

	stop := runScheduler(t, 24*time.Hour*7)
	require.Eventually(t, func() bool { return dailyState(t).Views["games"].Mark > 0 }, 10*time.Second, 10*time.Millisecond, "the daily read never ran")
	stop()

	assert.Len(t, w.pagesAsked(fetcher.CatalogGames), fetcher.MaxPagesPerView)
	history, _ := storage.GetHistory()
	assert.Empty(t, history, "a daily read is no crawl")
}

// ----- the weekly game tag views -----

func gameTagWorld(t *testing.T, tags ...string) (*dailyWorld, *crawler) {
	t.Helper()
	w := newDailyWorld(t)
	var ts []models.Tag
	for i, slug := range tags {
		ts = append(ts, models.Tag{Slug: slug, Count: int64(7200 - i), Catalog: models.KindGames})
	}
	require.NoError(t, storage.PutTags(ts))
	origBudget := weeklyGameTagPages
	t.Cleanup(func() { weeklyGameTagPages = origBudget })
	return w, newLightCrawler(crawlConfig{coverageTarget: 0.95}, 36, 100000, 1, 0, 8)
}

// tagBase is a number of ids that belong to one tag's view, so a test can tell the
// views apart by the listings they hold.
func tagBase(slug string) uint64 { return uint64(slug[0]-'a'+1) * 1_000_000 }

func TestGameTagViewsStopAtTheLastWeeklyMarkAndKeepTheTagOfEachView(t *testing.T) {
	w, c := gameTagWorld(t, "rpg", "puzzle")
	var mu sync.Mutex
	asked := map[string][]int64{}
	origFetch := fetchBrowsePage
	t.Cleanup(func() { fetchBrowsePage = origFetch })
	fetchBrowsePage = func(_ context.Context, s fetcher.Slice, page, _ int64) ([]models.Asset, fetcher.FetchOutcome, error) {
		assert.Equal(t, fetcher.CatalogGames, s.Catalog)
		assert.Equal(t, fetcher.SortNewest, s.Sort)
		mu.Lock()
		asked[s.Tags[0]] = append(asked[s.Tags[0]], page)
		mu.Unlock()
		// The pages hold the same listings in both views: 20,000 down by 100 a page.
		a := numbered(descending(20000 - 100*uint64(page))...)
		for i := range a {
			a[i].Kind = models.KindGames
		}
		return a, fetcher.FetchOK, nil
	}
	_ = w
	lastWeek := storage.DailyView{Mark: 19300, At: dailyNow.Add(-7 * 24 * time.Hour)}
	setDailyState(t, storage.DailyState{Tags: map[string]storage.DailyView{"rpg": lastWeek, "puzzle": lastWeek}})

	res := realGameTagViews(c, dailyNow)

	assert.True(t, res.complete)
	assert.ElementsMatch(t, []int64{1, 2, 3, 4, 5, 6, 7, 8}, asked["rpg"])
	assert.ElementsMatch(t, []int64{1, 2, 3, 4, 5, 6, 7, 8}, asked["puzzle"])
	recs := catalogRecords(t)
	require.Len(t, recs, 8*36, "the same listing in two views is one record")
	for _, rec := range recs {
		assert.Equal(t, "puzzle rpg", rec.Slugs, "the union of the tags of the views that showed it")
		assert.True(t, rec.IsFound())
	}
	page1 := median(descending(20000 - 100))
	for _, slug := range []string{"rpg", "puzzle"} {
		assert.EqualValues(t, page1, dailyState(t).Tags[slug].Mark, "%s: the mark moves to page 1 of its own view, as that read saw it", slug)
		assert.True(t, dailyNow.Equal(dailyState(t).Tags[slug].At))
	}
	assert.EqualValues(t, 2*8, c.gameTagPages)
}

func TestGameTagViewsWithNoMarkReadEightPagesEach(t *testing.T) {
	w, c := gameTagWorld(t, "rpg")

	res := realGameTagViews(c, dailyNow)

	assert.True(t, res.complete)
	assert.Len(t, w.pagesAsked(fetcher.CatalogGames), fetcher.LightNoMarkPages)
}

func TestGameTagViewsStopAtTheirBudgetAndLeaveTheMarkAlone(t *testing.T) {
	w, c := gameTagWorld(t, "rpg", "puzzle", "action", "arcade")
	weeklyGameTagPages = 20
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	res := realGameTagViews(c, dailyNow)

	assert.True(t, res.budgetReached)
	assert.False(t, res.complete)
	assert.EqualValues(t, 20, res.pages, "exactly the budget: two views of eight pages and the third cut at four")
	assert.Len(t, w.pagesAsked(fetcher.CatalogGames), 20)
	assert.EqualValues(t, 20, c.gameTagPages)
	assert.Contains(t, logs.String(), "the budget of 20 pages was reached")
	assert.Len(t, c.doneSlices, 2, "the cut view is not done")
	assert.Len(t, dailyState(t).Tags, 2, "a view that was read in full has its mark; the one cut by the budget and the ones not reached have none")
}

func TestGameTagViewsLeaveGamesMaxPagesAlone(t *testing.T) {
	_, c := gameTagWorld(t, "rpg")
	t.Setenv("GAMES_MAX_PAGES", "3")

	res := realGameTagViews(c, dailyNow)

	assert.EqualValues(t, fetcher.LightNoMarkPages, res.pages, "the sample's budget does not bound the weekly views")
}

func TestARestartReadsNoFinishedGameTagViewTwice(t *testing.T) {
	w, c := gameTagWorld(t, "aaa", "bbb", "ccc")
	var mu sync.Mutex
	asked := map[string]int{}
	failC := true
	origFetch := fetchBrowsePage
	t.Cleanup(func() { fetchBrowsePage = origFetch })
	fetchBrowsePage = func(_ context.Context, s fetcher.Slice, page, _ int64) ([]models.Asset, fetcher.FetchOutcome, error) {
		mu.Lock()
		asked[s.Tags[0]]++
		bad := failC && s.Tags[0] == "ccc"
		mu.Unlock()
		if bad {
			return nil, fetcher.FetchFailed, nil
		}
		a := numbered(descending(tagBase(s.Tags[0]) + 100)...)
		for i := range a {
			a[i].Kind = models.KindGames
		}
		return a, fetcher.FetchOK, nil
	}
	_ = w
	lastWeek := storage.DailyView{Mark: 1_000_000_000, At: dailyNow.Add(-7 * 24 * time.Hour)}
	setDailyState(t, storage.DailyState{Tags: map[string]storage.DailyView{"aaa": lastWeek, "bbb": lastWeek, "ccc": lastWeek}})

	first := realGameTagViews(c, dailyNow)

	assert.False(t, first.complete)
	assert.Equal(t, 2, asked["aaa"], "a view whose first batch is under the mark reads two pages")
	assert.Equal(t, 2, asked["bbb"])
	assert.Contains(t, c.doneSlices, "games/newest/tag-aaa")
	assert.Contains(t, c.doneSlices, "games/newest/tag-bbb")
	assert.NotContains(t, c.doneSlices, "games/newest/tag-ccc")
	spent := c.gameTagPages

	// The process restarts: a new crawler picks up the checkpoint the last
	// finished view wrote.
	failC = false
	again := newLightCrawler(crawlConfig{coverageTarget: 0.95}, 36, 100000, 1, 0, 8)
	again.resume(time.Hour)
	assert.Equal(t, spent, again.gameTagPages, "the budget spent comes back with the checkpoint")
	mu.Lock()
	asked = map[string]int{}
	mu.Unlock()

	second := realGameTagViews(again, dailyNow)

	assert.True(t, second.complete)
	assert.Zero(t, asked["aaa"], "a finished view is not read again")
	assert.Zero(t, asked["bbb"])
	assert.Equal(t, 2, asked["ccc"])
	assert.Equal(t, 2, second.doneBefore)
	for _, slug := range []string{"aaa", "bbb", "ccc"} {
		assert.EqualValues(t, median(descending(tagBase(slug)+100)), dailyState(t).Tags[slug].Mark, slug)
	}
}

// ----- the stored assets and games reach the weekly list -----

func foundRec(link, id, category, slugs string) storage.CatalogRecord {
	return storage.CatalogRecord{Link: link, ID: id, Title: "Found " + id, Category: category, Slugs: slugs, Author: "dev", Price: "$5.00"}
}

func TestStoredNewAssetsReachTheWeeklyListButScanOnlyAssetsDoNot(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, _, err := c.PutSighted([]storage.CatalogRecord{
			foundRec("https://dev.itch.io/found", "7000001", "game-assets", "fonts pixel-art"),
			foundRec("https://dev.itch.io/published", "7000002", "game-assets", ""),
			foundRec("https://dev.itch.io/sighted", "7000003", "game-assets", ""),
			foundRec("https://dev.itch.io/agame", "7000004", "games", ""),
			foundRec("https://dev.itch.io/dropped", "7000005", "game-assets", ""),
		}, dailyNow); err != nil {
			return err
		}
		if err := c.SaveResults([]storage.CatalogResult{{Link: "https://dev.itch.io/scanonly", Rec: storage.CatalogRecord{
			ID: "7000006", Title: "Only the scan knows it", Category: "game-assets", Outcome: storage.CatalogOK, Source: storage.CatalogSourcePage}}}); err != nil {
			return err
		}
		if _, err := c.AddLinks([]string{"https://dev.itch.io/dropped"}, 1); err != nil {
			return err
		}
		if _, err := c.FinishSitemap(1, 1, true, dailyNow); err != nil {
			return err
		}
		for gen := 2; gen <= 3; gen++ {
			if _, err := c.AddLinks([]string{"https://dev.itch.io/other"}, gen); err != nil {
				return err
			}
			if _, err := c.FinishSitemap(gen, 1, true, dailyNow); err != nil {
				return err
			}
		}
		return nil
	}))

	got := storedNewAssets(numbered(7000002), numbered(7000003), 201, nil, nil)

	require.Len(t, got, 1, "the found asset only: not the published or sighted ones, not a game, not the one the sitemap dropped, not the scan's own")
	a := got[0]
	assert.Equal(t, "7000001", a.GameId)
	assert.Equal(t, models.KindAssets, a.Kind)
	assert.EqualValues(t, 201, a.InvPopularity, "behind every asset the root view ranked")
	assert.Equal(t, []string{"fonts", "pixel-art"}, a.Tags)
	assert.Equal(t, "$5.00", a.Price)
}

func TestStoredNewAssetsWithNoCatalogAddNone(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assert.Empty(t, storedNewAssets(nil, nil, 1, nil, nil))
}

// dailyLightWorld is a light run with the daily features on and their network steps
// made up: the daily read and the game tag views do nothing.
func dailyLightWorld(t *testing.T, sighted []models.Asset) *lightWorld {
	t.Helper()
	w := fakeLight(t, sighted, nil)
	t.Setenv("DAILY_NEW", "true")
	origDaily, origViews := lightDaily, lightGameViews
	t.Cleanup(func() { lightDaily, lightGameViews = origDaily, origViews })
	lightDaily = func(time.Time) dailyResult { return dailyResult{} }
	lightGameViews = func(*crawler, time.Time) gameTagViewsResult { return gameTagViewsResult{} }
	return w
}

// median is the id in the middle of a sorted copy, as a page's mark is taken.
func median(ids []uint64) uint64 {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	return sorted[len(sorted)/2]
}

func TestTheWeeklyListHoldsTheFoundAssetsAndGamesAndNotTheScanOnlyOnes(t *testing.T) {
	dailyLightWorld(t, []models.Asset{{GameId: "7100001", Title: "Seen this week", Link: "https://dev.itch.io/seen", InvPopularity: 5}})
	seedPublished(t, assetEntries("old", 3), gameEntries("g", 2))
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, _, err := c.PutSighted([]storage.CatalogRecord{
			foundRec("https://dev.itch.io/found-asset", "7100002", "game-assets", ""),
			foundRec("https://dev.itch.io/found-game", "7100003", "games", "rpg"),
		}, dailyNow.Add(-time.Hour)); err != nil {
			return err
		}
		return c.SaveResults([]storage.CatalogResult{
			{Link: "https://dev.itch.io/scan-asset", Rec: storage.CatalogRecord{ID: "7100004", Title: "Scan only asset", Category: "game-assets", Outcome: storage.CatalogOK, Source: storage.CatalogSourcePage}},
			{Link: "https://dev.itch.io/scan-game", Rec: storage.CatalogRecord{ID: "7100005", Title: "Scan only game", Category: "games", Outcome: storage.CatalogOK, Source: storage.CatalogSourcePage}},
		})
	}))

	require.NoError(t, fetchAndStoreLight())

	assets, games := publishedKinds(t)
	assert.ElementsMatch(t, []string{"7100001", "7100002"}, newOnly(ids(assets), "old"), "the sighted asset and the stored one; the scan-only asset stays out")
	assert.Contains(t, ids(games), "7100003", "a new game the sitemap has not listed is published, not dropped as unlisted")
	assert.NotContains(t, ids(games), "7100005", "a game only the scan read, with no sitemap listing, stays out as before")
	var stored models.Asset
	for _, a := range assets {
		if a.GameId == "7100002" {
			stored = a
		}
	}
	assert.EqualValues(t, 201, stored.InvPopularity)
	rec := lastRecord(t)
	require.NotNil(t, rec.Check)
	assert.EqualValues(t, 2, rec.Check.DailyFound)
	assert.EqualValues(t, 2, rec.Check.DailyPublished)
}

// newOnly is ids without the ones that start with prefix.
func newOnly(all []string, prefix string) []string {
	var out []string
	for _, id := range all {
		if !strings.HasPrefix(id, prefix) {
			out = append(out, id)
		}
	}
	return out
}

func TestANewGameMissingFromTheSitemapIsKeptAndADroppedOneIsNot(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedCatalog(t, catSeed{id: "1"}, catSeed{id: "2"})
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, _, err := c.PutSighted([]storage.CatalogRecord{
			foundRec("https://dev.itch.io/brand-new", "9001", "games", ""),
			foundRec("https://dev.itch.io/dropped-later", "9002", "games", ""),
		}, dailyNow); err != nil {
			return err
		}
		if _, err := c.PutBrowse([]storage.CatalogRecord{{Link: "https://dev.itch.io/copy", ID: "9003", Title: "A copy of a published game", Category: "games"}}, dailyNow); err != nil {
			return err
		}
		// 9002 was in the sitemap once and then missed two complete reads.
		if _, err := c.AddLinks([]string{"https://dev.itch.io/dropped-later"}, 1); err != nil {
			return err
		}
		for gen := 2; gen <= 3; gen++ {
			if _, err := c.AddLinks([]string{catLink("1"), catLink("2")}, gen); err != nil {
				return err
			}
			if _, err := c.FinishSitemap(gen, 2, true, dailyNow.Add(time.Duration(gen)*time.Hour)); err != nil {
				return err
			}
		}
		return nil
	}))

	games, err := catalogGamesFor(nil, mergePolicy{})

	require.NoError(t, err)
	got := scannedIDs(games)
	assert.Contains(t, got, "9001", "a game no sitemap read has listed yet is merged")
	assert.NotContains(t, got, "9002", "a listing the sitemap dropped is not given a second life by being found")
	assert.NotContains(t, got, "9003", "a copy of the published dataset that the sitemap does not list is still not merged")
}

func TestTheWeeklyRunDoesTheDailyReadFirst(t *testing.T) {
	w := dailyLightWorld(t, assetEntries("a", 2))
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 2))
	var order []string
	inner := crawlLightPhase
	crawlLightPhase = func(cfg crawlConfig, part int, mark uint64) (lightRun, error) {
		order = append(order, "light")
		return inner(cfg, part, mark)
	}
	lightDaily = func(time.Time) dailyResult { order = append(order, "daily"); return dailyResult{} }
	lightGameViews = func(*crawler, time.Time) gameTagViewsResult {
		order = append(order, "tags")
		return gameTagViewsResult{}
	}

	require.NoError(t, fetchAndStoreLight())

	assert.Equal(t, []string{"daily", "light", "tags"}, order)
	assert.EqualValues(t, 1, w.lightCalls.Load())
}

func TestWithDailyNewOffALightRunIsWhatItWas(t *testing.T) {
	w := dailyLightWorld(t, assetEntries("a", 2))
	t.Setenv("DAILY_NEW", "false")
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 2))
	lightDaily = func(time.Time) dailyResult { t.Error("daily read"); return dailyResult{} }
	lightGameViews = func(*crawler, time.Time) gameTagViewsResult {
		t.Error("game tag views")
		return gameTagViewsResult{}
	}

	require.NoError(t, fetchAndStoreLight())

	assert.EqualValues(t, 1, w.lightCalls.Load())
	assert.Nil(t, lastRecord(t).Check)
	_, err := os.Stat(filepath.Join(storage.Dir(), storage.DailyFileName))
	assert.True(t, os.IsNotExist(err))
}

// ----- the weekly check -----

// checkWorld publishes n assets (ids 8000000 and up, the first untagged of them
// are the first untagged) and finds the first found of them in the catalog.
func checkWorld(t *testing.T, n, found, untagged int) {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	var assets []models.Asset
	for i := 0; i < n; i++ {
		a := numbered(uint64(8000000 + i))[0]
		if i >= untagged {
			a.Tags = []string{"fonts"}
		}
		assets = append(assets, a)
	}
	require.NoError(t, storage.PutAssets(assets))
	var recs []storage.CatalogRecord
	for i := 0; i < found; i++ {
		id := fmt.Sprint(8000000 + i)
		recs = append(recs, foundRec("https://dev.itch.io/f"+id, id, "game-assets", ""))
	}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, _, err := c.PutSighted(recs, dailyNow.Add(-24*time.Hour))
		return err
	}))
}

func freshDaily() storage.DailyState {
	at := dailyNow.Add(-6 * time.Hour)
	return storage.DailyState{Views: map[string]storage.DailyView{"games": {At: at}, "game-assets": {At: at}}}
}

func checkOf(t *testing.T, state storage.DailyState) *models.WeeklyCheck {
	t.Helper()
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	return weeklyCheck(checkInput{now: dailyNow, assetsBefore: 10, gamesBefore: 0}, state)
}

func TestTheWeeklyCheckOfAHealthyWeekHasNoWarning(t *testing.T) {
	checkWorld(t, 10, 10, 0)

	chk := checkOf(t, freshDaily())

	assert.Empty(t, chk.Warnings)
	assert.EqualValues(t, 10, chk.DailyFound)
	assert.EqualValues(t, 10, chk.DailyPublished)
	assert.EqualValues(t, 10, chk.AssetsAfter)
	assert.EqualValues(t, 10, chk.AssetsBefore)
	assert.InDelta(t, 6, chk.DailyAgeHours, 0.01)
}

func TestTheWeeklyCheckWarnsWhenUnder98PercentOfTheFindsArePublished(t *testing.T) {
	checkWorld(t, 100, 100, 0)
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, _, err := c.PutSighted([]storage.CatalogRecord{
			foundRec("https://dev.itch.io/lost1", "9100001", "game-assets", ""),
			foundRec("https://dev.itch.io/lost2", "9100002", "game-assets", ""),
			foundRec("https://dev.itch.io/lost3", "9100003", "game-assets", ""),
		}, dailyNow.Add(-time.Hour))
		return err
	}))

	chk := checkOf(t, freshDaily())

	assert.EqualValues(t, 103, chk.DailyFound)
	assert.EqualValues(t, 100, chk.DailyPublished)
	require.Len(t, chk.Warnings, 1, "100 of 103 is 97.1%")
	assert.Contains(t, chk.Warnings[0], "only 100 of the 103 new listings")
}

func TestTheWeeklyCheckDoesNotWarnAtExactly98Percent(t *testing.T) {
	checkWorld(t, 98, 98, 0)
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, _, err := c.PutSighted([]storage.CatalogRecord{
			foundRec("https://dev.itch.io/lost1", "9100001", "game-assets", ""),
			foundRec("https://dev.itch.io/lost2", "9100002", "game-assets", ""),
		}, dailyNow.Add(-time.Hour))
		return err
	}))

	chk := checkOf(t, freshDaily())

	assert.EqualValues(t, 100, chk.DailyFound)
	assert.Empty(t, chk.Warnings)
}

func TestTheWeeklyCheckWarnsWhenMoreThan20PercentOfTheNewListingsHaveNoTags(t *testing.T) {
	checkWorld(t, 10, 10, 3)

	chk := checkOf(t, freshDaily())

	require.Len(t, chk.Warnings, 1)
	assert.Contains(t, chk.Warnings[0], "3 of the 10 new published listings have no tags")
	assert.EqualValues(t, 3, chk.Untagged)
	assert.EqualValues(t, 3, chk.UntaggedNew)

	checkWorld(t, 10, 10, 2)
	assert.Empty(t, checkOf(t, freshDaily()).Warnings, "20% exactly is not over")
}

func TestTheWeeklyCheckCountsOldUntaggedListingsApartFromNewOnes(t *testing.T) {
	checkWorld(t, 10, 2, 8)

	chk := checkOf(t, freshDaily())

	assert.EqualValues(t, 8, chk.Untagged)
	assert.EqualValues(t, 2, chk.UntaggedNew)
	assert.Len(t, chk.Warnings, 1, "both new listings have no tags")
}

func TestTheWeeklyCheckWarnsWhenTheLastCompleteDailyReadIsOverTwoDaysOld(t *testing.T) {
	checkWorld(t, 4, 0, 0)
	old := func(h time.Duration) storage.DailyState {
		at := dailyNow.Add(-h)
		return storage.DailyState{Views: map[string]storage.DailyView{"games": {At: at}, "game-assets": {At: at}}}
	}

	assert.Empty(t, checkOf(t, old(47*time.Hour)).Warnings)
	chk := checkOf(t, old(73*time.Hour))
	require.Len(t, chk.Warnings, 1)
	assert.Contains(t, chk.Warnings[0], "3.0 days ago")
	oneView := storage.DailyState{Views: map[string]storage.DailyView{"games": {At: dailyNow.Add(-time.Hour)}}}
	chk = checkOf(t, oneView)
	assert.True(t, chk.DailyNever, "a read of one view is not a complete read")
	require.Len(t, chk.Warnings, 1)
	assert.Contains(t, chk.Warnings[0], "no complete daily read")
}

func TestTheWeeklyCheckCountsGamesAddedAndRemoved(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	games := gameEntries("", 0)
	for _, id := range []string{"2", "3", "4"} {
		g := numbered(0)[0]
		g.GameId, g.Kind = id, models.KindGames
		games = append(games, g)
	}
	require.NoError(t, storage.PutAssets(games))
	before := newIDSet(8)
	for _, id := range []uint64{1, 2, 3} {
		before.add(id)
	}
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	chk := weeklyCheck(checkInput{now: dailyNow, assets: lightMergeStats{added: 5, removed: 1, toGames: 2}, assetsBefore: 7, gamesBefore: 3, gamesIDs: before}, freshDaily())

	assert.EqualValues(t, 3, chk.GamesAfter)
	assert.EqualValues(t, 1, chk.GamesAdded, "4 is new")
	assert.EqualValues(t, 1, chk.GamesRemoved, "1 is gone")
	assert.EqualValues(t, 3, chk.GamesBefore)
	assert.EqualValues(t, 5, chk.AssetsAdded)
	assert.EqualValues(t, 3, chk.AssetsRemoved, "removed and moved to the games")
	assert.EqualValues(t, 7, chk.AssetsBefore)
}

func TestTheWeeklyCheckCountsTheSitemapLinksThatAreNeitherPublishedNorQueued(t *testing.T) {
	checkWorld(t, 3, 0, 0)
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		links := []string{"https://dev.itch.io/p0", "https://dev.itch.io/gap", "https://dev.itch.io/unread"}
		if _, err := c.AddLinks(links, 1); err != nil {
			return err
		}
		if _, err := c.FinishSitemap(1, 3, true, dailyNow); err != nil {
			return err
		}
		return c.SaveResults([]storage.CatalogResult{
			{Link: links[0], Rec: storage.CatalogRecord{ID: "8000000", Title: "p", Category: "game-assets", Outcome: storage.CatalogOK}},
			{Link: links[1], Rec: storage.CatalogRecord{ID: "8999999", Title: "gap", Category: "game-assets", Outcome: storage.CatalogOK}},
		})
	}))

	chk := checkOf(t, freshDaily())

	assert.Equal(t, map[string]int64{"game-assets": 1}, chk.SitemapGaps, "the one unread link is still queued, the published one is published")
}

func TestOlderHistoryAndCheckpointFilesStillLoad(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	old := `[{"When":"2026-12-01T00:00:00Z","DurationSeconds":5,"Indexed":5,"Catalogue":9,"Mode":"light","Part":1,"Parts":8}]`
	require.NoError(t, os.WriteFile(filepath.Join(storage.Dir(), storage.HistoryFileName), []byte(old), 0o644))

	h, err := storage.GetHistory()
	require.NoError(t, err)
	require.Len(t, h, 1)
	assert.Nil(t, h[0].Check)
	assert.Equal(t, models.CrawlModeLight, h[0].Mode)

	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: dailyNow, Check: &models.WeeklyCheck{DailyFound: 3, Warnings: []string{"w"}}}))
	h, err = storage.GetHistory()
	require.NoError(t, err)
	require.Len(t, h, 2)
	require.NotNil(t, h[1].Check)
	assert.EqualValues(t, 3, h[1].Check.DailyFound)
	raw, err := os.ReadFile(filepath.Join(storage.Dir(), storage.HistoryFileName))
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(raw), `"Check"`), "a record with no check leaves the field out")

	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseLight, Part: 0, Parts: 8, DoneSlices: []string{"root"}}))
	cpRaw, err := os.ReadFile(filepath.Join(storage.Dir(), storage.CheckpointLightFileName))
	require.NoError(t, err)
	assert.NotContains(t, string(cpRaw), "GameTagPages", "the field is left out when empty")
	c := newLightCrawler(crawlConfig{}, 36, 1000, 1, 0, 8)
	c.resume(time.Hour)
	assert.True(t, c.resumed)
	assert.Zero(t, c.gameTagPages)
}
