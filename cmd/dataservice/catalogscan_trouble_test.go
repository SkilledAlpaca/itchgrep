package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

func linkOf(i int) string { return fmt.Sprintf("https://dev.itch.io/g%d", i) }

// ---------------------------------------------------------------- saving

func TestTheLastSaveIsTriedForFiveMinutesAndThenTheResultsStayQueued(t *testing.T) {
	f := newFakeScan(3)
	f.saveErr = errors.New("database is locked")
	stats := runCatalogScan(context.Background(), f.env(1, allOK), 0)

	assert.True(t, stats.saveFailed)
	assert.Equal(t, 3, stats.unsaved)
	assert.True(t, stats.failed(), "the command must exit with an error")
	assert.GreaterOrEqual(t, sumDurations(f.sleeps), 4*time.Minute+30*time.Second, "tried again with growing waits for five minutes, the attempts' own time counted in")
	assert.LessOrEqual(t, sumDurations(f.sleeps), 5*time.Minute)
	assert.Empty(t, f.saved)
}

func TestTheWholeLastSaveAfterASignalStaysInsideSixtySecondsEvenWhenTheFileIsLocked(t *testing.T) {
	f := newFakeScan(10)
	ctx, cancel := context.WithCancel(context.Background())
	env := f.env(1, allOK)
	inner := env.fetch
	var n int
	env.fetch = func(c context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		if n++; n == 3 {
			cancel()
		}
		return inner(c, link)
	}
	// Every save fails, and each waits for the file's lock as long as it is
	// allowed to, which moves the clock by that long.
	var skew time.Duration
	baseNow := env.now
	env.now = func() time.Time {
		t := baseNow()
		f.mu.Lock()
		defer f.mu.Unlock()
		return t.Add(skew)
	}
	env.save = func([]storage.CatalogResult) error {
		f.mu.Lock()
		skew += 30 * time.Second
		f.mu.Unlock()
		return errors.New("database is locked")
	}
	var withins []time.Duration
	env.saveWithin = func(_ []storage.CatalogResult, within time.Duration) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		withins = append(withins, within)
		skew += min(within, 30*time.Second)
		return errors.New("database is locked")
	}
	stats := runCatalogScan(ctx, env, 0)

	assert.True(t, stats.saveFailed)
	require.NotEmpty(t, withins, "the last save after a signal is told how long it may wait for the lock")
	assert.LessOrEqual(t, skew+sumDurations(f.sleeps), 61*time.Second, "lock waits and sleeps together")
	assert.Equal(t, time.Minute, withins[0], "the first attempt may wait for the whole budget, no more")
	for _, w := range withins {
		assert.LessOrEqual(t, w, time.Minute)
	}
}

func TestTheLastSaveAfterASignalIsTriedForSixtySecondsOnly(t *testing.T) {
	f := newFakeScan(10)
	f.saveErr = errors.New("database is locked")
	ctx, cancel := context.WithCancel(context.Background())
	env := f.env(1, allOK)
	inner := env.fetch
	var n int
	env.fetch = func(c context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		if n++; n == 3 {
			cancel()
		}
		return inner(c, link)
	}
	stats := runCatalogScan(ctx, env, 0)

	assert.True(t, stats.interrupted)
	assert.True(t, stats.saveFailed)
	assert.GreaterOrEqual(t, sumDurations(f.sleeps), 40*time.Second)
	assert.LessOrEqual(t, sumDurations(f.sleeps), 60*time.Second)
	assert.True(t, stats.failed(), "a signal alone is no failure, but a save that did not work is")
}

