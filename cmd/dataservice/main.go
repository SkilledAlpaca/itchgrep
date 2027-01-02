// Command dataservice is the crawler binary: it periodically walks itch.io's
// asset catalog and then a bounded sample of its games catalog, aimed at the
// popular end (see internal/fetcher), builds a fresh search index and asset list from what it
// finds, and publishes both to the shared data directory cmd/webserver reads
// from (see internal/storage). The assets publish comes first and carries the
// previous dataset's games over; the games phase then publishes a second time
// with fresh games (see fetchAndStoreAssets and ADR 0010). It also
// exposes POST /trigger-fetch to start a crawl on demand, and self-heals an
// unopenable published index at startup (see selfheal.go) without waiting
// for the next scheduled crawl.
package main

import (
	"context"
	"errors"
	"fmt"
	"itchgrep/internal/config"
	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// scrapeInProgress guards against overlapping scrapes: /trigger-fetch spawns
// a background goroutine, and two concurrent scrapes would both write the
// same storage.IndexDirName directory and corrupt the index.
var scrapeInProgress atomic.Bool

// activeCrawler points at the crawler currently running, if any, so a
// shutdown signal can ask it for one last checkpoint before the process
// exits. Set by each phase as soon as its crawler exists, and cleared by
// fetchAndStoreAssets and resumeGamesPhase on every exit path via defer;
// scrapeInProgress already guarantees at most one crawl runs at a time, so
// there is never more than one crawler to point at. It stays set through the
// games publish on purpose: a signal landing then writes a checkpoint holding
// every game collected, with the pages spent, so the next start publishes at
// once instead of crawling a fresh budget.
var activeCrawler atomic.Pointer[crawler]

func main() {
	logging.Init()
	initPurge()

	// "dataservice purge-cache" purges Cloudflare's cache at once and exits; see
	// purgeCacheCommand. It reads nothing from the data directory, so it runs
	// before anything that touches it.
	if len(os.Args) > 1 && os.Args[1] == "purge-cache" {
		if err := purgeCacheCommand(); err != nil {
			logging.Fatal("purge-cache: %v", err)
		}
		logging.Info("purge-cache: done")
		return
	}

	// A process killed in the middle of a publish leaves its temporary files in
	// the data directory's publish-tmp folder. They are removed here, at every
	// start, command or service, and never the folder of a process still running.
	storage.CleanSpool()

	// "dataservice rebuild-index" rebuilds the index and assets.json from what
	// is already published and exits: no crawl, no listener. See
	// rebuildIndexOffline.
	if len(os.Args) > 1 && os.Args[1] == "rebuild-index" {
		if err := rebuildIndexOffline(); err != nil {
			logging.Fatal("rebuild-index: %v", err)
		}
		logging.Info("rebuild-index: done")
		waitForPurge()
		return
	}

	// "dataservice game-tags" runs the game details stage alone and exits; see
	// gameTagsCommand and ADR 0012.
	if len(os.Args) > 1 && os.Args[1] == "game-tags" {
		cmdCtx, stopCmd := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := gameTagsCommand(os.Args[2:], cmdCtx)
		stopCmd()
		if err != nil {
			logging.Fatal("game-tags: %v", err)
		}
		logging.Info("game-tags: done")
		waitForPurge()
		return
	}

	// "dataservice light-plan" prints what each part of the light crawl reads,
	// from tags.json, and sends nothing; see lightPlanCommand.
	if len(os.Args) > 1 && os.Args[1] == "light-plan" {
		if err := lightPlanCommand(os.Args[2:], context.Background()); err != nil {
			logging.Fatal("light-plan: %v", err)
		}
		return
	}

	// "dataservice catalog-scan", "catalog-report" and "catalog-publish" are the
	// full catalog scan (catalogscan.go, ADR 0017); each runs alone and exits.
	if len(os.Args) > 1 && runCatalogCommand(os.Args[1], os.Args[2:]) {
		waitForPurge()
		return
	}

	// The service is started with no arguments (Dockerfile.dataservice, compose).
	// Anything else reaching here is a command this build lacks (purge-cache on an
	// older build, say) and must not fall through into starting a second service.
	if len(os.Args) > 1 {
		logging.Fatal("unknown command %q: this build has no such subcommand, and the service takes no arguments", os.Args[1])
	}

	// A build killed part way leaves its staging directory behind; nothing else
	// removes it before the next publish, which can be a week away.
	if storage.CleanStaging() {
		logging.Info("Removed a leftover staging index from an interrupted build")
	}

	// Runs synchronously, before scheduleCrawls: a rebuild here takes minutes,
	// and scheduleCrawls would otherwise see a fresh assets.json and wait up to
	// CRAWL_INTERVAL - as long as a week - before an unopenable index got
	// fixed by the normal crawl cycle. See selfheal.go.
	if err := selfHealIndexFormat(); err != nil {
		logging.Error("Self-heal index rebuild failed, the previous index (if any) is left in place: %v", err)
	}

	// Canceled on SIGINT (Ctrl-C locally) or SIGTERM (what `docker stop` and
	// `docker compose down` actually send), mirroring cmd/webserver/main.go.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go scheduleCrawls(ctx, config.CrawlInterval())
	go watchIndexMarker(ctx)

	// An explicit mux rather than http.HandleFunc against DefaultServeMux: the
	// default mux is package-global, so anything any imported package
	// registers on it becomes reachable here too. An explicit mux is the only
	// way to know the full set of routes this process serves.
	mux := http.NewServeMux()
	mux.HandleFunc("/trigger-fetch", handleFetchTrigger)

	port := fmt.Sprintf(":%s", os.Getenv("PORT"))
	if port == ":" {
		port = ":8080"
	}
	logging.Info("Server listening on port %s", port)

	// Explicit timeouts rather than http.ListenAndServe's defaults, which are
	// none at all: a client that opens a connection and then sends its
	// request one byte at a time holds a goroutine and a file descriptor
	// indefinitely (Slowloris). This process has no reverse proxy of its own
	// in front of it on the compose network - webserver and cloudflared both
	// talk to it directly - so it cannot assume one absorbs that for it.
	srv := &http.Server{
		Addr:              port,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	serverErr := make(chan error, 1)
	go func() {
		serverErr <- srv.ListenAndServe()
	}()

	select {
	case err := <-serverErr:
		if err != nil && err != http.ErrServerClosed {
			logging.Fatal("Server failed to start: %v", err)
		}
	case <-ctx.Done():
		logging.Info("Shutdown signal received")

		// The HTTP server only ever serves /trigger-fetch, which returns as
		// soon as it has spawned the crawl goroutine - so there is nothing
		// long-running to wait out here, and a short deadline is enough.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logging.Error("HTTP server shutdown did not finish cleanly: %v", err)
		}
		cancel()

		// A crawl itself is NOT waited on here - it can run for six hours, and
		// this process has ~10s to exit. Instead, if one is running, ask it
		// for one last checkpoint so a resume picks up from close to where
		// this run actually stopped rather than from whatever
		// checkpointInterval last wrote on its own schedule. checkpoint()
		// takes the crawler's own mutex for the duration, so this is safe
		// alongside the crawl loop's own checkpoint(false) calls - both
		// serialize on the same lock - rather than a race that would need
		// restructuring the crawler to avoid.
		//
		// Best-effort, not airtight: activeCrawler is cleared by a defer right
		// at the end of fetchAndStoreAssets, after DeleteCheckpoint has already
		// run on a successful publish. A signal landing in that narrow,
		// few-instructions-wide window would rewrite a checkpoint file for a
		// crawl that just finished and already published - harmless (the next
		// run would just resume a "complete" checkpoint and republish
		// immediately) but worth naming rather than assuming away.
		if c := activeCrawler.Load(); c != nil {
			logging.Info("Crawl in progress; writing a final checkpoint before exit")
			c.checkpoint(true)
		}

		// The game details stage saves what it has read when asked to stop, so
		// a restart resumes from there.
		stopGameTags(5 * time.Second)
	}
}

// crawlAction is what decideCrawlAction tells scheduleCrawls to do on one
// tick.
type crawlAction int

const (
	actionNone crawlAction = iota
	actionCrawl
	// actionDaily is the daily read of the newest views (dailynew.go). It is only
	// chosen when no crawl is due: a due crawl goes first and does the read itself.
	actionDaily
)

// decideCrawlAction is the pure per-tick decision scheduleCrawls acts on,
// pulled out of the loop so it can be tested without a filesystem or a real
// crawl. hasData is false exactly when publishedAge found nothing to read -
// no crawl has ever published on this volume.
func decideCrawlAction(hasData bool, age, interval time.Duration) crawlAction {
	if !hasData {
		// startScrape's CompareAndSwap guard already prevents two crawls
		// racing for the same index directory, so there is no reason to wait
		// for anything else to start the first one.
		return actionCrawl
	}
	if age >= interval {
		return actionCrawl
	}
	return actionNone
}

// checkEvery is how often scheduleCrawls looks at the age of the published data.
// Far more often than the interval, so that a due crawl starts promptly after a
// restart, and so the log says something on a cadence a human watching it can
// make sense of. A variable so a test can shorten it.
var checkEvery = 15 * time.Minute

// scheduleCrawls rebuilds the index whenever the published one is older than
// interval, and is what stops a long-running deployment freezing at whatever
// the first crawl produced. It also runs the very first crawl on a fresh
// volume - there is no separate bootstrap step. It returns when ctx ends, or at
// once when interval is 0.
//
// The decision is made from the age of the data on disk rather than from a
// ticker started at boot. A ticker would restart its count on every container
// restart, so a service that gets restarted more often than the interval - a
// nightly appdata backup, an update, a reboot - would never crawl at all, and
// would do it silently.
func scheduleCrawls(ctx context.Context, interval time.Duration) {
	if interval == 0 {
		// Before the return, not after: with no schedule nothing else would
		// ever finish a games phase a restart cut short.
		cfg := loadCrawlConfig()
		recoverGamesPhase(cfg)
		startGameTagsIfDue(cfg)
		logging.Info("CRAWL_INTERVAL=0: the index will only rebuild when /trigger-fetch is called")
		return
	}
	logging.Info("Rebuilding the index whenever it is older than %v", interval)

	// consecutiveFailures drives the backoff below: a crawl that keeps
	// failing (itch.io markup change, a persistent COVERAGE_FLOOR trip) must
	// not be retried at the normal cadence, or it becomes continuous crawling
	// against itch.io until they block the origin.
	consecutiveFailures := 0
	// A games phase can only be left unfinished by a process that died, and
	// only a restart can follow that, so it is looked for once, on the first
	// pass. Re-reading a checkpoint every 15 minutes would parse up to ~100 MB
	// for an answer that cannot change while this process lives.
	firstPass := true
	var busy busyNotice
	var dailyBusyLogged time.Time
	// crawlNotBefore is when a crawl that failed may be tried again, kept only with
	// the daily reads on (ADR 0018): the scheduler then goes on ticking every
	// checkEvery during the backoff, which can last a week, so the daily read still
	// runs. With them off the scheduler sleeps the backoff, as it always did.
	var crawlNotBefore time.Time
	for {
		age, err := publishedAge()
		hasData := err == nil

		now := time.Now()
		daily := dailyIsDue(loadCrawlConfig(), now)
		action := decideTickAction(hasData, age, interval, daily)
		if action == actionCrawl && now.Before(crawlNotBefore) {
			action = actionNone
			if hasData && daily {
				action = actionDaily
			}
		}
		if action == actionCrawl {
			if !hasData {
				logging.Info("No published index yet; starting the first crawl")
			} else {
				logging.Info("Index is %v old, past the %v limit; rebuilding", age.Truncate(time.Minute), interval)
			}

			// Waited on synchronously, unlike the HTTP trigger, so this loop
			// knows whether the crawl it just started succeeded and can back
			// off before trying again.
			done := make(chan error, 1)
			if startScheduledScrape(func(err error) { done <- err }) {
				crawlErr := <-done
				var delay time.Duration
				var retry bool
				consecutiveFailures, delay, retry = nextAfterCrawl(crawlErr, consecutiveFailures, interval)
				if retry {
					if errors.Is(crawlErr, errCatalogBusy) {
						busy.note(time.Now(), age, interval)
						// Waiting for the scan is not a reason to hold back the
						// game details, which do not need the catalog.
						startGameTagsIfDue(loadCrawlConfig())
					} else {
						busy.clear()
						logging.Error("crawl failed (attempt %d, next retry in %s): %v", consecutiveFailures, delay, crawlErr)
					}
					if dailyEnabled(loadCrawlConfig()) {
						crawlNotBefore = time.Now().Add(delay)
						delay = min(delay, checkEvery)
						// The crawl just ran, so the next tick is not a restart: it
						// must not look for a games phase or a light run to finish.
						firstPass = false
					}
					if !sleepOrDone(ctx, delay) {
						return
					}
					continue
				}
			}
			// startScrape returning false means a /trigger-fetch call beat
			// the scheduler to it; that run's outcome is not this loop's to
			// track, so fall through to the normal check interval.
		} else if firstPass {
			// The dataset is fresh, so no crawl is due - but a restart in the
			// middle of the games phase leaves a fresh assets publish and a
			// games phase that never finished. Finish those games rather than
			// wait a whole interval for them.
			recoverGamesPhase(loadCrawlConfig())
		}
		if action == actionDaily {
			runScheduledDaily(&dailyBusyLogged)
		}
		// A backlog of page readings, or a run a restart cut short, is picked up
		// within the stage's budget without waiting for the next crawl. Looked at
		// on every check, not once: the stage runs a budget at a time with a gap
		// between runs, so what a run leaves waits for the next check that finds
		// the gap over. Nothing starts while a crawl holds the guard.
		busy.clear()
		startGameTagsIfDue(loadCrawlConfig())
		firstPass = false
		if !sleepOrDone(ctx, checkEvery) {
			return
		}
	}
}

// sleepOrDone sleeps for d and reports true, or returns false as soon as ctx
// ends.
func sleepOrDone(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// maxGamesStartupAttempts is how many times startup may restart one crawl's
// pending games phase. A process that keeps dying in that phase - an
// out-of-memory kill, say - would otherwise be restarted into it forever.
const maxGamesStartupAttempts = 3

// latestGamesStatus is the games status and the startup attempts of the newest
// history record, and whether there is one at all.
func latestGamesStatus() (status string, attempts int, ok bool) {
	history, err := storage.GetHistory()
	if err != nil || len(history) == 0 {
		return "", 0, false
	}
	// The games phase belongs to a crawl: a record a catalog publish appended
	// after it says nothing about whether that phase finished.
	for i := len(history) - 1; i >= 0; i-- {
		if !history[i].IsImport() {
			return history[i].GamesStatus, history[i].GamesAttempts, true
		}
	}
	return "", 0, false
}

// recoverGamesPhase finishes a games phase a restart cut short, and never
// touches the assets phase. Two things say a phase was cut short: the newest
// history record is still "pending" - the assets publish recorded it and no
// games outcome has replaced it - or a fresh games checkpoint is on disk. The
// first covers a restart before the phase's first checkpoint, about two minutes
// in, which leaves no checkpoint to find.
//
// It runs the games phase alone, restoring a checkpoint when there is one.
// Retries are bounded: a pending record is restarted at most
// maxGamesStartupAttempts times, counted in the record itself so the count
// survives the restarts it is counting. After that the phase is recorded as
// failed and left for the next crawl. A checkpoint that is too old, or that
// belongs to a run with games since switched off, is deleted instead, so it
// cannot linger.
func recoverGamesPhase(cfg crawlConfig) {
	if _, err := storage.GetAssetsUpdateTime(); err != nil {
		return // nothing published here, so no games phase can be pending
	}
	if resumeLightRun(cfg) {
		return
	}
	cp, updated, err := storage.GetCheckpoint()
	haveCheckpoint := err == nil && cp.PhaseOrAssets() == storage.PhaseGames
	status, attempts, haveRecord := latestGamesStatus()
	pending := haveRecord && status == models.GamesStatusPending

	if !gamesEnabled(cfg) {
		if haveCheckpoint {
			logging.Info("Dropping an interrupted games checkpoint: GAMES_MAX_PAGES=0")
			deleteCheckpointQuietly()
		}
		return
	}
	checkpointDue := haveCheckpoint && gamesResumeDue(cp, time.Since(updated), cfg.checkpointMaxAge)
	if haveCheckpoint && !checkpointDue {
		logging.Info("Dropping an interrupted games checkpoint: %s old, older than %s", time.Since(updated).Round(time.Minute), cfg.checkpointMaxAge)
		deleteCheckpointQuietly()
	}
	if !pending && !checkpointDue {
		return
	}

	if haveRecord && attempts >= maxGamesStartupAttempts {
		logging.Error("The games phase of the last crawl was restarted %d times and never finished; giving up on it until the next crawl. The previous games stay live.", attempts)
		recordGamesStatus(models.GamesStatusFailed, 0, 0, 0, false)
		deleteCheckpointQuietly()
		return
	}
	if checkpointDue {
		logging.Info("Found a games checkpoint %s old; finishing the games phase without recrawling assets", time.Since(updated).Round(time.Minute))
	} else {
		logging.Info("The last crawl's games phase never finished and left no checkpoint; running it now without recrawling assets")
	}
	// False when a /trigger-fetch run holds the crawl guard. That run's own
	// games phase supersedes this one.
	startScrapeWith(resumeGamesPhase, nil)
}

// noteGamesStartupAttempt counts one startup restart of the games phase in the
// newest history record, when that record is still pending.
func noteGamesStartupAttempt() {
	if err := storage.UpdateLatestCrawlHistory(func(r *models.CrawlRecord) {
		if r.GamesStatus == models.GamesStatusPending {
			r.GamesAttempts++
		}
	}); err != nil {
		logging.Warning("Failed to count the games phase restart in the crawl history: %v", err)
	}
}

// gamesResumeDue reports whether a games checkpoint is worth resuming: it has
// to be a games checkpoint, with something collected, and young enough.
// Pure, so the boundary is testable without a filesystem.
func gamesResumeDue(cp storage.Checkpoint, age, maxAge time.Duration) bool {
	return cp.PhaseOrAssets() == storage.PhaseGames && len(cp.Assets) > 0 && age <= maxAge
}

// backoffDelay is how long scheduleCrawls waits before retrying after
// consecutiveFailures scheduled crawls in a row have failed. Progression: 15
// minutes, 1 hour, 6 hours, then the crawl interval itself - a failure that
// persists past three attempts is not a transient one (a stalled run, a
// dropped connection), it is something like a markup change that needs a
// human, and hammering itch.io every few hours while that gets fixed is worse
// than waiting for the normal cadence.
//
// Never returns more than interval: a short CRAWL_INTERVAL configured for
// testing must not be defeated by a backoff step longer than the interval
// itself.
func backoffDelay(consecutiveFailures int, interval time.Duration) time.Duration {
	steps := [...]time.Duration{15 * time.Minute, time.Hour, 6 * time.Hour}

	delay := interval
	if consecutiveFailures >= 1 && consecutiveFailures <= len(steps) {
		delay = steps[consecutiveFailures-1]
	}
	if interval > 0 && delay > interval {
		delay = interval
	}
	return delay
}

// lastCrawlPublished is when this process last published a crawl (unix
// nanoseconds), so a stats.json and history.json that could not be written after
// it cannot make the schedule think the data is old and start another crawl at
// once, over and over.
var lastCrawlPublished atomic.Int64

// publishedAge is how long ago the current assets were crawled. It is not the age
// of assets.json: the games publish, the game details rebuild and rebuild-index
// all write that file again without crawling, and the schedule would start over
// each time. See storage.GetAssetsCrawled for where the time comes from, and what
// it is on data that predates it. The reading of assets.json is still what says
// whether anything is published at all.
func publishedAge() (time.Duration, error) {
	crawled, err := storage.GetAssetsCrawled()
	if err != nil {
		return 0, err
	}
	if own := lastCrawlPublished.Load(); own > 0 {
		if t := time.Unix(0, own); t.After(crawled) {
			crawled = t
		}
	}
	return time.Since(crawled), nil
}

// startScrape begins a crawl unless one is already running, reporting whether
// it did. Shared by the HTTP trigger and the scheduler so that both honor the
// same guard - two crawls would write the same index directory and corrupt it.
//
// onDone, if non-nil, receives the crawl's outcome once it finishes. The HTTP
// trigger has already responded to its caller before the crawl even starts
// and passes nil; the scheduler passes a callback and blocks on it so it can
// drive the failure backoff in scheduleCrawls.
func startScrape(onDone func(error)) bool {
	return startScrapeWith(fetchAndStoreAssets, onDone)
}

// startScrapeWith is startScrape for an arbitrary run: a full crawl, or the
// games-only resume. Both hold the same guard, so a games resume and a full
// crawl can never overlap and write one index directory at once.
func startScrapeWith(run func() error, onDone func(error)) bool {
	if !scrapeInProgress.CompareAndSwap(false, true) {
		return false
	}
	go func() {
		// Released on every exit path of run, including its early returns on
		// error.
		err := run()
		scrapeInProgress.Store(false)
		if onDone != nil {
			onDone(err)
		}
		// After the guard is released, so the stage does not see the crawl that
		// has just finished as one to yield to.
		startPendingGameTags()
	}()
	return true
}

// handleFetchTrigger is the /trigger-fetch endpoint: it starts a crawl in
// the background and returns immediately, without waiting for the crawl
// itself to finish.
func handleFetchTrigger(w http.ResponseWriter, r *http.Request) {
	// POST only. This is a state-changing action - it starts a crawl that can
	// run for hours - and GET must stay side-effect-free: a GET is what any
	// <img src=...> on any web page, or any scanner sweeping a LAN, sends
	// with no user intent behind it at all.
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	run := fetchAndStoreAssets
	if mode := r.URL.Query().Get("mode"); mode != "" {
		// "mode=light" is the way to start a light run for a trial; a plain trigger
		// is always the full crawl.
		if mode != "light" || !loadCrawlConfig().lightCrawl {
			http.Error(w, "mode=light needs LIGHT_CRAWL=true", http.StatusBadRequest)
			return
		}
		run = fetchAndStoreLight
	}
	if !startScrapeWith(run, nil) {
		http.Error(w, "A scrape is already in progress", http.StatusConflict)
		return
	}

	// Respond to indicate the process has started
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "Asset fetch and store initiated")
}

// fetchAndStoreAssets runs one full crawl end to end, in two published steps.
//
// First the assets phase: fetch, gate on coverage, index, publish. That
// publish carries the previous dataset's games over unchanged, so the site
// never loses its games while a crawl is in flight. Only then does the games
// phase run - a bounded sample, aimed at the popular end - and publish a second
// time with fresh games. The games catalog is about twenty times the asset one
// and a full games phase takes about 42 minutes at two requests a second (its
// page budget divided by the rate), so publishing the assets
// first keeps the assets as fresh as they ever were (ADR 0010).
//
// It returns nil once the assets are published, whatever the games phase did:
// a games failure is logged and recorded, never returned, because the assets
// are live and fresh and retrying the whole crawl would only hammer itch.io
// for a games sample the next scheduled crawl will take anyway. Every failure
// before that publish - a fetch failure, a coverage-floor trip, an indexing
// error, a publish failure - returns a non-nil error so the caller
// (scheduleCrawls) can back off instead of retrying immediately.
//
// The assets stages are a fixed sequence, each depending on the previous
// one's output, and none of them reorderable: the assets phase must finish
// before there is a coverage figure to gate on; the gate must pass before an
// index is built from a possibly-stalled crawl; publishCrawl must finish -
// index published, then assets.json written - before recordCrawlCompletion's
// bookkeeping describes a dataset that is actually live.
func fetchAndStoreAssets() error {
	// Checked before anything else, including cfg or the crawl itself: an
	// unwritable data directory (the classic cause is a bind-mounted
	// DATA_PATH never chown'd to the nonroot uid both images run as - see
	// docker-compose.yml's volumes: comments) previously surfaced only after
	// ~17 minutes of tag discovery and then a full ~6-hour crawl, at
	// storage.BuildIndex's own bleve.New call. This probe costs milliseconds and
	// fails the same way scheduleCrawls' normal backoff already handles, so
	// the operator sees the real cause immediately instead of last.
	if err := storage.EnsureWritable(); err != nil {
		logging.Error("Refusing to start a crawl: %v", err)
		return fmt.Errorf("storage.EnsureWritable: %w", err)
	}

	cfg := loadCrawlConfig()

	// activeCrawler is set inside each phase, as soon as its crawler exists,
	// so a shutdown signal arriving mid-crawl can still find it and force a
	// checkpoint - see activeCrawler's own doc comment. Cleared here,
	// unconditionally, once fetchAndStoreAssets is about to return. Storing nil
	// over an unset pointer (a fetch failure before the crawler was ever
	// constructed) is a harmless no-op.
	defer activeCrawler.Store(nil)

	result, err := crawlAssetsPhase(cfg)
	if err != nil {
		return err
	}
	c := result.crawler

	// A run that stalled must not replace a good index with a worse one.
	if err := checkCoverageFloor(result.coverage, cfg.coverageFloor); err != nil {
		logging.Error("Coverage %.1f%% is below COVERAGE_FLOOR %.1f%%; refusing to publish. The previous index is left in place.",
			result.coverage*100, cfg.coverageFloor*100)
		return err
	}

	// Read before this run's index is built, not just before PutAssets
	// overwrites assets.json: stampFirstSeen (inside publishCrawl) has to see
	// it before NewIndexedAsset converts this run's assets, or the index
	// just about to be published would carry no FirstSeen at all and /new
	// would stay empty for one full cycle after every genuine arrival.
	// Read as a stream that keeps the assets' ids and first-seen dates and
	// nothing of the games (ADR 0015).
	snapshot, err := readPreviousSnapshot()
	unreadable := err != nil
	if unreadable {
		// First ever publish, or an index from before this file existed.
		// Diffing against nothing makes every asset "new", which is the
		// honest answer for a dataset that never had a predecessor.
		snapshot = previousSnapshot{}
	}
	previousAssets := snapshot.assets

	// Coverage is measured against a count, which can be wrong. This is measured
	// against what the site is serving now.
	if err := checkNotShrunk(len(result.assets), len(previousAssets), cfg.coverageFloor); err != nil {
		logging.Error("Refusing to publish: %v. The previous index and assets.json stay live. If the catalog really shrank, set COVERAGE_FLOOR lower (0 turns the check off) for one crawl.", err)
		return err
	}

	// Carried over only while games are on. GAMES_MAX_PAGES=0 means the
	// publish holds no games, so turning them off takes effect at the next
	// assets publish rather than leaving a stale sample behind forever.
	var carried gamesFeed = func(func(*models.Asset) error) error { return nil }
	if gamesEnabled(cfg) && !unreadable {
		// An item can move between catalogs, so a carried game can share its id
		// with an asset this crawl just found; the asset wins (publishCrawlFrom).
		carried = publishedGamesFeed()
	}

	carriedGames, err := publishCrawlFrom(result.assets, previousAssets, carried, false)
	if err != nil {
		return err
	}

	recordCrawlCompletion(cfg, result, previousAssets, carriedGames, c)

	// The assets crawl is over and its checkpoint deleted; the games phase
	// installs its own crawler. Cleared now so a signal landing between the two
	// does not checkpoint a finished crawl.
	activeCrawler.Store(nil)
	result = crawlResult{}
	previousAssets, snapshot = nil, previousSnapshot{}

	runGamesStage(cfg, false)
	requestGameTags(cfg)
	return nil
}

// resumeGamesPhase is the games-only run scheduleCrawls starts when a restart
// interrupted the games phase: the assets are already published, so nothing
// before the games phase runs again. Like the games stage of a full crawl, it
// never returns a games failure.
func resumeGamesPhase() error {
	if err := storage.EnsureWritable(); err != nil {
		logging.Error("Refusing to resume the games phase: %v", err)
		return fmt.Errorf("storage.EnsureWritable: %w", err)
	}
	defer activeCrawler.Store(nil)
	noteGamesStartupAttempt()
	cfg := loadCrawlConfig()
	runGamesStage(cfg, true)
	requestGameTags(cfg)
	return nil
}

// withoutFirstSeen is games with FirstSeen and InvRecency cleared. Games enter
// and leave a bounded sample, so "first seen" would only measure
// when the sample happened to reach one, and /new and the feed would fill with
// arrivals that are nothing of the kind. Likewise a game's page in itch.io's
// newest view is not comparable with an asset's, so a recency rank on a game
// would interleave the two catalogs under "Recently added". Clearing both on
// every carried game also repairs a dataset an earlier build stamped. The input
// is modified in place and returned.
func withoutFirstSeen(games []models.Asset) []models.Asset {
	for i := range games {
		games[i].FirstSeen = time.Time{}
		games[i].InvRecency = 0
	}
	return games
}

// gamesEnabled reports whether the games phase is on. GAMES_MAX_PAGES=0 is
// the off switch.
func gamesEnabled(cfg crawlConfig) bool { return cfg.gamesMaxPages > 0 }

// gamesPageBudget is how many pages the games phase may fetch: GAMES_MAX_PAGES,
// lowered to SCRAPE_MAX_PAGES when that smoke-test cap is set and smaller.
// Zero means the phase is off.
func gamesPageBudget(cfg crawlConfig) int64 {
	budget := cfg.gamesMaxPages
	if budget > 0 && cfg.maxPages > 0 && cfg.maxPages < budget {
		budget = cfg.maxPages
	}
	return budget
}

// keepPreviousGames reports whether a games phase that collected fresh games
// is too thin to replace the previous dataset's games: none at all, or fewer
// than half as many as the previous dataset held - or, when the budget could
// never have reached that many, half of what it can reach. Without that second
// bound a deliberately lowered GAMES_MAX_PAGES would read as a failure forever
// and the old, larger sample would never be replaced. A games phase cut short by
// 429s or empty pages looks exactly like the thin case, and publishing it would
// cost the site most of its games for a failure that is not the games' fault.
//
// reach is the most games the phase's budget can collect, or zero when unknown.
func keepPreviousGames(previous, fresh int, reach int64) bool {
	expected := int64(previous)
	if reach > 0 && reach < expected {
		expected = reach
	}
	return fresh == 0 || int64(fresh)*2 < expected
}

// gamesResult is what the games phase produces.
type gamesResult struct {
	games      []models.Asset
	totalGames int64
	pages      int64

	// reach is the most games the page budget could have collected: the budget
	// times the page size. Zero when unknown.
	reach int64
}

// runGamesStage runs the games phase and publishes what it found, and is the
// only place a games failure is swallowed. Whatever happens here, the dataset
// already live - fresh assets plus the previous games - stays live: a panic
// is recovered, an error is logged, and a thin result keeps the previous
// games. The outcome is written to the crawl's history record.
func runGamesStage(cfg crawlConfig, resume bool) {
	if !gamesEnabled(cfg) {
		recordGamesStatus(models.GamesStatusOff, 0, 0, 0, false)
		return
	}

	status := models.GamesStatusFailed
	defer func() {
		if r := recover(); r != nil {
			logging.Error("Games phase panicked, the published dataset is left as it was: %v", r)
			status = models.GamesStatusFailed
		}
		if status == models.GamesStatusFailed {
			recordGamesStatus(status, 0, 0, 0, false)
			// A failed phase must not leave its checkpoint to be resumed: a
			// failure that repeats would then rerun every restart.
			if err := storage.DeleteCheckpoint(); err != nil {
				logging.Warning("Failed to delete the games checkpoint: %v", err)
			}
		}
	}()

	result, err := crawlGamesPhase(cfg, resume)
	if err != nil {
		logging.Error("Games phase failed, the published assets and previous games stay live: %v", err)
		return
	}
	outcome, err := publishGames(result)
	if err != nil {
		logging.Error("Publishing the games failed: %v", err)
		return
	}
	status = outcome
}

// publishGames merges the games phase's result into the live dataset and
// publishes it again, index first and assets.json last, like publishCrawl. The
// asset side is read back from the published assets.json rather than held in
// memory across the games phase: that keeps the two phases' peak memory apart,
// and it is the only source a games-only resume has.
func publishGames(result gamesResult) (status string, err error) {
	// Held from before the published list is read until the last write, so a
	// rebuild or a game details publish from another process cannot interleave.
	unlock, err := storage.LockPublish("games publish", 0)
	if err != nil {
		logging.Error("The games publish could not take the publish lock, the published dataset is as it was: %v", err)
		return models.GamesStatusFailed, fmt.Errorf("storage.LockPublish: %w", err)
	}
	defer unlock()
	// The list is built in a spool file: the published assets first, then the
	// sampled games, then the scanned ones, each read one at a time (ADR 0015).
	run, err := storage.NewSpoolRun()
	if err != nil {
		return models.GamesStatusFailed, err
	}
	defer run.Close()
	if err := checkSpoolSpace("the games publish", !scannedGamesRemoved()); err != nil {
		return models.GamesStatusFailed, err
	}
	list, err := newListWriter(run, "list.assets")
	if err != nil {
		return models.GamesStatusFailed, err
	}
	defer list.abort()
	sum, err := copyPublishedAssets(list, nil)
	if err != nil {
		return models.GamesStatusFailed, fmt.Errorf("storage.GetAssets: %w", err)
	}

	games := withoutTaken(result.games, sum.assetIDs)

	// The thinness check compares ranked games only: the games the full catalog
	// scan added (ADR 0017) are not the games phase's to replace, and counting them
	// would make every sample look thin.
	if keepPreviousGames(sum.nRanked, len(games), result.reach) {
		logging.Warning("Games phase collected %d games against %d previously published (its budget reaches %d); keeping the previous games",
			len(games), sum.nRanked, result.reach)
		recordGamesStatus(models.GamesStatusKept, int64(sum.nRanked+sum.nScanned), result.totalGames, result.pages, true)
		deleteCheckpointQuietly()
		return models.GamesStatusKept, nil
	}

	// The scanned games go after the sampled ones. With no catalog file and none
	// published before, this adds nothing, and the publish is what it was before
	// the scan existed. Otherwise a catalog that is missing, damaged or far
	// smaller than what is published keeps the scanned games already there.
	taken := make(map[string]struct{}, len(sum.assetIDs)+len(games))
	for id := range sum.assetIDs {
		taken[id] = struct{}{}
	}
	for i := range games {
		taken[games[i].GameId] = struct{}{}
	}
	scanned, err := scannedGamesForPublish(run, taken, sum.nScanned, len(games), false)
	if err != nil {
		return models.GamesStatusFailed, err
	}
	defer scanned.close()

	nAssets, nGames := sum.nAssets, len(games)
	withoutFirstSeen(games)
	for i := range games {
		if err := list.add(&games[i]); err != nil {
			return models.GamesStatusFailed, err
		}
	}
	if err := scanned.run(list.add); err != nil {
		return models.GamesStatusFailed, err
	}
	nScanned := scanned.n
	if nScanned > 0 {
		logging.Info("The publish adds %d scanned games after the %d ranked ones", nScanned, nGames)
	}
	if _, err := carryCategories(list, taken, scanned.ids); err != nil {
		return models.GamesStatusFailed, err
	}
	built, err := list.finish()
	if err != nil {
		return models.GamesStatusFailed, err
	}
	defer built.Close()
	if err := checkBuildSpace(built, "the games publish"); err != nil {
		return models.GamesStatusFailed, err
	}
	rates := storedRates()

	logging.Info("Creating index with %d fresh games and %d scanned games...", nGames, nScanned)
	if beforeBuildIndex != nil {
		if err := beforeBuildIndex(); err != nil {
			return models.GamesStatusFailed, err
		}
	}
	if _, err := buildIndex(built, rates); err != nil {
		return models.GamesStatusFailed, fmt.Errorf("storage.BuildIndex: %w", err)
	}
	if err := checkAssetsSpace(built, "the games publish"); err != nil {
		return models.GamesStatusFailed, err
	}
	logging.Info("Publishing index to %s", storage.IndexPath())
	markIndexStaleBeforePublish("games publish")
	if err := publishIndex(); err != nil {
		clearIndexStaleMarker()
		return models.GamesStatusFailed, fmt.Errorf("storage.PublishIndex: %w", err)
	}
	if err := putAssets(built); err != nil {
		// The index now holds the fresh games and assets.json the previous ones.
		return models.GamesStatusFailed, restoreIndexAgreement(fmt.Errorf("storage.PutAssets: %w", err))
	}
	clearIndexStaleMarker()
	logging.Info("Published %d assets and %d games (%d scanned)", nAssets, nGames+nScanned, nScanned)
	purgeAfterPublish("games publish")

	recordGamesStatus(models.GamesStatusFresh, int64(nGames+nScanned), result.totalGames, result.pages, true)
	deleteCheckpointQuietly()
	return models.GamesStatusFresh, nil
}

// putAssets is storage.PutAssetsFrom, a variable so a test can make the games
// publish's last write fail.
var putAssets = storage.PutAssetsFrom

// rebuildIndex is rebuildIndexFromPublishedData, a variable so a test can make
// the repair fail.
//
// It is the rebuild without the publish lock, because its one caller,
// restoreIndexAgreement, already holds it from publishGames.
var rebuildIndex = func() error { return rebuildPublished(false) }

// restoreIndexAgreement is what publishGames does when its index is published
// and assets.json then fails to write: the index describes the fresh games and
// assets.json still describes the previous ones, and the webserver, which
// answers from the index and resolves every hit against assets.json, would
// serve results it cannot find. assets.json is what the site keeps serving, so
// the index is rebuilt from it. If that fails as well, a marker makes the next
// start repair it (see selfHealIndexFormat). cause is the write's error, which
// is returned, wrapped with what became of the repair.
func restoreIndexAgreement(cause error) error {
	logging.Error("Publishing the games wrote the new index but not assets.json (%v); rebuilding the index from the assets.json that is still published", cause)
	rebuildErr := rebuildIndex()
	if rebuildErr == nil {
		logging.Warning("The index was rebuilt from the published assets.json and agrees with it again; the previous games are still live")
		clearIndexStaleMarker()
		return fmt.Errorf("%w (index restored from the published data)", cause)
	}
	logging.Error("Rebuilding the index failed (%v): the index and assets.json disagree until the next start rebuilds the index", rebuildErr)
	if markErr := storage.MarkIndexStale(cause.Error()); markErr != nil {
		logging.Error("Could not leave the %s marker either (%v): nothing will repair the index except the next crawl", storage.IndexStaleFileName, markErr)
	}
	return fmt.Errorf("%w (index and assets.json disagree: rebuild failed: %v)", cause, rebuildErr)
}

func deleteCheckpointQuietly() {
	if err := storage.DeleteCheckpoint(); err != nil {
		logging.Warning("Failed to delete crawl checkpoint: %v", err)
	}
}

// storedRates is the rate snapshot the published index was priced with, or the
// built-in one when none is stored. The games publish reuses it rather than
// fetching a new one: the dataset it republishes was priced by the assets
// publish minutes earlier, and one dataset describes one day's prices.
func storedRates() money.Rates {
	rates, err := storage.GetRates()
	if err != nil {
		logging.Info("No stored exchange rates (%v); using the built-in snapshot from %s", err, money.Fallback().Date)
		return money.Fallback()
	}
	return rates
}

// recordGamesStatus writes the games phase's outcome into the published stats
// and the crawl's history record, best-effort like recordCrawlCompletion's
// writes. games and total are only meaningful when haveCounts is true; on a
// failure the previous games stay live and their counts stay in the record.
func recordGamesStatus(status string, games, total, pages int64, haveCounts bool) {
	if haveCounts {
		stats, err := storage.GetStats()
		if err != nil {
			stats = models.Stats{}
		}
		stats.GamesIndexed = games
		if total > 0 {
			stats.GamesCatalog = total
		}
		if err := storage.PutStats(stats); err != nil {
			logging.Error("Failed to store crawl stats, games will not be counted: %v", err)
		}
	}
	if err := storage.UpdateLatestCrawlHistory(func(r *models.CrawlRecord) {
		r.GamesStatus = status
		if haveCounts {
			r.GamesIndexed = games
			if total > 0 {
				r.GamesCatalog = total
			}
			r.GamesPages = pages
		}
	}); err != nil {
		logging.Warning("Failed to record the games phase in the crawl history: %v", err)
	}
}

// crawlResult is what the assets phase produces: the deduplicated assets a
// crawl gathered, how much of the asset catalog they cover, and the
// bookkeeping (crawler included) later stages need to gate on, index, and
// record.
type crawlResult struct {
	assets         []models.Asset
	coverage       float64
	totalAssets    int64
	tagsDiscovered int64
	slicesPlanned  int64
	crawler        *crawler
}

// crawlAssetsPhase and crawlGamesPhase are the two network phases, variables
// so a test can drive the publish sequence around them without itch.io.
var (
	crawlAssetsPhase = runAssetsPhase
	crawlGamesPhase  = runGamesPhase
)

// runAssetsPhase runs one asset-catalog crawl: it sizes the catalog, discovers
// (or reuses) the tag universe, plans the slices needed to cover it, walks
// every slice, and attaches the tags and recency ranks gathered along the way.
// It is the first stage of fetchAndStoreAssets because every later stage - the
// coverage gate, the index build, the publish - depends on the asset list and
// coverage figure only a completed crawl can produce; nothing downstream can
// run first.
//
// Asset coverage gates the publish. The games catalog never does: it has its
// own phase, which runs after this one has published (see runGamesPhase).
func runAssetsPhase(cfg crawlConfig) (crawlResult, error) {
	claimed, err := fetcher.GetCatalogCount(fetcher.CatalogAssets)
	if err != nil {
		logging.Error("Failed to get asset count: %v", err)
		return crawlResult{}, fmt.Errorf("fetcher.GetCatalogCount(assets): %w", err)
	}
	// The count page is one number off one page, and a wrong one (a changed page,
	// a cache, a fault) would end the crawl at 95% of it. Measured against what
	// the last publish held instead when it claims far less than that.
	previousCatalog, previousIndexed := previousAssetFigures()
	totalAssets, adjusted := crawlTotal(claimed, previousCatalog, previousIndexed, cfg.coverageFloor)
	if adjusted {
		logging.Warning("The asset count page claims %d, far below the previous publish (catalog %d, %d indexed); crawling against %d instead. If the catalog really shrank, lower COVERAGE_FLOOR to accept the smaller dataset.",
			claimed, previousCatalog, previousIndexed, totalAssets)
	}

	// The root view's first page also tells us how many items a page holds,
	// which sets the ceiling on what any single view can reach.
	root := fetcher.Slice{Catalog: fetcher.CatalogAssets}
	firstPage, outcome := fetcher.FetchAssetPage(root, 1)
	if outcome != fetcher.FetchOK {
		logging.Error("Failed to fetch first page, terminating.")
		return crawlResult{}, fmt.Errorf("fetching first page: outcome %v", outcome)
	}
	itemsPerPage := firstPage.NumItems
	if itemsPerPage <= 0 {
		logging.Error("First page reported %d items per page, terminating.", itemsPerPage)
		return crawlResult{}, fmt.Errorf("first page reported %d items per page", itemsPerPage)
	}

	assetTags, err := loadOrDiscoverTags(cfg, fetcher.CatalogAssets)
	if err != nil {
		logging.Error("Failed to obtain asset tag universe: %v", err)
		return crawlResult{}, fmt.Errorf("loadOrDiscoverTags(assets): %w", err)
	}

	slices := fetcher.PlanSlices(fetcher.CatalogAssets, assetTags, itemsPerPage)
	logging.Info("Planned %d asset slices (%d tags); %d assets to cover, %d reachable per slice",
		len(slices), len(assetTags), totalAssets, fetcher.MaxPagesPerView*itemsPerPage)

	c := newCrawler(cfg, fetcher.CatalogAssets, itemsPerPage, totalAssets, cfg.maxPages, len(slices))
	// Published for the shutdown handler in main to find, and cleared by
	// fetchAndStoreAssets on every exit path via defer - see activeCrawler's
	// own doc comment.
	activeCrawler.Store(c)
	c.resume(cfg.checkpointMaxAge)
	// Computed after resume, not at PlanSlices: on a resumed run doneSlices is
	// now populated, and pages already accounted for by the checkpoint must
	// not inflate the ETA the way they would inflate a plain slice count.
	c.plannedPages = plannedPages(slices, c.doneSlices, itemsPerPage)
	c.run(slices)
	c.attachTags()
	c.attachRecency()

	coverage := c.coverage()
	logging.Info("Successfully fetched %d assets (%.1f%% of %d) using %d pages across %d slices, 429s: %d",
		len(c.assets), coverage*100, totalAssets, c.pagesFetched.Load(), c.slicesDone.Load(), fetcher.Refusals())

	return crawlResult{
		assets:         c.assets,
		coverage:       coverage,
		totalAssets:    totalAssets,
		tagsDiscovered: int64(len(assetTags)),
		slicesPlanned:  int64(len(slices)),
		crawler:        c,
	}, nil
}

// previousAssetFigures is the asset catalog size and the number of assets the
// last publish recorded, from stats.json and, for data that predates it, the
// newest history record. Zero for what is unknown.
func previousAssetFigures() (catalog, indexed int64) {
	if st, err := storage.GetStats(); err == nil {
		catalog, indexed = st.Catalog, st.Indexed
	}
	if catalog == 0 && indexed == 0 {
		if history, err := storage.GetHistory(); err == nil && len(history) > 0 {
			last := history[len(history)-1]
			catalog, indexed = last.Catalog, last.Indexed
		}
	}
	return catalog, indexed
}

// crawlTotal is the catalog size the assets phase measures itself against: the
// count page's claim, unless that is below floor times the larger of the
// previous catalog and the previous indexed count, in which case the previous
// figure stands and adjusted is true. The same COVERAGE_FLOOR that gates the
// publish sets what "far below" means, and a floor of zero (a smoke test, or
// an operator accepting a shrink) trusts the claim as it always did.
func crawlTotal(claimed, previousCatalog, previousIndexed int64, floor float64) (total int64, adjusted bool) {
	reference := max(previousCatalog, previousIndexed)
	if floor > 0 && reference > 0 && float64(claimed) < floor*float64(reference) {
		return reference, true
	}
	return claimed, false
}

// checkNotShrunk refuses a full crawl that found far fewer assets than the last
// publish held: under floor times that count. A count page that lies low, a
// block that hid most of the catalog and a markup change all look like this, and
// each of them would replace a good dataset with a thin one. A floor of zero
// turns the check off, which is how an operator accepts a real shrink.
func checkNotShrunk(found, previous int, floor float64) error {
	if floor <= 0 || previous <= 0 || float64(found) >= floor*float64(previous) {
		return nil
	}
	return fmt.Errorf("crawl found %d assets, %.1f%% of the %d published, below COVERAGE_FLOOR %.1f%%",
		found, float64(found)/float64(previous)*100, previous, floor*100)
}

// gamesDeadlineFloor and gamesDeadlineFactor set the games phase's wall-clock
// limit: the time its page budget takes at the request rate, times the factor,
// and never less than the floor. Variables so a test can shorten them.
var (
	gamesDeadlineFloor  = 30 * time.Minute
	gamesDeadlineFactor = 3
)

// gamesDeadline is how long the games phase may run: three times the time its
// budget takes at rps requests a second, and at least 30 minutes. The page
// budget bounds how many requests the phase makes, not how long they take; a
// run of 429s turns a 40-minute phase into days of pauses and retries, all of it
// holding the crawl guard and so blocking the next assets crawl.
func gamesDeadline(budget int64, rps int) time.Duration {
	if rps < 1 {
		rps = 1
	}
	d := time.Duration(gamesDeadlineFactor) * time.Duration(budget) * time.Second / time.Duration(rps)
	if d < gamesDeadlineFloor {
		d = gamesDeadlineFloor
	}
	return d
}

// maxFailedBatches is how many batches in a row may have every page fail before
// a phase gives up: itch.io refusing or returning nothing is not something more
// requests cure. Five batches are forty pages.
const maxFailedBatches = 5

// discoveryShare is the fraction of the games page budget tag discovery may
// spend, as a divisor: a fifth. The tag directories list their tags
// alphabetically, so an allowance that runs out partway loses everything late
// in the alphabet, pixel-art and platformer included. itch.io lists about 820
// tags, and a fifth of the default budget (1,000 requests) covers them all.
const discoveryShare = 5

// runGamesPhase crawls a bounded sample of the games catalog, aimed at the
// popular end, and hands back what it found. It never publishes and never gates:
// publishGames decides what to do with the result.
//
// Bounded three ways. The page budget (GAMES_MAX_PAGES) counts every request
// the phase makes - the catalog count, the probe of the first page, tag
// discovery, and each page of the plan - because the catalog is about 1.9
// million games and an unbounded walk at the polite request rate would take
// days. The wall-clock deadline (gamesDeadline) bounds the time, including the
// retries and pauses inside the fetcher. And five batches in a row with every
// page failed end it. The budget is also what bounds the index: every game is a
// document. The phase is best-effort end to end, so a failure to size the
// catalog or to discover tags only narrows it, and only a root view that will
// not answer fails it. What was collected when a limit ends the phase is what
// it returns.
//
// resume picks up a games checkpoint left by an interrupted run; a full crawl
// passes false, so a stale games checkpoint is never mistaken for its own.
func runGamesPhase(cfg crawlConfig, resume bool) (gamesResult, error) {
	budget := gamesPageBudget(cfg)
	if budget <= 0 {
		return gamesResult{}, fmt.Errorf("games phase is off")
	}

	deadline := gamesDeadline(budget, fetcher.RequestsPerSecond())
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	logging.Info("Games phase: page budget %d, wall-clock limit %s", budget, deadline.Round(time.Minute))

	// Requests made before the walk, which count against the budget.
	var spent int64

	spent++
	totalGames, err := fetcher.GetCatalogCountCtx(ctx, fetcher.CatalogGames)
	if err != nil {
		// Sizing is for the stats line alone; a failure must not cost a crawl
		// that can still collect games.
		logging.Warning("Failed to get games count, it will be unreported: %v", err)
		totalGames = 0
	}

	root := fetcher.Slice{Catalog: fetcher.CatalogGames}
	spent++
	firstPage, outcome := fetcher.FetchAssetPageCtx(ctx, root, 1)
	if outcome != fetcher.FetchOK {
		return gamesResult{}, fmt.Errorf("fetching the first games page: outcome %v", outcome)
	}
	itemsPerPage := firstPage.NumItems
	if itemsPerPage <= 0 {
		return gamesResult{}, fmt.Errorf("first games page reported %d items per page", itemsPerPage)
	}

	var gameTags []models.Tag
	if allowance := int(budget / discoveryShare); allowance > 0 {
		var used int
		gameTags, used, err = loadTagsWithin(ctx, cfg, fetcher.CatalogGames, allowance)
		spent += int64(used)
		if err != nil {
			// Without a vocabulary the plan shrinks to the root view, which
			// still reaches the catalog's most popular games.
			logging.Warning("Failed to obtain the games tag universe, planning from the root view alone: %v", err)
			gameTags = nil
		}
	} else {
		logging.Info("Games budget %d leaves tag discovery no requests; planning from the root view alone", budget)
	}

	slices := fetcher.PlanGamesSlices(gameTags, itemsPerPage, budget-spent)
	logging.Info("Planned %d games views (%d tags); page budget %d with %d spent on setup, about %d games, %d games in the catalog",
		len(slices), len(gameTags), budget, spent, budget*itemsPerPage, totalGames)

	c := newCrawler(cfg, fetcher.CatalogGames, itemsPerPage, totalGames, budget, len(slices))
	c.ctx = ctx
	c.exactBudget = true
	c.pagesBase = spent
	activeCrawler.Store(c)
	if resume {
		c.resume(cfg.checkpointMaxAge)
	}
	c.plannedPages = plannedPages(slices, c.doneSlices, itemsPerPage)
	c.run(slices)
	c.attachTags()

	logging.Info("Successfully fetched %d games using %d pages across %d views, 429s: %d",
		len(c.assets), c.pagesSpent(), c.slicesDone.Load(), fetcher.Refusals())
	return gamesResult{games: c.assets, totalGames: c.totalGames, pages: c.pagesSpent(), reach: budget * itemsPerPage}, nil
}

// newCrawler builds the crawler for one phase. Its maps are presized from
// what the phase can actually collect, not from the catalog: the games
// catalog is ~1.9 million entries and a phase bounded to 5,000 pages holds at
// most 180,000 of them, so presizing three maps by the catalog would reserve
// roughly ten times the memory the phase can ever use.
func newCrawler(cfg crawlConfig, catalog fetcher.Catalog, itemsPerPage, total, pageBudget int64, slices int) *crawler {
	capacity := expectedEntries(total, pageBudget, itemsPerPage)
	c := &crawler{
		cfg:          cfg,
		catalog:      catalog,
		itemsPerPage: itemsPerPage,
		pageBudget:   pageBudget,
		seen:         make(map[string]struct{}, capacity),
		tagSets:      make(map[string]map[string]struct{}, capacity),
		collected:    make(map[string]int64, 2),
		recency:      make(map[string]int64),
		doneSlices:   make(map[string]struct{}, slices),
		runStart:     time.Now(),
		// Both phases stop on sustained failure: itch.io refusing or erroring on
		// every page is not something more requests cure, and the assets phase
		// without this issued hundreds of requests a second against a 403.
		maxFailedBatches: maxFailedBatches,
	}
	if catalog == fetcher.CatalogGames {
		c.totalGames = total
		// Games rank behind every asset root page. The asset root is crawled
		// at most MaxPagesPerView deep, so that depth is the offset.
		c.rankBase = fetcher.MaxPagesPerView
	} else {
		c.totalAssets = total
	}
	return c
}

// maxPresize bounds what newCrawler presizes its maps for. The count page is
// untrusted: a claim of ninety million would otherwise reserve gigabytes up
// front and kill the process before the first page. The maps grow past this on
// their own if the crawl really finds more; it is only the starting size.
const maxPresize = 1 << 18

// expectedEntries is how many entries a phase can collect: the catalog size,
// or - when a page budget bounds the phase - the most that budget can hold,
// whichever is smaller. Zero total (an unsized catalog) falls back to the
// budget's reach.
func expectedEntries(total, pageBudget, itemsPerPage int64) int64 {
	reach := min(total, maxPresize)
	if pageBudget > 0 && itemsPerPage > 0 {
		bounded := int64(maxPresize)
		if itemsPerPage <= maxPresize/pageBudget {
			bounded = pageBudget * itemsPerPage
		}
		if reach <= 0 || bounded < reach {
			reach = bounded
		}
	}
	if reach < 0 {
		return 0
	}
	return reach
}

// checkCoverageFloor reports whether coverage clears floor, and if not, the
// error fetchAndStoreAssets returns instead of publishing. It is pure -
// nothing about it depends on a network or a real crawl - so the boundary
// itself (below floor errors and leaves the previous index untouched; at or
// above floor proceeds) can be tested directly.
func checkCoverageFloor(coverage, floor float64) error {
	if coverage < floor {
		return fmt.Errorf("coverage %.1f%% below COVERAGE_FLOOR %.1f%%", coverage*100, floor*100)
	}
	return nil
}

// publishedIndexExists reports whether an index is already published, which
// tells a first-ever publish from one that lost its history.
func publishedIndexExists() bool {
	fi, err := os.Stat(storage.IndexPath())
	return err == nil && fi.IsDir()
}

// firstSeenHistoryLost reports whether this publish has no arrival history to
// carry forward even though a previous publish evidently happened: neither the
// map nor the previous assets.json yielded anything, but an index is published.
func firstSeenHistoryLost(known storage.FirstSeenMap, previous []models.Asset) bool {
	return known == nil && len(previous) == 0 && publishedIndexExists()
}

// publishIndex is storage.PublishIndex, a variable so a test can make the
// publish fail.
var publishIndex = storage.PublishIndex

// ratesSource is chooseRates, a variable so a test needs no network.
var ratesSource = chooseRates

// publishCrawl builds the search index from assets plus the games carried over
// from the previous dataset and publishes it, then writes assets.json - in that
// order, and only that order. The webserver decides a new dataset is ready by
// watching assets.json's timestamp, so publishing the index first guarantees
// that by the time a webserver notices a fresh asset list, the index it will
// open already matches it; reversed, a webserver could open a fresh asset list
// against a stale or missing index.
//
// previousAssets is read by the caller before this runs (see
// fetchAndStoreAssets), since stampFirstSeen must see the prior publish's
// FirstSeen values before NewIndexedAsset - inside storage.BuildIndex - converts
// this run's assets into index documents. Both it and assets hold assets
// only; carriedGames are the previous dataset's games, republished as they
// were so the site keeps them while the games phase runs.
func publishCrawl(assets, previousAssets, carriedGames []models.Asset) error {
	_, err := publishCrawlFrom(assets, previousAssets, sliceFeed(carriedGames), false)
	return err
}

// publishCrawlFrom is publishCrawl for carried games that are read one at a time
// from a feed, under the publish lock, and written to a spool file (ADR 0015). It
// returns how many games it carried over. readsCatalog says the feed reads
// scanned games from catalog.db (a light run's does), so the early check of the
// volume's room counts the catalog as a publish that reads it does.
func publishCrawlFrom(assets, previousAssets []models.Asset, carried gamesFeed, readsCatalog bool) (carriedN int, err error) {
	known, err := storage.GetFirstSeen()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			logging.Info("No firstseen.json yet; seeding it from the last published assets.json")
		} else {
			// Loud on purpose: the map is the only memory of arrival dates
			// that spans more than one crawl. The assets.json fallback below
			// keeps /new from restamping the catalog, but a miss in the last
			// crawl is no longer forgiven until the map is rebuilt.
			logging.Error("firstseen.json is unreadable (%v); falling back to the FirstSeen values in assets.json", err)
		}
		known = nil
	}
	if firstSeenHistoryLost(known, previousAssets) {
		// A published index means a previous publish happened, so an empty
		// history here is lost history, not a first run. Every asset about to
		// be stamped will look new on /new and in the feed.
		logging.Error("FirstSeen history is lost: a published index exists, but neither firstseen.json nor the previous assets.json could be read. Every asset will be stamped as new in this publish.")
	}
	firstSeen := stampFirstSeen(known, previousAssets, assets, time.Now().UTC())

	// Rates are refreshed here, at the end of a crawl, because that is the only
	// moment the index is rebuilt - and PriceUSD is baked into the documents,
	// so the snapshot the index was built with is the snapshot it must be
	// queried with. Fetching them on a separate schedule would leave the stored
	// dollar values and the published rates describing different days.
	logging.Info("Creating index...")
	rates := ratesSource()
	// From the first byte of the build to the last write: two builds at once
	// share the staging directory and the second publishes a damaged index.
	unlock, err := storage.LockPublish("crawl publish", 0)
	if err != nil {
		logging.Error("The crawl publish could not take the publish lock, the published dataset is as it was: %v", err)
		return 0, fmt.Errorf("storage.LockPublish: %w", err)
	}
	defer unlock()

	// The list is built in a spool file in the data directory: the crawl's
	// assets, then the games carried over from the published dataset, read now,
	// under the lock, one at a time (ADR 0015).
	run, err := storage.NewSpoolRun()
	if err != nil {
		return 0, err
	}
	defer run.Close()
	if err := checkSpoolSpace("the crawl publish", readsCatalog && !scannedGamesRemoved()); err != nil {
		logging.Error("Refusing to publish: %v", err)
		return 0, err
	}
	list, err := newListWriter(run, "list.assets")
	if err != nil {
		return 0, err
	}
	defer list.abort()
	assetIDs := make(map[string]struct{}, len(assets))
	for i := range assets {
		assetIDs[assets[i].GameId] = struct{}{}
		if err := list.add(&assets[i]); err != nil {
			return 0, err
		}
	}
	// A catalog-publish -remove-scanned that ran after the games were chosen has
	// dropped the scanned games, and this publish must not put them back (the
	// file is read now, under the lock).
	removed := scannedGamesRemoved()
	clashes, droppedScanned := 0, 0
	taken := make(map[string]struct{}, len(assetIDs))
	for id := range assetIDs {
		taken[id] = struct{}{}
	}
	err = carried(func(g *models.Asset) error {
		// Whatever the caller did, no id goes into the dataset twice: the asset wins.
		if _, clash := assetIDs[g.GameId]; clash {
			clashes++
			return nil
		}
		if removed && g.Unranked() {
			droppedScanned++
			return nil
		}
		// Games enter and leave a bounded sample: see withoutFirstSeen.
		g.FirstSeen, g.InvRecency = time.Time{}, 0
		carriedN++
		taken[g.GameId] = struct{}{}
		return list.add(g)
	})
	if err != nil {
		return 0, err
	}
	if _, err := carryCategories(list, taken, nil); err != nil {
		return 0, err
	}
	if clashes > 0 {
		logging.Warning("Dropping %d games whose id is also an asset's; the asset is kept", clashes)
	}
	if droppedScanned > 0 {
		logging.Warning("The scanned games were removed with catalog-publish -remove-scanned (%s): this crawl publish drops the %d it carried over", removedScannedPath(), droppedScanned)
	}
	built, err := list.finish()
	if err != nil {
		return 0, err
	}
	defer built.Close()
	if err := checkBuildSpace(built, "the crawl publish"); err != nil {
		logging.Error("Refusing to publish: %v", err)
		return 0, err
	}
	// storage.BuildIndexFrom is shared with rebuildIndexFromPublishedData (selfheal.go),
	// which needs the exact same document construction and batching for a
	// rebuild that never recrawls to still produce an indistinguishable index.
	if _, err := buildIndex(built, rates); err != nil {
		logging.Error("Failed to build index: %v", err)
		return 0, fmt.Errorf("storage.BuildIndex: %w", err)
	}
	if err := checkAssetsSpace(built, "the crawl publish"); err != nil {
		logging.Error("Refusing to publish: %v", err)
		return 0, err
	}

	logging.Info("Publishing index to %s", storage.IndexPath())
	markIndexStaleBeforePublish("assets publish")
	if err := publishIndex(); err != nil {
		clearIndexStaleMarker()
		logging.Error("Failed to publish index: %v", err)
		return 0, fmt.Errorf("storage.PublishIndex: %w", err)
	}
	logging.Info("Successfully published index")

	// Now that the index priced with these rates is live, and before assets.json
	// moves (which is what tells the webserver to reload), publish the rates.
	// The webserver then never pairs an index with another crawl's snapshot.
	if err := storage.PutRates(rates); err != nil {
		logging.Warning("Failed to store exchange rates: %v", err)
	}

	logging.Info("Storing assets")
	if err := storage.PutAssetsFrom(built); err != nil {
		logging.Error("Failed to put assets: %v", err)
		return 0, fmt.Errorf("storage.PutAssets: %w", err)
	}
	clearIndexStaleMarker()
	logging.Info("Successfully stored %d assets and %d carried-over games", len(assets), carriedN)
	purgeAfterPublish("crawl")

	// After the assets, so a map entry never claims a publish that did not
	// happen. If this write fails the next crawl reads the stamps back out of
	// assets.json, so it is logged but does not fail a publish that succeeded.
	if err := storage.PutFirstSeen(firstSeen); err != nil {
		logging.Error("Failed to store firstseen.json (arrival dates will be read from assets.json next time): %v", err)
	}

	return carriedN, nil
}

