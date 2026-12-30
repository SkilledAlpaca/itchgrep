package main

import (
	"context"
	"fmt"
	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"slices"
	"time"
)

// The light weekly crawl (ADR 0016) updates the published list instead of
// rebuilding it: a light assets phase reads the root and newest views, the newest
// view of every tag and one part of the rest of the full plan; the sitemap and the
// games phase follow; page checks confirm which listings are gone; and one publish
// writes the merged list. This file holds the assets phase and the run around it.

const (
	// lightViewIDsFloorPercent is how much of what the root and the newest view can
	// hold (200 pages of ids) each must have held for the run to be trusted: a
	// view that came back thin was blocked or changed, and the run's merge would
	// then rank and date the whole list from a fragment.
	lightViewIDsFloorPercent = 90

	// newestBatch is how many pages of a newest tag view are read at once. Two
	// keeps the overshoot past the mark small: a view is a few pages deep.
	newestBatch = 2
)

// lightPageBackstop is the most browse pages one light run reads. The plan needs
// about 14,000, so reaching this is a fault somewhere (a view that never ends, a
// mark that never stops a walk), and the run keeps what it has. A variable so a
// test can lower it.
var lightPageBackstop int64 = 20000

// lightProbe is the asset count and the number of listings on a browse page: the
// two requests every assets phase starts with. A variable so a test needs no
// network.
var lightProbe = func(ctx context.Context) (claimed, itemsPerPage int64, err error) {
	claimed, err = fetcher.GetCatalogCountCtx(ctx, fetcher.CatalogAssets)
	if err != nil {
		return 0, 0, fmt.Errorf("fetcher.GetCatalogCount(assets): %w", err)
	}
	first, outcome := fetcher.FetchAssetPageCtx(ctx, fetcher.Slice{Catalog: fetcher.CatalogAssets}, 1)
	if outcome != fetcher.FetchOK {
		return 0, 0, fmt.Errorf("fetching first page: outcome %v", outcome)
	}
	if first.NumItems <= 0 {
		return 0, 0, fmt.Errorf("first page reported %d items per page", first.NumItems)
	}
	return claimed, first.NumItems, nil
}

// lightRun is what the light assets phase brings back.
type lightRun struct {
	// sighted is every asset the run read, with the tags it was seen under, its
	// popularity rank (the root page, or a rank behind the root view) and its
	// recency rank (the page in the newest view, or zero).
	sighted []models.Asset

	// rootIDs and newestIDs are how many ids the root view and the newest view
	// held, and rootDepth is how many pages deep the root view was read.
	rootIDs, newestIDs int
	rootDepth          int64

	// total is the asset catalog's size as the site claimed it, adjusted as a full
	// crawl adjusts it (crawlTotal).
	total         int64
	slicesPlanned int64
	tags          int64
	crawler       *crawler

	// keepRecency says the newest view's order could not be trusted (see
	// newestSortIgnored): the sightings carry no recency rank, and the merge
	// leaves every published recency rank as it is, so the mark does not move.
	keepRecency bool
}

// leadingViews is how many views at the head of a light plan are the root view
// and the newest view of the whole catalog, which PlanLightSlices puts first.
func leadingViews(plan []fetcher.Slice) int {
	n := 0
	for n < len(plan) && (plan[n].IsRoot() || plan[n].IsNewestRoot()) {
		n++
	}
	return n
}

// viewIDs is how many ids the root view and the newest view have held so far.
func (c *crawler) viewIDs() (rootIDs, newestIDs int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.assets {
		if rank := c.assets[i].InvPopularity; rank > 0 && rank <= c.maxRootRank {
			rootIDs++
		}
	}
	return rootIDs, len(c.recency)
}

// newestFirstPageMedian is the median id of the listings on the first newest
// page this run holds, zero when it holds none.
func (c *crawler) newestFirstPageMedian() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	ranked := make([]rankedID, 0, len(c.recency))
	for id, rank := range c.recency {
		if n, ok := numericID(id); ok {
			ranked = append(ranked, rankedID{n, rank})
		}
	}
	return lowestRankMedian(ranked)
}

