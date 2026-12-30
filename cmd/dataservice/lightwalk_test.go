package main

import (
	"context"
	"fmt"
	"strconv"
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

// numbered is assets with these ids.
func numbered(ids ...uint64) []models.Asset {
	out := make([]models.Asset, len(ids))
	for i, id := range ids {
		out[i] = models.Asset{GameId: strconv.FormatUint(id, 10), Title: "Pack " + strconv.FormatUint(id, 10), Link: fmt.Sprintf("https://a%d.itch.io/p", id)}
	}
	return out
}

// descending is a page of 36 ids that fall one by one from top.
func descending(top uint64) []uint64 {
	ids := make([]uint64, 36)
	for i := range ids {
		ids[i] = top - uint64(i)
	}
	return ids
}

func newestTagSlice(mark uint64) fetcher.Slice {
	return fetcher.Slice{Catalog: fetcher.CatalogAssets, Sort: fetcher.SortNewest, Tags: []string{"fonts"}, Count: 7200, StopBelowID: mark}
}

func lightTestCrawler() *crawler {
	return newLightCrawler(crawlConfig{coverageTarget: 0.95}, 36, 100000, 10, 0, 8)
}

// pagesByID serves page n of every view from ids(n), and records the pages asked for.
func pagesByID(t *testing.T, ids func(page int64) []uint64) (asked func() []int64) {
	t.Helper()
	var mu sync.Mutex
	var got []int64
	withBrowsePages(t, func(_ fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome) {
		mu.Lock()
		got = append(got, page)
		mu.Unlock()
		return numbered(ids(page)...), fetcher.FetchOK
	})
	return func() []int64 {
		mu.Lock()
		defer mu.Unlock()
		return append([]int64(nil), got...)
	}
}

func TestNewestSliceStopsBelowTheMark(t *testing.T) {
	// Page p holds ids from 10000-100p down: pages 1 to 4 are above the mark of
	// 9500, and the batch of pages 5 and 6 is the first whose median is below it.
	asked := pagesByID(t, func(p int64) []uint64 { return descending(10000 - 100*uint64(p)) })
	c := lightTestCrawler()

	c.runNewestSlice(newestTagSlice(9500))

	assert.ElementsMatch(t, []int64{1, 2, 3, 4, 5, 6}, asked(), "it reads two pages at a time and stops after the first batch under the mark")
	assert.Len(t, c.assets, 6*36, "the batch that stopped it is kept")
	assert.EqualValues(t, 6, c.pagesFetched.Load())
}

func TestNewestSliceSurvivesOldDraftsOnTop(t *testing.T) {
	// A draft that was published late has an old id and sits on the first page.
	// Ten of them do not make the batch's median old.
	drafts := []uint64{12, 14, 15, 17, 21, 22, 23, 25, 26, 28}
	asked := pagesByID(t, func(p int64) []uint64 {
		page := descending(20000 - 100*uint64(p))
		if p == 1 {
			copy(page[:10], drafts)
		}
		return page
	})
	c := lightTestCrawler()

	c.runNewestSlice(newestTagSlice(19300))

	assert.ElementsMatch(t, []int64{1, 2, 3, 4, 5, 6, 7, 8}, asked(), "page 1's drafts do not stop it: the first batch whose median is old is pages 7 and 8")
}

func TestNewestSliceIgnoresUnknownOldAssets(t *testing.T) {
	// Nothing under the mark was ever published. A walk that stopped on "two
	// pages of known listings" would read on; this one stops on the ids.
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.PutAssets(nil))
	asked := pagesByID(t, func(p int64) []uint64 { return descending(500 - 40*uint64(p)) })
	c := lightTestCrawler()

	c.runNewestSlice(newestTagSlice(1000))

	assert.ElementsMatch(t, []int64{1, 2}, asked())
}

func TestNewestSliceReadsEveryPageWhenThereIsNoMark(t *testing.T) {
	asked := pagesByID(t, func(p int64) []uint64 { return descending(1000000 - 100*uint64(p)) })
	c := lightTestCrawler()
	s := newestTagSlice(0)
	s.PageCap = fetcher.LightNoMarkPages

	c.runNewestSlice(s)

	assert.Len(t, asked(), fetcher.LightNoMarkPages)
}

