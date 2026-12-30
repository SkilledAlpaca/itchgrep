package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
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

// fakeScan stands in for itch.io, the clock and the catalog file.
type fakeScan struct {
	mu      sync.Mutex
	queue   []scanItem
	fetched []string
	saved   []storage.CatalogResult
	batches []int
	sleeps  []time.Duration
	saveErr error
	attempt map[string]int
}

func newFakeScan(n int) *fakeScan {
	f := &fakeScan{attempt: map[string]int{}}
	for i := 0; i < n; i++ {
		f.queue = append(f.queue, scanItem{link: fmt.Sprintf("https://dev.itch.io/g%d", i)})
	}
	return f
}

func goodListing(link string) fetcher.Listing {
	return fetcher.Listing{ID: "id-" + link[strings.LastIndex(link, "/")+1:], Title: "Title " + link, Category: "games", Slugs: []string{"b-tag", "a-tag"}, Ratings: 3}
}

// env builds a scanEnv whose fetch answers by the attempt number of the link.
func (f *fakeScan) env(workers int, answer func(link string, attempt int) fetcher.ListingOutcome) scanEnv {
	var tick int64
	return scanEnv{
		now: func() time.Time {
			f.mu.Lock()
			defer f.mu.Unlock()
			tick++
			return time.Unix(1_000_000+tick, 0)
		},
		fetch: func(ctx context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
			f.mu.Lock()
			f.fetched = append(f.fetched, link)
			f.attempt[link]++
			n := f.attempt[link]
			f.mu.Unlock()
			if ctx.Err() != nil {
				return fetcher.Listing{}, fetcher.ListingAborted
			}
			o := answer(link, n)
			if o == fetcher.ListingOK {
				return goodListing(link), o
			}
			return fetcher.Listing{}, o
		},
		plan: func(after []byte, n int) ([]scanItem, []byte, error) {
			start := 0
			if after != nil {
				start, _ = strconv.Atoi(string(after))
			}
			end := min(start+n, len(f.queue))
			var next []byte
			if end < len(f.queue) {
				next = []byte(strconv.Itoa(end))
			}
			return f.queue[start:end], next, nil
		},
		save: func(batch []storage.CatalogResult) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.saveErr != nil {
				return f.saveErr
			}
			f.saved = append(f.saved, batch...)
			f.batches = append(f.batches, len(batch))
			return nil
		},
		sleep: func(ctx context.Context, d time.Duration) error {
			f.mu.Lock()
			f.sleeps = append(f.sleeps, d)
			f.mu.Unlock()
			return ctx.Err()
		},
		workers:       workers,
		flushPages:    3,
		flushEvery:    time.Hour,
		pauseFirst:    catalogPauseFirst,
		pauseMax:      catalogPauseMax,
		saveBackoff:   time.Millisecond,
		left:          int64(len(f.queue)),
		progressEvery: 0,
	}
}

func allOK(string, int) fetcher.ListingOutcome { return fetcher.ListingOK }

func (f *fakeScan) outcomes() map[string]string {
	out := map[string]string{}
	for _, r := range f.saved {
		out[r.Link] = r.Rec.Outcome
	}
	return out
}

func TestTheScanReadsTheQueueInOrderAndSavesInBatches(t *testing.T) {
	f := newFakeScan(8)
	stats := runCatalogScan(context.Background(), f.env(1, allOK), 0)

	assert.Equal(t, 8, stats.pages)
	assert.Equal(t, 8, stats.byOutcome["ok"])
	assert.Equal(t, 8, stats.byCategory["games"])
	assert.Empty(t, stats.stopped)
	var order []string
	for _, it := range f.queue {
		order = append(order, it.link)
	}
	assert.Equal(t, order, f.fetched)
	assert.Equal(t, []int{3, 3, 2}, f.batches, "saved every three pages and once more at the end")

	first := f.saved[0].Rec
	assert.Equal(t, "ok", first.Outcome)
	assert.Equal(t, "id-g0", first.ID)
	assert.Equal(t, "a-tag b-tag", first.Slugs, "slugs are stored sorted in one string")
	assert.Equal(t, 3, first.Ratings)
	assert.Equal(t, storage.CatalogSourcePage, first.Source)
	assert.NotZero(t, first.At)
}

