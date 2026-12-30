package main

import (
	"context"
	"flag"
	"fmt"
	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// The game details stage reads each indexed game's own itch.io page once, for
// the full tag list the browse views never show, and keeps the answers in
// gametags.json (ADR 0012). It runs after the games phase has published, on its
// own, and can never delay or fail a publish: it holds no crawl guard while it
// reads, yields to any crawl that starts, and takes the guard only for the one
// index rebuild at its end.

// DefaultGameTagsMaxPages is GAME_TAGS_MAX_PAGES when unset: the pages one run
// of the stage may read. 30,000 takes 4.2 hours at the default two requests a
// second and 2.1 at four, a small part of the week between crawls, and reads
// the 92,000-game backlog in four runs. Zero turns the stage off.
const DefaultGameTagsMaxPages = 30000

const (
	// gameTagsRefreshAfter is how old a reading may get before it is read again,
	// oldest first, with whatever budget the unread and failed games leave. Tags
	// change slowly; 90 days is about 7,000 pages a week for the full set.
	gameTagsRefreshAfter = 90 * 24 * time.Hour

	// gameTagsMaxFails is how many failed attempts a game gets before it waits
	// for the refresh age like the rest.
	gameTagsMaxFails = 3

	// gameTagsFailedShare is the divisor of the budget that retries of failed
	// games may use: a tenth.
	gameTagsFailedShare = 10

	// gameTagsSustainedRefusals is how many pages in a row may be refused (429,
	// 403 or 503) or unavailable (another 5xx, an error, a timeout) before the
	// stage stops and keeps what it has read.
	gameTagsSustainedRefusals = 5

	// gameTagsSustainedNoPanel is how many pages in a row may answer 200 without
	// the info panel before the stage stops: a challenge page or changed markup
	// reads every page the same way, and more requests would only record more
	// failures.
	gameTagsSustainedNoPanel = 10

	// gameTagsFlushPages and gameTagsFlushEvery bound the work a stop or crash
	// can lose: the readings are written after this many pages or this long.
	gameTagsFlushPages = 200
	gameTagsFlushEvery = time.Minute

	// gameTagsSaveBackoff and gameTagsSaveBackoffMax bound the wait between
	// attempts to save after a save failed.
	gameTagsSaveBackoff    = 30 * time.Second
	gameTagsSaveBackoffMax = 10 * time.Minute
)

// gameTagsStartupGap is the least time since the last run finished before a
// scheduled check starts another, so a restart loop cannot spend a budget each
// time. A run that was cut short is not finished and resumes at once, up to
// gameTagsMaxResumes starts in a row. A variable so a test can shorten it.
var gameTagsStartupGap = 6 * time.Hour

// gameTagsDeadline is how long the stage may run: three times what its pages
// take at rps a second, and at least 30 minutes.
func gameTagsDeadline(pages int64, rps int) time.Duration {
	return gamesDeadline(pages, rps)
}

// gameRead is one page the stage means to read.
type gameRead struct {
	id, link string
	class    int // 0 never read, 1 retry, 2 refresh
}

// planGameReads is the pages to read, in order: games never read, most popular
// first; then failed ones, oldest attempt first, at most a tenth of the budget;
// then the oldest readings past the refresh age. budget caps the whole list;
// zero means no cap. Games whose link may not be requested are skipped.
func planGameReads(games []models.Asset, f models.GameTagFile, now time.Time, budget int64) []gameRead {
	plan, _ := planGameReadsFrom(func(fn func(g *models.Asset) error) error {
		for i := range games {
			if err := fn(&games[i]); err != nil {
				return err
			}
		}
		return nil
	}, f, now, budget)
	return plan
}

// planGameReadsFrom is planGameReads for listings that are read one at a time:
// only the games that may be read (the ranked ones with a valid link, a few tens
// of thousands) are kept, as an id, a link and two numbers each.
func planGameReadsFrom(each func(fn func(g *models.Asset) error) error, f models.GameTagFile, now time.Time, budget int64) ([]gameRead, error) {
	type cand struct {
		gameRead
		pop, at int64
	}
	var unread, retry, refresh []cand
	err := each(func(g *models.Asset) error {
		if g.KindOrAsset() != models.KindGames {
			return nil
		}
		if _, ok := fetcher.ValidGameLink(g.Link); !ok {
			return nil
		}
		// A game only the full catalog scan found already has its page read, and
		// the scanner handles its refreshes (ADR 0017).
		if g.Unranked() {
			return nil
		}
		r, seen := f.Games[g.GameId]
		c := cand{gameRead: gameRead{id: g.GameId, link: g.Link}, pop: g.InvPopularity, at: r.At}
		switch {
		case !seen:
			unread = append(unread, c)
		case r.Outcome == models.GameTagFailed && r.Fails < gameTagsMaxFails:
			c.class = 1
			retry = append(retry, c)
		case now.Sub(time.Unix(r.At, 0)) >= gameTagsRefreshAfter:
			c.class = 2
			refresh = append(refresh, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(unread, func(i, j int) bool {
		if unread[i].pop != unread[j].pop {
			return unread[i].pop < unread[j].pop
		}
		return unread[i].id < unread[j].id
	})
	byAge := func(s []cand) {
		sort.Slice(s, func(i, j int) bool {
			if s[i].at != s[j].at {
				return s[i].at < s[j].at
			}
			return s[i].id < s[j].id
		})
	}
	byAge(retry)
	byAge(refresh)

	if budget > 0 {
		if limit := int(budget / gameTagsFailedShare); len(retry) > limit {
			retry = retry[:limit]
		}
	}
	var plan []gameRead
	for _, s := range [][]cand{unread, retry, refresh} {
		for _, c := range s {
			if budget > 0 && int64(len(plan)) >= budget {
				return plan, nil
			}
			plan = append(plan, c.gameRead)
		}
	}
	return plan, nil
}

// readEnv is what readGameTags needs from outside, so a test can drive it
// without itch.io, a clock or a disk.
type readEnv struct {
	now        func() time.Time
	fetch      func(ctx context.Context, link string) fetcher.GamePage
	save       func(models.GameTagFile) error
	yield      func() bool // true when a crawl has started and the stage should step aside
	flushPages int
	flushEvery time.Duration

	// saveBackoff is the wait after the first failed save; zero means
	// gameTagsSaveBackoff.
	saveBackoff time.Duration
}

// readStats is what one stage run did.
type readStats struct {
	pages, ok, none, gone, failed, refused int
	noPanel                                int    // pages that answered 200 without the info panel; each counts as failed too
	emptyKept                              int    // good readings whose page listed no tags once; kept until a second empty read
	stopped                                string // why it ended early, empty when the plan was finished
}

// changed is how many readings carry new information.
func (s readStats) changed() int { return s.ok + s.none + s.gone }

// readGameTags reads the planned pages one at a time, in order, updating f and
// saving it in batches. It stops when ctx ends, when a crawl starts (yield),
// or after gameTagsSustainedRefusals refusals or server errors in a row;
// whatever was read is saved first. Such pages are not held against their game
// unless a page after them is read, which shows the trouble was the game's own.
func readGameTags(ctx context.Context, plan []gameRead, f *models.GameTagFile, env readEnv) (stats readStats) {
	if f.Games == nil {
		f.Games = map[string]models.GameTagReading{}
	}
	dirty, lastFlush := 0, time.Now()
	// A save that fails (the usual cause is a full disk) is not tried again on
	// every page: it waits, twice as long after each failure, up to
	// gameTagsSaveBackoffMax. The readings stay in f meanwhile, and the next save
	// that works writes all of them, so nothing read in the gap is lost while the
	// run is alive. Stopping always makes one last try, whatever the wait.
	var retryAt time.Time
	var wait time.Duration
	flush := func(force bool) {
		if dirty == 0 {
			return
		}
		if !force && time.Now().Before(retryAt) {
			return
		}
		if err := env.save(*f); err != nil {
			if wait == 0 {
				wait = env.saveBackoff
				if wait <= 0 {
					wait = gameTagsSaveBackoff
				}
			} else if wait *= 2; wait > gameTagsSaveBackoffMax {
				wait = gameTagsSaveBackoffMax
			}
			retryAt = time.Now().Add(wait)
			if force {
				logging.Error("Game details: the last save of %d unsaved readings failed and they are lost: %v", dirty, err)
				return
			}
			logging.Error("Game details: saving the readings failed (%d unsaved, kept in memory), trying again in %s: %v", dirty, wait, err)
			return
		}
		dirty, lastFlush, wait, retryAt = 0, time.Now(), 0, time.Time{}
	}
	defer flush(true)

	set := func(id string, r models.GameTagReading) {
		if old, ok := f.Games[id]; !ok || old.Slugs != r.Slugs || old.Outcome != r.Outcome {
			f.Unpublished = true
		}
		f.Games[id] = r
		dirty++
	}
	fail := func(id string, bump int) {
		old := f.Games[id]
		at := env.now().Unix()
		if old.HasPage() {
			old.At = at
			set(id, old)
			return
		}
		set(id, models.GameTagReading{At: at, Outcome: models.GameTagFailed, Fails: old.Fails + bump})
	}

	var refused []string
	run, panelless := 0, 0
	for _, item := range plan {
		if ctx.Err() != nil {
			stats.stopped = "interrupted"
			return stats
		}
		if env.yield != nil && env.yield() {
			stats.stopped = stoppedForCrawl
			return stats
		}
		res := env.fetch(ctx, item.link)
		stats.pages++
		switch res.Outcome {
		case fetcher.GamePageAborted:
			stats.pages--
			stats.stopped = "interrupted"
			return stats
		case fetcher.GamePageRefused, fetcher.GamePageUnavailable:
			stats.refused++
			run++
			refused = append(refused, item.id)
			if run >= gameTagsSustainedRefusals {
				stats.stopped = fmt.Sprintf("%d refusals or server errors in a row", run)
				// Recorded as failed attempts before stopping. Left unrecorded, the
				// next run plans the same pages first, since nothing says they were
				// tried, and stops on them again, for ever. Recorded, they move
				// behind the pages never tried and, after gameTagsMaxFails stops,
				// wait for the refresh age. A failed reading carries no tags, so it
				// does not make a rebuild due.
				unpublished := f.Unpublished
				for _, id := range refused {
					fail(id, 1)
					stats.failed++
				}
				f.Unpublished = unpublished
				return stats
			}
			continue
		case fetcher.GamePageNoPanel:
			fail(item.id, 1)
			stats.failed++
			stats.noPanel++
			panelless++
			if panelless >= gameTagsSustainedNoPanel {
				stats.stopped = fmt.Sprintf("%d pages in a row without the info panel", panelless)
				return stats
			}
			continue
		}
		run, panelless = 0, 0
		for _, id := range refused {
			fail(id, 1)
			stats.failed++
		}
		refused = refused[:0]

		at := env.now().Unix()
		switch res.Outcome {
		case fetcher.GamePageOK:
			set(item.id, models.GameTagReading{Slugs: models.JoinSlugs(res.Slugs), At: at, Outcome: models.GameTagOK})
			stats.ok++
		case fetcher.GamePageNoTags:
			if old := f.Games[item.id]; old.Outcome == models.GameTagOK && old.Slugs != "" && !old.Empty {
				// One empty read does not erase a good one: a page that lost its
				// tag rows for a moment would cost the game its tags for 90 days.
				// The reading stays as it was, time included, so the next run reads
				// the page again, and only a second empty read replaces it.
				old.Empty = true
				set(item.id, old)
				stats.emptyKept++
				break
			}
			set(item.id, models.GameTagReading{At: at, Outcome: models.GameTagNone})
			stats.none++
		case fetcher.GamePageGone:
			set(item.id, models.GameTagReading{At: at, Outcome: models.GameTagGone})
			stats.gone++
		case fetcher.GamePageRejected:
			set(item.id, models.GameTagReading{At: at, Outcome: models.GameTagFailed, Fails: gameTagsMaxFails})
			stats.failed++
		default:
			fail(item.id, 1)
			stats.failed++
		}
		if dirty >= env.flushPages || time.Since(lastFlush) >= env.flushEvery {
			flush(false)
		}
	}
	return stats
}

// stoppedForCrawl is readStats.stopped for a run that stepped aside because a
// crawl started.
const stoppedForCrawl = "a crawl started"

// gameTagsOptions is how one run of the stage differs from another.
type gameTagsOptions struct {
	pages   int64         // pages to read; 0 reads everything planned
	rebuild bool          // rebuild and republish the index when new readings arrived
	guard   bool          // yield to crawls and take the crawl guard to rebuild (the in-process stage)
	minGap  time.Duration // skip when the last run began less than this ago; 0 never skips
}

// gamePageFetch is fetcher.FetchGamePage, a variable so a test needs no network.
var gamePageFetch = fetcher.FetchGamePage

// runGameTagsStage is one run of the game details stage: lock, plan, read,
// rebuild once, record. It reports what it did in the log and never returns an
// error, because nothing is waiting on it.
func runGameTagsStage(ctx context.Context, opts gameTagsOptions) (stats readStats) {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("Game details stage panicked, the published data is as it was: %v", r)
		}
	}()
	unlock, locked, err := storage.LockGameTags()
	if err != nil {
		logging.Warning("Game details: cannot take the lock, skipping: %v", err)
		return stats
	}
	if !locked {
		logging.Info("Game details: another run holds the lock, skipping")
		return stats
	}
	defer unlock()

	f := storage.GetGameTags()
	left, resuming := gameTagsGapLeft(f, time.Now(), opts.minGap)
	if left > 0 {
		logging.Info("Game details: waiting %s more between runs (%s)", left.Round(time.Minute), opts.minGap)
		gameTagsNotBefore.Store(time.Now().Add(left).Unix())
		return stats
	}
	// The published list is read as a stream and never held: first for which of
	// the games that have a reading are still published (only those matter to
	// Prune), then for the pages to read (ADR 0015).
	present := map[string]struct{}{}
	err = storage.StreamAssets(func(a *models.Asset) error {
		if a.KindOrAsset() == models.KindGames {
			if _, ok := f.Games[a.GameId]; ok {
				present[a.GameId] = struct{}{}
			}
		}
		return nil
	})
	if err != nil {
		logging.Info("Game details: nothing published to read for (%v)", err)
		return stats
	}
	if resuming {
		f.Resumes++
		logging.Info("Game details: resuming a run that was cut short (restart %d of %d before the gap applies)", f.Resumes, gameTagsMaxResumes)
	}

	stamp := storage.GameTagsStamp()
	if dropped := f.Prune(present, stamp); dropped > 0 {
		logging.Info("Game details: dropped %d readings of games gone from the index for %d publishes", dropped, models.GameTagMaxMissing)
	}
	now := time.Now()
	plan, err := planGameReadsFrom(func(fn func(g *models.Asset) error) error { return storage.StreamAssets(fn) }, f, now, opts.pages)
	present = nil
	if err != nil {
		logging.Info("Game details: nothing published to read for (%v)", err)
		return stats
	}

	if len(plan) == 0 {
		logging.Info("Game details: every indexed game has a current reading, nothing to read")
		f.Run, f.Done, f.Resumes = now.Unix(), now.Unix(), 0
		saveGameTags(f)
		if opts.rebuild && f.Unpublished && ctx.Err() == nil {
			f.Unpublished = !republishAfterGameTags(opts.guard)
			saveGameTags(f)
		}
		gameTagsNotBefore.Store(now.Add(opts.minGap).Unix())
		recordGamesRead()
		return stats
	}
	var never, retry, refresh int
	for _, p := range plan {
		switch p.class {
		case 0:
			never++
		case 1:
			retry++
		default:
			refresh++
		}
	}
	rps := fetcher.RequestsPerSecond()
	deadline := gameTagsDeadline(int64(len(plan)), rps)
	logging.Info("Game details: reading %d pages (%d never read, %d retries, %d refreshes) at %d requests/second, about %s, wall-clock limit %s",
		len(plan), never, retry, refresh, rps, (time.Duration(len(plan)) * time.Second / time.Duration(rps)).Round(time.Minute), deadline.Round(time.Minute))

	f.Run = now.Unix()
	saveGameTags(f)
	rctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	env := readEnv{
		now:        time.Now,
		fetch:      gamePageFetch,
		save:       storage.PutGameTags,
		flushPages: gameTagsFlushPages,
		flushEvery: gameTagsFlushEvery,
	}
	if opts.guard {
		env.yield = scrapeInProgress.Load
	}
	progress := time.NewTicker(10 * time.Minute)
	stopProgress := make(chan struct{})
	var live atomic.Int64
	go func() {
		defer progress.Stop()
		for {
			select {
			case <-progress.C:
				logging.Info("Game details: %d of %d pages read, 429s: %d", live.Load(), len(plan), fetcher.Refusals())
			case <-stopProgress:
				return
			}
		}
	}()
	inner := env.fetch
	env.fetch = func(c context.Context, link string) fetcher.GamePage {
		defer live.Add(1)
		return inner(c, link)
	}
	stats = readGameTags(rctx, plan, &f, env)
	close(stopProgress)

	reason := "finished"
	if stats.stopped != "" {
		reason = "stopped: " + stats.stopped
	} else if rctx.Err() != nil {
		reason = "stopped: wall-clock limit"
	}
	logging.Info("Game details %s: %d pages, %d with tags, %d with none, %d gone, %d failed (%d without the info panel), %d refused, %d earlier readings kept after a first empty read",
		reason, stats.pages, stats.ok, stats.none, stats.gone, stats.failed, stats.noPanel, stats.refused, stats.emptyKept)
	if stats.noPanel > 0 {
		logging.Warning("Game details: %d pages answered without the info panel (a challenge page or changed markup); they are recorded as failures and earlier readings are kept", stats.noPanel)
	}
	if stats.gone > 0 {
		logging.Info("Game details: %d listings answered 404 or 410; they are recorded and stay in the index, remove them by hand or with the next crawl if they stay gone", stats.gone)
	}

	// A run stopped from outside (a signal, shutdown) saves what it read and
	// leaves at once: no rebuild, no recount, and it stays unfinished, so the
	// next start resumes it and publishes what it saved when it ends. A run that
	// yielded to a crawl is unfinished too, for the same reason.
	if ctx.Err() != nil {
		logging.Info("Game details: stopped from outside; the readings are saved and the next start resumes the run")
		return stats
	}
	if stats.stopped == stoppedForCrawl {
		return stats
	}
	f.Done, f.Resumes = time.Now().Unix(), 0
	saveGameTags(f)
	gameTagsNotBefore.Store(time.Now().Add(opts.minGap).Unix())

	if opts.rebuild && (stats.changed() > 0 || f.Unpublished) {
		f.Unpublished = !republishAfterGameTags(opts.guard)
		saveGameTags(f)
	}
	recordGamesRead()
	return stats
}

// saveGameTags writes the readings and logs a failure; a failed save is retried
// by the next one.
func saveGameTags(f models.GameTagFile) {
	if err := storage.PutGameTags(f); err != nil {
		logging.Warning("Game details: saving the readings failed: %v", err)
	}
}

// gameTagsMaxResumes is how many starts in a row may resume a run that was cut
// short before the gap between runs applies to it, counted from when it began.
// A process that keeps dying inside the stage is then started into it at most
// once every gap, like any finished one.
const gameTagsMaxResumes = 3

// gameTagsNotBefore is the earliest time (unix seconds) the scheduler need look
// at the stage again, so its fifteen-minute check does not read gametags.json
// each time. Zero means look now.
var gameTagsNotBefore atomic.Int64

// gameTagsGapLeft is how long a scheduled start must still wait, and whether
// this start resumes a run that was cut short. The gap runs from the end of a
// finished run, so it spaces runs out; an unfinished run (Run later than Done)
// resumes at once, up to gameTagsMaxResumes times, and after that waits the gap
// from its start. A gap of zero never waits.
func gameTagsGapLeft(f models.GameTagFile, now time.Time, gap time.Duration) (left time.Duration, resuming bool) {
	if gap <= 0 {
		return 0, false
	}
	remaining := func(unix int64) time.Duration {
		if d := gap - now.Sub(time.Unix(unix, 0)); d > 0 {
			return d
		}
		return 0
	}
	if f.Run > f.Done {
		if f.Resumes < gameTagsMaxResumes {
			return 0, true
		}
		return remaining(f.Run), false
	}
	if f.Done == 0 {
		return 0, false
	}
	return remaining(f.Done), false
}

// republishAfterGameTags rebuilds the index from the published assets, which
// merges the readings, once, and reports whether it did. In the scheduled stage
// it takes the crawl guard for that, and skips when a crawl holds it: that
// crawl's publish merges the readings anyway.
func republishAfterGameTags(guard bool) bool {
	if guard {
		if !scrapeInProgress.CompareAndSwap(false, true) {
			logging.Info("Game details: a crawl is running; its publish will merge the new readings")
			return false
		}
		defer scrapeInProgress.Store(false)
	}
	logging.Info("Game details: rebuilding the index with the new readings")
	if err := rebuildIndexOffline(); err != nil {
		logging.Error("Game details: the rebuild failed, the published index is as it was and the next publish merges the readings: %v", err)
		return false
	}
	logging.Info("Game details: the index and assets.json are republished")
	return true
}

// recordGamesRead stores how many indexed games have a page reading in
// stats.json, for the logs, the docs and the web layer.
func recordGamesRead() {
	f := storage.GetGameTags()
	var read int64
	err := storage.StreamAssets(func(a *models.Asset) error {
		if a.KindOrAsset() == models.KindGames && f.Games[a.GameId].HasPage() {
			read++
		}
		return nil
	})
	if err != nil {
		return
	}
	stats, err := storage.GetStats()
	if err != nil {
		stats = models.Stats{}
	}
	if stats.GamesRead == read {
		return
	}
	stats.GamesRead = read
	if err := storage.PutStats(stats); err != nil {
		logging.Warning("Game details: storing the count of games read failed: %v", err)
		return
	}
	logging.Info("Game details: %d indexed games have a page reading", read)
}

var (
	gameTagsRunning atomic.Bool
	gameTagsDue     atomic.Bool

	gameTagsMu     sync.Mutex
	gameTagsCancel context.CancelFunc
	gameTagsDone   chan struct{}
)

func gameTagsBudget(cfg crawlConfig) int64 { return cfg.gameTagsMaxPages }

// requestGameTags notes that the stage should run once the crawl guard is
// released: the games phase has just published. Starting it here would see the
// guard still held by the crawl that is finishing and yield at once.
func requestGameTags(cfg crawlConfig) {
	if gameTagsBudget(cfg) > 0 {
		gameTagsDue.Store(true)
	}
}

// startPendingGameTags starts the stage if a finished crawl asked for it.
func startPendingGameTags() {
	if gameTagsDue.CompareAndSwap(true, false) {
		startGameTags(loadCrawlConfig(), 0)
	}
}

// startGameTags starts the stage in the background unless it is off or already
// running, and reports whether it did. minGap is runGameTagsStage's.
func startGameTags(cfg crawlConfig, minGap time.Duration) bool {
	budget := gameTagsBudget(cfg)
	if budget <= 0 || !gameTagsRunning.CompareAndSwap(false, true) {
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	gameTagsMu.Lock()
	gameTagsCancel, gameTagsDone = cancel, done
	gameTagsMu.Unlock()
	go func() {
		defer close(done)
		defer cancel()
		yielded := func() bool {
			defer gameTagsRunning.Store(false)
			return runGameTagsStage(ctx, gameTagsOptions{pages: budget, rebuild: !cfg.lightCrawl, guard: true, minGap: minGap}).stopped == stoppedForCrawl
		}()
		// A stage that stepped aside for a crawl asks to be started again once the
		// crawl has released the guard, whatever the crawl's outcome: a crawl that
		// fails starts nothing else, and the scheduler would not look again until
		// its backoff was over. Asked after the stage has cleared its running flag,
		// so a crawl that ends first does not find the stage still running and
		// leave the request unanswered.
		if yielded {
			gameTagsDue.Store(true)
			if !scrapeInProgress.Load() {
				startPendingGameTags()
			}
		}
	}()
	return true
}

// startGameTagsIfDue is the stage's scheduled start, called at start-up and then
// from the scheduler loop on every check: it picks up a backlog on its own,
// within its budget, without waiting for the next weekly crawl. It does nothing
// while a crawl holds the guard (that crawl's games phase will start the
// stage), or before gameTagsNotBefore, and gameTagsStartupGap (counted from the
// end of a finished run, see gameTagsGapLeft) keeps a restart loop from
// spending the budget each time.
func startGameTagsIfDue(cfg crawlConfig) {
	if scrapeInProgress.Load() || time.Now().Unix() < gameTagsNotBefore.Load() {
		return
	}
	startGameTags(cfg, gameTagsStartupGap)
}

// stopGameTags asks a running stage to stop and waits up to wait for it to save
// what it read. Called on shutdown.
func stopGameTags(wait time.Duration) {
	gameTagsMu.Lock()
	cancel, done := gameTagsCancel, gameTagsDone
	gameTagsMu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(wait):
		logging.Warning("The game details stage did not finish saving within %s", wait)
	}
}

// gameTagsCommand is "dataservice game-tags [-limit N] [-no-rebuild]": the
// stage alone, against the published data, then exit. Without -limit it reads
// every page the plan holds, whatever GAME_TAGS_MAX_PAGES says; that variable
// is the scheduled stage's budget. Run it beside a running dataservice or not:
// the lock keeps it from overlapping the scheduled stage, but nothing keeps it
// from a crawl, so avoid its rebuild during one.
func gameTagsCommand(args []string, ctx context.Context) error {
	fs := flag.NewFlagSet("game-tags", flag.ContinueOnError)
	limit := fs.Int64("limit", 0, "read at most this many pages (0 reads every game without a current reading)")
	noRebuild := fs.Bool("no-rebuild", false, "keep the readings but do not rebuild and republish the index")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *limit < 0 {
		return fmt.Errorf("-limit must not be negative")
	}
	if _, err := storage.GetAssetsUpdateTime(); err != nil {
		return fmt.Errorf("nothing is published in %s to read pages for: %w", storage.Dir(), err)
	}
	if err := storage.EnsureWritable(); err != nil {
		return err
	}
	runGameTagsStage(ctx, gameTagsOptions{pages: *limit, rebuild: !*noRebuild})
	return nil
}
