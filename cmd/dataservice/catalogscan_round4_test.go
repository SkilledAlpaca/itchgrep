package main

import (
	"context"
	"errors"
	"os"
	"strings"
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

// ----------------------------------------- a crawl and removed scanned games

func TestACrawlPublishDropsCarriedScannedGamesWhenTheyWereRemovedAfterItsRead(t *testing.T) {
	fakePhases(t, nil, nil)
	carried := append(gameEntries("old", 3), scannedEntries("8", 4)...)
	// The crawl read the published games, and then catalog-publish -remove-scanned
	// ran, before the crawl took the publish lock.
	require.NoError(t, setScannedRemoved(true))
	require.NoError(t, publishCrawl(assetEntries("a", 2), nil, carried))
	_, games := publishedKinds(t)
	assert.Equal(t, []string{"old0", "old1", "old2"}, ids(games), "the scanned games are not put back")
}

func TestACrawlPublishKeepsCarriedScannedGamesWhenNothingWasRemoved(t *testing.T) {
	fakePhases(t, nil, nil)
	carried := append(gameEntries("old", 3), scannedEntries("8", 4)...)
	require.NoError(t, publishCrawl(assetEntries("a", 2), nil, carried))
	_, games := publishedKinds(t)
	assert.Len(t, games, 7)
}

// ------------------------------------------------ a fresh process, no canary

func TestAFreshProcessWithNothingPublishedDoesNotPauseUntilItGivesUpOnTheFirstRefusedPages(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 530)
	var mu sync.Mutex
	var sleeps []time.Duration
	// The newest 30 pages are refused every time; the rest read.
	withScanEnv(t, commandEnv(func(link string) fetcher.ListingOutcome {
		mu.Lock()
		defer mu.Unlock()
		if pageNumber(link) >= 500 {
			return fetcher.ListingRefused
		}
		return fetcher.ListingOK
	}, &sleeps))

	require.NoError(t, catalogScanCommand(nil, context.Background()), "no 48 hours of pauses on the same five pages")
	assert.LessOrEqual(t, len(sleeps), 8, "a handful of pauses, each on pages that then went to the end of the queue")
	for i := 0; i < 500; i++ {
		assert.Equal(t, storage.CatalogOK, recordFor(t, linkOf(i)).Outcome, linkOf(i))
	}
	for i := 500; i < 530; i++ {
		assert.Equal(t, storage.CatalogRefused, recordFor(t, linkOf(i)).Outcome, "refused three times at the end of the queue")
	}
}

func TestPagesReadInFullByAnEarlierRunAreTheCheckPagesOfAFreshProcess(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 100)
	var results []storage.CatalogResult
	for i := 0; i < 60; i++ {
		results = append(results, storage.CatalogResult{Link: linkOf(i), Rec: storage.CatalogRecord{ID: "x", Title: "T", Outcome: storage.CatalogOK, Source: storage.CatalogSourcePage}})
	}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error { return c.SaveResults(results) }))
	var mu sync.Mutex
	asked := map[string]int{}
	var sleeps []time.Duration
	withScanEnv(t, commandEnv(func(link string) fetcher.ListingOutcome {
		mu.Lock()
		defer mu.Unlock()
		asked[link]++
		if pageNumber(link) >= 92 && asked[link] == 1 {
			return fetcher.ListingRefused
		}
		return fetcher.ListingOK
	}, &sleeps))

	require.NoError(t, catalogScanCommand(nil, context.Background()))
	assert.Empty(t, sleeps, "the check read one of the pages the earlier run had read, so the refusals were the pages' own")
}

func TestSampleOKPagesPicksPagesReadInFullAndNothingElse(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 200)
	var results []storage.CatalogResult
	for i := 0; i < 200; i++ {
		rec := storage.CatalogRecord{ID: "x", Title: "T", Outcome: storage.CatalogOK, Source: storage.CatalogSourcePage}
		switch {
		case i%4 == 1:
			rec = storage.CatalogRecord{Outcome: storage.CatalogGone, Source: storage.CatalogSourcePage}
		case i%4 == 2:
			rec.Source = storage.CatalogSourceBrowse
		}
		results = append(results, storage.CatalogResult{Link: linkOf(i), Rec: rec})
	}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error { return c.SaveResults(results) }))
	var got []string
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) (err error) { got, err = c.SampleOKPages(20); return }))
	require.Len(t, got, 20)
	seen := map[string]bool{}
	for _, l := range got {
		assert.False(t, seen[l])
		seen[l] = true
		rec := recordFor(t, l)
		assert.Equal(t, storage.CatalogOK, rec.Outcome, l)
		assert.False(t, rec.IsBrowse(), l)
	}
}