func TestNewestSliceEndsWhereTheViewEnds(t *testing.T) {
	withBrowsePages(t, func(_ fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome) {
		if page > 3 {
			return nil, fetcher.FetchExhausted
		}
		return numbered(descending(50000 - 100*uint64(page))...), fetcher.FetchOK
	})
	c := lightTestCrawler()

	c.runNewestSlice(newestTagSlice(1))

	assert.Len(t, c.assets, 3*36)
}

func TestNewestSliceKeepsGoingPastAPageThatFailed(t *testing.T) {
	calls := withBrowsePages(t, func(_ fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome) {
		if page == 1 {
			return nil, fetcher.FetchFailed
		}
		return numbered(descending(10000 - 100*uint64(page))...), fetcher.FetchOK
	})
	c := lightTestCrawler()

	c.runNewestSlice(newestTagSlice(9500))

	assert.EqualValues(t, 6, calls.Load())
	assert.Zero(t, c.failedBatches, "a batch with one good page is not a failed batch")
}

func TestNewestSliceGivesUpOnSustainedFailure(t *testing.T) {
	calls := withBrowsePages(t, func(fetcher.Slice, int64) ([]models.Asset, fetcher.FetchOutcome) {
		return nil, fetcher.FetchFailed
	})
	c := lightTestCrawler()
	c.maxFailedBatches = 5

	c.runNewestSlice(newestTagSlice(9500))

	assert.EqualValues(t, 5*2, calls.Load(), "five batches of two pages")
	assert.True(t, c.halted())
}

func TestNewestSliceRecordsTheSliceTagsAndNoRecency(t *testing.T) {
	pagesByID(t, func(p int64) []uint64 { return descending(10000 - 100*uint64(p)) })
	c := lightTestCrawler()

	c.runNewestSlice(newestTagSlice(9500))

	assert.Empty(t, c.recency, "only the whole catalog's newest view ranks by recency")
	for _, set := range c.tagSets {
		assert.Contains(t, set, "fonts")
	}
	for _, a := range c.assets {
		assert.Equal(t, models.KindAssets, a.Kind)
	}
}

func TestNewestMarkIsTheMedianIdOfThePublishedNewestPage(t *testing.T) {
	var prev []models.Asset
	for i, id := range []uint64{900, 100, 905, 903, 901} {
		a := numbered(id)[0]
		a.InvRecency = 1
		if i == 1 {
			a.InvRecency = 2
		}
		prev = append(prev, a)
	}
	game := numbered(7)[0]
	game.InvRecency, game.Kind = 1, models.KindGames
	prev = append(prev, game, models.Asset{GameId: "bad", InvRecency: 1}, numbered(5000)[0])

	assert.EqualValues(t, 903, newestMark(prev), "the median of 900, 901, 903 and 905 by index; page 2, a game and a malformed id do not count")
	assert.Zero(t, newestMark(nil))
	assert.Zero(t, newestMark(numbered(1, 2, 3)), "no listing with a newest page means no mark")
}

func TestNewestMarkFallsBackToTheLowestPageThatWasRead(t *testing.T) {
	var prev []models.Asset
	for _, e := range []struct {
		id   uint64
		page int64
	}{{800, 2}, {802, 2}, {801, 2}, {700, 3}, {701, 3}} {
		a := numbered(e.id)[0]
		a.InvRecency = e.page
		prev = append(prev, a)
	}

	assert.EqualValues(t, 801, newestMark(prev), "page 1 failed to read last time: the mark is the median of page 2, not zero")
}

func TestCheckLightRunRefusesAThinRoot(t *testing.T) {
	for _, tc := range []struct {
		name          string
		root, newest  int
		wantErr, what string
	}{
		{"full views", 7200, 7200, "", ""},
		{"exactly 90 percent", 6480, 6480, "", ""},
		{"a thin root", 6479, 7200, "root", "root"},
		{"a thin newest view", 7200, 6479, "newest", "newest"},
		{"both thin", 100, 100, "root", "root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkViewIDs(tc.root, tc.newest, 36)
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.what)
		})
	}
}