// firstPageMedian is the median id of the listings on page 1 of the view the last
// walk read, whatever the view, zero when page 1 did not read. A tag's newest view
// has no recency ranks to take it from (newestFirstPageMedian), and the median is
// the same one: the middle id of the page.
func (c *crawler) firstPageMedian() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.firstPageIDs) == 0 {
		return 0
	}
	ids := slices.Clone(c.firstPageIDs)
	slices.Sort(ids)
	return ids[len(ids)/2]
}

// rankedID is a listing id and the page of the newest view it was on.
type rankedID struct {
	id   uint64
	rank int64
}

// lowestRankMedian is the median id of the listings on the lowest page present,
// zero when none has a page. Page 1 is the one wanted; when it is missing (its
// read failed), the lowest page there is stands in, and its ids are a little
// older, which only makes a mark read further.
func lowestRankMedian(ranked []rankedID) uint64 {
	lowest := int64(0)
	for _, r := range ranked {
		if r.rank > 0 && (lowest == 0 || r.rank < lowest) {
			lowest = r.rank
		}
	}
	var ids []uint64
	for _, r := range ranked {
		if r.rank == lowest && lowest > 0 {
			ids = append(ids, r.id)
		}
	}
	if len(ids) == 0 {
		return 0
	}
	slices.Sort(ids)
	return ids[len(ids)/2]
}

// newestSortTolerancePercent is how far below the old mark the median of this
// run's first newest page may fall and still be taken as the newest page.
const newestSortTolerancePercent = 1

// newestSortIgnored says whether the newest view's first page is clearly not the
// newest listings, which is what the site serves when it ignores the sort
// parameter (it then serves its default order, whose median id is far below).
// first is the median id of this run's first newest page and mark the median of
// the one the last publish held.
//
// The test is one-sided and loose, so it cannot trip on a quiet or untidy week.
// Listings only get newer: with few new listings the page is last week's with
// a few more on top, and its median is the old mark or above it. Late drafts and
// a few removals move the median by a handful of listings, which is far under
// one percent of an id that is millions. A median below the mark by more than
// the tolerance is not a newer page.
// With no mark or no page there is nothing to compare, and the page is trusted.
func newestSortIgnored(first, mark uint64) (median uint64, ignored bool) {
	if mark == 0 || first == 0 {
		return first, false
	}
	return first, first < mark-mark*newestSortTolerancePercent/100
}

