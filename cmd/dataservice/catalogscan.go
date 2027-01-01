package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"math/rand/v2"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The full catalog scan reads every listing's own page, not only the sample the
// browse views reach, and keeps what it finds in catalog.db (ADR 0017). It is a
// command of its own, "dataservice catalog-scan", because it runs for days: it
// needs no running dataservice, saves as it goes and continues where it stopped.
// Publishing what it found is a separate step (catalog-publish, or the next
// games publish), so a scan never touches the published dataset.
//
// It paces itself with the same limiter as every other request in the process,
// but a scan and the scheduled crawl are separate processes, so their rates add
// up. Don't run both at once.

const (
	// catalogFlushPages and catalogFlushEvery bound the work a stop or crash can
	// lose: the results are saved after this many pages or this long.
	catalogFlushPages = 200
	catalogFlushEvery = time.Minute

	// catalogMaxUnsaved is how many results may wait for a save that keeps
	// failing before the scan stops handing out pages.
	catalogMaxUnsaved = 5000

	// catalogProgressEvery is how often the scan logs where it is.
	catalogProgressEvery = 10 * time.Minute

	// catalogSustainedRefusals is how many pages in a row may be refused (429, 403
	// or 503) or unavailable (another 5xx, an error, a timeout) before the scan
	// pauses.
	catalogSustainedRefusals = 5

	// catalogSustainedNoPanel is how many pages in a row may answer 200 without an
	// id before the scan pauses: a challenge page or changed markup reads every
	// page the same way, and more requests would only record more failures.
	catalogSustainedNoPanel = 10

	// catalogBadStreak is how many answers in a row may come without one "ok"
	// (gone, restricted, noindex, rejected or failed, in any mix) before the scan
	// checks a page it knows is good. Pages after a markup change or a block read
	// like this, and none of them is worth recording as an answer.
	catalogBadStreak = 50

	// catalogCanaryTries is how many different known good pages a check tries, and
	// catalogCanaryLinks how many published links the scan keeps for it.
	catalogCanaryTries = 3
	catalogCanaryLinks = 20

	// catalogMaxCanaryPasses is how many checks in a row may find the known good
	// page reading while no page of the queue reads in full. After that the scan
	// pauses anyway: a block that spares the check pages is still a block.
	catalogMaxCanaryPasses = 20

	// catalogRateWindow and catalogRateMaxPercent are the refusal rate that pauses
	// the scan: more than 5% of the last 500 page reads refused.
	catalogRateWindow     = 500
	catalogRateMaxPercent = 5

	// catalogPauseFirst is the first pause; each one in a row doubles, up to
	// catalogPauseMax, and then every pause is that long. The scan gives up only
	// after catalogGiveUpAfter of pauses without a good page.
	catalogPauseFirst  = 15 * time.Minute
	catalogPauseMax    = 2 * time.Hour
	catalogGiveUpAfter = 48 * time.Hour

	// catalogMaxTries is how many times one run asks for a page that was refused.
	catalogMaxTries = 3

	// catalogPlanChunk is how many queued pages are loaded at once.
	catalogPlanChunk = 1000

	// catalogMaxWorkers bounds the workers; the limiter sets the pace anyway.
	catalogMaxWorkers = 64

	// catalogSitemapRefreshAfter is how old the last full sitemap read may get,
	// and catalogSitemapRetryAfter how long to wait after a read that did not
	// complete.
	catalogSitemapRefreshAfter = 7 * 24 * time.Hour
	catalogSitemapRetryAfter   = 6 * time.Hour

	// catalogSaveBackoff and catalogSaveBackoffMax bound the wait between attempts
	// to save, or to read the queue, after one failed.
	catalogSaveBackoff    = 30 * time.Second
	catalogSaveBackoffMax = 10 * time.Minute

	// catalogPlanRetryFor is how long a queue that can't be read is retried
	// before the scan gives up. catalogFinalSaveFor is the same for the last save
	// of a run, and catalogFinalSaveSignalFor for one after a signal, which the
	// service manager may not wait long for.
	catalogPlanRetryFor       = 30 * time.Minute
	catalogFinalSaveFor       = 5 * time.Minute
	catalogFinalSaveSignalFor = 60 * time.Second

	// catalogReportSample is how many random records of each outcome the report
	// prints.
	catalogReportSample = 20
)

// scanItem is one page the scan means to read.
type scanItem struct {
	link  string
	fails int
}

// scanResult is what a worker brought back for one page.
type scanResult struct {
	item    scanItem
	listing fetcher.Listing
	outcome fetcher.ListingOutcome
}

// scanEnv is what runCatalogScan needs from outside, so a test can drive it
// without itch.io, a clock or a disk.
type scanEnv struct {
	now   func() time.Time
	fetch func(ctx context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome)

	// plan returns up to n queued pages after the cursor and the cursor to
	// continue from, nil at the end of the queue.
	plan func(after []byte, n int) ([]scanItem, []byte, error)

	save  func([]storage.CatalogResult) error
	sleep func(ctx context.Context, d time.Duration) error

	// saveWithin is save with a limit on how long it may wait for the file's lock.
	// The last save after a signal uses it, so its whole time, lock waits
	// included, stays inside the time the service manager gives. May be nil, and
	// then save is used.
	saveWithin func(batch []storage.CatalogResult, within time.Duration) error

	// refreshSitemap runs when a progress tick finds the sitemap due, and reports
	// whether it added links. May be nil.
	refreshSitemap func(ctx context.Context) bool

	// canaryLinks returns links of pages that are known to be good, such as
	// published games, for the check after a streak of trouble or a pause. It
	// must be cheap: it is called for every check. May be nil.
	canaryLinks func() []string

	workers       int
	flushPages    int
	flushEvery    time.Duration
	progressEvery time.Duration
	pauseFirst    time.Duration
	pauseMax      time.Duration
	saveBackoff   time.Duration

	// The rest default to the constants above when zero.
	maxUnsaved         int
	badStreak          int
	planRetryFor       time.Duration
	finalSaveFor       time.Duration
	finalSaveSignalFor time.Duration
	giveUpAfter        time.Duration
	maxCanaryPasses    int
	rateWindow         int
	rateMaxPercent     int

	// refusals counts the 429 replies so far, retried ones included. It defaults to
	// fetcher.Refusals.
	refusals func() int64

	// left is how many pages the queue held at the start, for the progress line.
	left int64
}