func TestASignalAloneIsNotAFailureAndNeitherIsTheLimit(t *testing.T) {
	f := newFakeScan(10)
	ctx, cancel := context.WithCancel(context.Background())
	env := f.env(1, allOK)
	inner := env.fetch
	var n int
	env.fetch = func(c context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		if n++; n == 3 {
			cancel()
		}
		return inner(c, link)
	}
	stats := runCatalogScan(ctx, env, 0)
	assert.True(t, stats.interrupted)
	assert.False(t, stats.failed())

	g := newFakeScan(10)
	stats = runCatalogScan(context.Background(), g.env(2, allOK), 4)
	assert.False(t, stats.failed(), "reaching the limit is a normal end")
}

func TestTheScanStopsHandingOutPagesWhileTooManyResultsAreUnsavedAndResumesAfterASave(t *testing.T) {
	f := newFakeScan(20)
	f.saveErr = errors.New("disk full")
	env := f.env(1, allOK)
	env.flushPages = 1000
	env.maxUnsaved = 4
	var fetchedWhenHealed int
	inner := env.sleep
	var sleeps int
	env.sleep = func(ctx context.Context, d time.Duration) error {
		f.mu.Lock()
		sleeps++
		if sleeps == 3 {
			fetchedWhenHealed = len(f.fetched)
			f.saveErr = nil
		}
		f.mu.Unlock()
		return inner(ctx, d)
	}
	stats := runCatalogScan(context.Background(), env, 0)

	assert.Equal(t, 4, fetchedWhenHealed, "no more pages were handed out while four results waited for a save")
	assert.Equal(t, 20, stats.pages)
	assert.Len(t, f.saved, 20, "after the save worked the scan went on and nothing was lost")
}

func TestASaveThatFailsAtTheEndOfTheLimitIsStillReported(t *testing.T) {
	f := newFakeScan(5)
	f.saveErr = errors.New("nope")
	stats := runCatalogScan(context.Background(), f.env(1, allOK), 2)
	assert.True(t, stats.saveFailed)
}

// ------------------------------------------------------- bad streaks

func streakEnv(f *fakeScan, answer func(link string, attempt int) fetcher.ListingOutcome) scanEnv {
	env := f.env(1, answer)
	env.badStreak = 5
	return env
}

func TestAStreakOfPagesThatAreGoneIsRecordedWhenAPageKnownToBeGoodStillReads(t *testing.T) {
	f := newFakeScan(12)
	stats := runCatalogScan(context.Background(), streakEnv(f, func(link string, n int) fetcher.ListingOutcome {
		switch link {
		case linkOf(1), linkOf(2), linkOf(3), linkOf(4), linkOf(5), linkOf(6):
			return fetcher.ListingGone
		}
		return fetcher.ListingOK
	}), 0)

	got := f.outcomes()
	for i := 1; i <= 6; i++ {
		assert.Equal(t, "gone", got[linkOf(i)], linkOf(i))
	}
	assert.Equal(t, 2, f.attempt[linkOf(0)], "the last page that read in full was asked for again as the check")
	assert.Empty(t, f.sleeps, "the check passed, so the streak was real and the scan went on")
	assert.Equal(t, 6, stats.byOutcome["gone"])
	assert.Len(t, f.saved, 12)
}

func TestAStreakThatNoKnownGoodPageConfirmsIsHeldAndPutBackAndTheScanPauses(t *testing.T) {
	f := newFakeScan(10)
	healed := false
	env := streakEnv(f, func(link string, n int) fetcher.ListingOutcome {
		f.mu.Lock()
		defer f.mu.Unlock()
		if healed {
			return fetcher.ListingOK
		}
		return fetcher.ListingGone
	})
	env.canaryLinks = func() []string {
		return []string{"https://c.itch.io/1", "https://c.itch.io/1", "https://c.itch.io/2", "https://c.itch.io/3", "https://c.itch.io/4"}
	}
	inner := env.sleep
	env.sleep = func(ctx context.Context, d time.Duration) error {
		f.mu.Lock()
		healed = true
		f.mu.Unlock()
		return inner(ctx, d)
	}
	stats := runCatalogScan(context.Background(), env, 0)

	assert.Equal(t, []time.Duration{15 * time.Minute}, f.sleeps)
	for link, o := range f.outcomes() {
		assert.Equal(t, "ok", o, "no answer from the broken stretch was saved: %s", link)
	}
	assert.Equal(t, 10, stats.byOutcome["ok"])
	assert.Zero(t, stats.byOutcome["gone"])
	assert.Equal(t, 2, f.attempt["https://c.itch.io/1"], "the check, and the check after the pause")
	assert.Equal(t, 1, f.attempt["https://c.itch.io/3"])
	assert.Zero(t, f.attempt["https://c.itch.io/4"], "a check tries three different pages, no more")
}