// recordCrawlCompletion writes the crawl's bookkeeping - coverage stats,
// history, and the now-stale checkpoint's removal - after publishCrawl has
// already made the new index and asset list live. It runs last, and every
// write in it is best-effort: a publish that already succeeded must not be
// reported as failed just because one of these follow-up writes was, so
// failures here are logged and swallowed rather than returned.
//
// Every figure counts assets only. The games phase has not run yet, so the
// games fields carry what the publish actually holds - the games carried over
// - and are amended when that phase finishes.
func recordCrawlCompletion(cfg crawlConfig, result crawlResult, previousAssets []models.Asset, carriedGames int, c *crawler) {
	assets := result.assets

	// The games catalog size is the previous publish's, read from its stats:
	// this phase never looked at the games catalog.
	var gamesCatalog int64
	if previous, err := storage.GetStats(); err == nil {
		gamesCatalog = previous.GamesCatalog
	}
	if carriedGames == 0 {
		gamesCatalog = 0
	}

	publishedAt := time.Now().UTC()
	lastCrawlPublished.Store(publishedAt.UnixNano())

	// Written only on a run that published, so the figure the site quotes
	// always describes the dataset actually being served. CrawledAt is the time
	// the assets were crawled, kept apart from assets.json's modification time.
	if err := storage.PutStats(models.Stats{
		Indexed:      int64(len(assets)),
		Catalog:      result.totalAssets,
		GamesIndexed: int64(carriedGames),
		GamesCatalog: gamesCatalog,
		CrawledAt:    publishedAt,
	}); err != nil {
		logging.Error("Failed to store crawl stats, coverage will not be shown: %v", err)
	}

	gamesStatus := models.GamesStatusPending
	if !gamesEnabled(cfg) {
		gamesStatus = models.GamesStatusOff
	}

	newCount, removedCount := diffAssetIDs(previousAssets, assets)
	var freeCount int64
	for _, a := range assets {
		if a.Free() {
			freeCount++
		}
	}
	if err := storage.PutHistory(models.CrawlRecord{
		When:            publishedAt,
		DurationSeconds: int64(publishedAt.Sub(c.runStart).Seconds()),
		Indexed:         int64(len(assets)),
		Catalog:         result.totalAssets,
		NewAssets:       newCount,
		RemovedAssets:   removedCount,
		FreeAssets:      freeCount,
		Pages:           c.pagesFetched.Load(),
		SlicesDone:      c.slicesDone.Load(),
		SlicesPlanned:   result.slicesPlanned,
		Refusals:        fetcher.Refusals(),
		Tags:            result.tagsDiscovered,
		Resumed:         c.resumed,
		GamesIndexed:    int64(carriedGames),
		GamesCatalog:    gamesCatalog,
		GamesStatus:     gamesStatus,
	}); err != nil {
		logging.Warning("Failed to record crawl history: %v", err)
	}

	// The crawl completed and published, so the checkpoint is now stale. Left
	// behind, the next run would resume a finished crawl and skip every slice.
	if err := storage.DeleteCheckpoint(); err != nil {
		logging.Warning("Failed to delete crawl checkpoint: %v", err)
	}
	// A full crawl replaces what a light run's checkpoint was built against.
	deleteLightCheckpoint()
}