func TestSeveralWorkersReadEveryPageOnce(t *testing.T) {
	f := newFakeScan(60)
	stats := runCatalogScan(context.Background(), f.env(8, allOK), 0)
	assert.Equal(t, 60, stats.pages)
	assert.Len(t, f.saved, 60)
	seen := map[string]int{}
	for _, l := range f.fetched {
		seen[l]++
	}
	assert.Len(t, seen, 60)
	for l, n := range seen {
		assert.Equal(t, 1, n, l)
	}
}

func TestTheLimitStopsTheScanAfterThatManyPages(t *testing.T) {
	f := newFakeScan(20)
	stats := runCatalogScan(context.Background(), f.env(4, allOK), 5)
	assert.Equal(t, 5, stats.pages)
	assert.Len(t, f.saved, 5)
	assert.Empty(t, stats.stopped)
}

func TestAPageThatFailsIsTriedThreeTimesInTotalAndThenLeftAlone(t *testing.T) {
	f := newFakeScan(3)
	stats := runCatalogScan(context.Background(), f.env(1, func(link string, n int) fetcher.ListingOutcome {
		if link == "https://dev.itch.io/g1" {
			return fetcher.ListingFailed
		}
		return fetcher.ListingOK
	}), 0)

	assert.Equal(t, 3, f.attempt["https://dev.itch.io/g1"])
	assert.Equal(t, 1, f.attempt["https://dev.itch.io/g0"])
	assert.Equal(t, []string{"https://dev.itch.io/g0", "https://dev.itch.io/g1", "https://dev.itch.io/g2", "https://dev.itch.io/g1", "https://dev.itch.io/g2", "https://dev.itch.io/g1", "https://dev.itch.io/g2"}, f.fetched,
		"a failed page goes to the back of the queue, behind the pages not yet read; each failure is held until the last page that read in full is read again to check, which is what the repeated g2 is")
	assert.Equal(t, 3, stats.byOutcome["failed"])
	assert.Equal(t, 2, stats.byOutcome["ok"])
}

func TestAPageThatFailsOnceAndThenWorksIsReadInFull(t *testing.T) {
	f := newFakeScan(2)
	runCatalogScan(context.Background(), f.env(1, func(link string, n int) fetcher.ListingOutcome {
		if link == "https://dev.itch.io/g0" && n == 1 {
			return fetcher.ListingFailed
		}
		return fetcher.ListingOK
	}), 0)
	assert.Equal(t, "ok", f.outcomes()["https://dev.itch.io/g0"])
}

func TestEveryAnswerIsStoredUnderItsOwnOutcome(t *testing.T) {
	f := newFakeScan(5)
	answers := []fetcher.ListingOutcome{fetcher.ListingOK, fetcher.ListingGone, fetcher.ListingRestricted, fetcher.ListingNoIndex, fetcher.ListingRejected}
	runCatalogScan(context.Background(), f.env(1, func(link string, n int) fetcher.ListingOutcome {
		i, _ := strconv.Atoi(link[len("https://dev.itch.io/g"):])
		return answers[i]
	}), 0)
	got := f.outcomes()
	assert.Equal(t, "ok", got["https://dev.itch.io/g0"])
	assert.Equal(t, "gone", got["https://dev.itch.io/g1"])
	assert.Equal(t, "restricted", got["https://dev.itch.io/g2"])
	assert.Equal(t, "noindex", got["https://dev.itch.io/g3"])
	assert.Equal(t, "rejected", got["https://dev.itch.io/g4"])
	assert.Empty(t, f.saved[1].Rec.ID, "only a page that was read in full carries its fields")
}

func TestFiveRefusalsInARowPauseTheScanAndThePagesGoBackInTheQueueUnrecorded(t *testing.T) {
	f := newFakeScan(8)
	var refused int
	stats := runCatalogScan(context.Background(), f.env(1, func(link string, n int) fetcher.ListingOutcome {
		f.mu.Lock()
		defer f.mu.Unlock()
		if refused < 5 {
			refused++
			return fetcher.ListingRefused
		}
		return fetcher.ListingOK
	}), 0)

	assert.Equal(t, []time.Duration{15 * time.Minute}, f.sleeps)
	assert.Equal(t, 1, stats.pauses)
	assert.Equal(t, 8, stats.pages, "after the pause every page is read")
	for link, o := range f.outcomes() {
		assert.Equal(t, "ok", o, "the refused pages were not held against %s", link)
	}
	assert.Equal(t, 2, f.attempt["https://dev.itch.io/g0"], "the first page was asked for again after the pause")
	assert.Empty(t, stats.stopped)
}