func TestCheckLightRunUsesThePageSizeItWalked(t *testing.T) {
	assert.NoError(t, checkViewIDs(4320, 4320, 24), "200 pages of 24 is 4,800 ids, and 90 percent of that is 4,320")
	assert.Error(t, checkViewIDs(4319, 4800, 24))
}

func TestAThinRootOrNewestViewStopsTheWalkAtOnce(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedTags(t, "fonts", "icons")
	fakeProbe(t, 150000, 36)
	var tagViewPages atomic.Int64
	calls := withRankedPages(t, func(s fetcher.Slice, page int64) []uint64 {
		switch {
		case s.IsNewestTag():
			tagViewPages.Add(1)
		case s.IsNewestRoot():
			return worldPage(s, page)[:10]
		}
		return worldPage(s, page)
	})
	cfg := crawlConfig{tagCacheMaxAge: time.Hour, checkpointMaxAge: time.Hour, lightWeeks: 8, coverageFloor: 0.9}

	_, err := runLightAssetsPhase(cfg, 0, 85000)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "newest")
	assert.EqualValues(t, 400, calls.Load(), "the two views and nothing after them")
	assert.Zero(t, tagViewPages.Load())
	_, _, cerr := storage.GetCheckpointFor(storage.PhaseLight)
	assert.Error(t, cerr, "the checkpoint is dropped, so the retry reads the views again")

	cfg.coverageFloor = 0
	_, err = runLightAssetsPhase(cfg, 0, 85000)
	require.NoError(t, err, "with the floor off the same views are accepted")
}

func TestNewestSortIgnored(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first, mark uint64
		want        bool
	}{
		{"a page of newer listings", 4_100_000, 4_000_000, false},
		{"a quiet week: the same page", 4_000_000, 4_000_000, false},
		{"a few late drafts and removals", 3_999_000, 4_000_000, false},
		{"exactly at the tolerance", 3_960_000, 4_000_000, false},
		{"clearly older", 3_959_999, 4_000_000, true},
		{"the default order of the site", 900_000, 4_000_000, true},
		{"no mark", 900_000, 0, false},
		{"no page to judge", 0, 4_000_000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ignored := newestSortIgnored(tc.first, tc.mark)
			assert.Equal(t, tc.want, ignored)
		})
	}
}

func TestARunWhoseNewestViewIgnoresTheSortKeepsTheMarkAndCarriesOn(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedTags(t, "fonts")
	fakeProbe(t, 150000, 36)
	var tagViewPages atomic.Int64
	withRankedPages(t, func(s fetcher.Slice, page int64) []uint64 {
		switch {
		case s.IsNewestRoot():
			return descending(40000 - 36*uint64(page))
		case s.IsNewestTag():
			tagViewPages.Add(1)
		}
		return worldPage(s, page)
	})
	cfg := crawlConfig{tagCacheMaxAge: time.Hour, checkpointMaxAge: time.Hour, lightWeeks: 8}

	run, err := runLightAssetsPhase(cfg, 0, 85000)

	require.NoError(t, err)
	assert.True(t, run.keepRecency)
	assert.NotZero(t, tagViewPages.Load(), "the rest of the run goes on")
	for _, a := range run.sighted {
		assert.Zero(t, a.InvRecency, "no recency rank of this run is used: %s", a.GameId)
	}
	assert.EqualValues(t, 200, run.rootDepth)

	again, err := runLightAssetsPhase(cfg, 0, 85000)
	require.NoError(t, err)
	assert.True(t, again.keepRecency, "a resumed run reaches the same verdict")
}