func (e *scanEnv) fillDefaults() {
	if e.maxUnsaved <= 0 {
		e.maxUnsaved = catalogMaxUnsaved
	}
	if e.badStreak <= 0 {
		e.badStreak = catalogBadStreak
	}
	if e.maxCanaryPasses <= 0 {
		e.maxCanaryPasses = catalogMaxCanaryPasses
	}
	if e.rateWindow <= 0 {
		e.rateWindow = catalogRateWindow
	}
	if e.rateMaxPercent <= 0 {
		e.rateMaxPercent = catalogRateMaxPercent
	}
	if e.refusals == nil {
		e.refusals = fetcher.Refusals
	}
	if e.planRetryFor <= 0 {
		e.planRetryFor = catalogPlanRetryFor
	}
	if e.finalSaveFor <= 0 {
		e.finalSaveFor = catalogFinalSaveFor
	}
	if e.finalSaveSignalFor <= 0 {
		e.finalSaveSignalFor = catalogFinalSaveSignalFor
	}
	if e.giveUpAfter <= 0 {
		e.giveUpAfter = catalogGiveUpAfter
	}
	if e.saveBackoff <= 0 {
		e.saveBackoff = catalogSaveBackoff
	}
	if e.pauseFirst <= 0 {
		e.pauseFirst = catalogPauseFirst
	}
	if e.pauseMax <= 0 {
		e.pauseMax = catalogPauseMax
	}
	if e.flushPages <= 0 {
		e.flushPages = catalogFlushPages
	}
	if e.flushEvery <= 0 {
		e.flushEvery = catalogFlushEvery
	}
}

// scanStats is what one run did.
type scanStats struct {
	pages      int            // pages with an answer saved or waiting to be saved
	byOutcome  map[string]int // by stored outcome
	byCategory map[string]int // pages read in full, by category
	refused    int            // refused or unavailable answers, retried pages included
	pauses     int

	// stopped is why the run ended early, empty when the queue was finished or
	// the limit reached. A signal is "interrupted" with interrupted set.
	stopped     string
	interrupted bool

	// saveFailed is set when the last save of the run did not work. The pages
	// stay queued and the next run reads them again.
	saveFailed bool
	unsaved    int

	// heldQueued is how many pages were still held at the end: their answers are
	// not recorded, so they stay queued for the next run.
	heldQueued int
}

// failed reports whether the run ended in a way that is a failure for the
// operator: it stopped early for any reason but a signal, or it could not save.
func (s scanStats) failed() bool {
	return (s.stopped != "" && !s.interrupted) || s.saveFailed
}

// sleepFor is sleepCtx for the scan: it ends early when ctx does.
func sleepFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// nextBackoff is the wait after one that was cur long: first at the start, then
// twice as long up to catalogSaveBackoffMax.
func nextBackoff(cur, first time.Duration) time.Duration {
	if cur <= 0 {
		return first
	}
	return min(cur*2, catalogSaveBackoffMax)
}

// heldPage is a page whose answer is not recorded yet. An answer that looks like
// a block or a markup change is held until a page that reads in full shows the
// answers were the pages' own.
type heldPage struct {
	item    scanItem
	outcome string
}

// scanner is the state of one run. Its methods run on one goroutine; only the
// workers fetch concurrently.
type scanner struct {
	ctx   context.Context
	env   scanEnv
	limit int64
	stats scanStats

	work     chan scanItem
	results  chan scanResult
	workers  int
	inflight int
	handed   int64

	batch     []storage.CatalogResult
	lastFlush time.Time
	retryAt   time.Time
	wait      time.Duration

	// The queue, in the order pages are handed out: pages put back first, then
	// what the queue on disk holds, then failed pages, then refused ones.
	front, queue, retry, later []scanItem
	cursor                     []byte
	exhausted                  bool
	planFailed                 string
	blocked                    bool

	// Held answers. Refused pages are not recorded at all, and go to the end of
	// this run's queue after a good page. The others are recorded when a page
	// that reads in full follows, and go back in the queue when a pause starts.
	tries       map[string]int
	refusedHeld []scanItem
	nopanelHeld []heldPage
	badHeld     []heldPage

	lastOK                        string
	refusedRun, panelless, badRun int
	pauseDue                      string
	pausesInARow                  int
	pausedSinceGood               time.Duration

	// checkDue is set when a streak of trouble needs the check against a page
	// known to be good, and checkReason says which streak. canaryPasses counts the
	// checks in a row that passed with no page of the queue reading in full.
	checkDue     bool
	checkReason  string
	canaryPasses int

	// The window the refusal rate is judged over: page reads, refused answers
	// among them, and the fetcher's 429 count when it began.
	windowReads, windowRefused int
	window429Base              int64
}

// runCatalogScan reads the queued pages with env.workers workers, in the
// order the queue gives them, and saves the results in batches. It stops when
// ctx ends, when limit pages (zero for no limit) have been asked for, when the
// queue is empty, or after catalogGiveUpAfter of pauses without a good page.
// Whatever was read is saved first.
func runCatalogScan(ctx context.Context, env scanEnv, limit int64) scanStats {
	env.fillDefaults()
	s := &scanner{ctx: ctx, env: env, limit: limit, tries: map[string]int{}}
	s.stats.byOutcome, s.stats.byCategory = map[string]int{}, map[string]int{}
	s.workers = max(env.workers, 1)
	s.work = make(chan scanItem, s.workers)
	s.results = make(chan scanResult, s.workers)
	var wg sync.WaitGroup
	for i := 0; i < s.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range s.work {
				l, o := env.fetch(ctx, it.link)
				s.results <- scanResult{item: it, listing: l, outcome: o}
			}
		}()
	}
	defer func() {
		close(s.work)
		wg.Wait()
	}()
	s.lastFlush = env.now()
	s.newWindow()
	s.loop()
	return s.stats
}

func (s *scanner) loop() {
	start := s.env.now()
	var ticks <-chan time.Time
	if s.env.progressEvery > 0 {
		t := time.NewTicker(s.env.progressEvery)
		defer t.Stop()
		ticks = t.C
	}

	for s.stats.stopped == "" && s.planFailed == "" {
		if s.ctx.Err() != nil {
			s.interrupt()
			break
		}
		if s.pauseDue == "" && s.checkDue {
			s.drain()
			if s.checkDue {
				s.verifyStreak()
			}
		}
		if s.pauseDue != "" {
			if s.limitReached() {
				// A run that has read what it was asked to read ends; it does not
				// wait out trouble. The held pages stay queued for the next run.
				s.drain()
				logging.Warning("Catalog scan: %s, and the limit is reached, so the run ends instead of pausing", s.pauseDue)
				break
			}
			if !s.pause() {
				break
			}
			continue
		}
		s.handout()
		if s.inflight == 0 {
			if s.blocked {
				if !s.waitForSave() {
					break
				}
				continue
			}
			if s.settleHeldAtEnd() {
				continue
			}
			break
		}
		select {
		case r := <-s.results:
			s.inflight--
			s.handle(r)
		case <-ticks:
			s.logProgress(start)
			if s.env.refreshSitemap != nil {
				s.flush(true)
				if s.env.refreshSitemap(s.ctx) {
					s.resetQueue()
				}
			}
		case <-s.ctx.Done():
		}
		if len(s.batch) >= s.env.flushPages || s.env.now().Sub(s.lastFlush) >= s.env.flushEvery {
			s.flush(false)
		}
	}

	s.drain()
	if s.planFailed != "" {
		s.stats.stopped = s.planFailed
	}
	if s.stats.stopped == "" && s.ctx.Err() != nil {
		s.interrupt()
	}
	s.finalSave()
	s.stats.heldQueued = len(s.refusedHeld) + len(s.nopanelHeld) + len(s.badHeld)
	if s.stats.heldQueued > 0 {
		logging.Warning("Catalog scan: %d pages were still held without a recorded answer at the end and stay queued for the next run", s.stats.heldQueued)
	}
}

