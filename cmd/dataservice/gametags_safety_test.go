package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/search/query"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPageWithoutThePanelIsAFailureAndKeepsAGoodReading(t *testing.T) {
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage {
		return fetcher.GamePage{Outcome: fetcher.GamePageNoPanel}
	})
	f := models.NewGameTagFile()
	f.Games["g0"] = models.GameTagReading{Slugs: "keep me", Outcome: models.GameTagOK, At: 5}
	st := readGameTags(context.Background(), []gameRead{{id: "g0", link: "x"}, {id: "g1", link: "y"}}, &f, env)

	assert.Equal(t, 2, st.failed)
	assert.Equal(t, 2, st.noPanel)
	assert.Equal(t, 0, st.none, "it is not read as a page without tags")
	assert.Equal(t, "keep me", f.Games["g0"].Slugs)
	assert.Equal(t, models.GameTagOK, f.Games["g0"].Outcome)
	assert.Equal(t, models.GameTagFailed, f.Games["g1"].Outcome)
	assert.Equal(t, 1, f.Games["g1"].Fails)
	assert.Zero(t, st.changed())
}

func TestPanellessPagesInARowStopTheStage(t *testing.T) {
	var calls int
	env, saved := testEnv(func(context.Context, string) fetcher.GamePage {
		calls++
		if calls <= 3 {
			return okPage("a")
		}
		return fetcher.GamePage{Outcome: fetcher.GamePageNoPanel}
	})
	f := models.NewGameTagFile()
	st := readGameTags(context.Background(), planGameReads(linkedGames(40), f, time.Now(), 0), &f, env)

	assert.Contains(t, st.stopped, "without the info panel")
	assert.Equal(t, 3+gameTagsSustainedNoPanel, calls, "it stopped, it did not go on through the list")
	assert.Equal(t, 3, st.ok)
	require.NotEmpty(t, *saved)
	assert.Len(t, (*saved)[len(*saved)-1].Games, 3+gameTagsSustainedNoPanel, "and what was read is saved")
}

func TestAnOkPageBreaksTheRunOfPanellessPages(t *testing.T) {
	var calls int
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage {
		calls++
		if calls%gameTagsSustainedNoPanel == 0 {
			return okPage("a")
		}
		return fetcher.GamePage{Outcome: fetcher.GamePageNoPanel}
	})
	f := models.NewGameTagFile()
	st := readGameTags(context.Background(), planGameReads(linkedGames(40), f, time.Now(), 0), &f, env)
	assert.Empty(t, st.stopped)
	assert.Equal(t, 40, st.pages)
}

func TestOneEmptyReadKeepsAGoodReadingAndASecondReplacesIt(t *testing.T) {
	empty := func(context.Context, string) fetcher.GamePage {
		return fetcher.GamePage{Outcome: fetcher.GamePageNoTags}
	}
	env, _ := testEnv(empty)
	f := models.NewGameTagFile()
	f.Games["g0"] = models.GameTagReading{Slugs: "a b", Outcome: models.GameTagOK, At: 5}
	plan := []gameRead{{id: "g0", link: "x"}}

	st := readGameTags(context.Background(), plan, &f, env)
	assert.Equal(t, 0, st.none)
	assert.Equal(t, 1, st.emptyKept)
	assert.Equal(t, "a b", f.Games["g0"].Slugs, "the first empty read changes nothing the site shows")
	assert.Equal(t, models.GameTagOK, f.Games["g0"].Outcome)
	assert.EqualValues(t, 5, f.Games["g0"].At, "and it is due to be read again on the next run")
	assert.True(t, f.Games["g0"].Empty)

	now := time.Unix(5, 0).Add(gameTagsRefreshAfter + time.Hour)
	again := planGameReads(linkedGames(1), f, now, 0)
	assert.Equal(t, []string{"g0"}, planIDs(again), "the next run reads it first")

	st = readGameTags(context.Background(), plan, &f, env)
	assert.Equal(t, 1, st.none)
	assert.Equal(t, models.GameTagNone, f.Games["g0"].Outcome, "a second empty read, on a later run, replaces it")
	assert.Empty(t, f.Games["g0"].Slugs)
}

func TestATagsReadAfterAnEmptyOneClearsIt(t *testing.T) {
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage { return okPage("c") })
	f := models.NewGameTagFile()
	f.Games["g0"] = models.GameTagReading{Slugs: "a b", Outcome: models.GameTagOK, At: 5, Empty: true}
	readGameTags(context.Background(), []gameRead{{id: "g0", link: "x"}}, &f, env)
	assert.Equal(t, models.GameTagReading{Slugs: "c", Outcome: models.GameTagOK, At: 1_000_000}, f.Games["g0"])
}