// runLightAssetsPhase is runAssetsPhase for a light run: it sizes the catalog,
// plans this part (fetcher.PlanLightSlices), walks the plan and writes a complete
// checkpoint, so that a restart in a later step resumes with every view done. It
// fails when the walk was halted by failing pages, because what it holds is a
// fragment; the checkpoint it left lets the retry pick up from there. mark is
// the id the newest tag views stop at (newestMark), zero when there is none.
func runLightAssetsPhase(cfg crawlConfig, part int, mark uint64) (lightRun, error) {
	claimed, itemsPerPage, err := lightProbe(context.Background())
	if err != nil {
		logging.Error("Light crawl: failed to size the asset catalog: %v", err)
		return lightRun{}, err
	}
	previousCatalog, previousIndexed := previousAssetFigures()
	total, adjusted := crawlTotal(claimed, previousCatalog, previousIndexed, cfg.coverageFloor)
	if adjusted {
		logging.Warning("The asset count page claims %d, far below the previous publish (catalog %d, %d indexed); recording %d instead.",
			claimed, previousCatalog, previousIndexed, total)
	}

	tags, err := loadOrDiscoverTags(cfg, fetcher.CatalogAssets)
	if err != nil {
		logging.Error("Failed to obtain asset tag universe: %v", err)
		return lightRun{}, fmt.Errorf("loadOrDiscoverTags(assets): %w", err)
	}

	parts := cfg.lightWeeks
	plan := fetcher.PlanLightSlices(tags, itemsPerPage, part, parts, mark)
	logging.Info("Light crawl: part %d of %d plans %d views (%d tags), newest views stop at id %d", part+1, parts, len(plan), len(tags), mark)

	c := newLightCrawler(cfg, itemsPerPage, total, len(plan), part, parts)
	activeCrawler.Store(c)
	c.resume(cfg.checkpointMaxAge)
	c.plannedPages = plannedPages(plan, c.doneSlices, itemsPerPage)

	// The root and newest views come first and are judged at once: a view that
	// came back thin means the walk would only add to a fragment, and a retry
	// would then read the thousands of pages after them again.
	lead := leadingViews(plan)
	c.run(plan[:lead])
	if c.failedTooOften() {
		return lightRun{crawler: c}, fmt.Errorf("the light walk stopped: %s", c.haltReason())
	}
	rootIDs, newestIDs := c.viewIDs()
	if cfg.coverageFloor > 0 {
		if err := checkViewIDs(rootIDs, newestIDs, itemsPerPage); err != nil {
			logging.Error("Light crawl: %v. The previous index is left in place.", err)
			deleteLightCheckpoint()
			return lightRun{crawler: c}, err
		}
	}
	keepRecency := false
	if first, ignored := newestSortIgnored(c.newestFirstPageMedian(), mark); ignored {
		logging.Warning("Light crawl: the newest view's first page has median id %d, below the last publish's %d: the site seems to ignore the newest sort. This run's recency ranks are not used and the mark does not move.", first, mark)
		keepRecency = true
	}

	c.run(plan[lead:])
	c.attachTags()
	if !keepRecency {
		c.attachRecency()
	}

	if c.failedTooOften() {
		return lightRun{crawler: c}, fmt.Errorf("the light walk stopped: %s", c.haltReason())
	}
	// Forced, and after the tags and ranks are attached: a restart in any later
	// step (the sitemap, the games, the removal checks, a publish that failed)
	// resumes here with every view done.
	c.checkpoint(true)

	run := lightRun{sighted: c.assets, rootDepth: c.maxRootRank, total: total, slicesPlanned: int64(len(plan)), tags: int64(len(tags)), crawler: c, keepRecency: keepRecency}
	run.rootIDs, run.newestIDs = c.viewIDs()
	logging.Info("Light crawl: %d listings sighted in %d pages (root view %d ids to depth %d, newest view %d ids), 429s: %d",
		len(run.sighted), c.pagesFetched.Load(), run.rootIDs, run.rootDepth, run.newestIDs, fetcher.Refusals())
	return run, nil
}

// runNewestSlice reads a newest-first tag view two pages at a time and stops
// after the first batch whose median listing id is under s.StopBelowID: the view
// is ordered by when a listing was published, and ids rise with time, so
// everything deeper is older than what the last publish holds. The median, not
// the lowest id, because a draft published late carries an old id and sits among
// the newest, and because what is known and what is not says nothing about the
// ages of the unknown ones. A view with no mark reads the pages the plan gave it.
func (c *crawler) runNewestSlice(s fetcher.Slice) newestWalk {
	return c.runNewestSliceStop(s, 1)
}

// runNewestSliceStop is runNewestSlice that stops only after the median id of
// underNeeded batches in a row was under the mark. A batch of late drafts, which
// carry old ids, can sit among new listings and look like the mark; the daily read
// asks for two in a row.
func (c *crawler) runNewestSliceStop(s fetcher.Slice, underNeeded int) newestWalk {
	var w newestWalk
	under := 0
	maxPages := s.PagesToFetch(c.itemsPerPage)
	for start := int64(1); start <= maxPages; start += newestBatch {
		if c.budgetSpent() || c.halted() {
			return w
		}
		end := min(start+newestBatch-1, maxPages)

		perPage, exhausted, failed, ids := c.fetchPagesIDs(s, start, end, false, true)
		w.failedPages += failed
		if failed == len(perPage) {
			c.failedBatches++
		} else {
			c.failedBatches = 0
		}
		if exhausted {
			w.exhausted = true
			return w
		}
		if s.StopBelowID > 0 && medianBelow(ids, s.StopBelowID) {
			under++
			if under >= underNeeded {
				logging.Debug("Newest view %s stopped at page %d: the ids are below %d", s.Label(), end, s.StopBelowID)
				w.passedMark = true
				return w
			}
		} else {
			under = 0
		}
	}
	w.finished = true
	return w
}

// newestWalk says how a walk of a newest view ended: it passed the mark, the
// view ran out of pages, or it read every page it was given (finished). None of
// the three means a halt or a spent budget cut it short. failedPages is how many
// pages did not read.
type newestWalk struct {
	passedMark, exhausted, finished bool
	failedPages                     int
}