// limitReached reports whether the run has asked for as many pages as -limit
// allows. Pages a pause put back are not counted again.
func (s *scanner) limitReached() bool {
	return s.limit > 0 && s.handed >= s.limit
}

// resetQueue forgets the plan after a sitemap refresh added links, so the queue
// is read again from the start. The held and retry lists and the ask counts go
// with it: the pages in them are queued on disk anyway, and a page must not get
// extra attempts from a plan that no longer exists.
func (s *scanner) resetQueue() {
	s.front, s.queue, s.retry, s.later, s.cursor, s.exhausted = nil, nil, nil, nil, nil, false
	s.handed = max(s.handed-int64(len(s.refusedHeld)+len(s.nopanelHeld)+len(s.badHeld)), 0)
	s.refusedHeld, s.nopanelHeld, s.badHeld = nil, nil, nil
	s.tries = map[string]int{}
	s.refusedRun, s.panelless, s.badRun = 0, 0, 0
	s.checkDue, s.checkReason = false, ""
}

func (s *scanner) interrupt() {
	s.stats.stopped, s.stats.interrupted = "interrupted", true
}

// handout gives the workers pages until they are all busy, unless there is
// trouble to deal with, the limit is reached or too many results wait for a
// save.
func (s *scanner) handout() {
	s.blocked = false
	for s.inflight < s.workers {
		if s.pauseDue != "" || s.checkDue {
			return
		}
		if s.limit > 0 && s.handed >= s.limit {
			return
		}
		if len(s.batch) >= s.env.maxUnsaved {
			s.blocked = true
			return
		}
		it, ok := s.pop()
		if !ok {
			return
		}
		s.work <- it
		s.inflight++
		s.handed++
	}
}

// pop is the next page to read.
func (s *scanner) pop() (scanItem, bool) {
	if len(s.front) > 0 {
		it := s.front[0]
		s.front = s.front[1:]
		return it, true
	}
	if len(s.queue) == 0 && !s.exhausted {
		s.loadQueue()
	}
	if len(s.queue) > 0 {
		it := s.queue[0]
		s.queue = s.queue[1:]
		return it, true
	}
	if len(s.retry) > 0 {
		it := s.retry[0]
		s.retry = s.retry[1:]
		return it, true
	}
	if s.exhausted && len(s.later) > 0 {
		it := s.later[0]
		s.later = s.later[1:]
		return it, true
	}
	return scanItem{}, false
}

// loadQueue reads the next chunk of the queue. A queue that can't be read, such
// as a file another process holds locked, is tried again with growing waits
// for catalogPlanRetryFor; the scan is not ended by a moment's trouble.
func (s *scanner) loadQueue() {
	var waited, wait time.Duration
	for {
		items, next, err := s.env.plan(s.cursor, catalogPlanChunk)
		if err == nil {
			s.queue, s.cursor = items, next
			s.exhausted = next == nil
			return
		}
		if s.ctx.Err() != nil {
			return
		}
		if waited >= s.env.planRetryFor {
			s.planFailed = fmt.Sprintf("the queue could not be read for %s: %v", s.env.planRetryFor, err)
			s.exhausted = true
			return
		}
		wait = min(nextBackoff(wait, s.env.saveBackoff), s.env.planRetryFor-waited)
		logging.Error("Catalog scan: the queue could not be read, trying again in %s: %v", wait, err)
		if s.env.sleep(s.ctx, wait) != nil {
			return
		}
		waited += wait
	}
}

// record puts one answer in the batch. A page that failed or had no id goes to
// the back of the queue until it has failed catalogMaxFails times.
func (s *scanner) record(it scanItem, outcome string, l fetcher.Listing) {
	rec := storage.CatalogRecord{Outcome: outcome, At: s.env.now().Unix(), Source: storage.CatalogSourcePage}
	if outcome == storage.CatalogOK {
		rec = storage.CatalogRecord{
			ID: l.ID, Title: l.Title, Author: l.Author, Description: l.Description, Thumb: l.Thumb,
			Price: l.Price, PayWhatYouWant: l.PayWhatYouWant, Category: l.Category, Genre: l.Genre,
			Slugs: models.JoinSlugs(l.Slugs), Ratings: l.Ratings,
			At: rec.At, Outcome: outcome, Source: rec.Source,
			Details: storage.CatalogDetailsVersion, Score: l.Score, Status: l.Status, Platforms: l.Platforms,
			Engine: l.Engine, License: l.License, Session: l.Session, Languages: l.Languages,
			Inputs: l.Inputs, Accessibility: l.Accessibility,
			Published: l.Published, Updated: l.Updated, Released: l.Released,
		}
		s.stats.byCategory[l.Category]++
	}
	s.batch = append(s.batch, storage.CatalogResult{Link: it.link, Rec: rec})
	s.stats.pages++
	s.stats.byOutcome[outcome]++
	if outcome == storage.CatalogFailed || outcome == storage.CatalogNoPanel {
		if it.fails++; it.fails < storage.CatalogMaxFails {
			s.retry = append(s.retry, it)
		}
	}
}

// handle takes one answer and counts it in the window of page reads the refusal
// rate is judged over.
func (s *scanner) handle(r scanResult) {
	if r.outcome == fetcher.ListingAborted {
		return
	}
	s.windowReads++
	if r.outcome == fetcher.ListingRefused || r.outcome == fetcher.ListingUnavailable {
		s.windowRefused++
	}
	s.handleAnswer(r)
	s.checkRate()
}

// newWindow starts counting the refusal rate afresh.
func (s *scanner) newWindow() {
	s.windowReads, s.windowRefused = 0, 0
	s.window429Base = s.env.refusals()
}

// checkRate pauses the scan, as for a check page that does not read, when more
// than rateMaxPercent of the last rateWindow page reads were refused. A page that
// is refused and then read after a retry counts too, through the 429 replies the
// fetcher counts (fetcher.Refusals), since a site that answers one read in ten
// with 429 is a site to slow down for even when every retry works. The larger of
// the two counts is used, because a refused answer that ended a page is a 429
// reply as well. When only end-of-queue retries are left the rule does not apply:
// those pages were refused already, and the run must end.
func (s *scanner) checkRate() {
	if s.windowReads < s.env.rateWindow {
		return
	}
	refusals := max(int64(s.windowRefused), s.env.refusals()-s.window429Base)
	if refusals*100 > int64(s.env.rateMaxPercent)*int64(s.windowReads) && !s.onlyRetriesLeft() && s.pauseDue == "" {
		logging.Warning("Catalog scan: %d of the last %d page reads were refused (more than %d%%); slowing down with a pause", refusals, s.windowReads, s.env.rateMaxPercent)
		s.pauseDue = fmt.Sprintf("%d of the last %d page reads were refused", refusals, s.windowReads)
		return
	}
	s.newWindow()
}