// ---------------------------------------------------- the sitemap retry

func TestTheSitemapIsReadAgainSixHoursAfterAFirstGenerationThatStartedWithFailedFilesUntilAReadIsComplete(t *testing.T) {
	now := time.Unix(10_000_000, 0)
	meta := storage.CatalogMeta{Gen: 1, SitemapAt: now.Unix(), SitemapTriedAt: now.Unix(), SitemapFailed: []string{"games_5.xml"}}
	assert.False(t, sitemapDue(meta, now.Add(5*time.Hour)))
	assert.True(t, sitemapDue(meta, now.Add(6*time.Hour+time.Minute)), "retried after six hours, though the generation is a day old")
	meta.SitemapTriedAt = now.Add(6 * time.Hour).Unix()
	assert.False(t, sitemapDue(meta, now.Add(7*time.Hour)), "and six hours after each try")
	meta.SitemapFailed = nil
	assert.False(t, sitemapDue(meta, now.Add(30*time.Hour)), "once a read is complete the weekly rule is all that is left")
}

func TestFailedFileNamesOfTheFirstGenerationAreKeptAndAClearedByACompleteRead(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	now := time.Unix(10_000_000, 0)
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		started, err := c.FinishSitemapNamed(1, 10, false, []string{"games_5.xml", "games_9.xml"}, now)
		require.NoError(t, err)
		require.True(t, started)
		meta, _ := c.Meta()
		assert.Equal(t, []string{"games_5.xml", "games_9.xml"}, meta.SitemapFailed)

		started, err = c.FinishSitemapNamed(2, 10, false, []string{"games_5.xml"}, now.Add(7*time.Hour))
		require.NoError(t, err)
		assert.False(t, started, "a later generation needs every file")
		meta, _ = c.Meta()
		assert.Equal(t, []string{"games_5.xml", "games_9.xml"}, meta.SitemapFailed, "and the retry goes on")

		started, err = c.FinishSitemapNamed(2, 10, true, nil, now.Add(14*time.Hour))
		require.NoError(t, err)
		assert.True(t, started)
		meta, _ = c.Meta()
		assert.Empty(t, meta.SitemapFailed, "a complete read ends the retries")
		return nil
	}))
}

// ----------------------------------------------------- the refusal rate

// everyTenth is the pages whose number ends in 5.
func everyNth(n int, link string) bool { return pageNumber(link)%n == 5 }

func TestMoreThanFivePercentRefusedOverFiveHundredReadsPausesTheScan(t *testing.T) {
	f := newFakeScan(1000)
	stats := runCatalogScan(context.Background(), f.env(1, func(link string, attempt int) fetcher.ListingOutcome {
		if attempt == 1 && everyNth(10, link) {
			return fetcher.ListingRefused
		}
		return fetcher.ListingOK
	}), 0)
	require.NotEmpty(t, f.sleeps, "one read in ten refused, with no streak of five, is a rate to slow down for")
	assert.Equal(t, 15*time.Minute, f.sleeps[0])
	assert.Empty(t, stats.stopped)
	assert.Equal(t, 1000, stats.byOutcome["ok"], "every page is read in the end")
}

func TestFourPercentRefusedDoesNotPauseTheScan(t *testing.T) {
	f := newFakeScan(1000)
	stats := runCatalogScan(context.Background(), f.env(1, func(link string, attempt int) fetcher.ListingOutcome {
		if attempt == 1 && everyNth(25, link) {
			return fetcher.ListingRefused
		}
		return fetcher.ListingOK
	}), 0)
	assert.Empty(t, f.sleeps)
	assert.Equal(t, 1000, stats.byOutcome["ok"])
}

func TestTooManyRetriedRepliesCountAsRefusalsEvenWhenTheRetryWorked(t *testing.T) {
	var replies atomic.Int64
	answer := func(link string, attempt int) fetcher.ListingOutcome {
		if attempt == 1 && everyNth(10, link) {
			replies.Add(1)
		}
		return fetcher.ListingOK
	}
	f := newFakeScan(1000)
	env := f.env(1, answer)
	env.refusals = replies.Load
	stats := runCatalogScan(context.Background(), env, 0)
	require.NotEmpty(t, f.sleeps, "every page read in full, but one 429 reply in ten")
	assert.Equal(t, 1000, stats.byOutcome["ok"])
	assert.Zero(t, stats.refused, "none of the pages ended refused")
}

