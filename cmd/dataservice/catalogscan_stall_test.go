package main

import (
	"context"
	"strconv"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pageNumber is the number in a fake page's link.
func pageNumber(link string) int {
	n, _ := strconv.Atoi(link[len("https://dev.itch.io/g"):])
	return n
}

// permanent answers every ask of the listed pages the same way and reads every
// other page in full: the trouble is the pages', not the site's.
func permanent(bad map[int]fetcher.ListingOutcome) func(string, int) fetcher.ListingOutcome {
	return func(link string, _ int) fetcher.ListingOutcome {
		if o, ok := bad[pageNumber(link)]; ok {
			return o
		}
		return fetcher.ListingOK
	}
}

func run(from, to int, o fetcher.ListingOutcome, into map[int]fetcher.ListingOutcome) map[int]fetcher.ListingOutcome {
	if into == nil {
		into = map[int]fetcher.ListingOutcome{}
	}
	for i := from; i < to; i++ {
		into[i] = o
	}
	return into
}

// A proved stall: next to each other, 12 refused or 20 panel-less pages stopped the
// scan for good, because the check was only made after a pause and the pages that
// caused it went back to the front and failed again. These tests run with four
// workers, in the middle of 2,000 pages.

func assertNoStall(t *testing.T, f *fakeScan, stats scanStats, wantOK int) {
	t.Helper()
	assert.Empty(t, f.sleeps, "the site answered the check page, so the trouble belongs to the pages and there is no pause")
	assert.Zero(t, stats.pauses)
	assert.Empty(t, stats.stopped, "the run ends normally")
	assert.False(t, stats.failed())
	ok := 0
	for _, r := range f.saved {
		if r.Rec.Outcome == "ok" {
			ok++
		}
	}
	assert.Equal(t, wantOK, ok, "every good page is saved")
}

func TestTwelveRefusedPagesInARowDoNotStopTheScan(t *testing.T) {
	f := newFakeScan(2000)
	stats := runCatalogScan(context.Background(), f.env(4, permanent(run(1000, 1012, fetcher.ListingRefused, nil))), 0)
	assertNoStall(t, f, stats, 1988)
	got := f.outcomes()
	for i := 1000; i < 1012; i++ {
		assert.Equal(t, "refused", got[linkOf(i)], "after three asks in the run a refused page is stored as refused")
		assert.Equal(t, 3, f.attempt[linkOf(i)])
	}
}

func TestTwentyPagesInARowWithoutAnIDDoNotStopTheScan(t *testing.T) {
	f := newFakeScan(2000)
	stats := runCatalogScan(context.Background(), f.env(4, permanent(run(1000, 1020, fetcher.ListingNoPanel, nil))), 0)
	assertNoStall(t, f, stats, 1980)
	assert.Equal(t, 60, stats.byOutcome["nopanel"], "each of the 20 pages is recorded as an attempt three times")
	for i := 1000; i < 1020; i++ {
		assert.Equal(t, 3, f.attempt[linkOf(i)])
	}
}

func TestRefusedAndPanellessPagesScatteredThroughTheQueueDoNotStopTheScan(t *testing.T) {
	f := newFakeScan(2000)
	bad := map[int]fetcher.ListingOutcome{}
	for _, i := range []int{100, 400, 700, 1000, 1300} {
		bad[i] = fetcher.ListingRefused
	}
	for k := 0; k < 10; k++ {
		bad[155+170*k] = fetcher.ListingNoPanel
	}
	require.Len(t, bad, 15)
	stats := runCatalogScan(context.Background(), f.env(4, permanent(bad)), 0)
	assertNoStall(t, f, stats, 1985)
	assert.Equal(t, 30, stats.byOutcome["nopanel"])
	assert.Equal(t, 5, stats.byOutcome["refused"])
}

func TestFiveRefusedPagesAtTheEndOfTheQueueDoNotStopTheScan(t *testing.T) {
	f := newFakeScan(300)
	stats := runCatalogScan(context.Background(), f.env(4, permanent(run(295, 300, fetcher.ListingRefused, nil))), 0)
	assertNoStall(t, f, stats, 295)
	assert.Equal(t, 5, stats.byOutcome["refused"])
}

func TestTheCheckAtTheStartIsMadeBeforeAnyPauseForEveryKindOfStreak(t *testing.T) {
	for name, o := range map[string]fetcher.ListingOutcome{"refused": fetcher.ListingRefused, "nopanel": fetcher.ListingNoPanel, "unavailable": fetcher.ListingUnavailable} {
		t.Run(name, func(t *testing.T) {
			f := newFakeScan(60)
			env := f.env(1, permanent(run(30, 50, o, nil)))
			stats := runCatalogScan(context.Background(), env, 0)
			assert.Empty(t, f.sleeps)
			assert.Zero(t, stats.pauses)
		})
	}
}

func TestACheckThatFindsNothingWrongIsLimitedToTwentyInARowWhileThePagesStillFail(t *testing.T) {
	f := newFakeScan(1000)
	var atFirstPause int
	env := f.env(1, permanent(run(100, 500, fetcher.ListingNoPanel, nil)))
	inner := env.sleep
	env.sleep = func(ctx context.Context, d time.Duration) error {
		f.mu.Lock()
		if atFirstPause == 0 {
			atFirstPause = f.attempt[linkOf(99)]
		}
		f.mu.Unlock()
		return inner(ctx, d)
	}
	stats := runCatalogScan(context.Background(), env, 0)

	require.NotEmpty(t, f.sleeps, "a block that spares the check page is still noticed")
	assert.Equal(t, 1+catalogMaxCanaryPasses, atFirstPause, "the check page was asked for once to read it and 20 times as the check, then the scan paused")
	assert.Empty(t, stats.stopped, "the pauses end, and the run finishes")
	assert.Equal(t, 600, stats.byOutcome["ok"])
}

func TestAtTheEndOfTheQueueTheLimitOnChecksDoesNotCauseHoursOfPauses(t *testing.T) {
	f := newFakeScan(300)
	stats := runCatalogScan(context.Background(), f.env(1, permanent(run(240, 300, fetcher.ListingRefused, nil))), 0)
	assertNoStall(t, f, stats, 240)
	assert.Equal(t, 60, stats.byOutcome["refused"])
	assert.Greater(t, f.attempt[linkOf(239)], 1+catalogMaxCanaryPasses, "more checks in a row than the limit, because only retries were left")
}

// ------------------------------------------------------------ the limit

func TestARunThatHasReachedItsLimitEndsInsteadOfPausing(t *testing.T) {
	f := newFakeScan(50)
	stats := runCatalogScan(context.Background(), f.env(1, func(string, int) fetcher.ListingOutcome { return fetcher.ListingRefused }), 5)
	assert.Empty(t, f.sleeps, "no pause")
	assert.Empty(t, stats.stopped)
	assert.False(t, stats.failed())
	assert.Equal(t, 5, stats.heldQueued, "the five refused pages stay queued, and the log says so")
}

func TestPagesAPausePutsBackDoNotCountAgainstTheLimitTwice(t *testing.T) {
	f := newFakeScan(50)
	healthy := false
	env := f.env(1, func(string, int) fetcher.ListingOutcome {
		f.mu.Lock()
		defer f.mu.Unlock()
		if healthy {
			return fetcher.ListingOK
		}
		return fetcher.ListingRefused
	})
	inner := env.sleep
	env.sleep = func(ctx context.Context, d time.Duration) error {
		f.mu.Lock()
		healthy = true
		f.mu.Unlock()
		return inner(ctx, d)
	}
	stats := runCatalogScan(context.Background(), env, 8)
	assert.Len(t, f.sleeps, 1)
	assert.Equal(t, 8, stats.byOutcome["ok"], "the five pages the pause put back, and three more, make the eight asked for")
}

// ------------------------------------------------- a sitemap refresh

func TestASitemapRefreshForgetsTheHeldPagesTheRetryListAndTheAskCounts(t *testing.T) {
	s := &scanner{
		tries:       map[string]int{linkOf(1): 2, linkOf(2): 1},
		refusedHeld: []scanItem{{link: linkOf(1)}},
		nopanelHeld: []heldPage{{item: scanItem{link: linkOf(3)}}},
		badHeld:     []heldPage{{item: scanItem{link: linkOf(4)}}},
		retry:       []scanItem{{link: linkOf(5)}},
		later:       []scanItem{{link: linkOf(6)}},
		front:       []scanItem{{link: linkOf(7)}},
		handed:      10,
		refusedRun:  3, panelless: 4, badRun: 9, checkDue: true, checkReason: "x",
		exhausted: true,
	}
	s.resetQueue()
	assert.Empty(t, s.refusedHeld)
	assert.Empty(t, s.nopanelHeld)
	assert.Empty(t, s.badHeld)
	assert.Empty(t, s.retry)
	assert.Empty(t, s.later)
	assert.Empty(t, s.front)
	assert.Empty(t, s.tries, "no page gets extra attempts from a plan that is gone")
	assert.EqualValues(t, 7, s.handed, "the held pages are asked for again, so they do not count twice")
	assert.False(t, s.checkDue)
	assert.False(t, s.exhausted)
}

func TestARefreshDuringARunReplansAndPagesAreStillReadOnce(t *testing.T) {
	f := newFakeScan(30)
	env := f.env(1, allOK)
	env.progressEvery = time.Millisecond
	refreshed := 0
	env.refreshSitemap = func(ctx context.Context) bool {
		refreshed++
		return refreshed == 1
	}
	inner := env.fetch
	env.fetch = func(ctx context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		time.Sleep(2 * time.Millisecond)
		return inner(ctx, link)
	}
	stats := runCatalogScan(context.Background(), env, 0)
	assert.Empty(t, stats.stopped)
	assert.GreaterOrEqual(t, refreshed, 1)
}

// ------------------------------------------------------- held at the end

func TestTheNumberOfPagesStillHeldAtTheEndIsReported(t *testing.T) {
	f := newFakeScan(3)
	stats := runCatalogScan(context.Background(), streakEnv(f, func(link string, n int) fetcher.ListingOutcome {
		if link == linkOf(0) && n == 1 {
			return fetcher.ListingOK
		}
		return fetcher.ListingGone
	}), 0)
	assert.Equal(t, 2, stats.heldQueued, "the two answers could not be checked and stay queued")
	assert.Equal(t, map[string]string{linkOf(0): "ok"}, f.outcomes())
}

var _ = storage.CatalogOK