// handleAnswer takes one answer. Only a page that reads in full is recorded at once.
func (s *scanner) handleAnswer(r scanResult) {
	switch r.outcome {
	case fetcher.ListingAborted:
		return
	case fetcher.ListingRefused, fetcher.ListingUnavailable:
		s.stats.refused++
		s.refusedRun++
		s.tries[r.item.link]++
		s.refusedHeld = append(s.refusedHeld, r.item)
		if s.refusedRun >= catalogSustainedRefusals {
			s.needCheck(fmt.Sprintf("%d refusals or server errors in a row", s.refusedRun))
		}
		return
	case fetcher.ListingNoPanel:
		s.refusedRun = 0
		s.panelless++
		s.nopanelHeld = append(s.nopanelHeld, heldPage{r.item, storage.CatalogNoPanel})
		if s.panelless >= catalogSustainedNoPanel {
			s.needCheck(fmt.Sprintf("%d pages in a row without an id", s.panelless))
		}
		return
	}
	s.refusedRun, s.panelless = 0, 0
	if r.outcome == fetcher.ListingOK {
		s.lastOK = r.item.link
		s.canaryPasses = 0
		s.resolveGood()
		s.record(r.item, storage.CatalogOK, r.listing)
		return
	}
	s.badHeld = append(s.badHeld, heldPage{r.item, outcomeName(r.outcome)})
	if s.badRun++; s.badRun >= s.env.badStreak {
		s.needCheck(fmt.Sprintf("%d answers in a row without a page read in full", s.badRun))
	}
}

// needCheck asks for the check against a page known to be good. Every kind of
// streak gets it before any pause: a pause is for a site that is not answering,
// not for pages that are.
func (s *scanner) needCheck(reason string) {
	if !s.checkDue {
		s.checkDue, s.checkReason = true, reason
	}
}

// outcomeName is the stored outcome of a page that answered but did not read in
// full.
func outcomeName(o fetcher.ListingOutcome) string {
	switch o {
	case fetcher.ListingGone:
		return storage.CatalogGone
	case fetcher.ListingRestricted:
		return storage.CatalogRestricted
	case fetcher.ListingNoIndex:
		return storage.CatalogNoIndex
	case fetcher.ListingRejected:
		return storage.CatalogRejected
	}
	return storage.CatalogFailed
}

// resolveGood is what a page that reads in full, or a bad streak that a known
// good page showed to be real, settles: the held answers are recorded, refused
// pages go to the end of this run's queue (up to catalogMaxTries asks each), and
// the counters start over.
func (s *scanner) resolveGood() {
	s.settleHeld()
	s.pausesInARow, s.pausedSinceGood = 0, 0
}

// settleHeld is what a page known to be good shows about the held answers: they
// belong to the pages. The panel-less and other answers are recorded as attempts,
// and a refused page goes to the end of this run's queue with its ask count kept.
// After catalogMaxTries asks in a run it is stored as "refused", which is final
// and never published; "-retry refused" asks for it again. The pause count is not
// touched: only a page of the queue that reads in full ends a run of pauses.
func (s *scanner) settleHeld() {
	for _, p := range s.nopanelHeld {
		s.record(p.item, p.outcome, fetcher.Listing{})
	}
	for _, p := range s.badHeld {
		s.record(p.item, p.outcome, fetcher.Listing{})
	}
	for _, it := range s.refusedHeld {
		if s.tries[it.link] < catalogMaxTries {
			s.later = append(s.later, it)
			continue
		}
		s.record(it, storage.CatalogRefused, fetcher.Listing{})
	}
	s.nopanelHeld, s.badHeld, s.refusedHeld = s.nopanelHeld[:0], s.badHeld[:0], s.refusedHeld[:0]
	s.refusedRun, s.panelless, s.badRun = 0, 0, 0
	s.pauseDue, s.checkDue, s.checkReason = "", false, ""
}

// noCheckPage reports that there is no page at all to check against: none read in
// full in this run, and none known from the published dataset or the catalog.
func (s *scanner) noCheckPage() bool {
	return s.lastOK == "" && (s.env.canaryLinks == nil || len(s.env.canaryLinks()) == 0)
}

// requeueHeld puts every held page back at the front of the queue, unrecorded.
// A refused page does not count as an ask of this run that a pause caused.
func (s *scanner) requeueHeld() {
	var back []scanItem
	for _, it := range s.refusedHeld {
		s.tries[it.link]--
		back = append(back, it)
	}
	for _, p := range s.nopanelHeld {
		back = append(back, p.item)
	}
	for _, p := range s.badHeld {
		back = append(back, p.item)
	}
	if s.noCheckPage() {
		// With no page known to be good at all (a fresh process, nothing published),
		// the pages that caused the pause would fail again at once and pause the scan
		// again, and so on until it gave up. Put at the end of the queue, they wait
		// until a page elsewhere has read in full and the check is possible.
		s.later = append(s.later, back...)
	} else {
		s.front = append(back, s.front...)
	}
	s.handed = max(s.handed-int64(len(back)), 0)
	s.nopanelHeld, s.badHeld, s.refusedHeld = nil, nil, nil
}

// drain waits for the pages already asked for, so a pause or a stop starts
// with nothing in flight.
func (s *scanner) drain() {
	for s.inflight > 0 {
		s.handle(<-s.results)
		s.inflight--
	}
}

// checkKnownGood reads pages that are known to be good: the last page of this
// run that read in full, then published games, up to catalogCanaryTries different
// ones, until one reads in full. possible is false when there is no such page to
// try.
func (s *scanner) checkKnownGood() (ok, possible bool) {
	var cands []string
	if s.lastOK != "" {
		cands = append(cands, s.lastOK)
	}
	if s.env.canaryLinks != nil {
		for _, l := range s.env.canaryLinks() {
			if !slices.Contains(cands, l) {
				cands = append(cands, l)
			}
		}
	}
	if len(cands) > catalogCanaryTries {
		cands = cands[:catalogCanaryTries]
	}
	if len(cands) == 0 {
		return false, false
	}
	for _, l := range cands {
		if s.ctx.Err() != nil {
			return false, true
		}
		if _, o := s.env.fetch(s.ctx, l); o == fetcher.ListingOK {
			return true, true
		}
	}
	return false, true
}

// verifyStreak settles a streak of answers without an "ok". When a known good
// page still reads, the pages really are gone or restricted and their answers
// are recorded; when none does, the streak is the site's or the markup's and the
// pages go back in the queue.
func (s *scanner) verifyStreak() {
	reason := s.checkReason
	if !s.onlyRetriesLeft() && s.canaryPasses >= s.env.maxCanaryPasses {
		s.pauseDue = fmt.Sprintf("%s, and %d checks in a row found a page known to be good while no page of the queue read in full", reason, s.canaryPasses)
		return
	}
	if ok, _ := s.checkKnownGood(); ok {
		s.canaryPasses++
		logging.Info("Catalog scan: %s, and a page known to be good still reads, so the trouble is the pages' own; recording them as attempts and asking again later", reason)
		s.settleHeld()
		return
	}
	s.pauseDue = reason + ", and no page known to be good reads"
}

// onlyRetriesLeft reports whether the queue is read to its end and nothing but
// pages put back for another try remains. The limit on checks that find nothing
// wrong does not apply then: every page there has a try count that ends it, so
// the run finishes by itself and must not turn into hours of pauses.
func (s *scanner) onlyRetriesLeft() bool {
	return s.exhausted && len(s.queue) == 0 && len(s.front) == 0
}