func TestMergeLightKeepsThePublishedRecencyWhenTheRunDistrustsItsNewestView(t *testing.T) {
	published := numbered(100, 101, 102)
	published[0].InvRecency, published[1].InvRecency = 1, 2
	sightedAsset := numbered(100, 103)
	sightedAsset[0].InvRecency, sightedAsset[1].InvRecency = 5, 6
	run := lightRun{sighted: sightedAsset, rootDepth: 200, keepRecency: true}

	merged, _, err := mergeLight(func(fn func(*models.Asset) error) error {
		for i := range published {
			if err := fn(&published[i]); err != nil {
				return err
			}
		}
		return nil
	}, run, nil, nil)

	require.NoError(t, err)
	byid := byID(merged)
	assert.EqualValues(t, 1, byid["100"].InvRecency, "a sighted asset keeps its published rank, not the run's")
	assert.EqualValues(t, 2, byid["101"].InvRecency, "an unsighted one is not cleared")
	assert.Zero(t, byid["103"].InvRecency, "a new asset has none")
	assert.EqualValues(t, 100, newestMark(merged), "so the next mark is the one this run started with")
}

func TestTheLightWalkIgnoresTheCoverageTarget(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	calls := withBrowsePages(t, func(s fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome) {
		return numbered(descending(100000 - 100*uint64(page) - 1000*uint64(len(s.Label())))...), fetcher.FetchOK
	})
	// 36 assets against a catalog of 10: coverage is far over the target at once.
	c := newLightCrawler(crawlConfig{coverageTarget: 0.95}, 36, 10, 3, 0, 8)
	slices := []fetcher.Slice{
		{Catalog: fetcher.CatalogAssets, Count: 72},
		{Catalog: fetcher.CatalogAssets, Sort: fetcher.SortNewest, Count: 72, PageInFull: true},
		{Catalog: fetcher.CatalogAssets, Tags: []string{"fonts"}, Count: 72, PageInFull: true},
	}

	c.run(slices)

	assert.EqualValues(t, 6, calls.Load(), "all three views are read, two pages each")
	assert.EqualValues(t, 3, c.slicesDone.Load())

	full := newCrawler(crawlConfig{coverageTarget: 0.95}, fetcher.CatalogAssets, 36, 10, 0, 3)
	before := calls.Load()
	full.run(slices)
	assert.Less(t, calls.Load()-before, int64(6), "the full crawl still stops at its target")
}

func TestTheLightWalkDoesNotAbandonAViewByItsYield(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	calls := withBrowsePages(t, func(_ fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome) {
		return numbered(1, 2, 3), fetcher.FetchOK
	})
	// A view with no cap of its own: the plan caps the ones a full crawl may
	// abandon, and the walk itself judges none.
	view := fetcher.Slice{Catalog: fetcher.CatalogAssets, Sort: fetcher.SortTopRated, Tags: []string{"fonts"}, Count: 7200}

	cfg := crawlConfig{minYield: 0.05, coverageTarget: 0.99}
	light := newLightCrawler(cfg, 36, 100000, 1, 0, 8)
	light.run([]fetcher.Slice{view})
	lightPages := calls.Load()
	full := newCrawler(cfg, fetcher.CatalogAssets, 36, 100000, 0, 1)
	full.run([]fetcher.Slice{view})
	fullPages := calls.Load() - lightPages

	assert.EqualValues(t, fetcher.MaxPagesPerView, lightPages, "the light walk reads the pages it was planned")
	assert.EqualValues(t, 2*maxConcurrentRequests, fullPages, "a full crawl abandons a view that yields nothing new after its window of 16 pages")
}

func TestTheLightWalkStopsAtItsBackstop(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	old := lightPageBackstop
	lightPageBackstop = 20
	t.Cleanup(func() { lightPageBackstop = old })
	calls := withBrowsePages(t, func(_ fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome) {
		return numbered(descending(900000 - 100*uint64(page))...), fetcher.FetchOK
	})
	c := newLightCrawler(crawlConfig{}, 36, 100000, 5, 0, 8)
	slices := []fetcher.Slice{
		{Catalog: fetcher.CatalogAssets, Count: 7200},
		{Catalog: fetcher.CatalogAssets, Sort: fetcher.SortNewest, Count: 7200, PageInFull: true},
	}

	c.run(slices)

	assert.LessOrEqual(t, calls.Load(), int64(24), "the walk ends within a batch of the backstop")
	assert.Equal(t, "the light run's backstop of 20 pages was reached", c.haltReason())
	assert.EqualValues(t, 0, c.slicesDone.Load(), "the view the backstop cut is not done, so a resume reads it")
	assert.NotContains(t, c.doneSlices, "root")
}