// firstSeenForgetAfter is how many consecutive published crawls may miss an
// asset before its FirstSeen is forgotten. Crawls are partial by nature (rate
// limits, pages that fail once), so an asset absent from one crawl is usually
// still there; forgetting it at once made it "new" again, and /new and the
// feed listed old assets as fresh arrivals.
const firstSeenForgetAfter = 6

// stampFirstSeen carries FirstSeen forward id by id and marks genuine
// newcomers with publishedAt. It returns the map to persist.
//
// known is firstseen.json, which may be nil (first run, or a file that
// failed to parse). previous is the last publish's assets.json: its FirstSeen
// values fill in for any id the map lacks, which seeds the map on first run,
// covers a crash between the two writes, and is the fallback for a corrupt
// map. Only an id in neither is a newcomer, so a damaged map degrades to the
// old behavior rather than restamping the catalog.
//
// An id present in both keeps whatever FirstSeen it already had, including
// zero: old stock that predates this feature must never be relabeled as new
// just because this happens to be the run that looked. An id absent from the
// current crawl keeps its record with Missed incremented, and is pruned only
// once it has been absent for firstSeenForgetAfter crawls in a row.
//
// Games are outside all of this. They enter and leave a bounded sample, so "first seen" for a game would only record when the sample reached
// it. A game in current keeps a zero FirstSeen and gets no record, a game in
// previous is not carried into the map, and a map entry for a game id (written
// by an earlier build that stamped them) is dropped, so the map never grows
// with the games sample.
func stampFirstSeen(known storage.FirstSeenMap, previous, current []models.Asset, publishedAt time.Time) storage.FirstSeenMap {
	merged := make(storage.FirstSeenMap, len(known)+len(previous))
	gameIDs := make(map[string]struct{})
	for _, a := range previous {
		if a.KindOrAsset() == models.KindGames {
			gameIDs[a.GameId] = struct{}{}
			continue
		}
		merged[a.GameId] = storage.FirstSeenRecord{FirstSeen: a.FirstSeen}
	}
	for id, rec := range known {
		merged[id] = rec
	}
	for i := range current {
		if current[i].KindOrAsset() == models.KindGames {
			gameIDs[current[i].GameId] = struct{}{}
		}
	}
	for id := range gameIDs {
		delete(merged, id)
	}

	seen := make(map[string]struct{}, len(current))
	for i := range current {
		if current[i].KindOrAsset() == models.KindGames {
			current[i].FirstSeen = time.Time{}
			continue
		}
		id := current[i].GameId
		seen[id] = struct{}{}
		if rec, ok := merged[id]; ok {
			current[i].FirstSeen = rec.FirstSeen
			merged[id] = storage.FirstSeenRecord{FirstSeen: rec.FirstSeen}
			continue
		}
		current[i].FirstSeen = publishedAt
		merged[id] = storage.FirstSeenRecord{FirstSeen: publishedAt}
	}

	for id, rec := range merged {
		if _, ok := seen[id]; ok {
			continue
		}
		rec.Missed++
		if rec.Missed >= firstSeenForgetAfter {
			delete(merged, id)
			continue
		}
		merged[id] = rec
	}
	return merged
}