// pause waits out trouble: it puts the held pages back, waits, and checks a known
// good page before any more are handed out. It reports false when the run
// ends instead.
func (s *scanner) pause() bool {
	s.drain()
	if s.pauseDue == "" {
		return true
	}
	if s.pausedSinceGood >= s.env.giveUpAfter {
		s.stats.stopped = fmt.Sprintf("%s; paused %d times over %s without a good page, so giving up", s.pauseDue, s.pausesInARow, s.pausedSinceGood)
		return false
	}
	d := s.env.pauseFirst
	for i := 0; i < s.pausesInARow && d < s.env.pauseMax; i++ {
		d *= 2
	}
	d = min(d, s.env.pauseMax)
	held := len(s.refusedHeld) + len(s.nopanelHeld) + len(s.badHeld)
	logging.Warning("Catalog scan: %s; pausing for %s (pause %d in a row), %d pages go back in the queue", s.pauseDue, d, s.pausesInARow+1, held)
	s.requeueHeld()
	s.flush(false)
	s.refusedRun, s.panelless, s.badRun, s.pauseDue, s.checkDue, s.checkReason = 0, 0, 0, "", false, ""
	s.canaryPasses = 0
	s.newWindow()
	s.pausesInARow++
	s.stats.pauses++
	if err := s.env.sleep(s.ctx, d); err != nil {
		s.interrupt()
		return false
	}
	s.pausedSinceGood += d
	if ok, possible := s.checkKnownGood(); possible && !ok {
		if s.ctx.Err() != nil {
			s.interrupt()
			return false
		}
		s.pauseDue = "no page known to be good reads after the pause"
	}
	return true
}

// waitForSave holds the scan while results wait for a save that does not work,
// and reports false when a signal ends the wait.
func (s *scanner) waitForSave() bool {
	for {
		if s.flush(true) {
			return true
		}
		if s.env.sleep(s.ctx, s.wait) != nil {
			s.interrupt()
			return false
		}
	}
}

// flush saves the batch. A save that fails keeps the batch in memory and the
// next try waits longer, up to ten minutes; force ignores that wait. It reports
// whether the batch is saved.
func (s *scanner) flush(force bool) bool {
	if len(s.batch) == 0 {
		return true
	}
	if !force && s.env.now().Before(s.retryAt) {
		return false
	}
	if err := s.env.save(s.batch); err != nil {
		s.wait = nextBackoff(s.wait, s.env.saveBackoff)
		s.retryAt = s.env.now().Add(s.wait)
		logging.Error("Catalog scan: saving failed (%d unsaved, kept in memory), trying again in %s: %v", len(s.batch), s.wait, err)
		return false
	}
	s.batch, s.lastFlush, s.wait, s.retryAt = s.batch[:0], s.env.now(), 0, time.Time{}
	return true
}

// settleHeldAtEnd is for a run that has nothing more to hand out, because the
// queue is empty or the limit is reached: answers still held without a page
// that reads in full after them are recorded when a page known to be good still
// reads. Otherwise they stay queued for the next run. It reports whether it
// recorded answers that put pages back in the queue to be tried again, so the
// run goes on with them.
func (s *scanner) settleHeldAtEnd() bool {
	held := len(s.refusedHeld) + len(s.nopanelHeld) + len(s.badHeld)
	if held == 0 || s.ctx.Err() != nil {
		return false
	}
	if ok, _ := s.checkKnownGood(); !ok {
		logging.Warning("Catalog scan: %d answers without a page read in full could not be checked against a known good page and stay queued", held)
		return false
	}
	s.settleHeld()
	return (len(s.retry) > 0 || len(s.later) > 0) && !s.limitReached()
}

// finalSave is the last save of a run, tried for catalogFinalSaveFor (a shorter
// time after a signal). Results that can't be saved are not recorded, so their
// pages stay queued and the next run reads them again.
func (s *scanner) finalSave() {
	if len(s.batch) == 0 {
		return
	}
	budget := s.env.finalSaveFor
	signalled := s.ctx.Err() != nil
	if signalled {
		budget = s.env.finalSaveSignalFor
	}
	// used is the time of the waits and of the save attempts themselves, lock
	// waits included, so after a signal the whole last save stays inside budget.
	var used, wait time.Duration
	for {
		began := s.env.now()
		var err error
		if signalled && s.env.saveWithin != nil {
			err = s.env.saveWithin(s.batch, max(budget-used, time.Millisecond))
		} else {
			err = s.env.save(s.batch)
		}
		spent := s.env.now().Sub(began)
		if err == nil {
			s.batch, s.lastFlush, s.wait, s.retryAt = s.batch[:0], s.env.now(), 0, time.Time{}
			return
		}
		logging.Error("Catalog scan: saving failed (%d unsaved, kept in memory): %v", len(s.batch), err)
		used += max(spent, 0)
		if used >= budget {
			break
		}
		wait = min(nextBackoff(wait, s.env.saveBackoff), budget-used)
		_ = s.env.sleep(context.Background(), wait)
		used += wait
	}
	s.stats.saveFailed, s.stats.unsaved = true, len(s.batch)
	logging.Error("Catalog scan: the last save of %d pages did not work in %s; they are not recorded and stay queued, so the next run reads them again", len(s.batch), budget)
}

func (s *scanner) logProgress(start time.Time) {
	elapsed := s.env.now().Sub(start)
	left := max(s.env.left-int64(s.stats.pages), 0)
	if s.stats.pages == 0 || elapsed <= 0 {
		logging.Info("Catalog scan: %d pages read, %d left, 429s: %d", s.stats.pages, left, fetcher.Refusals())
		return
	}
	rate := float64(s.stats.pages) / elapsed.Seconds()
	eta := time.Duration(float64(left)/rate) * time.Second
	logging.Info("%s", progressMessage(s.stats.pages, left, rate, eta, fetcher.Refusals(), s.stats.refused))
}

// progressMessage is the progress line of the scan. fuzzyETA already says
// "roughly N hours left" (or "almost done"), so it is used as it is.
func progressMessage(pages int, left int64, rate float64, eta time.Duration, refusals int64, refused int) string {
	return fmt.Sprintf("Catalog scan: %d pages read, %d left, %.1f pages/second, %s, 429s: %d, refused or unavailable: %d",
		pages, left, rate, fuzzyETA(eta), refusals, refused)
}

// sitemapDue reports whether the sitemap has to be read again: it was never
// read, or the last complete read is a week old. After a read that did not
// complete it waits six hours first.
func sitemapDue(m storage.CatalogMeta, now time.Time) bool {
	if len(m.SitemapFailed) > 0 {
		// The first generation started with files that failed: their links are
		// missing, so the sitemap is read again six hours after each try until a
		// read is complete.
		return now.Sub(time.Unix(m.SitemapTriedAt, 0)) >= catalogSitemapRetryAfter
	}
	if m.SitemapTriedAt > m.SitemapAt && now.Sub(time.Unix(m.SitemapTriedAt, 0)) < catalogSitemapRetryAfter {
		return false
	}
	return m.SitemapAt == 0 || now.Sub(time.Unix(m.SitemapAt, 0)) >= catalogSitemapRefreshAfter
}