func TestARealBackstopIsTwentyThousandPages(t *testing.T) {
	assert.EqualValues(t, 20000, lightPageBackstop)
}

// A light assets phase end to end, with the network replaced.

// withRankedPages is withBrowsePages for a test that reads ranks: the page parser
// stamps the rank the crawler asks for on every asset, and so does this.
func withRankedPages(t *testing.T, f func(s fetcher.Slice, page int64) []uint64) *atomic.Int64 {
	t.Helper()
	orig := fetchBrowsePage
	t.Cleanup(func() { fetchBrowsePage = orig })
	var calls atomic.Int64
	fetchBrowsePage = func(_ context.Context, s fetcher.Slice, page, rank int64) ([]models.Asset, fetcher.FetchOutcome, error) {
		calls.Add(1)
		assets := numbered(f(s, page)...)
		for i := range assets {
			assets[i].InvPopularity = rank
		}
		return assets, fetcher.FetchOK, nil
	}
	return &calls
}

func fakeProbe(t *testing.T, total, perPage int64) {
	t.Helper()
	orig := lightProbe
	t.Cleanup(func() { lightProbe = orig })
	lightProbe = func(context.Context) (int64, int64, error) { return total, perPage, nil }
}

func seedTags(t *testing.T, slugs ...string) {
	t.Helper()
	var tags []models.Tag
	for _, s := range slugs {
		tags = append(tags, models.Tag{Slug: s, Count: 500, Updated: time.Now()})
	}
	require.NoError(t, storage.PutTags(tags))
}

// worldPage is the browse page a made-up site serves: the root and newest views
// list ids that fall from 100000, and a tag's newest view lists its own range.
func worldPage(s fetcher.Slice, page int64) []uint64 {
	switch {
	case s.IsRoot():
		return descending(100000 - 36*uint64(page))
	case s.IsNewestRoot():
		return descending(90000 - 36*uint64(page))
	case s.IsNewestTag():
		return descending(80000 + uint64(len(s.Tags[0]))*1000 - 36*uint64(page))
	}
	return descending(70000 - 36*uint64(page))
}

func TestTheLightAssetsPhaseWalksThePlanAndReportsWhatItHeld(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedTags(t, "fonts", "icons")
	fakeProbe(t, 150000, 36)
	var mu sync.Mutex
	read := map[string]int{}
	withRankedPages(t, func(s fetcher.Slice, page int64) []uint64 {
		mu.Lock()
		read[s.Label()]++
		mu.Unlock()
		return worldPage(s, page)
	})
	cfg := crawlConfig{tagCacheMaxAge: time.Hour, checkpointMaxAge: time.Hour, lightWeeks: 8}

	run, err := runLightAssetsPhase(cfg, 0, 85000)

	require.NoError(t, err)
	assert.EqualValues(t, 200, run.rootDepth)
	assert.Equal(t, 200*36, run.rootIDs)
	assert.Equal(t, 200*36, run.newestIDs)
	assert.EqualValues(t, 150000, run.total)
	assert.Equal(t, 200, read["root"])
	assert.Equal(t, 200, read["newest"])
	assert.NotZero(t, read["newest/tag-fonts"], "the newest view of each tag is read")
	assert.NotZero(t, read["newest/tag-icons"])
	assert.Less(t, read["newest/tag-fonts"], 200, "and stopped by the mark")
	assert.NoError(t, checkViewIDs(run.rootIDs, run.newestIDs, 36))

	var root, newest *models.Asset
	for i := range run.sighted {
		a := &run.sighted[i]
		if a.GameId == "99964" {
			root = a
		}
		if a.GameId == "89964" {
			newest = a
		}
	}
	require.NotNil(t, root)
	require.NotNil(t, newest)
	assert.EqualValues(t, 1, root.InvPopularity, "a root page is the popularity rank")
	assert.Zero(t, root.InvRecency)
	assert.EqualValues(t, 1, newest.InvRecency, "the newest view's page is the recency rank")
	assert.Greater(t, newest.InvPopularity, run.rootDepth, "an asset only the newest view found ranks behind the root view")
	assert.Equal(t, []string{"fonts", "icons"}, tagsOfSighted(run.sighted, "84964"), "the newest view of a tag teaches the asset its tag")

	cp, _, err := storage.GetCheckpointFor(storage.PhaseLight)
	require.NoError(t, err, "the phase leaves a complete checkpoint behind")
	assert.Equal(t, storage.PhaseLight, cp.Phase)
	assert.Len(t, cp.Assets, len(run.sighted))
	assert.Equal(t, 0, cp.Part)
	assert.Equal(t, 8, cp.Parts)
	_, _, err = storage.GetCheckpoint()
	assert.Error(t, err, "checkpoint.json is not touched")
}