// diffAssetIDs compares two publishes by game id, since that is the only
// stable identity an asset carries across crawls - titles and descriptions
// can change without the asset itself being new or gone.
func diffAssetIDs(previous, current []models.Asset) (newCount, removedCount int64) {
	prevIDs := make(map[string]struct{}, len(previous))
	for _, a := range previous {
		prevIDs[a.GameId] = struct{}{}
	}
	curIDs := make(map[string]struct{}, len(current))
	for _, a := range current {
		curIDs[a.GameId] = struct{}{}
	}
	for id := range curIDs {
		if _, ok := prevIDs[id]; !ok {
			newCount++
		}
	}
	for id := range prevIDs {
		if _, ok := curIDs[id]; !ok {
			removedCount++
		}
	}
	return newCount, removedCount
}

// crawlConfig is the tuning for one crawl. Every field has a working default,
// so the dataservice runs with no configuration at all.
type crawlConfig struct {
	coverageTarget   float64       // stop once this fraction of the catalog is collected
	coverageFloor    float64       // below this, refuse to publish
	minYield         float64       // abandon a slice yielding fewer new assets than this, as a fraction of a page
	tagCacheMaxAge   time.Duration // rediscover the tag universe when the cache is older than this
	checkpointMaxAge time.Duration // ignore a crawl checkpoint older than this
	maxPages         int64         // total page budget across all slices; 0 means unlimited
	maxTags          int           // how many tags discovery may visit; 0 means the package default
	gamesMaxPages    int64         // page budget for the games phase; 0 turns the phase off
	gameTagsMaxPages int64         // page budget for the game details stage; 0 turns it off

	lightCrawl  bool // scheduled crawls are light runs (lightcrawl.go, ADR 0016)
	lightWeeks  int  // parts in the light rotation, 1 to MaxLightWeeks
	lightRemove bool // a light run removes the assets its page checks confirm; off, it only logs them
	dailyNew    bool // with lightCrawl, read the newest views daily and add a weekly check (dailynew.go, ADR 0018)
}