// refreshSitemap reads the sitemap into the catalog, opening the file for each
// chunk of links only, and reports how many links were new. It logs a failure
// and returns what it got: a scan goes on with the links it has.
func refreshSitemap(ctx context.Context, now time.Time) (added int) {
	var meta storage.CatalogMeta
	if err := storage.WithCatalog(func(c *storage.Catalog) (err error) { meta, err = c.Meta(); return }); err != nil {
		logging.Error("Catalog scan: cannot read the catalog to refresh the sitemap: %v", err)
		return 0
	}
	gen := meta.SitemapGeneration()
	logging.Info("Catalog scan: reading the sitemap (generation %d, the last complete one held %d links)", gen, meta.GenLinks)
	emit := func(links []string) error {
		return storage.WithCatalog(func(c *storage.Catalog) error {
			n, err := c.AddLinks(links, gen)
			added += n
			return err
		})
	}
	spoolFailed := false
	spooled, serr := storage.NewLinkSpool(max(meta.Links, meta.GenLinks))
	if serr != nil {
		logging.Warning("Catalog scan: the links of the sitemap are written as they arrive, which rewrites much of the catalog file: %v", serr)
	} else {
		defer spooled.Close()
		emit = func(links []string) error {
			err := spooled.Add(links)
			spoolFailed = spoolFailed || err != nil
			return err
		}
	}
	res, err := fetcher.ReadGameSitemaps(ctx, emit)
	if spooled != nil && !spoolFailed && ctx.Err() == nil {
		n, cerr := spooled.Commit(ctx, gen)
		added += n
		if err == nil {
			err = cerr
		}
	}
	if err != nil {
		logging.Error("Catalog scan: the sitemap read stopped after %d of %d files and %d links: %v", res.FilesRead, res.Files, res.Links, err)
		if ctx.Err() == nil {
			if err := storage.WithCatalog(func(c *storage.Catalog) error { return c.MarkSitemapAttempt(now) }); err != nil {
				logging.Error("Catalog scan: recording the sitemap attempt failed: %v", err)
			}
		}
		return added
	}
	var started bool
	err = storage.WithCatalog(func(c *storage.Catalog) (err error) {
		started, err = c.FinishSitemapNamed(gen, res.Links, res.Complete, res.Failed, now)
		return
	})
	switch {
	case err != nil:
		logging.Error("Catalog scan: recording the sitemap read failed: %v", err)
	case started && len(res.Failed) > 0:
		logging.Warning("Catalog scan: sitemap generation %d holds %d links in %d files, but these files could not be read: %s; their links are missing, and the sitemap is read again in %s until a read is complete. %d links are new",
			gen, res.Links, res.Files, strings.Join(res.Failed, ", "), catalogSitemapRetryAfter, added)
	case started:
		logging.Info("Catalog scan: sitemap generation %d holds %d links in %d files; %d are new", gen, res.Links, res.Files, added)
	default:
		logging.Warning("Catalog scan: the sitemap read (%d of %d files, %d links, failed: %s) does not start a new generation; the %d new links are kept, and it is not tried again for %s",
			res.FilesRead, res.Files, res.Links, strings.Join(res.Failed, ", "), added, catalogSitemapRetryAfter)
	}
	return added
}

// browseRecords turns the published dataset into catalog records.
func browseRecords(published []models.Asset) []storage.CatalogRecord {
	recs := make([]storage.CatalogRecord, 0, len(published))
	for i := range published {
		recs = append(recs, browseRecord(&published[i]))
	}
	return recs
}

// browseRecord turns one published listing into a catalog record.
func browseRecord(a *models.Asset) storage.CatalogRecord {
	category := storage.CatalogCategoryGames
	switch {
	case a.IsMore():
		category = models.CategoryOfKind(a.Kind)
	case a.KindOrAsset() != models.KindGames:
		category = "game-assets"
	}
	return storage.CatalogRecord{
		Link: a.Link, ID: a.GameId, Title: a.Title, Author: fetcher.SafeAuthor(a.Author, a.Link), Description: a.Description,
		Thumb: a.ThumbUrl, Price: a.Price, PayWhatYouWant: a.PayWhatYouWant, Category: category,
		Genre: a.Genre, Slugs: models.JoinSlugs(a.Tags),
	}
}

