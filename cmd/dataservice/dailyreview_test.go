package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tagSite is a made-up site for the weekly newest views of the game tags. Every tag
// has ids of its own, and every week 50 new ones appear on top of the view.
type tagSite struct {
	mu      sync.Mutex
	week    int
	asked   map[string][]int64
	fail    func(week int, slug string, page int64) bool
	onFetch func(slug string, page int64)
}

// tagTop is the highest id of a tag's newest view in a week.
func tagTop(slug string, week int) uint64 {
	n, _ := strconv.Atoi(strings.TrimPrefix(slug, "tag"))
	return uint64(n)*1_000_000 + uint64(week)*50 + 5000
}

func tagSlugs(n int) []string {
	var out []string
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf("tag%02d", i))
	}
	return out
}

func installTagSite(t *testing.T) *tagSite {
	t.Helper()
	s := &tagSite{asked: map[string][]int64{}, week: 1}
	orig := fetchBrowsePage
	t.Cleanup(func() { fetchBrowsePage = orig })
	fetchBrowsePage = func(_ context.Context, sl fetcher.Slice, page, _ int64) ([]models.Asset, fetcher.FetchOutcome, error) {
		slug := sl.Tags[0]
		s.mu.Lock()
		s.asked[slug] = append(s.asked[slug], page)
		week, fail, hook := s.week, s.fail, s.onFetch
		s.mu.Unlock()
		if hook != nil {
			hook(slug, page)
		}
		if fail != nil && fail(week, slug, page) {
			return nil, fetcher.FetchFailed, nil
		}
		a := numbered(descending(tagTop(slug, week) - 36*uint64(page-1))...)
		for i := range a {
			a[i].Kind = models.KindGames
		}
		return a, fetcher.FetchOK, nil
	}
	return s
}

func (s *tagSite) setWeek(w int) {
	s.mu.Lock()
	s.week = w
	s.mu.Unlock()
}

func (s *tagSite) reset() {
	s.mu.Lock()
	s.asked = map[string][]int64{}
	s.mu.Unlock()
}

func (s *tagSite) pages(slug string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.asked[slug])
}

func newWeeklyCrawler() *crawler {
	return newLightCrawler(crawlConfig{coverageTarget: 0.95}, 36, 100000, 1, 0, 8)
}

// ----- per-tag marks (1, 2) -----

func TestEveryGameTagKeepsBeingReadThroughEightWeeksWithOneFailedPage(t *testing.T) {
	slugs := tagSlugs(12)
	gameTagWorld(t, slugs...)
	weeklyGameTagPages = 72
	site := installTagSite(t)
	site.fail = func(week int, slug string, page int64) bool { return week == 2 && slug == "tag11" && page == 1 }
	final := dailyNow.Add(8 * 7 * 24 * time.Hour)

	for week := 1; week <= 8; week++ {
		site.setWeek(week)
		res := realGameTagViews(newWeeklyCrawler(), dailyNow.Add(time.Duration(week)*7*24*time.Hour))
		assert.LessOrEqual(t, res.pages, weeklyGameTagPages, "week %d stays inside its budget", week)
		if week == 2 {
			assert.False(t, res.complete, "a page of one view did not read")
		}
	}

	state := dailyState(t)
	for _, slug := range slugs {
		v, ok := state.Tags[slug]
		require.True(t, ok, "%s was never read completely", slug)
		assert.LessOrEqual(t, final.Sub(v.At), 14*24*time.Hour, "%s was last read completely %v before the end", slug, final.Sub(v.At))
	}
	assert.EqualValues(t, median(descending(tagTop("tag11", 8))), state.Tags["tag11"].Mark, "the tag whose page failed caught up")
}