// DefaultGamesMaxPages is GAMES_MAX_PAGES when unset.
const DefaultGamesMaxPages = 5000

// DefaultLightWeeks is LIGHT_CRAWL_WEEKS when unset or invalid, and MaxLightWeeks
// the most it may be.
const (
	DefaultLightWeeks = 8
	MaxLightWeeks     = 52
)

func loadCrawlConfig() crawlConfig {
	cfg := crawlConfig{
		coverageTarget: config.EnvNonNegativeFloat("COVERAGE_TARGET", 0.95),
		// Below what a full crawl actually reaches (~89%), or the run that
		// proves the crawler works is the run that refuses to publish. Above
		// what a stalled or truncated one produces, so a bad run still cannot
		// replace a good index.
		coverageFloor:    config.EnvNonNegativeFloat("COVERAGE_FLOOR", 0.75),
		minYield:         config.EnvNonNegativeFloat("SLICE_MIN_YIELD", 0.05),
		tagCacheMaxAge:   config.EnvDuration("TAG_CACHE_MAX_AGE", 168*time.Hour),
		checkpointMaxAge: config.EnvDuration("CHECKPOINT_MAX_AGE", 24*time.Hour),
		maxTags:          int(config.EnvInt("MAX_TAGS", fetcher.DefaultMaxTags)),
		// 5,000 requests at 36 games a page reach at most 180,000 games, a
		// sample aimed at the popular end, and take about 42 minutes at the
		// default two requests a second (requests divided by the rate). The
		// views overlap, so the sample is smaller than that. The cap bounds
		// the index as well as the crawl: every game is a document, and the
		// asset-only index is already ~740 MB. Zero is a real setting - it
		// turns the games phase off - which is why this is not EnvInt.
		gamesMaxPages: config.EnvNonNegativeInt("GAMES_MAX_PAGES", DefaultGamesMaxPages),
		// Pages the game details stage may read per run (ADR 0012). It is a
		// separate budget on purpose: it never draws on the crawl's. Zero turns
		// it off.
		gameTagsMaxPages: config.EnvNonNegativeInt("GAME_TAGS_MAX_PAGES", DefaultGameTagsMaxPages),

		// Off by default: with LIGHT_CRAWL unset every code path is the full crawl's.
		lightCrawl:  config.EnvBool("LIGHT_CRAWL", false),
		lightRemove: config.EnvBool("LIGHT_CRAWL_REMOVE", false),
		lightWeeks:  int(config.EnvInt("LIGHT_CRAWL_WEEKS", DefaultLightWeeks)),
		dailyNew:    config.EnvBool("DAILY_NEW", true), // in effect only while LIGHT_CRAWL is on (dailyEnabled)
	}
	if cfg.lightWeeks > MaxLightWeeks {
		logging.Warning("Ignoring invalid LIGHT_CRAWL_WEEKS=%d (more than %d), using %d", cfg.lightWeeks, MaxLightWeeks, DefaultLightWeeks)
		cfg.lightWeeks = DefaultLightWeeks
	}

	// SCRAPE_MAX_PAGES caps how many pages each phase fetches, across every
	// slice of it - the assets phase, and separately the games phase, whose
	// own GAMES_MAX_PAGES it can only lower. A full crawl is thousands of pages and takes about six hours at
	// a polite request rate, which makes it a painful way to smoke-test the
	// rest of the pipeline (indexing, publishing, webserver pickup).
	// Setting this small exercises every one of those stages in a couple of
	// minutes. Leave it unset in production.
	if v := os.Getenv("SCRAPE_MAX_PAGES"); v != "" {
		if maxPages, err := strconv.ParseInt(v, 10, 64); err == nil && maxPages > 0 {
			logging.Warning("SCRAPE_MAX_PAGES=%d set: fetching at most %d pages in total. This produces a PARTIAL index and is intended for testing only.", maxPages, maxPages)
			cfg.maxPages = maxPages
			// A deliberately truncated run would otherwise trip the publish
			// floor and refuse to store anything, which defeats the purpose.
			cfg.coverageFloor = 0
			// Discovery costs one request per tag and ignores the page budget,
			// so without this a "couple of minutes" smoke test still spends
			// ~17 minutes walking the tag universe before fetching anything.
			if os.Getenv("MAX_TAGS") == "" {
				cfg.maxTags = 25
			}
		} else {
			logging.Warning("Ignoring invalid SCRAPE_MAX_PAGES=%q", v)
		}
	}
	return cfg
}

