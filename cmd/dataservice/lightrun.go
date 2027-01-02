package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
)

// errCatalogBusy is what a light run returns when a catalog scan holds the
// catalog. It is not a failure: the scheduler tries again at its next check
// instead of backing off.
var errCatalogBusy = errors.New("a catalog scan holds the catalog")

// The network steps of a light run, variables so a test makes no request.
var (
	crawlLightPhase   = runLightAssetsPhase
	lightSitemap      = realLightSitemap
	lightFetchListing = fetcher.FetchListing
)

// lightShrinkPercent is how much of the published assets a merged list must
// still hold: under it a light run refuses to publish, as the full crawl does at
// COVERAGE_FLOOR.
const lightShrinkPercent = 95

// scheduledRun is the run the scheduler starts: a light run when LIGHT_CRAWL is
// on and there are published assets to update, a full crawl otherwise. The first
// crawl of a new install, and a data directory with no assets, are always full.
func scheduledRun(cfg crawlConfig) func() error {
	if cfg.lightCrawl && hasPublishedAssets() {
		return fetchAndStoreLight
	}
	return fetchAndStoreAssets
}

// startScheduledScrape is startScrape for the scheduler: the run scheduledRun
// picks.
func startScheduledScrape(onDone func(error)) bool {
	return startScrapeWith(pickScheduledRun(loadCrawlConfig()), onDone)
}

// pickScheduledRun is scheduledRun, a variable so a test can give the scheduler a
// run that fails.
var pickScheduledRun = scheduledRun

// resumeLightRun is recoverGamesPhase's look for a light run a restart cut short:
// a light checkpoint young enough to resume starts the run again, which skips the
// views it finished and resumes its games phase on its own. It reports whether it
// started one (or whether another crawl holds the guard, which then has the
// checkpoint to itself). A checkpoint that is too old, or left over from before
// LIGHT_CRAWL was turned off, is deleted. It reads nothing but the one file, and
// does nothing for a data directory that never had a light run.
func resumeLightRun(cfg crawlConfig) bool {
	cp, updated, err := storage.GetCheckpointFor(storage.PhaseLight)
	if err != nil {
		return false
	}
	age := lightCheckpointAge(cp, updated)
	switch {
	case !cfg.lightCrawl:
		logging.Info("Dropping a light crawl checkpoint: LIGHT_CRAWL is off")
		deleteLightCheckpoint()
		return false
	case age > cfg.checkpointMaxAge || len(cp.Assets) == 0:
		logging.Info("Dropping a light crawl checkpoint: %s old, older than %s", age.Round(time.Minute), cfg.checkpointMaxAge)
		deleteLightCheckpoint()
		return false
	case cp.Attempts >= maxGamesStartupAttempts:
		logging.Error("The light run was restarted %d times at startup and never finished; giving up on it until the next crawl. The published data stays live.", cp.Attempts)
		deleteLightCheckpoint()
		return false
	}
	// Counted in the checkpoint itself, before the run starts, so the count
	// survives the restart it is counting.
	cp.Attempts++
	if err := storage.PutCheckpoint(cp); err != nil {
		logging.Warning("Could not count the light run's startup attempt, so it is not resumed: %v", err)
		return false
	}
	logging.Info("Found a light crawl checkpoint %s old; finishing the light run (startup attempt %d of %d)", age.Round(time.Minute), cp.Attempts, maxGamesStartupAttempts)
	startScrapeWith(fetchAndStoreLight, nil)
	return true
}

// busyWarnEvery is how often the log repeats the warning that a catalog scan is
// holding up the light crawl.
const busyWarnEvery = 6 * time.Hour

// busyNotice is what the scheduler says while a catalog scan holds the catalog
// and the crawl that is due waits for it. The wait is checked every checkEvery
// and can last as long as the scan, which is days, so the log says it once when it
// starts, at most every busyWarnEvery after, and says once, more plainly, when the
// published data has grown older than two crawl intervals.
type busyNotice struct {
	since, lastWarned time.Time
	staleWarned       bool
}