func TestTwoDeadTagsDoNotHoldUpTheHealthyOnesOverFourWeeks(t *testing.T) {
	slugs := tagSlugs(22)
	gameTagWorld(t, slugs...)
	weeklyGameTagPages = 22 * 8
	site := installTagSite(t)
	site.fail = func(_ int, slug string, _ int64) bool { return slug == "tag01" || slug == "tag02" }
	end := dailyNow.Add(4 * 7 * 24 * time.Hour)

	for week := 1; week <= 4; week++ {
		site.setWeek(week)
		realGameTagViews(newWeeklyCrawler(), dailyNow.Add(time.Duration(week)*7*24*time.Hour))
		if week == 2 {
			state := dailyState(t)
			for _, slug := range slugs[2:] {
				assert.Contains(t, state.Tags, slug, "%s was read by week 2", slug)
			}
		}
	}

	state := dailyState(t)
	for _, slug := range slugs[2:] {
		v := state.Tags[slug]
		assert.LessOrEqual(t, end.Sub(v.At), 14*24*time.Hour, "%s stays current", slug)
	}
	for _, slug := range slugs[:2] {
		assert.False(t, state.Tags[slug].Tried.IsZero(), "%s was tried", slug)
		assert.Zero(t, state.Tags[slug].Mark, "a dead tag never gets a mark")
		assert.True(t, state.Tags[slug].At.IsZero(), "or a complete time")
	}
}

func TestAFailedViewKeepsItsOwnMarkAndTheOthersMove(t *testing.T) {
	gameTagWorld(t, "tag01", "tag02")
	site := installTagSite(t)
	site.fail = func(_ int, slug string, page int64) bool { return slug == "tag02" && page == 3 }
	old := dailyNow.Add(-7 * 24 * time.Hour)
	setDailyState(t, storage.DailyState{Tags: map[string]storage.DailyView{
		"tag01": {Mark: tagTop("tag01", 0) - 17, At: old},
		"tag02": {Mark: tagTop("tag02", 0) - 17, At: old},
	}})

	res := realGameTagViews(newWeeklyCrawler(), dailyNow)

	assert.False(t, res.complete)
	s := dailyState(t)
	assert.EqualValues(t, median(descending(tagTop("tag01", 1))), s.Tags["tag01"].Mark, "the view that read moved")
	assert.True(t, dailyNow.Equal(s.Tags["tag01"].At))
	assert.EqualValues(t, tagTop("tag02", 0)-17, s.Tags["tag02"].Mark, "the view with a failed page keeps its mark")
	assert.True(t, old.Equal(s.Tags["tag02"].At))
}

func TestARetryWhoseViewsAreAllDoneReadsNothingAndSavesNoMark(t *testing.T) {
	_, c := gameTagWorld(t, "tag01", "tag02")
	site := installTagSite(t)
	for _, slug := range []string{"tag01", "tag02"} {
		c.doneSlices["games/newest/tag-"+slug] = struct{}{}
	}

	res := realGameTagViews(c, dailyNow)

	assert.Equal(t, 2, res.doneBefore)
	assert.Zero(t, site.pages("tag01")+site.pages("tag02"))
	assert.Empty(t, dailyState(t).Tags, "no mark moves for a view this run did not read")
}

func TestGameTagsAreReadOldestFirstAndNeverReadOnesBeforeAll(t *testing.T) {
	_, c := gameTagWorld(t, "tag01", "tag02", "tag03", "tag04")
	installTagSite(t)
	weeklyGameTagPages = 10
	high := tagTop("tag01", 5) * 1000
	setDailyState(t, storage.DailyState{Tags: map[string]storage.DailyView{
		"tag01": {Mark: high, At: dailyNow.Add(-24 * time.Hour)},
		"tag02": {Mark: high, At: dailyNow.Add(-30 * 24 * time.Hour)},
		"tag04": {Mark: high, At: dailyNow.Add(-10 * 24 * time.Hour)},
	}})

	realGameTagViews(c, dailyNow)

	assert.Contains(t, c.doneSlices, "games/newest/tag-tag03", "never read: first")
	assert.Contains(t, c.doneSlices, "games/newest/tag-tag02", "the oldest read: next")
	assert.Len(t, c.doneSlices, 2, "the budget of 10 pages is a view of 8 and a view of 2")
}

// ----- the checkpoint (4) -----