func init() { storage.CatalogMinFirstGenLinks = 1 }

func sumDurations(ds []time.Duration) (total time.Duration) {
	for _, d := range ds {
		total += d
	}
	return total
}

func TestPausesDoubleUpToTwoHoursThenStayAtTwoHoursAndEndOnlyAfterFortyEightHours(t *testing.T) {
	f := newFakeScan(50)
	stats := runCatalogScan(context.Background(), f.env(1, func(string, int) fetcher.ListingOutcome { return fetcher.ListingUnavailable }), 0)

	require.NotEmpty(t, f.sleeps, "the scan paused")
	assert.Equal(t, []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 2 * time.Hour}, f.sleeps[:5])
	for _, d := range f.sleeps[3:] {
		assert.Equal(t, 2*time.Hour, d, "after the doubling every pause is two hours")
	}
	total := sumDurations(f.sleeps)
	assert.GreaterOrEqual(t, total, 48*time.Hour)
	assert.Less(t, total-f.sleeps[len(f.sleeps)-1], 48*time.Hour, "it gave up at the first pause that reached 48 hours, not later")
	assert.Contains(t, stats.stopped, "giving up")
	assert.True(t, stats.failed(), "a scan that gave up is a failure for the command")
	assert.Empty(t, f.saved, "nothing was read, so nothing is recorded as a failure")
}

// blockedUntilAPause makes the site refuse everything, the check pages too, from
// the start of a run and after every pause is over only lets goodPages asks
// through before it blocks again. env.sleep is wrapped to end a block.
func blockedUntilAPause(f *fakeScan, env *scanEnv, goodPages int) func(string, int) fetcher.ListingOutcome {
	healthy := goodPages
	inner := env.sleep
	env.sleep = func(ctx context.Context, d time.Duration) error {
		f.mu.Lock()
		healthy = goodPages
		f.mu.Unlock()
		return inner(ctx, d)
	}
	return func(string, int) fetcher.ListingOutcome {
		f.mu.Lock()
		defer f.mu.Unlock()
		if healthy > 0 {
			healthy--
			return fetcher.ListingOK
		}
		return fetcher.ListingRefused
	}
}

func TestAGoodPageStartsTheFortyEightHoursOver(t *testing.T) {
	f := newFakeScan(300)
	var answer func(string, int) fetcher.ListingOutcome
	env := f.env(1, func(l string, n int) fetcher.ListingOutcome { return answer(l, n) })
	env.pauseFirst, env.pauseMax = 2*time.Hour, 2*time.Hour
	answer = blockedUntilAPause(f, &env, 10)
	stats := runCatalogScan(context.Background(), env, 0)
	assert.Empty(t, stats.stopped, "pauses that a good page follows never add up to the 48 hours")
	assert.GreaterOrEqual(t, sumDurations(f.sleeps), 48*time.Hour, "though together they are longer than that")
	assert.Equal(t, 300, stats.byOutcome["ok"]+stats.heldQueued, "every page was read, or is held for the next run because the site was blocked when the queue ended")
}

func TestAGoodPageEndsTheRunOfPausesAndStartsTheCountOver(t *testing.T) {
	f := newFakeScan(40)
	var answer func(string, int) fetcher.ListingOutcome
	env := f.env(1, func(l string, n int) fetcher.ListingOutcome { return answer(l, n) })
	answer = blockedUntilAPause(f, &env, 10)
	runCatalogScan(context.Background(), env, 0)
	require.NotEmpty(t, f.sleeps, "five refusals in a row, and a check page that is refused too, pause the scan")
	for _, d := range f.sleeps {
		assert.Equal(t, 15*time.Minute, d, "every pause is a first one: a good page came between")
	}
}