// discoverTags is fetcher.DiscoverTagsFull, a variable so a test needs no network.
var discoverTags = fetcher.DiscoverTagsFull

// thinDiscovery reports whether a discovery pass found too little to replace the
// vocabulary it was refreshing: nothing at all, or under half of what was known.
// With nothing known, nothing is too thin except an empty result.
func thinDiscovery(found, known int) bool {
	return found == 0 || found*2 < known
}

// loadOrDiscoverTags returns the tag universe for one catalog, preferring the
// cached copy. Discovery costs several hundred requests to itch.io and the tag
// set barely moves between runs, so it is only rebuilt when the cache is
// missing or stale for this catalog.
//
// One cache file holds both catalogs' vocabularies (models.Tag.Catalog says
// which is which). Entries without a catalog are read as assets - that is
// what every entry in a pre-games cache is - so the first games run discovers
// games, merges, and rewrites, and later runs find both halves ready.
//
// Freshness is judged per catalog, from each entry's own Updated stamp, not
// from the file's modification time: the file moves whenever either catalog is
// rewritten, so a games discovery would otherwise make a week-old asset
// vocabulary look minutes old and keep it past TAG_CACHE_MAX_AGE.
func loadOrDiscoverTags(cfg crawlConfig, catalog fetcher.Catalog) ([]models.Tag, error) {
	tags, _, err := loadTagsWithin(context.Background(), cfg, catalog, 0)
	return tags, err
}

// loadTagsWithin is loadOrDiscoverTags with discovery bounded: ctx ends it, and
// maxRequests, when positive, caps the requests it may make. It returns how many
// it made, which is zero when the cache served.
func loadTagsWithin(ctx context.Context, cfg crawlConfig, catalog fetcher.Catalog, maxRequests int) ([]models.Tag, int, error) {
	all, fileUpdated, err := storage.GetTags()
	var have []models.Tag
	switch {
	case err != nil:
		// Not fatal - discovery below rebuilds it. But say why, or a cache
		// that silently never loads is indistinguishable from a cold start
		// and quietly costs a few hundred requests on every single run.
		logging.Info("No usable tag cache (%v), discovering", err)
	default:
		for _, t := range all {
			if tagInCatalog(t, catalog) {
				have = append(have, t)
			}
		}
		if len(have) > 0 {
			age := time.Since(tagsMeasuredAt(have, fileUpdated))
			if age < cfg.tagCacheMaxAge {
				logging.Info("Using cached tag universe: %d %s tags, %s old", len(have), catalog.Path(), age.Round(time.Minute))
				return have, 0, nil
			}
		}
		logging.Info("Cached tag universe has no fresh %s tags, discovering", catalog.Path())
	}

	found, err := discoverTags(ctx, catalog, nil, cfg.maxTags, maxRequests)
	requests := found.Requests
	if err != nil {
		return nil, requests, err
	}
	tags := found.Tags
	if thinDiscovery(len(tags), len(have)) {
		// A pass that read nothing, or a small part of what was known, is a
		// failure of the pass (a refusal, a changed page, a spent allowance), not
		// news that the vocabulary shrank. Storing it would take pages away from
		// /tag/{slug} and the sitemap and shrink the plan of every crawl until the
		// next discovery. Nothing is stored, so the cache stays as old as it was
		// and the next load tries again; the crawl plans from what was known.
		logging.Warning("Tag discovery found %d %s tags against %d known; keeping the known ones and not storing the result", len(tags), catalog.Path(), len(have))
		if len(have) > 0 {
			return have, requests, nil
		}
		return tags, requests, nil
	}
	now := time.Now().UTC()
	for i := range tags {
		tags[i].Updated = now
	}
	// A tag whose own page could not be read keeps the entry it had: the failure
	// says nothing about the tag, and dropping it would 404 a tag page that
	// worked yesterday.
	if len(found.Failed) > 0 {
		failed := make(map[string]struct{}, len(found.Failed))
		for _, slug := range found.Failed {
			failed[slug] = struct{}{}
		}
		got := make(map[string]struct{}, len(tags))
		for _, t := range tags {
			got[t.Slug] = struct{}{}
		}
		kept := 0
		for _, t := range have {
			if _, bad := failed[t.Slug]; !bad {
				continue
			}
			if _, ok := got[t.Slug]; ok {
				continue
			}
			t.Updated = now
			tags = append(tags, t)
			kept++
		}
		if kept > 0 {
			logging.Info("Tag discovery: kept %d %s tags from the cache whose pages could not be read", kept, catalog.Path())
		}
	}
	// Merge into whatever the cache held for the other catalog, so one
	// discovery pass never discards the other vocabulary - and stamp that
	// vocabulary with the file time it was last written at if it carries no
	// stamp of its own, so rewriting the file does not make it look fresh.
	merged := append([]models.Tag(nil), tags...)
	for _, t := range all {
		if tagInCatalog(t, catalog) {
			continue
		}
		if t.Updated.IsZero() {
			t.Updated = fileUpdated
		}
		merged = append(merged, t)
	}
	if err := storage.PutTags(merged); err != nil {
		// A cache we failed to write is not a reason to abandon a crawl we
		// already paid for.
		logging.Warning("Failed to cache tag universe: %v", err)
	}
	return tags, requests, nil
}

// tagInCatalog reports whether a cached tag belongs to catalog. An entry with
// no Catalog is an asset tag, which is what the cache held before games.
func tagInCatalog(t models.Tag, catalog fetcher.Catalog) bool {
	if t.Catalog == "" {
		return catalog == fetcher.CatalogAssets
	}
	return t.Catalog == catalog.Kind()
}

// tagsMeasuredAt is when a catalog's cached tags were measured: the oldest
// entry's own stamp, with the cache file's time standing in for an entry that
// predates the stamp. The oldest, so a half-refreshed set reads as stale
// rather than fresh.
func tagsMeasuredAt(tags []models.Tag, fileUpdated time.Time) time.Time {
	var oldest time.Time
	for _, t := range tags {
		at := t.Updated
		if at.IsZero() {
			at = fileUpdated
		}
		if oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
	}
	return oldest
}

// crawler walks the planned slices, collecting assets and deduplicating them
// by GameId. Assets appear in several tag views each, so without the
// dedup set the same asset would be fetched and stored many times over.
//
// One crawler serves one phase: assets, then games (see newCrawler). The assets
// of c.assets are therefore all of one catalog, whatever the field is called.
type crawler struct {
	cfg          crawlConfig
	catalog      fetcher.Catalog
	itemsPerPage int64
	totalAssets  int64
	totalGames   int64

	// firstPageIDs holds the ids on page 1 of the view the last walk of
	// runNewestSlice read, whatever its slice: the mark of a tag's newest view. It
	// is guarded by mu.
	firstPageIDs []uint64

	// pageBudget is how many pages this phase may fetch; zero is unbounded.
	// Per phase: SCRAPE_MAX_PAGES bounds the assets phase and GAMES_MAX_PAGES
	// the games phase, so one cannot starve the other.
	pageBudget int64

	// pagesBase is pages already spent when the crawler starts walking: the
	// phase's setup requests, and the pages a resumed checkpoint says earlier
	// processes spent. They count against pageBudget but not against the pace of
	// the ETA, which measures this process's own fetching.
	pagesBase int64

	// exactBudget makes a batch stop at the budget rather than finish its eight
	// pages, so the phase never makes more requests than pageBudget. Set for the
	// games phase; the assets phase has always rounded up to a whole batch.
	exactBudget bool

	// ctx ends the phase at its wall-clock deadline: it is passed down to every
	// fetch, so a retry or a pause in the fetcher gives way to it too. Nil means
	// no deadline, which is the assets phase.
	ctx context.Context

	// maxFailedBatches ends the phase after that many consecutive batches in
	// which every page failed; zero means never. failedBatches is the current
	// run of them. Only the walk touches it, one batch at a time.
	maxFailedBatches int
	failedBatches    int

	// light marks the assets phase of a light crawl (lightcrawl.go): it
	// checkpoints to its own file, resumes whatever the catalog size, and judges
	// no view by its yield. lightPart and lightParts say which part of which
	// rotation it walks, and a checkpoint of another one is not resumed.
	light                 bool
	lightPart, lightParts int

	// lightStarted, lightAttempts and lightRemovals travel in the light
	// checkpoint (storage.Checkpoint.Started, Attempts and Removals).
	lightStarted  time.Time
	lightAttempts int
	lightRemovals *storage.LightRemovals

	// gameTagPages is how many pages the weekly newest views of the game tags have
	// read in this light run (dailynew.go). They are read by crawlers of their
	// own, so they count against their own budget and not the run's backstop.
	gameTagPages int64

	// rankBase is added to every popularity rank this crawler assigns. Zero for
	// assets; for games, the depth of the asset root view, so a game's rank
	// never ties with an asset's - the two root views rank within their own
	// catalogs, and only a fixed offset keeps them apart.
	rankBase int64

	mu     sync.Mutex
	seen   map[string]struct{}
	assets []models.Asset

	// collected counts unique entries per Kind. A phase only collects its own
	// catalog, but a page can carry an entry stamped with the other (the
	// dedup is across both), and the counts keep each figure honest.
	collected map[string]int64

	// tagSets accumulates, per GameId, the tags of every slice an asset was
	// seen in. Repeat sightings are what make this worth keeping: the dedup
	// below discards the asset itself on a second sighting, but the fact that
	// it also appeared under another tag is exactly the information itch.io's
	// listing JSON does not give us, and it costs nothing to retain.
	tagSets map[string]map[string]struct{}

	// recency is the page an asset appeared on in the root newest view, keyed
	// by GameId. Collected exactly like tagSets and for the same reason: the
	// crawl already fetches those pages as one of four orderings, and their
	// sequence was previously thrown away.
	//
	// Only the root newest view contributes. Within a tag's newest view a page
	// number means "newest of the 400 assets tagged fonts", which is not
	// comparable to any other slice's - the same trap InvPopularity avoids by
	// only trusting the root view.
	recency map[string]int64

	// maxRootRank is how deep the root view was crawled. Root page numbers are
	// a true global popularity rank; page numbers within any other slice are
	// not comparable to them, so slice-only assets are ranked after this.
	maxRootRank int64

	// doneSlices are slice labels already finished, whether in this run or in
	// the checkpointed run being resumed.
	doneSlices map[string]struct{}

	// resumed is true once resume actually restores a checkpoint, as opposed
	// to finding none, a stale one, or one for a different catalog size.
	// Recorded on CrawlRecord because it explains a low NewAssets/RemovedAssets
	// count that would otherwise look like the diff logic was broken.
	resumed bool

	lastCheckpoint time.Time

	// runStart is when this process instance began crawling - not when a
	// resumed checkpoint's original run began. It is the numerator's clock for
	// the ETA (see etaLabel) and the DurationSeconds recorded on CrawlRecord;
	// both describe what this run has actually spent, not work inherited from
	// an earlier process.
	runStart time.Time

	// plannedPages is the page budget this run expects to spend: the planned
	// slices' PagesToFetch, minus whatever a resumed checkpoint already marked
	// done. It only ever overestimates, because SLICE_MIN_YIELD abandons slices
	// before they reach it - and an overestimate that shrinks as the crawl
	// progresses is the safe direction for an ETA to be wrong in. For a phase
	// with a pageBudget the budget is the tighter ceiling; see expectedPages.
	plannedPages int64

	pagesFetched atomic.Int64
	slicesDone   atomic.Int64
}