func TestTheTagViewsWriteTheCheckpointAtTheIntervalAndOnceAtTheEnd(t *testing.T) {
	_, c := gameTagWorld(t, "tag01", "tag02", "tag03")
	site := installTagSite(t)
	doneAtThirdView := -1
	site.onFetch = func(slug string, page int64) {
		if slug == "tag03" && page == 1 {
			cp, _, err := storage.GetCheckpointFor(storage.PhaseLight)
			if err == nil {
				doneAtThirdView = len(cp.DoneSlices)
			}
		}
	}

	realGameTagViews(c, dailyNow)

	assert.LessOrEqual(t, doneAtThirdView, 1, "the checkpoint holds every asset the run read: it is not written after every view")
	cp, _, err := storage.GetCheckpointFor(storage.PhaseLight)
	require.NoError(t, err)
	assert.Len(t, cp.DoneSlices, 3, "the one at the end holds every finished view")
	assert.EqualValues(t, 3*8, cp.GameTagPages)
}

func TestARestartBetweenCheckpointsReadsAgainAndLeavesNoGap(t *testing.T) {
	_, c := gameTagWorld(t, "tag01", "tag02", "tag03")
	site := installTagSite(t)
	var snapCP storage.Checkpoint
	var snapDaily storage.DailyState
	var haveCP bool
	site.onFetch = func(slug string, page int64) {
		if slug == "tag03" && page == 1 {
			cp, _, err := storage.GetCheckpointFor(storage.PhaseLight)
			if err == nil {
				snapCP, haveCP = cp, true
			}
			snapDaily, _ = storage.GetDaily()
		}
	}
	realGameTagViews(c, dailyNow)
	require.True(t, haveCP, "the first view's checkpoint was written")
	require.Contains(t, snapDaily.Tags, "tag02", "a view's mark is saved when the view is stored, not at the next checkpoint")
	require.NotContains(t, snapDaily.Tags, "tag03")

	// The process died while the third view was being read: what is on disk is the
	// checkpoint and the marks as they were then.
	require.NoError(t, storage.PutCheckpoint(snapCP))
	require.NoError(t, storage.PutDaily(snapDaily))
	site.reset()
	site.onFetch = nil
	again := newWeeklyCrawler()
	again.resume(time.Hour)

	res := realGameTagViews(again, dailyNow.Add(time.Hour))

	assert.True(t, res.complete)
	assert.Zero(t, site.pages("tag01"), "a view the checkpoint holds as done is not read")
	assert.LessOrEqual(t, site.pages("tag02"), 2, "a view the checkpoint missed is read again, and stops at the mark it saved")
	assert.Equal(t, 8, site.pages("tag03"))
	s := dailyState(t)
	recs := catalogRecords(t)
	for _, slug := range []string{"tag01", "tag02", "tag03"} {
		assert.EqualValues(t, median(descending(tagTop(slug, 1))), s.Tags[slug].Mark, slug)
		for p := uint64(0); p < 8 && slug == "tag03"; p++ {
			for _, id := range descending(tagTop(slug, 1) - 36*p) {
				assert.Contains(t, recs, fmt.Sprint(id), "no id between the old mark and the new one is missing")
			}
		}
	}
}

// ----- failed batches carry over (8) -----

func TestFailedBatchesCarryFromOneTagViewToTheNext(t *testing.T) {
	w, c := gameTagWorld(t, tagSlugs(10)...)
	var tags []models.Tag
	for _, slug := range tagSlugs(10) {
		tags = append(tags, models.Tag{Slug: slug, Count: 72, Catalog: models.KindGames})
	}
	require.NoError(t, storage.PutTags(tags))
	w.fail = func(fetcher.Catalog, int64) bool { return true }

	res := realGameTagViews(c, dailyNow)

	assert.False(t, res.complete)
	assert.EqualValues(t, maxFailedBatches*newestBatch, w.calls.Load(), "five views of one batch each, then the site is taken to be refusing")
	assert.Equal(t, maxFailedBatches, res.views)
}

// ----- a view that never passes its mark (15) -----

func TestATagViewThatReachesItsLastPageWithoutPassingItsMarkWarns(t *testing.T) {
	w, c := gameTagWorld(t, "tag01")
	w.ids = func(_ fetcher.Catalog, page int64) []uint64 { return descending(2_000_000_000 - 36*uint64(page)) }
	setDailyState(t, storage.DailyState{Tags: map[string]storage.DailyView{"tag01": {Mark: 1000, At: dailyNow.Add(-7 * 24 * time.Hour)}}})
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	res := realGameTagViews(c, dailyNow)

	assert.True(t, res.complete)
	assert.Contains(t, logs.String(), "games/newest/tag-tag01 reached its last page (200) without passing its mark 1000", "listings may have been missed")
}