func TestRefusedPagesNeverCountAsFailuresAndGoToTheEndOfTheRunsQueueAfterAGoodPage(t *testing.T) {
	f := newFakeScan(5)
	stats := runCatalogScan(context.Background(), f.env(1, func(link string, n int) fetcher.ListingOutcome {
		switch link {
		case "https://dev.itch.io/g0", "https://dev.itch.io/g1":
			if n == 1 {
				return fetcher.ListingRefused
			}
		}
		return fetcher.ListingOK
	}), 0)
	for link, o := range f.outcomes() {
		assert.Equal(t, "ok", o, link)
	}
	assert.Len(t, f.saved, 5)
	assert.Zero(t, stats.byOutcome["failed"], "a refusal is the server's answer, not the page's failure")
	assert.Equal(t, []string{
		"https://dev.itch.io/g0", "https://dev.itch.io/g1", "https://dev.itch.io/g2", "https://dev.itch.io/g3", "https://dev.itch.io/g4",
		"https://dev.itch.io/g0", "https://dev.itch.io/g1"}, f.fetched, "the refused pages are asked for again after the rest")
	assert.Empty(t, f.sleeps, "two refusals are not a pause")
}

func TestARefusedPageIsAskedForAtMostThreeTimesARunAndThenStoredAsRefused(t *testing.T) {
	f := newFakeScan(4)
	runCatalogScan(context.Background(), f.env(1, func(link string, n int) fetcher.ListingOutcome {
		switch link {
		case "https://dev.itch.io/g0":
			return fetcher.ListingRefused
		case "https://dev.itch.io/g1":
			if n == 1 {
				return fetcher.ListingRefused
			}
		}
		return fetcher.ListingOK
	}), 0)
	assert.Equal(t, 3, f.attempt["https://dev.itch.io/g0"])
	assert.Equal(t, "refused", f.outcomes()["https://dev.itch.io/g0"], "after three asks it is stored with its own final outcome, never published")
	assert.Equal(t, "ok", f.outcomes()["https://dev.itch.io/g1"])
}

func TestAPauseAfterRefusalsPutsTheHeldPagesBackWithoutSpendingTheirTries(t *testing.T) {
	f := newFakeScan(6)
	healthyAfterPause := false
	env := f.env(1, func(link string, n int) fetcher.ListingOutcome {
		f.mu.Lock()
		defer f.mu.Unlock()
		if healthyAfterPause {
			return fetcher.ListingOK
		}
		return fetcher.ListingRefused
	})
	inner := env.sleep
	env.sleep = func(ctx context.Context, d time.Duration) error {
		f.mu.Lock()
		healthyAfterPause = true
		f.mu.Unlock()
		return inner(ctx, d)
	}
	stats := runCatalogScan(context.Background(), env, 0)
	assert.Equal(t, 6, stats.byOutcome["ok"])
	assert.Zero(t, stats.byOutcome["failed"])
	assert.Len(t, f.saved, 6)
}

func TestAfterAPauseAKnownGoodPageIsCheckedBeforeMorePagesAreHandedOut(t *testing.T) {
	f := newFakeScan(12)
	var canaryAnswers atomic.Int32
	env := f.env(1, func(link string, n int) fetcher.ListingOutcome {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case link == "https://dev.itch.io/g0":
			if n == 1 {
				return fetcher.ListingOK
			}
			if canaryAnswers.Add(1) <= 2 {
				return fetcher.ListingUnavailable
			}
			return fetcher.ListingOK
		case n == 1 && slices.Contains([]string{linkOf(1), linkOf(2), linkOf(3), linkOf(4), linkOf(5)}, link):
			return fetcher.ListingRefused
		}
		return fetcher.ListingOK
	})
	stats := runCatalogScan(context.Background(), env, 0)
	assert.Equal(t, []time.Duration{15 * time.Minute, 30 * time.Minute}, f.sleeps,
		"the first pause ended with the known good page still failing, so the scan paused again before reading anything")
	assert.Equal(t, 12, stats.byOutcome["ok"])
	assert.Equal(t, 4, f.attempt["https://dev.itch.io/g0"], "the first read, the check before the first pause, and the checks after each pause")
}

func TestTenPagesInARowWithoutAnIDPauseTheScan(t *testing.T) {
	f := newFakeScan(30)
	var seen int
	stats := runCatalogScan(context.Background(), f.env(1, func(link string, n int) fetcher.ListingOutcome {
		f.mu.Lock()
		defer f.mu.Unlock()
		if seen < 10 {
			seen++
			return fetcher.ListingNoPanel
		}
		return fetcher.ListingOK
	}), 0)
	assert.Equal(t, []time.Duration{15 * time.Minute}, f.sleeps)
	assert.Equal(t, 30, stats.byOutcome["ok"])
	assert.Zero(t, stats.byOutcome["nopanel"], "the ten were put back in the queue, not counted as failures")
}

