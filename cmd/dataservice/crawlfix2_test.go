package main

import (
	"context"
	"errors"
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

func withBrowsePages(t *testing.T, f func(s fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome)) *atomic.Int64 {
	t.Helper()
	orig := fetchBrowsePage
	t.Cleanup(func() { fetchBrowsePage = orig })
	var calls atomic.Int64
	fetchBrowsePage = func(_ context.Context, s fetcher.Slice, page, _ int64) ([]models.Asset, fetcher.FetchOutcome, error) {
		calls.Add(1)
		a, o := f(s, page)
		return a, o, nil
	}
	return &calls
}

func assetSlices() []fetcher.Slice {
	tags := []models.Tag{{Slug: "a", Count: 5000}, {Slug: "b", Count: 5000}, {Slug: "c", Count: 5000}}
	return fetcher.PlanSlices(fetcher.CatalogAssets, tags, 36)
}

func TestTheAssetsPhaseStopsOnSustainedFailedBatches(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	calls := withBrowsePages(t, func(fetcher.Slice, int64) ([]models.Asset, fetcher.FetchOutcome) {
		return nil, fetcher.FetchFailed
	})
	c := newCrawler(crawlConfig{coverageTarget: 0.95, minYield: 0.05}, fetcher.CatalogAssets, 36, 50000, 0, 5)

	c.run(assetSlices())

	assert.LessOrEqual(t, calls.Load(), int64(maxFailedBatches*maxConcurrentRequests), "five batches of eight pages, then the phase gives up")
	assert.Empty(t, c.doneSlices, "the slice it was cut short in is not marked done")
}

func TestAHaltedCrawlSavesWhatItCollectedForTheNextRun(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	withBrowsePages(t, func(_ fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome) {
		if page > 8 {
			return nil, fetcher.FetchFailed
		}
		return []models.Asset{{GameId: "item-" + string(rune('a'+page))}}, fetcher.FetchOK
	})
	c := newCrawler(crawlConfig{coverageTarget: 0.95, minYield: 0}, fetcher.CatalogAssets, 36, 50000, 0, 5)
	c.lastCheckpoint = time.Now()

	c.run(assetSlices())

	require.True(t, c.halted())
	cp, _, err := storage.GetCheckpoint()
	require.NoError(t, err, "a halted crawl may be refused at the coverage floor, and then the checkpoint is all that is left of it")
	assert.Len(t, cp.Assets, 8)
	assert.Empty(t, cp.DoneSlices, "the slice it was cut short in is not marked done")
}

func TestAPartiallyFailingAssetsPhaseKeepsGoing(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	calls := withBrowsePages(t, func(s fetcher.Slice, page int64) ([]models.Asset, fetcher.FetchOutcome) {
		if page%8 == 0 {
			return []models.Asset{{GameId: s.Label() + "-" + string(rune('a'+page%26))}}, fetcher.FetchOK
		}
		return nil, fetcher.FetchFailed
	})
	c := newCrawler(crawlConfig{coverageTarget: 0.95, minYield: 0}, fetcher.CatalogAssets, 36, 50000, 200, 5)

	c.run(assetSlices())

	assert.Greater(t, calls.Load(), int64(maxFailedBatches*maxConcurrentRequests))
}

func TestSustainedServerErrorsAndTimeoutsStopTheDetailsStage(t *testing.T) {
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage {
		return fetcher.GamePage{Outcome: fetcher.GamePageUnavailable}
	})
	f := models.NewGameTagFile()
	plan := planGameReads(linkedGames(30), f, time.Now(), 0)

	st := readGameTags(context.Background(), plan, &f, env)

	assert.Equal(t, gameTagsSustainedRefusals, st.pages)
	assert.Contains(t, st.stopped, "in a row")
	assert.Len(t, f.Games, gameTagsSustainedRefusals, "the pages that stopped the run are recorded, or the next run plans them first again")
	for _, r := range f.Games {
		assert.Equal(t, models.GameTagFailed, r.Outcome)
	}
}

func TestAnAnsweredPageBreaksTheRunOfServerErrors(t *testing.T) {
	var n atomic.Int64
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage {
		if n.Add(1)%gameTagsSustainedRefusals == 0 {
			return okPage("x")
		}
		return fetcher.GamePage{Outcome: fetcher.GamePageUnavailable}
	})
	f := models.NewGameTagFile()
	plan := planGameReads(linkedGames(20), f, time.Now(), 0)

	st := readGameTags(context.Background(), plan, &f, env)

	assert.Empty(t, st.stopped)
	assert.Equal(t, 20, st.pages)
}

func TestAFailingSaveBacksOffInsteadOfRetryingOnEveryPage(t *testing.T) {
	var saves atomic.Int64
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage {
		time.Sleep(2 * time.Millisecond)
		return okPage("x")
	})
	env.flushPages = 1
	env.saveBackoff = 40 * time.Millisecond
	env.save = func(models.GameTagFile) error {
		saves.Add(1)
		return errors.New("no space left on device")
	}
	f := models.NewGameTagFile()
	plan := planGameReads(linkedGames(100), f, time.Now(), 0)

	readGameTags(context.Background(), plan, &f, env)

	assert.Less(t, saves.Load(), int64(15), "a save per page would be 100")
	assert.Len(t, f.Games, 100, "every reading is still in memory")
}

func TestReadingsHeldInMemoryAreSavedWhenSpaceReturns(t *testing.T) {
	var mu sync.Mutex
	var last map[string]models.GameTagReading
	var calls int
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage {
		time.Sleep(2 * time.Millisecond)
		return okPage("x")
	})
	env.flushPages = 1
	env.saveBackoff = 20 * time.Millisecond
	env.save = func(f models.GameTagFile) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls <= 3 {
			return errors.New("no space left on device")
		}
		last = map[string]models.GameTagReading{}
		for k, v := range f.Games {
			last[k] = v
		}
		return nil
	}
	f := models.NewGameTagFile()
	plan := planGameReads(linkedGames(60), f, time.Now(), 0)

	readGameTags(context.Background(), plan, &f, env)

	mu.Lock()
	defer mu.Unlock()
	assert.Len(t, last, 60, "the first readings, read while saving failed, are in the file that finally got written")
}

func TestACrawlThatEndsInFailureLetsTheStageResume(t *testing.T) {
	t.Setenv("GAME_TAGS_MAX_PAGES", "100")
	publishedWithLinks(t, 8)
	gate := make(chan struct{})
	var once sync.Once
	n := fakePages(t, func(string) fetcher.GamePage {
		once.Do(func() { <-gate })
		return okPage("pixel-art")
	})

	require.True(t, startGameTags(loadCrawlConfig(), 0))
	require.Eventually(t, func() bool { return n.Load() == 1 }, 5*time.Second, 5*time.Millisecond)

	crawlEnds := make(chan struct{})
	require.True(t, startScrapeWith(func() error {
		<-crawlEnds
		return errors.New("crawl failed")
	}, nil))
	close(gate)
	require.Eventually(t, func() bool { return !gameTagsRunning.Load() }, 5*time.Second, 5*time.Millisecond)
	assert.EqualValues(t, 1, n.Load(), "the stage stepped aside for the crawl after the page in flight")

	close(crawlEnds)

	require.Eventually(t, func() bool { return n.Load() == 8 }, 10*time.Second, 5*time.Millisecond, "the stage resumed without waiting for a scheduler check")
	waitForStage(t)
	assert.Len(t, storage.GetGameTags().Games, 8)
}