func TestAShortTagViewThatSimplyEndsDoesNotWarn(t *testing.T) {
	w, c := gameTagWorld(t, "tag01")
	w.ids = func(_ fetcher.Catalog, page int64) []uint64 { return descending(2_000_000_000 - 36*uint64(page)) }
	require.NoError(t, storage.PutTags([]models.Tag{{Slug: "tag01", Count: 72, Catalog: models.KindGames}}))
	setDailyState(t, storage.DailyState{Tags: map[string]storage.DailyView{"tag01": {Mark: 1000, At: dailyNow.Add(-7 * 24 * time.Hour)}}})
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	res := realGameTagViews(c, dailyNow)

	assert.True(t, res.complete)
	assert.Equal(t, int64(2), res.pages, "the view is two pages long")
	assert.NotContains(t, logs.String(), "without passing its mark", "a view that ends at its last page, short of the 200-page limit, has been read to its end")
}

// ----- the daily walk (7) -----

func TestADailyWalkNeedsTwoBatchesInARowUnderTheMark(t *testing.T) {
	w := newDailyWorld(t)
	w.ids = func(cat fetcher.Catalog, page int64) []uint64 {
		low := page >= 3 && page <= 4 || page >= 7
		if low {
			return shifted(cat, descending(5000-36*uint64(page)))
		}
		return shifted(cat, descending(20000-36*uint64(page)))
	}
	setDailyState(t, storage.DailyState{Views: map[string]storage.DailyView{
		"games":       {Mark: 10000, At: dailyNow.Add(-24 * time.Hour)},
		"game-assets": {Mark: 10000 + assetBase, At: dailyNow.Add(-24 * time.Hour)},
	}})

	realDailyRead(dailyNow)

	assert.ElementsMatch(t, []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, w.pagesAsked(fetcher.CatalogGames), "a batch of late drafts under the mark does not end the walk; two in a row do")
}

func TestADailyReadLogsThePagesAndTheShareOfNewListings(t *testing.T) {
	newDailyWorld(t)
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	realDailyRead(dailyNow)
	assert.Contains(t, logs.String(), "games: 200 pages, 7200 listings, 7200 new (100%)")
	logs.Reset()
	realDailyRead(dailyNow.Add(24 * time.Hour))

	assert.Contains(t, logs.String(), "games: 4 pages, 144 listings, 0 new (0%)", "the second read stops after two batches under its mark, and everything on them is known")
}

// ----- the scheduler keeps ticking while a crawl backs off (3) -----

func schedulerWorld(t *testing.T, light bool) (crawls, dailies *atomic.Int64) {
	t.Helper()
	quickScheduler(t)
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("LIGHT_CRAWL", strconv.FormatBool(light))
	t.Setenv("DAILY_NEW", "true")
	t.Setenv("GAME_TAGS_MAX_PAGES", "0")
	gameTagsNotBefore.Store(0)
	seedPublished(t, assetEntries("old", 2), gameEntries("g", 2))
	aged(t, 3*24*time.Hour)
	crawls, dailies = new(atomic.Int64), new(atomic.Int64)
	origPick, origDaily := pickScheduledRun, lightDaily
	t.Cleanup(func() { pickScheduledRun, lightDaily = origPick, origDaily })
	pickScheduledRun = func(crawlConfig) func() error {
		return func() error { crawls.Add(1); return fmt.Errorf("the crawl fails") }
	}
	lightDaily = func(time.Time) dailyResult { dailies.Add(1); return dailyResult{} }
	return crawls, dailies
}

func TestADailyReadRunsWhileAFailedCrawlBacksOff(t *testing.T) {
	crawls, dailies := schedulerWorld(t, true)

	stop := runScheduler(t, 24*time.Hour)
	require.Eventually(t, func() bool { return dailies.Load() >= 3 }, 10*time.Second, 10*time.Millisecond, "the scheduler slept through the backoff and ran no daily read")
	stop()

	assert.EqualValues(t, 1, crawls.Load(), "the crawl waits out its backoff of 15 minutes")
}