// copyPublishedIntoCatalog is step 1: the published games and assets go in
// with source browse, so their pages are not read. A record of a page that was
// read is never replaced.
//
// It returns about twenty links of published games for the checks against a page
// known to be good: this is the one time the scan reads the published dataset.
func copyPublishedIntoCatalog(now time.Time) (canaries []string) {
	// The published list is read as a stream, 20,000 listings at a time, and is
	// never held (ADR 0015). The catalog is open only while a batch is saved.
	canary := newCanaryPicker(catalogCanaryLinks)
	batch := make([]storage.CatalogRecord, 0, 20000)
	written := 0
	var saveErr error
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		err := storage.WithCatalog(func(c *storage.Catalog) error {
			w, err := c.PutBrowse(batch, now)
			written += w
			return err
		})
		batch = batch[:0]
		if err != nil {
			saveErr = err
		}
		return err
	}
	err := storage.StreamAssets(func(a *models.Asset) error {
		canary.offer(a)
		batch = append(batch, browseRecord(a))
		if len(batch) >= 20000 {
			return flush()
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	canaries = canary.links()
	if saveErr != nil {
		logging.Error("Catalog scan: copying the published listings into the catalog failed: %v", saveErr)
		return canaries
	}
	if err != nil {
		if written == 0 && len(canaries) == 0 {
			logging.Info("Catalog scan: nothing published to copy into the catalog (%v)", err)
			return nil
		}
		logging.Error("Catalog scan: reading the published listings failed after %d were copied: %v", written, err)
		return canaries
	}
	logging.Info("Catalog scan: %d published listings were new or changed in the catalog", written)
	return canaries
}

// retryOutcomes are the outcomes "-retry" accepts.
var retryOutcomes = []string{
	storage.CatalogGone, storage.CatalogRestricted, storage.CatalogNoIndex,
	storage.CatalogNoPanel, storage.CatalogFailed, storage.CatalogRejected, storage.CatalogRefused,
}

// catalogScanCommand is "dataservice catalog-scan [-limit N] [-retry OUTCOMES]
// [-details rated|all]".
// It returns an error, so the process exits with a failure, when the scan
// stopped early for any reason but a signal or the limit, when the last save
// did not work, and when no links are known.
func catalogScanCommand(args []string, ctx context.Context) error {
	fs := flag.NewFlagSet("catalog-scan", flag.ContinueOnError)
	limit := fs.Int64("limit", 0, "read at most this many pages (0 reads the whole queue)")
	retry := fs.String("retry", "", "put pages with these outcomes (comma separated, such as rejected,failed) back in the queue before scanning; use it once by hand, not in an automatic restart")
	sample := fs.Bool("sample", false, "read -limit pages picked at random from the whole queue instead of the newest ones")
	details := fs.String("details", "", "put pages that hold no page details (score, platforms, dates and so on) back in the queue, behind the pages never read: rated for pages with ratings and copies of published listings, all for every page; the old answers stay until a new read is saved; use it once by hand, not in an automatic restart")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *details != "" {
		if *details != storage.DetailsRated && *details != storage.DetailsAll {
			return fmt.Errorf("-details takes %s or %s, not %q", storage.DetailsRated, storage.DetailsAll, *details)
		}
		if *retry != "" {
			return errors.New("-details and -retry can't be used together: run them one after the other")
		}
		if *sample {
			return errors.New("-details and -sample can't be used together: the sample would be picked from the queue it just changed")
		}
	}
	if *limit < 0 {
		return fmt.Errorf("-limit must not be negative")
	}
	if *sample && *limit == 0 {
		return errors.New("-sample needs -limit: it reads that many pages picked at random")
	}
	var retryList []string
	if *retry != "" {
		for _, o := range strings.Split(*retry, ",") {
			o = strings.TrimSpace(o)
			if !slices.Contains(retryOutcomes, o) {
				return fmt.Errorf("-retry takes outcomes from %s, not %q", strings.Join(retryOutcomes, ", "), o)
			}
			retryList = append(retryList, o)
		}
	}
	if err := storage.EnsureWritable(); err != nil {
		return err
	}
	unlock, locked, err := storage.LockCatalogScan()
	if err != nil {
		return err
	}
	if !locked {
		return errors.New("another catalog scan is running, so this one was not started")
	}
	defer unlock()

	now := time.Now()
	if err := storage.WithCatalog(func(*storage.Catalog) error { return nil }); err != nil {
		return fmt.Errorf("the catalog cannot be opened: %w", err)
	}
	if len(retryList) > 0 {
		var n int
		if err := storage.WithCatalog(func(c *storage.Catalog) (err error) { n, err = c.RequeueOutcomes(retryList); return }); err != nil {
			return fmt.Errorf("-retry: %w", err)
		}
		logging.Info("Catalog scan: %d pages with outcome %s are back in the queue", n, strings.Join(retryList, " or "))
	}
	if *details != "" {
		var counts storage.DetailsCounts
		if err := storage.WithCatalog(func(c *storage.Catalog) (err error) { counts, err = c.CountDetails(); return }); err != nil {
			return fmt.Errorf("-details: %w", err)
		}
		logging.Info("Catalog scan: %d records hold page details; -details rated would queue %d pages and -details all %d", counts.WithDetails, counts.Rated, counts.All)
		var n int
		if err := storage.WithCatalog(func(c *storage.Catalog) (err error) { n, err = c.RequeueDetails(*details); return }); err != nil {
			return fmt.Errorf("-details: %w", err)
		}
		logging.Info("Catalog scan: %d pages are queued to be read again for their details, behind the pages never read", n)
	}
	canaries := copyPublishedIntoCatalog(now)
	if len(canaries) < catalogCanaryLinks {
		// A fresh process with little or nothing published has no page it can check
		// against. Pages of the catalog that were read in full by an earlier run are
		// as good, and are picked without loading the pages.
		var sampled []string
		if err := storage.WithCatalog(func(c *storage.Catalog) (err error) {
			sampled, err = c.SampleOKPages(catalogCanaryLinks - len(canaries))
			return
		}); err != nil {
			logging.Warning("Catalog scan: could not pick pages known to be good from the catalog: %v", err)
		}
		canaries = append(canaries, sampled...)
	}

	var meta storage.CatalogMeta
	if err := storage.WithCatalog(func(c *storage.Catalog) (err error) { meta, err = c.Meta(); return }); err != nil {
		return err
	}
	if sitemapDue(meta, now) {
		refreshSitemap(ctx, now)
		if err := storage.WithCatalog(func(c *storage.Catalog) (err error) { meta, err = c.Meta(); return }); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if meta.Links == 0 {
		return errors.New("the catalog knows no links: the sitemap could not be read and there is nothing to scan")
	}

	rps := fetcher.RequestsPerSecond()
	workers := min(rps, catalogMaxWorkers)
	logging.Info("Catalog scan: %d links known, %d pages in the queue, %d workers at %d requests/second, about %s",
		meta.Links, meta.Todo, workers, rps, (time.Duration(meta.Todo) * time.Second / time.Duration(rps)).Round(time.Minute))

	env := scanEnvFor(workers, int64(meta.Todo))
	if env.canaryLinks == nil {
		// The list is read once, here; each check gets it in a new random order, so
		// the same few pages are not asked for every time.
		env.canaryLinks = func() []string {
			links := slices.Clone(canaries)
			rand.Shuffle(len(links), func(i, j int) { links[i], links[j] = links[j], links[i] })
			return links
		}
	}
	if *sample {
		var picked []storage.PlanItem
		if err := storage.WithCatalog(func(c *storage.Catalog) (err error) { picked, err = c.SampleTodo(int(*limit)); return }); err != nil {
			return fmt.Errorf("-sample: %w", err)
		}
		items := make([]scanItem, 0, len(picked))
		for _, p := range picked {
			items = append(items, scanItem{link: p.Link, fails: p.Fails})
		}
		logging.Info("Catalog scan: -sample picked %d of the %d queued pages at random", len(items), meta.Todo)
		env.plan = fixedPlan(items)
		env.left = int64(len(items))
		env.refreshSitemap = nil
	}
	stats := runCatalogScan(ctx, env, *limit)
	logScanSummary(stats)
	switch {
	case stats.saveFailed:
		return fmt.Errorf("the last %d results could not be saved", stats.unsaved)
	case stats.failed():
		return fmt.Errorf("the scan stopped early: %s", stats.stopped)
	}
	return nil
}

// fixedPlan is a queue that is a list known in advance, such as a random sample.
// The cursor is the position in the list.
func fixedPlan(items []scanItem) func(after []byte, n int) ([]scanItem, []byte, error) {
	return func(after []byte, n int) ([]scanItem, []byte, error) {
		from := 0
		if len(after) == 4 {
			from = int(binary.BigEndian.Uint32(after))
		}
		to := min(from+n, len(items))
		if to >= len(items) {
			return items[from:to], nil, nil
		}
		next := make([]byte, 4)
		binary.BigEndian.PutUint32(next, uint32(to))
		return items[from:to], next, nil
	}
}

// scanEnvFor builds the scan's environment. A variable so a test can run the
// command without itch.io.
var scanEnvFor = realScanEnv

// reportOut is where catalog-report prints. A variable so a test can look at
// the catalog file while the report is being written.
var reportOut io.Writer = os.Stdout

// realScanEnv wires the scan to itch.io and the catalog file.
func realScanEnv(workers int, left int64) scanEnv {
	return scanEnv{
		now:   time.Now,
		fetch: fetcher.FetchListing,
		plan: func(after []byte, n int) (items []scanItem, next []byte, err error) {
			err = storage.WithCatalog(func(c *storage.Catalog) error {
				planned, nx, err := c.NextTodo(after, n)
				for _, p := range planned {
					items = append(items, scanItem{link: p.Link, fails: p.Fails})
				}
				next = nx
				return err
			})
			return
		},
		save: func(batch []storage.CatalogResult) error {
			return storage.WithCatalog(func(c *storage.Catalog) error { return c.SaveResults(batch) })
		},
		saveWithin: func(batch []storage.CatalogResult, within time.Duration) error {
			return storage.WithCatalogWithin(within, func(c *storage.Catalog) error { return c.SaveResults(batch) })
		},
		sleep: sleepFor,
		refreshSitemap: func(ctx context.Context) bool {
			var meta storage.CatalogMeta
			if err := storage.WithCatalog(func(c *storage.Catalog) (err error) { meta, err = c.Meta(); return }); err != nil || !sitemapDue(meta, time.Now()) {
				return false
			}
			return refreshSitemap(ctx, time.Now()) > 0
		},
		workers:       workers,
		flushPages:    catalogFlushPages,
		flushEvery:    catalogFlushEvery,
		progressEvery: catalogProgressEvery,
		pauseFirst:    catalogPauseFirst,
		pauseMax:      catalogPauseMax,
		left:          left,
	}
}

// canaryLinksOf picks about catalogCanaryLinks links of published games at
// random, for the check against a page known to be good. They are taken from the
// list the scan loads once at its start; the published dataset is never read
// again during a scan.
func canaryLinksOf(published []models.Asset) []string {
	p := newCanaryPicker(catalogCanaryLinks)
	for i := range published {
		p.offer(&published[i])
	}
	return p.links()
}

// canaryPicker picks up to n links of published games with a valid link, at
// random and without holding the list: each game offered has the same chance of
// being kept (reservoir sampling).
type canaryPicker struct {
	n    int
	seen int
	have []string
}

func newCanaryPicker(n int) *canaryPicker { return &canaryPicker{n: n} }

func (p *canaryPicker) offer(a *models.Asset) {
	if a.KindOrAsset() != models.KindGames {
		return
	}
	if _, ok := fetcher.ValidGameLink(a.Link); !ok {
		return
	}
	p.seen++
	if len(p.have) < p.n {
		p.have = append(p.have, a.Link)
		return
	}
	if k := rand.IntN(p.seen); k < p.n {
		p.have[k] = a.Link
	}
}

func (p *canaryPicker) links() []string { return p.have }

func logScanSummary(stats scanStats) {
	reason := "finished"
	if stats.stopped != "" {
		reason = "stopped: " + stats.stopped
	}
	logging.Info("Catalog scan %s: %d pages, %d refused or unavailable, %d pauses", reason, stats.pages, stats.refused, stats.pauses)
	logging.Info("Catalog scan, by outcome: %s", countsLine(stats.byOutcome))
	logging.Info("Catalog scan, pages read in full, by category: %s", countsLine(stats.byCategory))
}

// countsLine is a count map as "name n, name n", the largest first.
func countsLine(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]] != m[keys[j]] {
			return m[keys[i]] > m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, m[k])
	}
	return strings.Join(parts, ", ")
}