// plannedPages sums PagesToFetch across the slices this run will actually
// crawl. Asset coverage is deliberately not the basis for an ETA anywhere in
// this file: coverage saturates near coverageTarget by design (see done), so
// an estimate built on it would stall well short of finishing. Pages are what
// the rate limiter actually paces, so they are what remaining time is
// measured against.
func plannedPages(slices []fetcher.Slice, done map[string]struct{}, itemsPerPage int64) int64 {
	var total int64
	for _, s := range slices {
		if !s.Valid() {
			continue
		}
		if _, ok := done[s.Label()]; ok {
			continue
		}
		total += s.PagesToFetch(itemsPerPage)
	}
	return total
}

// checkpointInterval is the minimum wall-clock gap between checkpoint writes.
// A checkpoint serializes every asset collected so far (~26 MB at full
// coverage), so writing one per slice would spend more time uploading than
// crawling; writing one per hour would make the feature pointless.
//
// At 3 minutes, a ~6 hour crawl wrote roughly 120 checkpoints: 3-4 GB of
// fsync'd full rewrites, each one taken with the crawler mutex held. 10
// minutes cuts that to ~36 checkpoints - about a third of the write volume -
// while only widening the worst case (everything since the last checkpoint,
// lost on a kill) from 3 minutes of re-crawling to 10.
const checkpointInterval = 10 * time.Minute

// catalogSizeClose reports whether the asset catalog is still about the size it
// had when a checkpoint was taken: within 2 percent. It gains about one asset a
// minute, so an exact match would drop almost every checkpoint after a restart,
// and a day's growth, the oldest a checkpoint is resumed by default, is under 1
// percent.
func catalogSizeClose(then, now int64) bool {
	diff := now - then
	if diff < 0 {
		diff = -diff
	}
	return then > 0 && diff*50 <= then
}

// resume restores a partially-complete crawl. It is best-effort: any problem
// means starting fresh, which costs time but is never wrong.
//
// Only a checkpoint of this crawler's own phase is restored. A games checkpoint
// is ignored by an assets run (a full crawl supersedes it) and the reverse. An
// assets checkpoint written before the phased crawl may hold games as well,
// from an older build that crawled both in one run; those entries and their
// slice labels are dropped, since the games phase collects games on its own.
func (c *crawler) resume(maxAge time.Duration) {
	cp, updated, err := storage.GetCheckpointFor(c.phase())
	if err != nil {
		logging.Info("No crawl checkpoint to resume (%v), starting fresh", err)
		return
	}
	age := time.Since(updated)
	if c.light {
		age = lightCheckpointAge(cp, updated)
	}
	if age > maxAge {
		logging.Info("Ignoring crawl checkpoint: %s old, older than %s", age.Round(time.Minute), maxAge)
		return
	}
	if cp.PhaseOrAssets() != c.phase() {
		logging.Info("Ignoring crawl checkpoint: it belongs to the %s phase, this is the %s phase", cp.PhaseOrAssets(), c.phase())
		return
	}
	if c.light && (cp.Part != c.lightPart || cp.Parts != c.lightParts) {
		logging.Info("Ignoring light checkpoint: it is for part %d of %d, this is part %d of %d", cp.Part+1, cp.Parts, c.lightPart+1, c.lightParts)
		return
	}
	// A light run does not compare the size at all: the catalog gains about an
	// asset a minute, the plan of a light run does not depend on the size, and
	// the run's only coverage figure is the count of ids its root and newest
	// views held (checkLightRun).
	if c.catalog != fetcher.CatalogGames && !c.light && !catalogSizeClose(cp.TotalAssets, c.totalAssets) {
		// The catalog moved a long way underneath the checkpoint. Coverage
		// arithmetic and the slice plan were both computed against the old
		// size, so resuming would silently mix two different crawls.
		//
		// Not checked for games: that catalog grows by thousands of entries
		// a day, and the phase is a bounded sample whose arithmetic does not
		// depend on it.
		logging.Info("Ignoring crawl checkpoint: catalog was %d assets, now %d", cp.TotalAssets, c.totalAssets)
		return
	}

	kind := c.catalog.Kind()
	for _, a := range cp.Assets {
		if a.GameId == "" || a.KindOrAsset() != kind {
			continue
		}
		if _, ok := c.seen[a.GameId]; ok {
			continue
		}
		c.seen[a.GameId] = struct{}{}
		c.collected[a.KindOrAsset()]++
		c.assets = append(c.assets, a)
		if len(a.Tags) > 0 {
			set := make(map[string]struct{}, len(a.Tags))
			for _, t := range a.Tags {
				set[t] = struct{}{}
			}
			c.tagSets[a.GameId] = set
		}
	}
	for _, label := range cp.DoneSlices {
		// Slice labels of the games catalog carry a "games/" prefix, which is
		// what keeps the two catalogs' done-sets apart in one checkpoint file.
		isGamesLabel := strings.HasPrefix(label, "games/")
		// A light run also keeps the weekly newest views of the game tags it
		// finished (dailynew.go) in its done set, under their "games/" labels.
		if isGamesLabel != (c.catalog == fetcher.CatalogGames) && !c.light {
			continue
		}
		c.doneSlices[label] = struct{}{}
	}
	c.maxRootRank = cp.MaxRootRank
	if c.totalGames == 0 {
		c.totalGames = cp.CatalogTotal
	}
	if c.catalog == fetcher.CatalogGames {
		// The budget is for the phase, not for each process that works on it:
		// without this every restart would crawl a whole budget again, up to
		// whatever the restarts add up to. A checkpoint from before the figure was
		// kept is estimated from what it holds - at least one page per page's
		// worth of entries, so an underestimate, never an overspend.
		pages := cp.PagesFetched
		if pages <= 0 && c.itemsPerPage > 0 {
			pages = (int64(len(c.assets)) + c.itemsPerPage - 1) / c.itemsPerPage
		}
		c.pagesBase += pages
	}
	if c.light {
		// The backstop on pages is for the run, not for each process of it.
		c.pagesBase += cp.PagesFetched
		if !cp.Started.IsZero() {
			c.lightStarted = cp.Started
		}
		c.lightAttempts = cp.Attempts
		c.lightRemovals = cp.Removals
		c.gameTagPages = cp.GameTagPages
	}
	// Restored rather than recomputed: the newest root view may well be among
	// the slices already marked done, in which case nothing will visit it again
	// and every rank it produced would otherwise be lost.
	for id, rank := range cp.Recency {
		c.recency[id] = rank
	}
	c.resumed = true

	logging.Info("Resuming %s crawl from checkpoint %s old: %d entries, %d slices already done",
		c.phase(), time.Since(updated).Round(time.Minute), len(c.assets), len(c.doneSlices))
}

// phase is the storage.Phase* value this crawler's checkpoints carry.
func (c *crawler) phase() string {
	if c.catalog == fetcher.CatalogGames {
		return storage.PhaseGames
	}
	if c.light {
		return storage.PhaseLight
	}
	return storage.PhaseAssets
}

// checkpoint persists progress so far, at most once per checkpointInterval.
// Failure is logged and ignored: losing a checkpoint costs a restart, whereas
// aborting the crawl over one loses the crawl.
func (c *crawler) checkpoint(force bool) {
	c.mu.Lock()
	if !force && time.Since(c.lastCheckpoint) < checkpointInterval {
		c.mu.Unlock()
		return
	}
	c.lastCheckpoint = time.Now()

	// Copy under the lock; the upload below must not hold it, since the crawl
	// keeps recording assets throughout.
	//
	// Tags are materialized into the copy rather than left to attachTags at the
	// end of the crawl: a checkpoint has to be self-contained, or resuming from
	// one would silently drop every tag learned before the interruption.
	assets := make([]models.Asset, len(c.assets))
	copy(assets, c.assets)
	for i := range assets {
		set := c.tagSets[assets[i].GameId]
		if len(set) == 0 {
			continue
		}
		tags := make([]string, 0, len(set))
		for t := range set {
			tags = append(tags, t)
		}
		sort.Strings(tags)
		assets[i].Tags = tags
	}

	// Copied rather than shared: the crawl keeps writing to c.recency while the
	// checkpoint is being serialized outside the lock, and marshaling a map
	// under concurrent write is a panic, not a race detector's opinion.
	recency := make(map[string]int64, len(c.recency))
	for id, rank := range c.recency {
		recency[id] = rank
	}

	cp := storage.Checkpoint{
		Phase:        c.phase(),
		CatalogTotal: c.totalGames,
		Assets:       assets,
		DoneSlices:   make([]string, 0, len(c.doneSlices)),
		MaxRootRank:  c.maxRootRank,
		TotalAssets:  c.totalAssets,
		Recency:      recency,
		PagesFetched: c.pagesSpent(),
	}
	if c.light {
		cp.Part, cp.Parts = c.lightPart, c.lightParts
		cp.Started, cp.Attempts, cp.Removals = c.lightStarted, c.lightAttempts, c.lightRemovals
		cp.GameTagPages = c.gameTagPages
	}
	for label := range c.doneSlices {
		cp.DoneSlices = append(cp.DoneSlices, label)
	}
	c.mu.Unlock()

	if err := storage.PutCheckpoint(cp); err != nil {
		logging.Warning("Failed to write crawl checkpoint: %v", err)
		return
	}
	logging.Debug("Checkpointed %d assets, %d slices done", len(cp.Assets), len(cp.DoneSlices))
}

// maxConcurrentRequests bounds how many fetches are in flight. Request pacing
// itself lives in internal/fetcher, which rate-limits every outbound request
// (including internal retries), so this only affects how many pages can be
// waiting on a response at once - it cannot make the crawl hit itch.io harder.
const maxConcurrentRequests = 8