func TestWithLightCrawlOffAFailedCrawlBacksOffAsItAlwaysDid(t *testing.T) {
	crawls, dailies := schedulerWorld(t, false)
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	stop := runScheduler(t, 24*time.Hour)
	require.Eventually(t, func() bool { return crawls.Load() >= 1 }, 10*time.Second, 10*time.Millisecond)
	time.Sleep(400 * time.Millisecond)
	stop()

	assert.EqualValues(t, 1, crawls.Load(), "one attempt, then it sleeps the whole backoff")
	assert.Zero(t, dailies.Load())
	assert.Equal(t, 1, strings.Count(logs.String(), "crawl failed (attempt 1, next retry in 15m0s)"), "the log line is the one it always was")
	assert.Equal(t, 1, strings.Count(logs.String(), "Index is "), "and the scheduler did not look at the data again while it slept")
}

func TestAFailedCrawlsBackoffDoesNotStartASecondLightRunFromTheFirstPassRecovery(t *testing.T) {
	crawls, dailies := schedulerWorld(t, true)
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseLight, Part: 0, Parts: 8, Assets: assetEntries("n", 2)}))
	origPhase := crawlLightPhase
	t.Cleanup(func() { crawlLightPhase = origPhase })
	crawlLightPhase = func(crawlConfig, int, uint64) (lightRun, error) {
		return lightRun{}, fmt.Errorf("no network in a test")
	}
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	stop := runScheduler(t, 24*time.Hour)
	require.Eventually(t, func() bool { return dailies.Load() >= 3 }, 10*time.Second, 10*time.Millisecond)
	stop()

	assert.EqualValues(t, 1, crawls.Load())
	assert.NotContains(t, logs.String(), "finishing the light run", "the backoff is not a restart: nothing resumes a light run in it")
}

func TestWithLightCrawlOffAFailedCrawlLeavesALightCheckpointAloneWhileItBacksOff(t *testing.T) {
	crawls, dailies := schedulerWorld(t, false)
	require.NoError(t, storage.PutCheckpoint(storage.Checkpoint{Phase: storage.PhaseLight, Part: 0, Parts: 8, Assets: assetEntries("n", 2)}))
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	stop := runScheduler(t, 24*time.Hour)
	require.Eventually(t, func() bool { return crawls.Load() >= 1 }, 10*time.Second, 10*time.Millisecond)
	time.Sleep(400 * time.Millisecond)
	stop()

	assert.EqualValues(t, 1, crawls.Load())
	assert.Zero(t, dailies.Load())
	assert.NotContains(t, logs.String(), "light crawl checkpoint", "the scheduler sleeps the whole backoff and looks at nothing")
	_, _, err := storage.GetCheckpointFor(storage.PhaseLight)
	assert.NoError(t, err, "the checkpoint is as it was")
}

// ----- stored listings and the merge (6, 10, 11, 12, 13) -----

func TestASitemapListedRecordBeatsAFoundUnlistedOneWithTheSameID(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	prev := storage.CatalogMinFirstGenLinks
	storage.CatalogMinFirstGenLinks = 1
	t.Cleanup(func() { storage.CatalogMinFirstGenLinks = prev })
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, _, err := c.PutSighted([]storage.CatalogRecord{foundRec("https://dev.itch.io/aa-old-link", "5000", "games", "")}, dailyNow); err != nil {
			return err
		}
		if err := c.SaveResults([]storage.CatalogResult{{Link: "https://dev.itch.io/zz-listed", Rec: storage.CatalogRecord{
			ID: "5000", Title: "Read in full", Category: "games", Outcome: storage.CatalogOK, Source: storage.CatalogSourcePage, Ratings: 12}}}); err != nil {
			return err
		}
		if _, err := c.AddLinks([]string{"https://dev.itch.io/zz-listed"}, 1); err != nil {
			return err
		}
		_, err := c.FinishSitemap(1, 1, true, dailyNow)
		return err
	}))

	games, err := catalogGamesFor(nil, mergePolicy{})

	require.NoError(t, err)
	require.Len(t, games, 1)
	assert.Equal(t, "Read in full", games[0].Title, "the link the sitemap lists is the one that counts, whichever sorts first")
	assert.Equal(t, "https://dev.itch.io/zz-listed", games[0].Link)
}