func TestTheCheckAfterABadStreakUsesTheLastGoodPageOfTheRunFirstAndNeedsOnlyOneToRead(t *testing.T) {
	f := newFakeScan(8)
	env := streakEnv(f, func(link string, n int) fetcher.ListingOutcome {
		switch link {
		case "https://c.itch.io/2":
			return fetcher.ListingOK
		case linkOf(0):
			if n > 1 {
				return fetcher.ListingGone
			}
			return fetcher.ListingOK
		case linkOf(7):
			return fetcher.ListingOK
		}
		return fetcher.ListingGone
	})
	env.canaryLinks = func() []string { return []string{"https://c.itch.io/1", "https://c.itch.io/2", "https://c.itch.io/3"} }
	runCatalogScan(context.Background(), env, 0)

	assert.Equal(t, "gone", f.outcomes()[linkOf(1)], "the second published page read in full, so the streak was real")
	assert.Equal(t, 1, f.attempt["https://c.itch.io/1"])
	assert.Equal(t, 1, f.attempt["https://c.itch.io/2"])
	assert.Zero(t, f.attempt["https://c.itch.io/3"])
}

func TestAnswersHeldAtTheEndOfARunAreRecordedOnlyWhenAKnownGoodPageReads(t *testing.T) {
	f := newFakeScan(3)
	runCatalogScan(context.Background(), streakEnv(f, func(link string, n int) fetcher.ListingOutcome {
		if link == linkOf(0) {
			return fetcher.ListingOK
		}
		return fetcher.ListingGone
	}), 0)
	assert.Equal(t, "gone", f.outcomes()[linkOf(1)])
	assert.Equal(t, "gone", f.outcomes()[linkOf(2)])

	g := newFakeScan(3)
	runCatalogScan(context.Background(), streakEnv(g, func(link string, n int) fetcher.ListingOutcome {
		if link == linkOf(0) && n == 1 {
			return fetcher.ListingOK
		}
		return fetcher.ListingGone
	}), 0)
	assert.Equal(t, map[string]string{linkOf(0): "ok"}, g.outcomes(), "the check failed, so the two answers stay queued for the next run")

	h := newFakeScan(2)
	runCatalogScan(context.Background(), streakEnv(h, func(string, int) fetcher.ListingOutcome { return fetcher.ListingGone }), 0)
	assert.Empty(t, h.saved, "with nothing known to be good to check against, nothing is saved")
}

func TestAnswersHeldWhenTheRunIsInterruptedAreNotSaved(t *testing.T) {
	f := newFakeScan(10)
	ctx, cancel := context.WithCancel(context.Background())
	env := streakEnv(f, func(link string, n int) fetcher.ListingOutcome {
		if link == linkOf(0) {
			return fetcher.ListingOK
		}
		return fetcher.ListingGone
	})
	env.badStreak = 50
	inner := env.fetch
	var n int
	env.fetch = func(c context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		if n++; n == 4 {
			cancel()
		}
		return inner(c, link)
	}
	stats := runCatalogScan(ctx, env, 0)
	assert.True(t, stats.interrupted)
	assert.Equal(t, map[string]string{linkOf(0): "ok"}, f.outcomes(), "pages answered gone but not yet confirmed stay queued")
}