// note records one more postponed check at now. age is the age of the published
// data and interval the crawl interval.
func (b *busyNotice) note(now time.Time, age, interval time.Duration) {
	if b.since.IsZero() {
		b.since = now
	}
	if b.lastWarned.IsZero() || now.Sub(b.lastWarned) >= busyWarnEvery {
		b.lastWarned = now
		logging.Warning("A catalog scan holds the catalog, so the crawl that is due waits for it (it has waited %s; no full crawl is started instead, game details go on, and the next check is in %s)",
			now.Sub(b.since).Round(time.Minute), checkEvery)
	}
	if interval > 0 && age > 2*interval && !b.staleWarned {
		b.staleWarned = true
		logging.Warning("The published data is %s old, over two crawl intervals of %s, and the crawl is still waiting for the catalog scan to end. Finish or stop the scan to bring the data up to date",
			age.Round(time.Minute), interval)
	}
}

// clear ends a wait: the next one starts afresh.
func (b *busyNotice) clear() { *b = busyNotice{} }

// nextAfterCrawl is what the scheduler does after a crawl it waited for: the
// failure count to carry on with, how long to wait, and whether to wait before
// looking again (retry) or carry on with the games details check and the normal
// interval. A busy catalog is not a failure.
func nextAfterCrawl(err error, failures int, interval time.Duration) (newFailures int, delay time.Duration, retry bool) {
	switch {
	case err == nil:
		return 0, 0, false
	case errors.Is(err, errCatalogBusy):
		return failures, checkEvery, true
	default:
		failures++
		return failures, backoffDelay(failures, interval), true
	}
}

// realLightSitemap reads the sitemap into the catalog when it is due and reports
// whether that started a new generation. A missing catalog is created by the
// read.
func realLightSitemap(ctx context.Context, now time.Time) bool {
	var before storage.CatalogMeta
	if err := storage.WithCatalog(func(c *storage.Catalog) (err error) { before, err = c.Meta(); return }); err != nil {
		logging.Error("Light crawl: cannot read the catalog, the sitemap is not read: %v", err)
		return false
	}
	if !sitemapDue(before, now) {
		logging.Info("Light crawl: the sitemap was read %s ago; not due", now.Sub(time.Unix(before.SitemapAt, 0)).Round(time.Hour))
		return false
	}
	refreshSitemap(ctx, now)
	var after storage.CatalogMeta
	if err := storage.WithCatalog(func(c *storage.Catalog) (err error) { after, err = c.Meta(); return }); err != nil {
		logging.Error("Light crawl: cannot read the catalog after the sitemap: %v", err)
		return false
	}
	return after.Gen > before.Gen
}