func TestAFoundListingWithALinkCountsAsListedBeforeTheFirstSitemapGeneration(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, err := c.AddLinks([]string{"https://dev.itch.io/early"}, 1); err != nil {
			return err
		}
		_, _, err := c.PutSighted([]storage.CatalogRecord{foundRec("https://dev.itch.io/early", "7001", "games", "")}, dailyNow)
		return err
	}))

	games, err := catalogGamesFor(nil, mergePolicy{})

	require.NoError(t, err)
	assert.Equal(t, []string{"7001"}, scannedIDs(games), "no complete read can have dropped the link yet")
}

func TestAFoundGameTheSitemapNeverListsStaysWhateverItsAge(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	prev := storage.CatalogMinFirstGenLinks
	storage.CatalogMinFirstGenLinks = 1
	t.Cleanup(func() { storage.CatalogMinFirstGenLinks = prev })
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, _, err := c.PutSighted([]storage.CatalogRecord{foundRec("https://dev.itch.io/old-find", "8001", "games", "")}, time.Now().Add(-400*24*time.Hour)); err != nil {
			return err
		}
		if _, _, err := c.PutSighted([]storage.CatalogRecord{foundRec("https://dev.itch.io/dropped", "8003", "games", "")}, time.Now().Add(-time.Hour)); err != nil {
			return err
		}
		var others []string
		for i := 1; i <= 9; i++ {
			others = append(others, fmt.Sprintf("https://dev.itch.io/other%d", i))
		}
		for gen, links := range [][]string{append([]string{"https://dev.itch.io/dropped"}, others...), others, others} {
			if _, err := c.AddLinks(links, gen+1); err != nil {
				return err
			}
			if _, err := c.FinishSitemap(gen+1, len(links), true, dailyNow); err != nil {
				return err
			}
		}
		return nil
	}))

	games, err := catalogGamesFor(nil, mergePolicy{})

	require.NoError(t, err)
	assert.Equal(t, []string{"8001"}, scannedIDs(games), "age alone never drops a find; one the sitemap listed and then dropped is dropped")
}

func TestOfTwoFoundUnlistedRecordsWithOneIDTheOneSightedLatestWins(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, _, err := c.PutSighted([]storage.CatalogRecord{foundRec("https://dev.itch.io/aa-earlier", "9001", "games", "")}, dailyNow.Add(-48*time.Hour)); err != nil {
			return err
		}
		if _, _, err := c.PutSighted([]storage.CatalogRecord{foundRec("https://dev.itch.io/zz-later", "9001", "games", "")}, dailyNow); err != nil {
			return err
		}
		_, _, err := c.PutSighted([]storage.CatalogRecord{foundRec("https://dev.itch.io/mm-middle", "9001", "games", "")}, dailyNow.Add(-24*time.Hour))
		return err
	}))

	games, err := catalogGamesFor(nil, mergePolicy{})

	require.NoError(t, err)
	require.Len(t, games, 1)
	assert.Equal(t, "https://dev.itch.io/zz-later", games[0].Link, "the last one a browse read saw, not the first link alphabetically")
}

func TestStoredNewAssetsSkipIdsThePublishedListHoldsAsGames(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, _, err := c.PutSighted([]storage.CatalogRecord{
			foundRec("https://dev.itch.io/moved", "7000010", "game-assets", ""),
			foundRec("https://dev.itch.io/real", "7000011", "game-assets", ""),
		}, dailyNow)
		return err
	}))
	games := newIDSet(8)
	games.add(7000010)

	got := storedNewAssets(nil, nil, 5, games, nil)

	require.Len(t, got, 1)
	assert.Equal(t, "7000011", got[0].GameId, "an id the published list holds as a game is not added as an asset")
}