func TestARefusalRateInTheLastRetriesDoesNotPauseTheScan(t *testing.T) {
	f := newFakeScan(80)
	env := f.env(1, permanent(run(20, 80, fetcher.ListingRefused, nil)))
	env.rateWindow = 100
	stats := runCatalogScan(context.Background(), env, 0)
	assert.Empty(t, f.sleeps, "the window filled while only end-of-queue retries were left")
	assert.Empty(t, stats.stopped)
	assert.Equal(t, 60, stats.byOutcome["refused"])
}

func TestAfterARatePauseANewWindowStarts(t *testing.T) {
	var replies atomic.Int64
	f := newFakeScan(1500)
	env := f.env(1, func(link string, attempt int) fetcher.ListingOutcome {
		if attempt == 1 && pageNumber(link) < 500 && everyNth(10, link) {
			replies.Add(1)
		}
		return fetcher.ListingOK
	})
	env.refusals = replies.Load
	runCatalogScan(context.Background(), env, 0)
	assert.Len(t, f.sleeps, 1, "only the first window was over the rate; the pause did not carry its count into the next ones")
}

// -------------------------------------------- the pause count, a canary pass

func TestACheckThatPassesDoesNotResetThePauseCount(t *testing.T) {
	f := newFakeScan(30)
	canary := "https://c.itch.io/1"
	env := f.env(1, func(link string, attempt int) fetcher.ListingOutcome {
		if link == canary {
			switch attempt {
			case 1, 4:
				return fetcher.ListingRefused
			}
			return fetcher.ListingOK
		}
		if pageNumber(link) < 10 {
			return fetcher.ListingRefused
		}
		return fetcher.ListingOK
	})
	env.canaryLinks = func() []string { return []string{canary} }
	runCatalogScan(context.Background(), env, 0)
	require.GreaterOrEqual(t, len(f.sleeps), 2)
	assert.Equal(t, []time.Duration{15 * time.Minute, 30 * time.Minute}, f.sleeps[:2],
		"the check that passed between the two pauses did not make the second a first one")
}

// ---------------------------------------- the run loop and a sitemap refresh

func TestTheRunLoopForgetsTheHeldPagesAndReplansAfterASitemapRefresh(t *testing.T) {
	f := newFakeScan(3)
	var g1Started atomic.Bool
	release := make(chan struct{})
	var once sync.Once
	env := f.env(1, func(link string, attempt int) fetcher.ListingOutcome {
		switch link {
		case linkOf(0):
			if attempt == 1 {
				return fetcher.ListingRefused
			}
		case linkOf(1):
			if attempt == 1 {
				g1Started.Store(true)
				<-release
			}
		}
		return fetcher.ListingOK
	})
	env.progressEvery = time.Millisecond
	env.refreshSitemap = func(context.Context) bool {
		if !g1Started.Load() {
			return false
		}
		first := false
		once.Do(func() { close(release); first = true })
		return first
	}
	stats := runCatalogScan(context.Background(), env, 0)

	assert.Empty(t, stats.stopped)
	assert.Equal(t, 2, f.attempt[linkOf(1)], "the queue was read again from the start after the refresh")
	assert.Equal(t, 2, f.attempt[linkOf(0)], "g0 was asked for again by the new plan, and not a third time from the held list that the refresh forgot")
}

// ------------------------------------------------ the index repair, authors

func TestTheScheduledIndexRepairWritesNoAddressAsAnAuthor(t *testing.T) {
	publishedWithMarkerSetup(t)
	require.NoError(t, storage.PutAssets([]models.Asset{withAddress(assetEntries("a", 1)[0]), withAddress(gameEntries("g", 1)[0])}))
	markUnopenable(t)
	repairMarkedIndexIfDue()
	require.False(t, storage.IndexMarkedStale())
	all, err := storage.GetAssets()
	require.NoError(t, err)
	require.Len(t, all, 2)
	for _, a := range all {
		assert.NotContains(t, a.Author, "@")
	}
	assertNoAddressPublished(t, "mossmaker")
}

// ----------------------------------------------- -remove-scanned, a failure

func TestAFailedRemoveScannedSaysTheChoiceWasSavedAndTheNextGamesPublishRemovesTheGames(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("7", 2), append(gameEntries("old", 3), scannedEntries("8", 4)...))
	orig := putAssets
	putAssets = func(storage.AssetSource) error { return errors.New("disk full") }
	t.Cleanup(func() { putAssets = orig })

	err := catalogPublishCommand([]string{"-remove-scanned"}, context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disk full")
	assert.Contains(t, err.Error(), "the choice to remove the scanned games was saved")
	assert.Contains(t, err.Error(), "the next games publish will remove them")
	assert.True(t, scannedGamesRemoved())
	_, statErr := os.Stat(removedScannedPath())
	assert.NoError(t, statErr)
	assert.True(t, strings.Contains(err.Error(), scannedRemovedFileName))
}