func TestNoPanelAnswersStillWaitForALaterGoodPage(t *testing.T) {
	f := newFakeScan(4)
	runCatalogScan(context.Background(), streakEnv(f, func(link string, n int) fetcher.ListingOutcome {
		if link == linkOf(1) && n == 1 {
			return fetcher.ListingNoPanel
		}
		return fetcher.ListingOK
	}), 0)
	assert.Equal(t, "ok", f.outcomes()[linkOf(1)])
}

// --------------------------------------------------- pause and drain

func TestAPauseDrainsWhatIsInFlightWithSeveralWorkersAndLosesNoPage(t *testing.T) {
	f := newFakeScan(120)
	healed := false
	env := f.env(8, func(link string, n int) fetcher.ListingOutcome {
		f.mu.Lock()
		h := healed
		f.mu.Unlock()
		time.Sleep(time.Duration(len(link)%3) * time.Millisecond)
		if h {
			return fetcher.ListingOK
		}
		return fetcher.ListingRefused
	})
	inner := env.sleep
	env.sleep = func(ctx context.Context, d time.Duration) error {
		f.mu.Lock()
		healed = true
		f.mu.Unlock()
		return inner(ctx, d)
	}
	stats := runCatalogScan(context.Background(), env, 0)

	require.NotEmpty(t, f.sleeps, "the refusals paused the scan")
	assert.Equal(t, 120, stats.pages)
	seen := map[string]int{}
	for _, r := range f.saved {
		seen[r.Link]++
		assert.Equal(t, "ok", r.Rec.Outcome)
	}
	assert.Len(t, seen, 120, "every page was read and saved")
	for l, c := range seen {
		assert.Equal(t, 1, c, "%s was saved once", l)
	}
	assert.Zero(t, stats.byOutcome["failed"])
}

func TestABadStreakWithSeveralWorkersIsCheckedAfterTheWorkersAreDrained(t *testing.T) {
	f := newFakeScan(60)
	env := f.env(6, func(link string, n int) fetcher.ListingOutcome {
		time.Sleep(time.Millisecond)
		if link == linkOf(0) || link >= linkOf(50) && len(link) == len(linkOf(50)) {
			return fetcher.ListingOK
		}
		return fetcher.ListingGone
	})
	env.badStreak = 8
	env.canaryLinks = func() []string { return []string{linkOf(0)} }
	stats := runCatalogScan(context.Background(), env, 0)
	assert.Equal(t, 60, stats.pages)
	assert.Equal(t, 60, len(f.saved))
}

// --------------------------------------------------------- the command

func commandEnv(fetch func(link string) fetcher.ListingOutcome, sleeps *[]time.Duration) func(int, int64) scanEnv {
	return func(workers int, left int64) scanEnv {
		e := realScanEnv(1, left)
		e.flushPages = 2
		e.fetch = func(_ context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
			o := fetch(link)
			if o == fetcher.ListingOK {
				return goodListing(link), o
			}
			return fetcher.Listing{}, o
		}
		e.sleep = func(ctx context.Context, d time.Duration) error {
			if sleeps != nil {
				*sleeps = append(*sleeps, d)
			}
			return ctx.Err()
		}
		e.saveBackoff = time.Millisecond
		return e
	}
}

func withScanEnv(t *testing.T, fn func(int, int64) scanEnv) {
	t.Helper()
	orig := scanEnvFor
	scanEnvFor = fn
	t.Cleanup(func() { scanEnvFor = orig })
}

func seedLinks(t *testing.T, n int) {
	t.Helper()
	var all []string
	for i := 0; i < n; i++ {
		all = append(all, linkOf(i))
	}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, err := c.AddLinks(all, 1); err != nil {
			return err
		}
		_, err := c.FinishSitemap(1, n, true, time.Now())
		return err
	}))
}