func TestAnEmptyReadOfAGameNeverReadIsRecordedAtOnce(t *testing.T) {
	env, _ := testEnv(func(context.Context, string) fetcher.GamePage {
		return fetcher.GamePage{Outcome: fetcher.GamePageNoTags}
	})
	f := models.NewGameTagFile()
	readGameTags(context.Background(), []gameRead{{id: "g0", link: "x"}}, &f, env)
	assert.Equal(t, models.GameTagNone, f.Games["g0"].Outcome)
}

func TestReadingsWrittenBeforeTheEmptyFlagStillLoad(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.PutGameTags(models.GameTagFile{Games: map[string]models.GameTagReading{"g": {Slugs: "a", Outcome: models.GameTagOK, At: 3}}}))
	got := storage.GetGameTags().Games["g"]
	assert.Equal(t, "a", got.Slugs)
	assert.False(t, got.Empty)
}

func TestTheGamesPublishCarriesPageTagsIntoTheIndexAndAssetsJSON(t *testing.T) {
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
	assert.Contains(t, games[1].Tags, "pixel-art", "assets.json")

	idx, err := bleve.Open(storage.IndexPath())
	require.NoError(t, err)
	defer idx.Close()
	q := query.NewTermQuery("pixel-art")
	q.SetField("TagSlugs")
	res, err := idx.Search(bleve.NewSearchRequest(q))
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Total, "the index")
	assert.Equal(t, "g1", res.Hits[0].ID)
}

func TestTheGapRunsFromTheEndOfAFinishedRunAndNotFromItsStart(t *testing.T) {
	now := time.Unix(10_000_000, 0)
	gap := 6 * time.Hour
	at := func(ago time.Duration) int64 { return now.Add(-ago).Unix() }

	left, resuming := gameTagsGapLeft(models.GameTagFile{Run: at(8 * time.Hour), Done: at(2 * time.Hour)}, now, gap)
	assert.Equal(t, 4*time.Hour, left, "a run that began 8 hours ago and ended 2 ago still owes 4")
	assert.False(t, resuming)

	left, _ = gameTagsGapLeft(models.GameTagFile{Run: at(8 * time.Hour), Done: at(7 * time.Hour)}, now, gap)
	assert.Zero(t, left)

	left, resuming = gameTagsGapLeft(models.GameTagFile{Run: at(time.Minute)}, now, gap)
	assert.Zero(t, left, "an unfinished run resumes at once")
	assert.True(t, resuming)

	left, resuming = gameTagsGapLeft(models.GameTagFile{Run: at(time.Hour), Resumes: gameTagsMaxResumes}, now, gap)
	assert.Equal(t, 5*time.Hour, left, "a process that keeps dying waits the gap from its last start")
	assert.False(t, resuming)

	left, _ = gameTagsGapLeft(models.GameTagFile{}, now, gap)
	assert.Zero(t, left, "nothing ever ran")
	left, _ = gameTagsGapLeft(models.GameTagFile{Run: at(time.Minute), Done: at(time.Minute)}, now, 0)
	assert.Zero(t, left, "a gap of zero never waits")
}

func TestAnInterruptedRunResumesAtOnceAndPublishesWhatItSavedWhenItEnds(t *testing.T) {
	publishedWithLinks(t, 6)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int64
	fakePages(t, func(string) fetcher.GamePage {
		if calls.Add(1) == 4 {
			cancel()
			return fetcher.GamePage{Outcome: fetcher.GamePageAborted}
		}
		return okPage("pixel-art")
	})
	dataFile := filepath.Join(storage.Dir(), storage.DataFileName)
	before, err := os.Stat(dataFile)
	require.NoError(t, err)
	opts := gameTagsOptions{rebuild: true, guard: true, minGap: gameTagsStartupGap}

	runGameTagsStage(ctx, opts)

	f := storage.GetGameTags()
	assert.Len(t, f.Games, 3, "what it read is saved")
	assert.Greater(t, f.Run, f.Done, "the run is left unfinished")
	assert.True(t, f.Unpublished)
	after, err := os.Stat(dataFile)
	require.NoError(t, err)
	assert.Equal(t, before.ModTime(), after.ModTime(), "a stopped run does not rebuild")

	st := runGameTagsStage(context.Background(), opts)

	assert.Equal(t, 3, st.ok, "the restart resumed the run, with no gap to wait out")
	f = storage.GetGameTags()
	assert.Len(t, f.Games, 6)
	assert.GreaterOrEqual(t, f.Done, f.Run)
	assert.False(t, f.Unpublished)
	_, games := publishedKinds(t)
	for _, g := range games {
		assert.Contains(t, g.Tags, "pixel-art", "the first run's readings are published too")
	}

	n := calls.Load()
	runGameTagsStage(context.Background(), opts)
	assert.Equal(t, n, calls.Load(), "a finished run waits the gap")
}