// fetchAndStoreLight is one light run end to end (ADR 0016): the light assets
// phase, the sitemap when it is due, the games phase, the page checks, one merge
// and one publish. It holds the catalog scan lock throughout. Every failure before
// the publish returns an error, so the scheduler backs off, and leaves its
// checkpoints for the retry; the publish itself is publishCrawlFrom's.
//
// The merge reads the published assets.json before the publish lock is taken, so
// a manual publish command that runs in between is overwritten by this run's list
// built from the older file. The scheduler and the triggers run one crawl at a
// time, and those commands are rare, so the lock is not held for hours.
func fetchAndStoreLight() error {
	if err := storage.EnsureWritable(); err != nil {
		logging.Error("Refusing to start a crawl: %v", err)
		return fmt.Errorf("storage.EnsureWritable: %w", err)
	}
	cfg := loadCrawlConfig()
	defer activeCrawler.Store(nil)
	start := time.Now()

	unlock, ok, err := storage.LockCatalogScan()
	if err != nil {
		return fmt.Errorf("storage.LockCatalogScan: %w", err)
	}
	if !ok {
		logging.Info("Light crawl: a catalog scan holds the catalog; trying again at the next check")
		return errCatalogBusy
	}
	released := false
	release := func() {
		if !released {
			released = true
			unlock()
		}
	}
	defer release()

	snapshot, err := readPreviousSnapshotWith(true)
	if err != nil || len(snapshot.assets) == 0 {
		logging.Warning("Light crawl: the published assets could not be read (%v); running a full crawl instead", err)
		release()
		deleteLightCheckpoint()
		return fetchAndStoreAssets()
	}

	history, _ := storage.GetHistory()
	part := nextLightPart(history, cfg.lightWeeks)
	mark := newestMark(snapshot.assets)

	// The daily read is the weekly run's first step (ADR 0018). It never fails the
	// run: what it could not read is read again from the old marks by the next one.
	daily := dailyEnabled(cfg)
	if daily {
		lightDaily(time.Now())
	}
	run, err := crawlLightPhase(cfg, part, mark)
	if err != nil {
		return err
	}

	newGeneration := lightSitemap(context.Background(), time.Now())
	if daily {
		lightGameViews(run.crawler, time.Now())
	}

	var games gamesResult
	gamesStatus := models.GamesStatusOff
	if gamesEnabled(cfg) {
		games, gamesStatus = lightGamesPhase(cfg, run.crawler.resumed, snapshot.nRanked)
	}
	freshIDs := map[string]struct{}{}
	if gamesStatus == models.GamesStatusFresh {
		for i := range games.games {
			freshIDs[games.games[i].GameId] = struct{}{}
		}
	}

	drop, nominated, pagesRead := lightRemovals(cfg, run, snapshot.assets, part, cfg.lightWeeks)
	if daily {
		// Listings the daily reads stored that this run did not see join the list
		// through the same merge. run.sighted is cut short first so the crawler's own
		// list, which the checkpoint holds, does not grow.
		if extra := storedNewAssets(snapshot.assets, run.sighted, run.rootDepth+1, snapshot.gameIDs, drop); len(extra) > 0 {
			run.sighted = append(slices.Clip(run.sighted), extra...)
		}
	}

	merged, mstats, err := mergeLight(func(fn func(*models.Asset) error) error { return storage.StreamAssets(fn) }, run, drop, freshIDs)
	if err != nil {
		return fmt.Errorf("mergeLight: %w", err)
	}
	if cfg.coverageFloor > 0 && len(merged)*100 < len(snapshot.assets)*lightShrinkPercent {
		logging.Error("Light crawl: the merged list holds %d assets, under %d%% of the %d published; refusing to publish. The previous index is left in place.",
			len(merged), lightShrinkPercent, len(snapshot.assets))
		return fmt.Errorf("the merged list holds %d assets, under %d%% of the %d published", len(merged), lightShrinkPercent, len(snapshot.assets))
	}

	changed := mstats.updated + mstats.added + mstats.removed + mstats.toGames
	carried := 0
	published := false
	if changed == 0 && gamesStatus != models.GamesStatusFresh && !newGeneration {
		logging.Info("Light crawl: nothing changed (%d assets kept, games %s, no new sitemap generation); the index is not rebuilt", mstats.kept, gamesStatus)
	} else {
		assetIDs := make(map[string]struct{}, len(merged))
		for i := range merged {
			assetIDs[merged[i].GameId] = struct{}{}
		}
		feed := gamesFeed(func(func(*models.Asset) error) error { return nil })
		if gamesEnabled(cfg) {
			feed = lightGamesFeed(assetIDs, games.games, gamesStatus != models.GamesStatusFresh, snapshot.nScanned, cfg.lightRemove)
		}
		// The found marks of what this run removes are cleared before the publish, so
		// a crash between the two cannot bring the removed assets back: the next run
		// finds them gone from the catalog's finds. A publish that fails leaves them in
		// the published list, and the retry removes them again.
		clearRemovedFound(snapshot.assets, drop)
		carried, err = publishCrawlFrom(merged, snapshot.assets, feed, true)
		if err != nil {
			return err
		}
		published = true
	}

	deleteLightCheckpoint()
	if gamesEnabled(cfg) {
		deleteGamesCheckpoint()
	}
	activeCrawler.Store(nil)

	var check *models.WeeklyCheck
	if daily {
		state, _ := storage.GetDaily()
		now := time.Now()
		check = weeklyCheck(checkInput{now: now, assets: mstats, assetsBefore: len(snapshot.assets), gamesBefore: snapshot.nGames, gamesIDs: snapshot.gameIDs}, state)
		state.WeeklyAt = now
		if err := storage.PutDaily(state); err != nil {
			logging.Warning("Weekly check: the time of the check could not be saved: %v", err)
		}
	}

	recordLightCompletion(cfg, run, lightOutcome{
		merged: merged, stats: mstats, part: part, nominated: nominated, pagesRead: pagesRead,
		games: games, gamesStatus: gamesStatus, carried: carried, published: published, started: start, check: check,
	})
	requestGameTags(cfg)
	return nil
}