func TestTheScanCommandFailsWhenNoLinksAreKnown(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	prev := storage.CatalogMinFirstGenLinks
	storage.CatalogMinFirstGenLinks = 0
	defer func() { storage.CatalogMinFirstGenLinks = prev }()
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, err := c.FinishSitemap(1, 0, true, time.Now())
		return err
	}))
	err := catalogScanCommand(nil, context.Background())
	assert.ErrorContains(t, err, "no links")
}

func TestTheScanCommandReturnsAnErrorWhenTheScanStopsEarlyAndNilWhenItFinishes(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 6)
	withScanEnv(t, commandEnv(func(string) fetcher.ListingOutcome { return fetcher.ListingRefused }, nil))
	err := catalogScanCommand(nil, context.Background())
	assert.ErrorContains(t, err, "stopped early")

	withScanEnv(t, commandEnv(func(string) fetcher.ListingOutcome { return fetcher.ListingOK }, nil))
	assert.NoError(t, catalogScanCommand([]string{"-limit", "2"}, context.Background()), "the limit is a normal end")
	assert.NoError(t, catalogScanCommand(nil, context.Background()))
	assert.NoError(t, catalogScanCommand(nil, context.Background()), "a finished queue is a finished scan")
}

func TestTheScanCommandReturnsAnErrorWhenTheLastSaveFails(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 3)
	withScanEnv(t, func(w int, left int64) scanEnv {
		e := commandEnv(func(string) fetcher.ListingOutcome { return fetcher.ListingOK }, nil)(w, left)
		e.save = func([]storage.CatalogResult) error { return errors.New("read-only file system") }
		return e
	})
	assert.ErrorContains(t, catalogScanCommand(nil, context.Background()), "could not be saved")
}

func TestRetryPutsPagesWithThoseOutcomesBackInTheQueueWithTheirFailuresReset(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 4)
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		return c.SaveResults([]storage.CatalogResult{
			{Link: linkOf(0), Rec: storage.CatalogRecord{Outcome: storage.CatalogRejected}},
			{Link: linkOf(1), Rec: storage.CatalogRecord{Outcome: storage.CatalogGone}},
			{Link: linkOf(2), Rec: storage.CatalogRecord{ID: "3", Title: "T", Category: "games", Outcome: storage.CatalogOK}},
			{Link: linkOf(3), Rec: storage.CatalogRecord{Outcome: storage.CatalogFailed}},
		})
	}))
	var mu sync.Mutex
	var fetched []string
	withScanEnv(t, commandEnv(func(link string) fetcher.ListingOutcome {
		mu.Lock()
		fetched = append(fetched, link)
		mu.Unlock()
		return fetcher.ListingOK
	}, nil))

	require.NoError(t, catalogScanCommand(nil, context.Background()))
	assert.Equal(t, []string{linkOf(3)}, fetched, "without -retry only the page that had failed once is read again")

	fetched = nil
	require.NoError(t, catalogScanCommand([]string{"-retry", "rejected, gone"}, context.Background()))
	assert.ElementsMatch(t, []string{linkOf(0), linkOf(1)}, fetched)

	assert.ErrorContains(t, catalogScanCommand([]string{"-retry", "ok"}, context.Background()), "-retry takes")
	assert.ErrorContains(t, catalogScanCommand([]string{"-retry", "bogus"}, context.Background()), "-retry takes")
}

func TestTheSitemapIsNotReadAgainForSixHoursAfterOneThatDidNotComplete(t *testing.T) {
	now := time.Unix(50_000_000, 0)
	old := now.Add(-8 * 24 * time.Hour).Unix()
	assert.True(t, sitemapDue(storage.CatalogMeta{SitemapAt: old}, now))
	assert.False(t, sitemapDue(storage.CatalogMeta{SitemapAt: old, SitemapTriedAt: now.Add(-5 * time.Hour).Unix()}, now), "tried five hours ago and not completed")
	assert.True(t, sitemapDue(storage.CatalogMeta{SitemapAt: old, SitemapTriedAt: now.Add(-6 * time.Hour).Unix()}, now))
	assert.False(t, sitemapDue(storage.CatalogMeta{SitemapTriedAt: now.Add(-time.Hour).Unix()}, now), "never completed, but tried an hour ago")
	assert.True(t, sitemapDue(storage.CatalogMeta{SitemapAt: old, SitemapTriedAt: old}, now), "a complete read a week ago is due again")
}