func TestFewerThanTenPagesWithoutAnIDAreRecordedAsAttemptsOnceAGoodPageFollows(t *testing.T) {
	f := newFakeScan(6)
	runCatalogScan(context.Background(), f.env(1, func(link string, n int) fetcher.ListingOutcome {
		if link == "https://dev.itch.io/g0" && n == 1 {
			return fetcher.ListingNoPanel
		}
		return fetcher.ListingOK
	}), 0)
	assert.Empty(t, f.sleeps)
	var panelless int
	for _, r := range f.saved {
		if r.Rec.Outcome == "nopanel" {
			panelless++
		}
	}
	assert.Equal(t, 1, panelless)
	assert.Equal(t, "ok", f.outcomes()["https://dev.itch.io/g0"])
}

func TestStoppingSavesWhatWasReadAndLeavesTheRestForTheNextRun(t *testing.T) {
	f := newFakeScan(20)
	ctx, cancel := context.WithCancel(context.Background())
	env := f.env(1, allOK)
	inner := env.fetch
	var n int
	env.fetch = func(c context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		n++
		if n == 5 {
			cancel()
		}
		return inner(c, link)
	}
	stats := runCatalogScan(ctx, env, 0)
	assert.Equal(t, "interrupted", stats.stopped)
	assert.GreaterOrEqual(t, len(f.saved), 4, "everything read before the signal is saved, the unsaved batch included")
	assert.Less(t, len(f.saved), 20)
	assert.Len(t, f.saved, stats.pages)
}

func TestAFailedSaveKeepsTheResultsAndTriesAgain(t *testing.T) {
	f := newFakeScan(9)
	f.saveErr = errors.New("disk full")
	env := f.env(1, allOK)
	inner := env.fetch
	var n int
	env.fetch = func(c context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		if n++; n == 7 {
			f.mu.Lock()
			f.saveErr = nil
			f.mu.Unlock()
			time.Sleep(5 * time.Millisecond)
		}
		return inner(c, link)
	}
	stats := runCatalogScan(context.Background(), env, 0)
	assert.Equal(t, 9, stats.pages)
	assert.Len(t, f.saved, 9, "nothing read while the disk was full is lost")
}

func TestAQueueThatCannotBeReadIsRetriedForThirtyMinutesBeforeTheScanGivesUp(t *testing.T) {
	f := newFakeScan(3)
	env := f.env(1, allOK)
	env.plan = func([]byte, int) ([]scanItem, []byte, error) { return nil, nil, errors.New("file locked") }
	stats := runCatalogScan(context.Background(), env, 0)
	assert.Contains(t, stats.stopped, "file locked")
	assert.True(t, stats.failed())
	assert.Zero(t, stats.pages)
	require.NotEmpty(t, f.sleeps)
	assert.Equal(t, 30*time.Minute, sumDurations(f.sleeps), "retried with growing waits until 30 minutes had passed")
	assert.Greater(t, len(f.sleeps), 3)
}

func TestAQueueThatIsBrieflyLockedDoesNotEndTheScan(t *testing.T) {
	f := newFakeScan(6)
	env := f.env(1, allOK)
	inner := env.plan
	var calls int
	env.plan = func(after []byte, n int) ([]scanItem, []byte, error) {
		if calls++; calls <= 3 {
			return nil, nil, errors.New("timeout waiting for the file lock")
		}
		return inner(after, n)
	}
	stats := runCatalogScan(context.Background(), env, 0)
	assert.Empty(t, stats.stopped)
	assert.Equal(t, 6, stats.pages)
	assert.Len(t, f.sleeps, 3)
}