// lightGamesPhase runs the games phase of a light run and says how it ended:
// fresh when it collected enough to replace the published ranked games, kept when
// it was too thin, failed on an error or a panic. It never returns an error: a
// games failure does not stop the assets from publishing. Once the phase is done
// its checkpoint is written in full, so a restart before the publish resumes it
// without reading a page.
func lightGamesPhase(cfg crawlConfig, resume bool, previousRanked int) (result gamesResult, status string) {
	status = models.GamesStatusFailed
	defer func() {
		if r := recover(); r != nil {
			logging.Error("Light crawl: the games phase panicked, the published games stay: %v", r)
			result, status = gamesResult{}, models.GamesStatusFailed
		}
	}()
	res, err := crawlGamesPhase(cfg, resume)
	if err != nil {
		logging.Error("Light crawl: the games phase failed, the published games stay: %v", err)
		return gamesResult{}, models.GamesStatusFailed
	}
	if c := activeCrawler.Load(); c != nil && c.catalog == fetcher.CatalogGames {
		c.checkpoint(true)
	}
	if keepPreviousGames(previousRanked, len(res.games), res.reach) {
		logging.Warning("Light crawl: the games phase collected %d games against %d previously published (its budget reaches %d); keeping the previous games",
			len(res.games), previousRanked, res.reach)
		return res, models.GamesStatusKept
	}
	return res, models.GamesStatusFresh
}