func tagsOfSighted(assets []models.Asset, id string) []string {
	for _, a := range assets {
		if a.GameId == id {
			return a.Tags
		}
	}
	return nil
}

func TestTheLightAssetsPhaseResumesWithoutReadingTwice(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedTags(t, "fonts")
	fakeProbe(t, 150000, 36)
	calls := withRankedPages(t, worldPage)
	cfg := crawlConfig{tagCacheMaxAge: time.Hour, checkpointMaxAge: time.Hour, lightWeeks: 8}
	first, err := runLightAssetsPhase(cfg, 3, 85000)
	require.NoError(t, err)
	readFirst := calls.Load()

	// The catalog has grown 10 percent since: a light run resumes anyway.
	fakeProbe(t, 165000, 36)
	second, err := runLightAssetsPhase(cfg, 3, 85000)

	require.NoError(t, err)
	assert.Equal(t, readFirst, calls.Load(), "no browse view is read twice")
	assert.True(t, second.crawler.resumed)
	assert.Len(t, second.sighted, len(first.sighted))
	assert.Equal(t, first.rootIDs, second.rootIDs)
	assert.Equal(t, first.newestIDs, second.newestIDs)
	assert.Equal(t, first.rootDepth, second.rootDepth)
}

func TestTheLightAssetsPhaseFailsWhenItsViewsWereCutShort(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedTags(t, "fonts")
	fakeProbe(t, 150000, 36)
	withBrowsePages(t, func(fetcher.Slice, int64) ([]models.Asset, fetcher.FetchOutcome) {
		return nil, fetcher.FetchFailed
	})
	cfg := crawlConfig{tagCacheMaxAge: time.Hour, checkpointMaxAge: time.Hour, lightWeeks: 8}

	_, err := runLightAssetsPhase(cfg, 0, 85000)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed on every page")
}

func TestTheLightAssetsPhaseNeedsTheCountAndTheFirstPage(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedTags(t, "fonts")
	orig := lightProbe
	t.Cleanup(func() { lightProbe = orig })
	lightProbe = func(context.Context) (int64, int64, error) { return 0, 0, fmt.Errorf("blocked") }
	calls := withBrowsePages(t, func(fetcher.Slice, int64) ([]models.Asset, fetcher.FetchOutcome) {
		return nil, fetcher.FetchFailed
	})

	_, err := runLightAssetsPhase(crawlConfig{tagCacheMaxAge: time.Hour, lightWeeks: 8}, 0, 1)

	require.Error(t, err)
	assert.Zero(t, calls.Load(), "nothing is read when the site does not answer the count")
}

func TestFetchPagesWithoutIDsIsWhatItWas(t *testing.T) {
	calls := withBrowsePages(t, func(_ fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome) {
		return numbered(uint64(page)*10, uint64(page)*10+1), fetcher.FetchOK
	})
	c := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, 1000, 0, 1)

	perPage, exhausted, failed := c.fetchPages(fetcher.Slice{Catalog: fetcher.CatalogAssets}, 1, 4, true)

	assert.Equal(t, []int{2, 2, 2, 2}, perPage)
	assert.False(t, exhausted)
	assert.Zero(t, failed)
	assert.EqualValues(t, 4, calls.Load())
}