// catalogReport is what catalog-report prints, gathered while the catalog file
// is open so the file is closed before anything is printed.
type catalogReport struct {
	meta    storage.CatalogMeta
	counts  map[reportGroup]int
	samples map[string][]storage.CatalogRecord
	seen    map[string]int
	details storage.DetailsCounts
}

type reportGroup struct{ outcome, category, source string }

func gatherCatalogReport(ctx context.Context) (*catalogReport, error) {
	c, err := storage.OpenCatalogReadOnly()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	r := &catalogReport{counts: map[reportGroup]int{}, samples: map[string][]storage.CatalogRecord{}, seen: map[string]int{}}
	if r.meta, err = c.Meta(); err != nil {
		return nil, err
	}
	err = c.EachRecord(func(rec storage.CatalogRecord, _ bool) error {
		source := rec.Source
		if rec.IsFound() {
			source += " found"
		}
		r.counts[reportGroup{rec.Outcome, rec.Category, source}]++
		r.seen[rec.Outcome]++
		if len(r.samples[rec.Outcome]) < catalogReportSample {
			r.samples[rec.Outcome] = append(r.samples[rec.Outcome], rec)
		} else if j := rand.IntN(r.seen[rec.Outcome]); j < catalogReportSample {
			r.samples[rec.Outcome][j] = rec
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	if r.details, err = c.CountDetails(); err != nil {
		return nil, err
	}
	return r, nil
}

// catalogReportCommand is "dataservice catalog-report": the counts by
// category, outcome and source, and 20 random records of each outcome. The
// catalog is closed before anything is printed, so a slow reader of the output
// can't hold the file against a scan.
func catalogReportCommand(args []string, ctx context.Context) error {
	r, err := gatherCatalogReport(ctx)
	if err != nil {
		return err
	}
	meta, counts, samples, seen := r.meta, r.counts, r.samples, r.seen

	out := reportOut
	fmt.Fprintf(out, "links %d, queued %d, pages %d, sitemap generation %d (%d links)", meta.Links, meta.Todo, meta.Pages, meta.Gen, meta.GenLinks)
	if meta.SitemapAt > 0 {
		fmt.Fprintf(out, ", read %s", time.Unix(meta.SitemapAt, 0).UTC().Format(time.RFC3339))
	}
	fmt.Fprintln(out)
	fmt.Fprintf(out, "details %d, scores %d, -details rated would queue %d, all %d\n", r.details.WithDetails, r.details.WithScore, r.details.Rated, r.details.All)
	groups := make([]reportGroup, 0, len(counts))
	for g := range counts {
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if a.outcome != b.outcome {
			return a.outcome < b.outcome
		}
		if a.category != b.category {
			return a.category < b.category
		}
		return a.source < b.source
	})
	fmt.Fprintln(out, "\ncount  outcome  category  source")
	for _, g := range groups {
		fmt.Fprintf(out, "%d  %s  %s  %s\n", counts[g], g.outcome, g.category, g.source)
	}
	outcomes := make([]string, 0, len(samples))
	for o := range samples {
		outcomes = append(outcomes, o)
	}
	sort.Strings(outcomes)
	for _, o := range outcomes {
		fmt.Fprintf(out, "\n%s: %d random of %d\n", o, len(samples[o]), seen[o])
		for _, r := range samples[o] {
			fmt.Fprintf(out, "  %s %s category=%s source=%s fails=%d title=%q author=%q price=%q pwyw=%t genre=%q ratings=%d slugs=%q thumb=%q desc=%q\n",
				r.ID, r.Link, r.Category, r.Source, r.Fails, r.Title, r.Author, r.Price, r.PayWhatYouWant, r.Genre, r.Ratings, r.Slugs, r.Thumb, r.Description)
		}
	}
	return nil
}

// catalogCommands are the subcommands of the full catalog scan, by name.
var catalogCommands = map[string]func(args []string, ctx context.Context) error{
	"catalog-scan":    catalogScanCommand,
	"catalog-report":  catalogReportCommand,
	"catalog-publish": catalogPublishCommand,
}

// runCatalogCommand runs the named subcommand under a context that SIGINT and
// SIGTERM cancel, and reports whether name was one. A scan that gets a signal
// saves what it read before it returns.
func runCatalogCommand(name string, args []string) bool {
	fn, ok := catalogCommands[name]
	if !ok {
		return false
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := fn(args, ctx)
	stop()
	if err != nil {
		logging.Fatal("%s: %v", name, err)
	}
	logging.Info("%s: done", name)
	return true
}