func (c *crawler) coverage() float64 {
	if c.totalAssets <= 0 {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return float64(c.collected[models.KindAssets]) / float64(c.totalAssets)
}

// record adds a page's assets, returning how many were new. Assets already
// seen in an earlier slice keep the rank they were first given, but still
// contribute this slice's tags.
//
// Deduping is by GameId within one crawler, which collects one catalog, so an
// entry seen under several views is one entry. It says nothing across the two
// catalogs: an item can move from one to the other between crawls, so an id can
// be in the games carried over or sampled and in the assets collected. The
// publish steps drop the game in that case (see withoutAssetIDs).
func (c *crawler) record(assets []models.Asset, sliceTags []string, recencyPage int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	added := 0
	for _, a := range assets {
		if a.GameId == "" {
			continue
		}
		if _, ok := c.seen[a.GameId]; !ok {
			c.seen[a.GameId] = struct{}{}
			c.collected[a.KindOrAsset()]++
			c.assets = append(c.assets, a)
			added++
		}

		// Outside the new-asset branch for the same reason tags are: an asset
		// first collected from tag-fonts still learns its recency when the
		// newest view reaches it. Lowest page wins, so a re-crawl that sees it
		// earlier moves it forward rather than leaving the first sighting to
		// stand.
		if recencyPage > 0 {
			if prev, ok := c.recency[a.GameId]; !ok || recencyPage < prev {
				c.recency[a.GameId] = recencyPage
			}
		}

		// Deliberately outside the new-asset branch: an asset already collected
		// from tag-pixel-art still teaches us something when it turns up again
		// under tag-sprites.
		for _, t := range sliceTags {
			set := c.tagSets[a.GameId]
			if set == nil {
				set = make(map[string]struct{}, len(sliceTags))
				c.tagSets[a.GameId] = set
			}
			set[t] = struct{}{}
		}
	}
	return added
}

// attachTags materializes the accumulated tag sets onto the collected assets.
// Called once after the crawl: doing it per sighting would mean rewriting a
// slice header on every duplicate, which is most of what the crawl sees.
func (c *crawler) attachTags() {
	c.mu.Lock()
	defer c.mu.Unlock()

	tagged := 0
	for i := range c.assets {
		set := c.tagSets[c.assets[i].GameId]
		if len(set) == 0 {
			continue
		}
		tags := make([]string, 0, len(set))
		for t := range set {
			tags = append(tags, t)
		}
		sort.Strings(tags) // stable output, so reruns diff cleanly
		c.assets[i].Tags = tags
		tagged++
	}
	logging.Info("Attached tags to %d/%d assets", tagged, len(c.assets))
}

// attachRecency stamps the newest-view ranks onto the collected assets, for the
// same reason and at the same point as attachTags.
//
// The count it logs is worth watching. It cannot exceed what itch.io's 200-page
// ceiling exposes - about 7,200 assets - so a much smaller number means the
// newest root view was abandoned early or never scheduled, and the recency
// ordering is correspondingly partial.
func (c *crawler) attachRecency() {
	c.mu.Lock()
	defer c.mu.Unlock()

	ranked := 0
	for i := range c.assets {
		if rank, ok := c.recency[c.assets[i].GameId]; ok {
			c.assets[i].InvRecency = rank
			ranked++
		}
	}
	logging.Info("Attached recency ranks to %d/%d assets", ranked, len(c.assets))
}

func (c *crawler) run(slices []fetcher.Slice) {
	stopProgress := make(chan struct{})
	go c.logProgress(stopProgress, len(slices))
	defer close(stopProgress)

	// Only the assets phase has a coverage target to reach; see walk. A light run
	// has none either: it reads the views it planned, and checkLightRun judges
	// what they held.
	c.walk(slices, c.catalog != fetcher.CatalogGames && !c.light)
}

// budgetSpent reports whether this phase's page budget has been exhausted:
// SCRAPE_MAX_PAGES for the assets phase, the games budget for the games phase.
func (c *crawler) budgetSpent() bool {
	return c.pageBudget > 0 && c.pagesSpent() >= c.pageBudget
}

// pagesSpent is every page counted against the budget: the ones this process
// fetched, plus pagesBase.
func (c *crawler) pagesSpent() int64 {
	return c.pagesBase + c.pagesFetched.Load()
}

// context is the phase's context, or a background one when it has no deadline.
func (c *crawler) context() context.Context {
	if c.ctx == nil {
		return context.Background()
	}
	return c.ctx
}

// halted reports whether the phase has to stop for a reason other than its
// budget: the wall-clock deadline passed, or too many batches in a row failed
// outright. The collected games are kept either way.
func (c *crawler) halted() bool {
	if c.ctx != nil && c.ctx.Err() != nil {
		return true
	}
	return c.failedTooOften() || c.backstopReached()
}

// failedTooOften reports whether too many batches in a row failed on every page.
func (c *crawler) failedTooOften() bool {
	return c.maxFailedBatches > 0 && c.failedBatches >= c.maxFailedBatches
}

// backstopReached reports whether a light run has read lightPageBackstop pages.
// It is a halt, not a spent budget, so the view it cuts is not marked done and a
// resume reads it.
func (c *crawler) backstopReached() bool {
	return c.light && c.pagesSpent() >= lightPageBackstop
}

// haltReason says why halted is true, for the log.
func (c *crawler) haltReason() string {
	if c.ctx != nil && c.ctx.Err() != nil {
		return "the wall-clock limit passed"
	}
	if c.backstopReached() && !c.failedTooOften() {
		return fmt.Sprintf("the light run's backstop of %d pages was reached", lightPageBackstop)
	}
	return fmt.Sprintf("%d batches in a row failed on every page", c.failedBatches)
}

// expectedPages is the most pages this phase can still be expected to fetch in
// total: the planned slices' pages, capped by the page budget. Without the cap
// the games phase's plan - hundreds of slices of up to 200 pages each - would
// read as hundreds of hours of work for a phase that stops at 5,000 pages.
func (c *crawler) expectedPages() int64 {
	if c.pageBudget > 0 && c.pageBudget-c.pagesBase < c.plannedPages {
		return c.pageBudget - c.pagesBase
	}
	return c.plannedPages
}

// walk crawls one catalog's slices in order.
//
// respectTarget is true for the asset phase only. The games catalog is far
// larger than a run can page through at a polite request rate, so its phase
// has no coverage target to reach and stops on its page budget alone.
func (c *crawler) walk(slices []fetcher.Slice, respectTarget bool) {
	for _, s := range slices {
		if (respectTarget && c.coverage() >= c.cfg.coverageTarget) || c.budgetSpent() {
			logging.Info("Crawl budget spent; skipping %d remaining slices", len(slices)-int(c.slicesDone.Load())+1)
			return
		}
		if c.halted() {
			logging.Warning("Stopping the crawl: %s; skipping %d remaining slices, keeping what was collected", c.haltReason(), len(slices)-int(c.slicesDone.Load()))
			return
		}
		if !s.Valid() {
			// itch.io answers a malformed slice with 403, so this is a planner
			// bug rather than something to retry.
			logging.Error("Skipping invalid slice %q: violates the browse URL grammar", s.Label())
			continue
		}

		label := s.Label()
		c.mu.Lock()
		_, alreadyDone := c.doneSlices[label]
		c.mu.Unlock()
		if alreadyDone {
			c.slicesDone.Add(1)
			continue
		}

		if c.light && s.IsNewestTag() {
			c.runNewestSlice(s)
		} else {
			c.runSlice(s, respectTarget)
		}

		// A slice cut short by a halt is not done: a checkpoint that said so would
		// have the next run skip the rest of it. What it collected is saved at
		// once, because a halted crawl can end below the coverage floor, and the
		// next run then resumes from here instead of asking for it all again.
		if c.halted() {
			c.checkpoint(true)
			continue
		}
		c.mu.Lock()
		c.doneSlices[label] = struct{}{}
		c.mu.Unlock()
		c.slicesDone.Add(1)

		c.checkpoint(false)
	}
}

// runSlice pages through one view, stopping when the view is exhausted, when
// it stops yielding anything new, when the crawl as a whole has spent its
// page budget, or - for the asset catalog - when asset coverage reaches the
// target.
func (c *crawler) runSlice(s fetcher.Slice, respectTarget bool) {
	isRoot := s.IsRoot()
	maxPages := s.PagesToFetch(c.itemsPerPage)

	// Trailing window of per-page yields. A single page is too noisy to judge
	// a slice on: one dense page among barren ones would keep a spent slice
	// alive, and one sparse page would abandon a productive one.
	//
	// Sized in whole batches. It used to be 5, but fetchPages returns
	// maxConcurrentRequests (8) counts at a time, so the window was already
	// full when the first batch landed and every slice was judged on its first
	// 8 pages - the guard against judging a slice before it had a fair sample
	// never once fired. Measured consequence: 257 of 314 abandoned slices died
	// at exactly page 8.
	const yieldWindow = 2 * maxConcurrentRequests
	var recentYield []int
	threshold := c.cfg.minYield * float64(c.itemsPerPage)

	for start := int64(1); start <= maxPages; start += maxConcurrentRequests {
		if c.budgetSpent() || c.halted() || (respectTarget && c.coverage() >= c.cfg.coverageTarget) {
			return
		}

		end := start + maxConcurrentRequests - 1
		if end > maxPages {
			end = maxPages
		}
		if c.exactBudget && c.pageBudget > 0 {
			if left := c.pageBudget - c.pagesSpent(); end-start+1 > left {
				end = start + left - 1
			}
		}

		newAssets, exhausted, failed := c.fetchPages(s, start, end, isRoot)
		if failed == len(newAssets) {
			c.failedBatches++
		} else {
			c.failedBatches = 0
		}
		if isRoot {
			c.mu.Lock()
			if end > c.maxRootRank {
				c.maxRootRank = end
			}
			c.mu.Unlock()
		}

		recentYield = append(recentYield, newAssets...)
		if len(recentYield) > yieldWindow {
			recentYield = recentYield[len(recentYield)-yieldWindow:]
		}

		if exhausted {
			return
		}

		// The root view is never abandoned early: it is the only source of
		// global popularity rank, and truncating it would leave later slices
		// ranking against an incomplete baseline.
		if isRoot {
			continue
		}
		// Nor is a view that reaches assets nothing else reaches. Browse results
		// are popularity-ordered, so a low yield near the front means "the
		// popular end of this set is already collected", not "this set holds
		// nothing new" - the unique assets are precisely the deepest ones. See
		// Slice.PageInFull.
		if s.PageInFull {
			continue
		}
		// A light run reads at most the window a full crawl judges a view on (the
		// plan caps it), and has seen too little of the catalog to judge a yield.
		if c.light {
			continue
		}
		if sliceSpent(recentYield, yieldWindow, threshold) {
			logging.Debug("Abandoning slice %s at page %d: yield below threshold", s.Label(), end)
			return
		}
	}
}

// sliceSpent reports whether a slice has stopped paying for itself: its
// trailing window is full and averages fewer new assets per page than the
// threshold. An incomplete window is never spent - judging a slice before it
// has been given a fair sample abandons productive views on one sparse page.
func sliceSpent(recentYield []int, window int, threshold float64) bool {
	if len(recentYield) < window {
		return false
	}
	total := 0
	for _, y := range recentYield {
		total += y
	}
	return float64(total)/float64(len(recentYield)) < threshold
}

// fetchPages fetches pages [start, end] of a slice concurrently, returning the
// per-page counts of newly seen assets, whether the view ran out of pages, and
// how many pages failed outright: a failed fetch, or a page that would not
// parse. A page past the view's end or cut off by the phase's deadline is not a
// failure.
func (c *crawler) fetchPages(s fetcher.Slice, start, end int64, isRoot bool) ([]int, bool, int) {
	perPage, exhausted, failures, _ := c.fetchPagesIDs(s, start, end, isRoot, false)
	return perPage, exhausted, failures
}

// fetchPagesIDs is fetchPages that, when wantIDs is set, also returns the numeric
// ids of every listing the pages held, in no order, for a walk that stops by id.
// Each goroutine writes only its own page's slot and the caller reads them after
// the wait, so the slots need no lock.
func (c *crawler) fetchPagesIDs(s fetcher.Slice, start, end int64, isRoot, wantIDs bool) ([]int, bool, int, []uint64) {
	n := int(end - start + 1)
	perPage := make([]int, n)
	exhausted := make([]bool, n)
	failed := make([]bool, n)
	pageIDs := make([][]uint64, n)

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			pageNum := start + int64(i)

			assets, outcome, err := fetchBrowsePage(c.context(), s, pageNum, c.rankFor(s, pageNum))
			c.pagesFetched.Add(1)
			switch outcome {
			case fetcher.FetchExhausted:
				exhausted[i] = true
				return
			case fetcher.FetchFailed:
				failed[i] = true
				return
			case fetcher.FetchAborted:
				return
			}

			if err != nil {
				logging.Error("Failed to parse %s page %d: %v", s.Label(), pageNum, err)
				failed[i] = true
				return
			}
			// Stamp the catalog this page came from. ParseAssetPage cannot
			// know it - the cell markup is identical across catalogs - so
			// the slice is the only authority on which is which.
			for i := range assets {
				assets[i].Kind = s.Catalog.Kind()
			}
			if wantIDs {
				pageIDs[i] = numericIDs(assets)
			}
			// Zero for every other slice, which record reads as "this view
			// says nothing about recency".
			recencyPage := int64(0)
			if s.IsNewestRoot() {
				recencyPage = pageNum
			}
			perPage[i] = c.record(assets, s.Tags, recencyPage)
		}(i)
	}
	wg.Wait()

	failures := 0
	for _, f := range failed {
		if f {
			failures++
		}
	}
	var ids []uint64
	for _, p := range pageIDs {
		ids = append(ids, p...)
	}
	if start == 1 && wantIDs {
		c.mu.Lock()
		c.firstPageIDs = pageIDs[0]
		c.mu.Unlock()
	}
	for _, e := range exhausted {
		if e {
			return perPage, true, failures, ids
		}
	}
	return perPage, false, failures, ids
}

// fetchBrowsePage fetches one browse page and parses it, a variable so a test can
// drive the crawler without itch.io. err is a page that arrived and would not
// parse; outcome says how the fetch itself ended.
var fetchBrowsePage = func(ctx context.Context, s fetcher.Slice, pageNum, rank int64) ([]models.Asset, fetcher.FetchOutcome, error) {
	data, outcome := fetcher.FetchAssetPageCtx(ctx, s, pageNum)
	if outcome != fetcher.FetchOK {
		return nil, outcome, nil
	}
	assets, err := fetcher.ParseAssetPage(data, rank)
	return assets, outcome, err
}

// rankFor produces the InvPopularity to stamp on assets from a given page.
//
// In a catalog's root view the page number is a genuine popularity rank within
// that catalog. The games catalog ranks in its own space, so its numbers are
// pushed behind the asset root's depth (rankBase) rather than sharing the
// first pages with it. In any other slice the page number is only a rank
// within that slice - page 3 of tag-fonts and page 3 of tag-pixel-art mean
// entirely different things - so slice-only entries are pushed behind
// everything the roots ranked, preserving the ordering search relevance
// depends on.
func (c *crawler) rankFor(s fetcher.Slice, pageNum int64) int64 {
	if s.IsRoot() {
		return c.rankBase + pageNum
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rankBase + c.maxRootRank + pageNum
}

func (c *crawler) logProgress(stop <-chan struct{}, totalSlices int) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			c.mu.Lock()
			assetCount, gameCount := c.collected[models.KindAssets], c.collected[models.KindGames]
			c.mu.Unlock()

			// Refusals are included because they are otherwise invisible: a
			// crawl being refused half the time and one running clean produce
			// identical progress lines, differing only in how slowly the count
			// climbs.
			if c.catalog == fetcher.CatalogGames {
				logging.Info("games: %d (page budget %d), slices: %d/%d, pages: %d, 429s: %d, %s",
					gameCount, c.pageBudget,
					c.slicesDone.Load(), totalSlices,
					c.pagesSpent(), fetcher.Refusals(), c.etaLabel())
				continue
			}
			pct := 0.0
			if c.totalAssets > 0 {
				pct = float64(assetCount) / float64(c.totalAssets) * 100
			}
			logging.Info("assets: %d/%d (%.1f%%), slices: %d/%d, pages: %d, 429s: %d, %s",
				assetCount, c.totalAssets, pct,
				c.slicesDone.Load(), totalSlices,
				c.pagesFetched.Load(), fetcher.Refusals(), c.etaLabel())
		}
	}
}

// etaLabel is the fuzzy time-to-completion appended to the progress line.
//
// Pages, not the asset count above, are the basis: a page costs the same rate
// limiter delay whichever slice it comes from, so remaining time is remaining
// pages times observed pace. Observed pace already absorbs 429 pauses, since
// they show up as elapsed wall-clock time without a matching page fetched.
func (c *crawler) etaLabel() string {
	pagesFetched := c.pagesFetched.Load()
	if pagesFetched == 0 {
		return "estimating"
	}

	pace := time.Since(c.runStart) / time.Duration(pagesFetched)

	remaining := c.expectedPages() - pagesFetched
	if remaining < 0 {
		// expectedPages is a ceiling that only ever overestimates (slices
		// abandoned early via SLICE_MIN_YIELD never reach it) - never a reason
		// to report a negative time left.
		remaining = 0
	}

	return fuzzyETA(pace * time.Duration(remaining))
}