func TestAProgressTickRefreshesTheSitemapAndReplansTheQueueFromTheTop(t *testing.T) {
	f := newFakeScan(6)
	env := f.env(1, allOK)
	env.progressEvery = time.Millisecond
	var fromTop, refreshed int
	innerPlan := env.plan
	env.plan = func(after []byte, n int) ([]scanItem, []byte, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if after == nil {
			fromTop++
		}
		done := map[string]bool{}
		for _, r := range f.saved {
			done[r.Link] = true
		}
		items, next, err := innerPlan(after, n)
		var unread []scanItem
		for _, it := range items {
			if !done[it.link] {
				unread = append(unread, it)
			}
		}
		return unread, next, err
	}
	inner := env.fetch
	env.fetch = func(c context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		time.Sleep(3 * time.Millisecond)
		return inner(c, link)
	}
	env.refreshSitemap = func(context.Context) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		refreshed++
		if refreshed > 1 {
			return false
		}
		f.queue = append([]scanItem{{link: "https://dev.itch.io/brand-new"}}, f.queue...)
		return true
	}
	runCatalogScan(context.Background(), env, 0)

	assert.GreaterOrEqual(t, refreshed, 1)
	assert.Equal(t, 2, fromTop, "the queue was planned from the top at the start and again after the refresh")
	assert.Equal(t, 1, f.attempt["https://dev.itch.io/brand-new"], "the link the refresh added is read, though it sits in front of the cursor")
	for _, it := range f.queue {
		assert.Contains(t, f.outcomes(), it.link)
	}
}

func TestARunAgainstTheRealCatalogContinuesWhereItStopped(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	var all []string
	for i := 0; i < 10; i++ {
		all = append(all, fmt.Sprintf("https://dev.itch.io/g%d", i))
	}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, err := c.AddLinks(all, 1)
		return err
	}))

	var fetched []string
	var mu sync.Mutex
	newEnv := func() scanEnv {
		e := realScanEnv(1, 10)
		e.fetch = func(_ context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
			mu.Lock()
			fetched = append(fetched, link)
			mu.Unlock()
			return goodListing(link), fetcher.ListingOK
		}
		e.flushPages = 2
		return e
	}

	first := runCatalogScan(context.Background(), newEnv(), 4)
	assert.Equal(t, 4, first.pages)
	second := runCatalogScan(context.Background(), newEnv(), 0)
	assert.Equal(t, 6, second.pages)
	assert.Len(t, fetched, 10)
	seen := map[string]bool{}
	for _, l := range fetched {
		assert.False(t, seen[l], "%s was read twice", l)
		seen[l] = true
	}
	assert.Equal(t, "https://dev.itch.io/g9", fetched[0], "the newest link comes first")

	third := runCatalogScan(context.Background(), newEnv(), 0)
	assert.Zero(t, third.pages, "a finished queue has nothing to read")
}

func TestASecondScanIsRefusedWhileOneIsRunning(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	unlock, ok, err := storage.LockCatalogScan()
	require.NoError(t, err)
	require.True(t, ok)
	defer unlock()
	err = catalogScanCommand(nil, context.Background())
	assert.ErrorContains(t, err, "another catalog scan is running")
}

func TestTheScanCommandRejectsANegativeLimit(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assert.Error(t, catalogScanCommand([]string{"-limit", "-1"}, context.Background()))
}

func TestTheSitemapIsDueAfterSevenDays(t *testing.T) {
	now := time.Unix(10_000_000, 0)
	assert.True(t, sitemapDue(storage.CatalogMeta{}, now), "never read")
	assert.False(t, sitemapDue(storage.CatalogMeta{SitemapAt: now.Add(-6 * 24 * time.Hour).Unix()}, now))
	assert.True(t, sitemapDue(storage.CatalogMeta{SitemapAt: now.Add(-7 * 24 * time.Hour).Unix()}, now))
}

func TestThePublishedDatasetBecomesBrowseRecordsOfTheRightCategory(t *testing.T) {
	recs := browseRecords([]models.Asset{
		{GameId: "1", Title: "A game", Link: "https://a.itch.io/g", Kind: models.KindGames, Genre: "Puzzle", Tags: []string{"b", "a", "Bad Tag"}, Price: "$1.00"},
		{GameId: "2", Title: "A pack", Link: "https://a.itch.io/p", PayWhatYouWant: true},
	})
	require.Len(t, recs, 2)
	assert.Equal(t, "games", recs[0].Category)
	assert.Equal(t, "a b", recs[0].Slugs)
	assert.Equal(t, "Puzzle", recs[0].Genre)
	assert.Equal(t, "game-assets", recs[1].Category)
	assert.True(t, recs[1].PayWhatYouWant)
}

func TestCountsLineListsTheLargestFirst(t *testing.T) {
	assert.Equal(t, "none", countsLine(nil))
	assert.Equal(t, "ok 5, gone 2, noindex 2", countsLine(map[string]int{"gone": 2, "ok": 5, "noindex": 2}))
}