// medianBelow reports whether the median of ids is under limit. No ids have no
// median, and a batch that brought none (pages that failed) is no reason to stop.
func medianBelow(ids []uint64, limit uint64) bool {
	if len(ids) == 0 {
		return false
	}
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	return sorted[len(sorted)/2] < limit
}

// numericIDs is the ids of assets that are ids of itch.io's: digits, no leading
// zero.
func numericIDs(assets []models.Asset) []uint64 {
	ids := make([]uint64, 0, len(assets))
	for i := range assets {
		if id, ok := numericID(assets[i].GameId); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

// newestMark is the id the newest tag views of a light run stop at: the median id
// of the published assets that were on page 1 of the newest view when they were
// published, or on the lowest page they were on when page 1 did not read. Every
// listing newer than that publish is above it, give or take the late drafts the
// median ignores. Zero when no published asset has a recency rank, as on data a
// full crawl published before newest ranks were kept.
func newestMark(prev []models.Asset) uint64 {
	var ranked []rankedID
	for i := range prev {
		a := &prev[i]
		if a.KindOrAsset() == models.KindGames || a.InvRecency <= 0 {
			continue
		}
		if id, ok := numericID(a.GameId); ok {
			ranked = append(ranked, rankedID{id, a.InvRecency})
		}
	}
	return lowestRankMedian(ranked)
}

// checkViewIDs refuses a run whose root or newest view came back thin: under 90
// percent of the ids 200 pages of perPage listings hold. Both views feed every
// rank the merge writes, and a run that fails here publishes nothing and backs
// off as a full crawl does. The light assets phase asks as soon as the two views
// are read.
func checkViewIDs(rootIDs, newestIDs int, perPage int64) error {
	full := int64(fetcher.MaxPagesPerView) * perPage
	for _, view := range []struct {
		name string
		ids  int
	}{{"root", rootIDs}, {"newest", newestIDs}} {
		if int64(view.ids)*100 < full*lightViewIDsFloorPercent {
			return fmt.Errorf("the %s view held %d ids, under %d%% of the %d it can hold; refusing to publish from a fragment",
				view.name, view.ids, lightViewIDsFloorPercent, full)
		}
	}
	return nil
}

// newLightCrawler is the crawler of the light assets phase. part counts from
// zero, and a checkpoint of another part or of a rotation of another size is not
// resumed.
func newLightCrawler(cfg crawlConfig, itemsPerPage, total int64, nSlices, part, parts int) *crawler {
	c := newCrawler(cfg, fetcher.CatalogAssets, itemsPerPage, total, cfg.maxPages, nSlices)
	c.light, c.lightPart, c.lightParts = true, part, parts
	c.lightStarted = time.Now()
	return c
}

// lightCheckpointAge is how old a light checkpoint is for CHECKPOINT_MAX_AGE: the
// time since its run first began when it says so, and since the file was last
// written otherwise. A retry rewrites the file, which would otherwise make a run
// that keeps failing look young for ever.
func lightCheckpointAge(cp storage.Checkpoint, written time.Time) time.Duration {
	if !cp.Started.IsZero() {
		return time.Since(cp.Started)
	}
	return time.Since(written)
}

// setLightRemovals keeps the result of the page checks for the light checkpoint
// and writes it at once.
func (c *crawler) setLightRemovals(r *storage.LightRemovals) {
	c.mu.Lock()
	c.lightRemovals = r
	c.mu.Unlock()
	c.checkpoint(true)
}

// nextLightPart is the part the next light update reads: the one after the part
// of the newest light record in history, wrapping at the end of the rotation.
// Full crawls in between are skipped, and a rotation of another size than the
// one the record has (LIGHT_CRAWL_WEEKS changed), or no light record at all,
// starts again at part zero.
func nextLightPart(history []models.CrawlRecord, parts int) int {
	for i := len(history) - 1; i >= 0; i-- {
		r := history[i]
		if r.Mode != models.CrawlModeLight {
			continue
		}
		if r.Parts != parts || r.Part < 0 || r.Part >= parts {
			return 0
		}
		return (r.Part + 1) % parts
	}
	return 0
}