// lightGamesFeed is the games a light publish writes after the assets: the ranked
// games, this run's sample or the published ones, then the scanned games from
// scannedGamesForPublishWith, which makes the weekly sitemap read retire removed
// scanned games too when removeUnlisted is set (LIGHT_CRAWL_REMOVE). With it off
// the games the sitemap has dropped stay, and the log says how many would have
// gone. It uses a spool run of its own and reads the published list
// when it is called, which is under the publish lock.
func lightGamesFeed(assetIDs map[string]struct{}, fresh []models.Asset, keepPublished bool, previousScanned int, removeUnlisted bool) gamesFeed {
	return func(fn func(g *models.Asset) error) error {
		run, err := storage.NewSpoolRun()
		if err != nil {
			return err
		}
		defer run.Close()
		taken := make(map[string]struct{}, len(assetIDs)+len(fresh))
		for id := range assetIDs {
			taken[id] = struct{}{}
		}
		emit := func(g *models.Asset) error {
			if _, clash := taken[g.GameId]; clash {
				return nil
			}
			taken[g.GameId] = struct{}{}
			return fn(g)
		}
		if keepPublished {
			err = storage.StreamAssets(func(a *models.Asset) error {
				if a.KindOrAsset() != models.KindGames || a.Unranked() {
					return nil
				}
				return emit(a)
			})
		} else {
			err = sliceFeed(fresh)(emit)
		}
		if err != nil {
			return err
		}
		published := newIDSet(max(previousScanned, 1<<10))
		err = storage.StreamAssets(func(a *models.Asset) error {
			if a.KindOrAsset() == models.KindGames && a.Unranked() {
				if id, ok := numericID(a.GameId); ok {
					published.add(id)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		unlisted := &unlistedPolicy{published: published, keep: !removeUnlisted}
		scanned, err := scannedGamesForPublishWith(run, taken, mergePolicy{previous: previousScanned, unlisted: unlisted})
		if err != nil {
			return err
		}
		defer scanned.close()
		switch {
		case unlisted.found == 0:
		case removeUnlisted:
			logging.Info("Light crawl: %d published scanned games are missing from the last two complete sitemap reads and are dropped", unlisted.found)
		default:
			logging.Info("Light crawl: %d published scanned games are missing from the last two complete sitemap reads; LIGHT_CRAWL_REMOVE is off, so they are kept", unlisted.found)
		}
		return scanned.run(fn)
	}
}

// lightRemovals is the removal step of a light run: the page checks, or the
// result of them a checkpoint kept from an earlier attempt of the run, and then
// what LIGHT_CRAWL_REMOVE makes of it. It returns the ids to drop, how many assets
// were nominated and how many pages were read. A fresh result is saved in the
// light checkpoint at once, so a retry after a failed publish does not read the
// pages again.
func lightRemovals(cfg crawlConfig, run lightRun, prev []models.Asset, part, parts int) (drop map[string]struct{}, nominated, pagesRead int) {
	var saved *storage.LightRemovals
	if run.crawler != nil {
		run.crawler.mu.Lock()
		saved = run.crawler.lightRemovals
		run.crawler.mu.Unlock()
	}
	if saved != nil {
		logging.Info("Light crawl: using the page checks an earlier attempt of this run made (%d nominated, %d pages read)", len(saved.Nominated), saved.PagesRead)
	} else {
		noms, read, complete := lightNominations(run, prev, part, parts)
		saved = &storage.LightRemovals{PagesRead: read}
		for _, n := range noms {
			saved.Nominated = append(saved.Nominated, storage.LightNomination{ID: n.id, Link: n.link, Reason: n.reason, Dropped: n.dropped})
		}
		if complete && run.crawler != nil {
			run.crawler.setLightRemovals(saved)
		}
	}
	noms := make([]removalNomination, len(saved.Nominated))
	for i, n := range saved.Nominated {
		noms[i] = removalNomination{removalCandidate: removalCandidate{id: n.ID, link: n.Link, dropped: n.Dropped}, verdict: verdictRemove, reason: n.Reason}
	}
	logNominations(noms)
	if !cfg.lightRemove {
		if len(noms) > 0 {
			logging.Info("Light crawl: %d assets nominated for removal; LIGHT_CRAWL_REMOVE is off, so none is removed", len(noms))
		}
		return nil, len(noms), saved.PagesRead
	}
	drop = make(map[string]struct{}, len(noms))
	for _, n := range noms {
		drop[n.id] = struct{}{}
	}
	return drop, len(noms), saved.PagesRead
}

// lightNominations picks the unsighted assets whose pages are worth reading,
// reads them, and returns the nominations and how many pages it read. complete
// says the answer is a whole one worth keeping; every kind of trouble (no
// catalog, a damaged one, a sitemap not read often enough, a site that refuses)
// ends in no nomination, and is not complete, so a later attempt asks again.
func lightNominations(run lightRun, prev []models.Asset, part, parts int) (noms []removalNomination, pagesRead int, complete bool) {
	if !storage.CatalogExists() {
		logging.Info("Light crawl: there is no catalog file, so no removal is checked until the sitemap has been read three times")
		return nil, 0, false
	}
	meta, err := catalogMetaReadOnly()
	if err != nil {
		logging.Error("Light crawl: the catalog could not be read for removals, none are checked: %v", err)
		return nil, 0, false
	}
	if ok, why := removalsAllowed(meta); !ok {
		logging.Info("Light crawl: no removal is checked: %s", why)
		return nil, 0, false
	}
	sighted := make(map[string]struct{}, len(run.sighted))
	for i := range run.sighted {
		sighted[run.sighted[i].GameId] = struct{}{}
	}
	states := func(links []string) (out []storage.LinkState, err error) {
		c, err := storage.OpenCatalogReadOnly()
		if err != nil {
			return nil, err
		}
		defer c.Close()
		return c.LinkStates(links)
	}
	cands, err := removalCandidates(prev, sighted, states, part, parts, time.Now())
	if err != nil {
		logging.Error("Light crawl: the catalog could not be read for removals, none are checked: %v", err)
		return nil, 0, false
	}
	if len(cands) == 0 {
		return nil, 0, true
	}
	env := removalEnv{fetch: lightFetchListing}
	env.knownLink, env.knownID = knownSightedLink(run.sighted)
	noms, pagesRead, err = confirmRemovals(context.Background(), env, cands)
	if err != nil {
		logging.Error("Light crawl: the removal checks of %d assets gave up, nothing is removed: %v", len(cands), err)
		return nil, pagesRead, false
	}
	return noms, pagesRead, true
}

// minRemovalGen is the first sitemap generation from which the sitemap says
// anything about a removed listing: with one generation no link can have been
// missed twice, and the first read may have been accepted with files missing.
const minRemovalGen = 2

// removalsAllowed says whether the catalog's sitemap record is fit to nominate
// removals from: at least generation minRemovalGen, and no file of the read that
// began it failed. why says what is wrong when it is not.
func removalsAllowed(m storage.CatalogMeta) (ok bool, why string) {
	switch {
	case m.Gen < minRemovalGen:
		return false, fmt.Sprintf("the sitemap has been read to generation %d, and removals need generation %d", m.Gen, minRemovalGen)
	case len(m.SitemapFailed) > 0:
		return false, fmt.Sprintf("the sitemap read that began the catalog failed on %d files (%v)", len(m.SitemapFailed), m.SitemapFailed)
	}
	return true, ""
}

// catalogMetaReadOnly is the catalog's meta record, read without taking the
// catalog for writing.
func catalogMetaReadOnly() (storage.CatalogMeta, error) {
	c, err := storage.OpenCatalogReadOnly()
	if err != nil {
		return storage.CatalogMeta{}, err
	}
	defer c.Close()
	return c.Meta()
}

// knownSightedLink is the link and id of an asset this run sighted whose page may
// be read, for the checks against a page known to be good, or empty when none is.
func knownSightedLink(sighted []models.Asset) (link, id string) {
	for i := range sighted {
		if _, ok := fetcher.ValidGameLink(sighted[i].Link); ok && sighted[i].GameId != "" {
			return sighted[i].Link, sighted[i].GameId
		}
	}
	return "", ""
}

// lightOutcome is what a finished light run tells the bookkeeping.
type lightOutcome struct {
	merged      []models.Asset
	stats       lightMergeStats
	part        int
	nominated   int
	pagesRead   int
	games       gamesResult
	gamesStatus string
	carried     int
	published   bool
	started     time.Time
	check       *models.WeeklyCheck
}

// recordLightCompletion writes the run's stats and history record, best-effort
// like recordCrawlCompletion: a publish that happened is not undone by a bookkeeping
// write that did not.
func recordLightCompletion(cfg crawlConfig, run lightRun, o lightOutcome) {
	publishedAt := time.Now().UTC()
	lastCrawlPublished.Store(publishedAt.UnixNano())
	if o.published {
		purgeAfterPublish("light update")
	}

	previous, _ := storage.GetStats()
	gamesIndexed, gamesCatalog := previous.GamesIndexed, previous.GamesCatalog
	if o.published {
		gamesIndexed = int64(o.carried)
	}
	if o.gamesStatus == models.GamesStatusFresh && o.games.totalGames > 0 {
		gamesCatalog = o.games.totalGames
	}
	if err := storage.PutStats(models.Stats{
		Indexed:      int64(len(o.merged)),
		Catalog:      run.total,
		GamesIndexed: gamesIndexed,
		GamesCatalog: gamesCatalog,
		CrawledAt:    publishedAt,
	}); err != nil {
		logging.Error("Failed to store crawl stats, coverage will not be shown: %v", err)
	}

	var free int64
	for i := range o.merged {
		if o.merged[i].Free() {
			free++
		}
	}
	c := run.crawler
	if err := storage.PutHistory(models.CrawlRecord{
		When:            publishedAt,
		DurationSeconds: int64(publishedAt.Sub(o.started).Seconds()),
		Indexed:         int64(len(o.merged)),
		Catalog:         run.total,
		NewAssets:       int64(o.stats.added),
		RemovedAssets:   int64(o.stats.removed + o.stats.toGames),
		FreeAssets:      free,
		Pages:           c.pagesFetched.Load() + int64(o.pagesRead),
		SlicesDone:      c.slicesDone.Load(),
		SlicesPlanned:   run.slicesPlanned,
		Refusals:        fetcher.Refusals(),
		Tags:            run.tags,
		Resumed:         c.resumed,
		GamesIndexed:    gamesIndexed,
		GamesCatalog:    gamesCatalog,
		GamesPages:      o.games.pages,
		GamesStatus:     o.gamesStatus,
		Mode:            models.CrawlModeLight,
		Part:            o.part,
		Parts:           cfg.lightWeeks,
		Check:           o.check,
	}); err != nil {
		logging.Warning("Failed to record crawl history: %v", err)
	}

	logging.Info("Light crawl: part %d of %d done in %s: %d listings sighted, %d assets kept, %d updated, %d added, %d removed, %d nominated for removal, %d moved to the games; games %s; index rebuilt: %t; %d pages read for the assets and %d page checks",
		o.part+1, cfg.lightWeeks, time.Since(o.started).Round(time.Second), len(run.sighted), o.stats.kept, o.stats.updated, o.stats.added,
		o.stats.removed, o.nominated, o.stats.toGames, o.gamesStatus, o.published, c.pagesFetched.Load(), o.pagesRead)
}

// deleteLightCheckpoint removes the light checkpoint, quietly.
func deleteLightCheckpoint() {
	if err := storage.DeleteCheckpointFor(storage.PhaseLight); err != nil {
		logging.Warning("Failed to delete the light crawl checkpoint: %v", err)
	}
}

// deleteGamesCheckpoint removes checkpoint.json if it is a games checkpoint, and
// leaves another phase's alone.
func deleteGamesCheckpoint() {
	cp, _, err := storage.GetCheckpoint()
	if err == nil && cp.PhaseOrAssets() == storage.PhaseGames {
		deleteCheckpointQuietly()
	}
}