func TestAnAuthorWithAnEmailAnywhereInItIsReplacedInTheCopiesOfPublishedGames(t *testing.T) {
	recs := browseRecords([]models.Asset{
		{GameId: "1", Link: "https://kid.itch.io/g", Author: "kid@school.net, Bob", Kind: models.KindGames},
		{GameId: "2", Link: "https://bob.itch.io/g", Author: "Bob", Kind: models.KindGames},
	})
	assert.Equal(t, "kid", recs[0].Author)
	assert.Equal(t, "Bob", recs[1].Author)
}

func TestTheReportClosesTheCatalogBeforeItPrintsAnything(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 3)
	prevTimeout := storage.CatalogOpenTimeout
	storage.CatalogOpenTimeout = 300 * time.Millisecond
	defer func() { storage.CatalogOpenTimeout = prevTimeout }()

	var writes int
	var openedWhilePrinting error
	reportOut = writerFunc(func(p []byte) (int, error) {
		if writes++; writes == 1 {
			c, err := storage.OpenCatalog()
			openedWhilePrinting = err
			if err == nil {
				c.Close()
			}
		}
		return len(p), nil
	})
	defer func() { reportOut = os.Stdout }()

	require.NoError(t, catalogReportCommand(nil, context.Background()))
	assert.NoError(t, openedWhilePrinting, "a writer could open the catalog while the report was being printed")
	assert.Positive(t, writes)
}

type writerFunc func(p []byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

// ------------------------------------------------------------- a kill

// TestCatalogScanKillChild is the child of the kill test below. Run on its own
// it does nothing.
func TestCatalogScanKillChild(t *testing.T) {
	dir := os.Getenv("CATALOG_SCAN_KILL_DIR")
	if dir == "" {
		return
	}
	os.Setenv("DATA_DIR", dir)
	var reads atomic.Int32
	e := realScanEnv(1, 10)
	e.flushPages = 3
	e.flushEvery = time.Hour
	e.fetch = func(_ context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		if reads.Add(1) == 8 {
			os.WriteFile(dir+"/child-ready", []byte("x"), 0o644)
			time.Sleep(time.Hour)
		}
		return goodListing(link), fetcher.ListingOK
	}
	runCatalogScan(context.Background(), e, 0)
}

func TestAScanKilledInTheMiddleKeepsWhatItSavedAndReadsTheRestAgain(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	seedLinks(t, 10)

	cmd := exec.Command(os.Args[0], "-test.run=^TestCatalogScanKillChild$")
	cmd.Env = append(os.Environ(), "CATALOG_SCAN_KILL_DIR="+dir)
	require.NoError(t, cmd.Start())
	killed := false
	defer func() {
		if !killed {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(dir + "/child-ready"); err == nil {
			break
		}
		require.True(t, time.Now().Before(deadline), "the child never reached its eighth page")
		time.Sleep(20 * time.Millisecond)
	}
	require.NoError(t, cmd.Process.Kill(), "SIGKILL: no clean close and no final save")
	cmd.Wait()
	killed = true

	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		meta, err := c.Meta()
		require.NoError(t, err)
		assert.Equal(t, 6, meta.Pages, "two batches of three were saved; the seventh page was not")
		items, _, err := c.NextTodo(nil, 100)
		require.NoError(t, err)
		var got []string
		for _, it := range items {
			got = append(got, it.Link)
		}
		assert.Equal(t, []string{linkOf(3), linkOf(2), linkOf(1), linkOf(0)}, got, "the page that was in the unsaved batch is read again, newest first")
		return nil
	}))
}