func TestReadingsSavedByAStoppedRunArePublishedEvenWhenNothingIsLeftToRead(t *testing.T) {
	publishedWithLinks(t, 3)
	f := models.NewGameTagFile()
	for _, id := range []string{"g0", "g1", "g2"} {
		f.Games[id] = models.GameTagReading{Slugs: "pixel-art", Outcome: models.GameTagOK, At: time.Now().Unix()}
	}
	f.Run, f.Unpublished = time.Now().Add(-time.Hour).Unix(), true
	require.NoError(t, storage.PutGameTags(f))
	n := fakePages(t, func(string) fetcher.GamePage { return okPage("x") })

	runGameTagsStage(context.Background(), gameTagsOptions{rebuild: true, guard: true, minGap: gameTagsStartupGap})

	assert.Zero(t, n.Load())
	_, games := publishedKinds(t)
	for _, g := range games {
		assert.Contains(t, g.Tags, "pixel-art")
	}
	assert.False(t, storage.GetGameTags().Unpublished)
}

func TestAProcessThatKeepsDyingIsNotRestartedIntoTheStageForever(t *testing.T) {
	publishedWithLinks(t, 4)
	n := fakePages(t, func(string) fetcher.GamePage { return okPage("x") })
	f := models.NewGameTagFile()
	f.Run, f.Resumes = time.Now().Add(-time.Hour).Unix(), gameTagsMaxResumes
	require.NoError(t, storage.PutGameTags(f))

	runGameTagsStage(context.Background(), gameTagsOptions{pages: 4, rebuild: true, guard: true, minGap: gameTagsStartupGap})
	assert.Zero(t, n.Load(), "started an hour ago after three resumes: it waits")

	f.Run = time.Now().Add(-7 * time.Hour).Unix()
	require.NoError(t, storage.PutGameTags(f))
	runGameTagsStage(context.Background(), gameTagsOptions{pages: 4, rebuild: true, guard: true, minGap: gameTagsStartupGap})
	assert.EqualValues(t, 4, n.Load(), "and runs once the gap has passed")
	assert.Zero(t, storage.GetGameTags().Resumes, "finishing clears the count")
}

func TestTheSchedulerLoopRechecksAWaitingBacklogWithoutARestart(t *testing.T) {
	quickScheduler(t)
	t.Setenv("GAME_TAGS_MAX_PAGES", "2")
	publishedWithLinks(t, 6)
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now().UTC(), Indexed: 2, GamesStatus: models.GamesStatusFresh}))
	orig := gameTagsStartupGap
	gameTagsStartupGap = 60 * time.Millisecond
	t.Cleanup(func() { gameTagsStartupGap = orig })
	n := fakePages(t, func(string) fetcher.GamePage { return okPage("pixel-art") })

	stop := runScheduler(t, 7*24*time.Hour)
	defer stop()

	require.Eventually(t, func() bool { return n.Load() == 6 }, 20*time.Second, 5*time.Millisecond, "three runs of two pages, one process")
}