func TestTheCatalogReportCountsFindsWaitingForAPageReadApartFromCopies(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, err := c.AddLinks([]string{"https://dev.itch.io/f1", "https://dev.itch.io/f2", "https://dev.itch.io/copy"}, 1); err != nil {
			return err
		}
		if _, _, err := c.PutSighted([]storage.CatalogRecord{foundRec("https://dev.itch.io/f1", "1", "games", ""), foundRec("https://dev.itch.io/f2", "2", "games", "")}, dailyNow); err != nil {
			return err
		}
		_, err := c.PutBrowse([]storage.CatalogRecord{foundRec("https://dev.itch.io/copy", "3", "games", "")}, dailyNow)
		return err
	}))
	var out bytes.Buffer
	reportOut = &out
	t.Cleanup(func() { reportOut = os.Stdout })

	require.NoError(t, catalogReportCommand(nil, context.Background()))

	assert.Contains(t, out.String(), "queued 2,", "the two finds wait for a page read; the copy does not")
	assert.Contains(t, out.String(), "2  ok  games  browse found")
	assert.Contains(t, out.String(), "1  ok  games  browse\n")
}

func TestARunClearsTheFoundMarkOfTheAssetsItRemoved(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	prev := []models.Asset{linkedAsset("11", time.Time{}), linkedAsset("12", time.Time{})}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, _, err := c.PutSighted([]storage.CatalogRecord{
			foundRec(prev[0].Link, "11", "game-assets", ""),
			foundRec(prev[1].Link, "12", "game-assets", ""),
		}, dailyNow)
		return err
	}))

	clearRemovedFound(prev, map[string]struct{}{"11": {}})

	recs := catalogRecords(t)
	assert.False(t, recs["11"].IsFound(), "the removed asset is not a find any longer")
	assert.True(t, recs["12"].IsFound())
	assert.Empty(t, storedNewAssets(prev[1:], nil, 5, nil, nil), "and it does not come back as a stored new asset")
}

func TestStoredNewAssetsSkipTheIdsARunRemoves(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, _, err := c.PutSighted([]storage.CatalogRecord{
			foundRec(linkedAsset("11", time.Time{}).Link, "11", "game-assets", ""),
			foundRec(linkedAsset("12", time.Time{}).Link, "12", "game-assets", ""),
		}, dailyNow)
		return err
	}))

	got := storedNewAssets(nil, nil, 5, nil, map[string]struct{}{"11": {}})

	require.Len(t, got, 1)
	assert.Equal(t, "12", got[0].GameId, "the id the run removes is not added back")
}

func TestARemovedAssetsFoundMarkIsClearedEvenWhenThePublishFailsAndTheRetryRemovesItAgain(t *testing.T) {
	shrinkWorld(t, 4)
	t.Setenv("LIGHT_CRAWL_REMOVE", "true")
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, _, err := c.PutSighted([]storage.CatalogRecord{
			foundRec(linkedAsset("96", time.Time{}).Link, "96", "game-assets", ""),
		}, dailyNow)
		return err
	}))
	prevWait := storage.PublishLockWait
	storage.PublishLockWait = 50 * time.Millisecond
	t.Cleanup(func() { storage.PublishLockWait = prevWait })
	unlock, err := storage.LockPublish("a test holding the lock", time.Hour)
	require.NoError(t, err)

	require.Error(t, fetchAndStoreLight(), "the publish cannot take its lock")
	unlock()

	assert.Contains(t, publishedIDs(t), "96", "nothing is lost: the removed asset is still published")
	assert.False(t, catalogRecords(t)["96"].IsFound(), "the mark was cleared before the publish, so a crash after it cannot bring the asset back")

	require.NoError(t, fetchAndStoreLight())

	assert.NotContains(t, publishedIDs(t), "96", "the retry removes it again")
}

func TestARemovingLightRunClearsTheFoundMarkOfWhatItRemoved(t *testing.T) {
	shrinkWorld(t, 4)
	t.Setenv("LIGHT_CRAWL_REMOVE", "true")
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, _, err := c.PutSighted([]storage.CatalogRecord{
			foundRec(linkedAsset("96", time.Time{}).Link, "96", "game-assets", ""),
			foundRec(linkedAsset("10", time.Time{}).Link, "10", "game-assets", ""),
		}, dailyNow)
		return err
	}))

	require.NoError(t, fetchAndStoreLight())

	recs := catalogRecords(t)
	assert.NotContains(t, publishedIDs(t), "96")
	assert.False(t, recs["96"].IsFound(), "removed from the published list: no longer a find")
	assert.True(t, recs["10"].IsFound(), "an asset that stays keeps its mark")
}