func TestAStoppedRunDoesNotRebuildTheIndex(t *testing.T) {
	publishedWithLinks(t, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int64
	fakePages(t, func(string) fetcher.GamePage {
		if calls.Add(1) == 3 {
			cancel()
			return fetcher.GamePage{Outcome: fetcher.GamePageAborted}
		}
		return okPage("pixel-art")
	})
	dataFile := filepath.Join(storage.Dir(), storage.DataFileName)
	before, err := os.Stat(dataFile)
	require.NoError(t, err)

	st := runGameTagsStage(ctx, gameTagsOptions{rebuild: true})

	assert.Equal(t, 2, st.ok)
	assert.Equal(t, "interrupted", st.stopped)
	after, err := os.Stat(dataFile)
	require.NoError(t, err)
	assert.Equal(t, before.ModTime(), after.ModTime(), "docs/deployment.md: a stopped run exits without rebuilding")
	assert.Len(t, storage.GetGameTags().Games, 2)
}

// A partial tag discovery must not replace the vocabulary.

func stubDiscovery(t *testing.T, d fetcher.TagDiscovery) {
	t.Helper()
	orig := discoverTags
	t.Cleanup(func() { discoverTags = orig })
	discoverTags = func(context.Context, fetcher.Catalog, []string, int, int) (fetcher.TagDiscovery, error) {
		return d, nil
	}
}

func gameTagsStored(t *testing.T) map[string]models.Tag {
	t.Helper()
	all, _, err := storage.GetTags()
	require.NoError(t, err)
	out := map[string]models.Tag{}
	for _, tag := range all {
		if tag.Catalog == models.KindGames {
			out[tag.Slug] = tag
		}
	}
	return out
}

func knownGameTags(t *testing.T, n int) []models.Tag {
	t.Helper()
	old := time.Now().Add(-30 * 24 * time.Hour).UTC()
	var tags []models.Tag
	for i := 0; i < n; i++ {
		tags = append(tags, models.Tag{Slug: fmt.Sprintf("tag-%d", i), Count: int64(100 - i), Catalog: models.KindGames, Updated: old})
	}
	require.NoError(t, storage.PutTags(append(tags, models.Tag{Slug: "fonts", Count: 4, Catalog: models.KindAssets, Updated: old})))
	return tags
}

func TestAPartialDiscoveryKeepsTheTagsWhosePagesFailed(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	known := knownGameTags(t, 10)
	var fresh []models.Tag
	for _, tag := range known[:8] {
		tag.Count++
		fresh = append(fresh, tag)
	}
	stubDiscovery(t, fetcher.TagDiscovery{Tags: fresh, Requests: 10, Failed: []string{"tag-8", "tag-9"}})

	got, _, err := loadTagsWithin(context.Background(), crawlConfig{tagCacheMaxAge: time.Hour}, fetcher.CatalogGames, 0)
	require.NoError(t, err)

	stored := gameTagsStored(t)
	assert.Len(t, stored, 10, "the two tags whose pages failed are still known")
	assert.EqualValues(t, 92, stored["tag-8"].Count, "with the count they had")
	assert.EqualValues(t, 101, stored["tag-0"].Count, "and the others carry the new count")
	assert.Len(t, got, 10, "the crawl plans from them too")
	assert.Contains(t, gameTagsStored(t), "tag-9")
	all, _, _ := storage.GetTags()
	assert.Len(t, all, 11, "the asset vocabulary is untouched")
}

func TestATagThatIsNoLongerLinkedIsDropped(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	known := knownGameTags(t, 10)
	stubDiscovery(t, fetcher.TagDiscovery{Tags: known[:9], Requests: 9})

	_, _, err := loadTagsWithin(context.Background(), crawlConfig{tagCacheMaxAge: time.Hour}, fetcher.CatalogGames, 0)
	require.NoError(t, err)
	assert.Len(t, gameTagsStored(t), 9, "a tag nothing failed on, and nothing links to any more, goes")
}

func TestAThinDiscoveryIsNotStoredAsFresh(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	known := knownGameTags(t, 10)
	before, _, err := storage.GetTags()
	require.NoError(t, err)
	stubDiscovery(t, fetcher.TagDiscovery{Tags: known[:4], Requests: 4})

	got, _, err := loadTagsWithin(context.Background(), crawlConfig{tagCacheMaxAge: time.Hour}, fetcher.CatalogGames, 0)
	require.NoError(t, err)

	after, _, err := storage.GetTags()
	require.NoError(t, err)
	assert.Equal(t, before, after, "four tags against ten known is a failed pass, and nothing is written, so the stamps stay old")
	assert.Len(t, got, 10, "the crawl plans from what was known")
}

func TestAnEmptyDiscoveryIsNotStoredAtAll(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	known := knownGameTags(t, 6)
	stubDiscovery(t, fetcher.TagDiscovery{Requests: 6, Failed: []string{"tag-0", "tag-1", "tag-2", "tag-3", "tag-4", "tag-5"}})

	got, _, err := loadTagsWithin(context.Background(), crawlConfig{tagCacheMaxAge: time.Hour}, fetcher.CatalogGames, 0)
	require.NoError(t, err)
	assert.Len(t, got, len(known))
	assert.Len(t, gameTagsStored(t), len(known))

	t.Setenv("DATA_DIR", t.TempDir())
	got, _, err = loadTagsWithin(context.Background(), crawlConfig{tagCacheMaxAge: time.Hour}, fetcher.CatalogGames, 0)
	require.NoError(t, err)
	assert.Empty(t, got)
	_, _, err = storage.GetTags()
	assert.Error(t, err, "with nothing known either, no empty file is written")
}
