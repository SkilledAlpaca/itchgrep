package main

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
)

// The daily new-listings read (ADR 0018). itch.io's newest list stops at 200 pages,
// about a day and a half of new games and five days of new assets, so a weekly
// read of it cannot see most new games. A daily read of the newest view of the
// games and of the assets, back to where the last one stopped, stores what it
// finds in catalog.db and publishes nothing; the weekly light update publishes it,
// adds the newest view of every game tag, and checks the result.

const (
	// dailyEvery is how often the scheduler runs a daily read, counted from the
	// last complete one.
	dailyEvery = 24 * time.Hour

	// dailyRetryAfter is how long a daily read waits after one that did not
	// complete, so a refusing site is not asked again at every scheduler check.
	dailyRetryAfter = 6 * time.Hour

	// weeklyCheckPublishedPercent and weeklyCheckUntaggedPercent are the limits of
	// the weekly check: under the first the publish missed new listings the daily
	// reads found, and over the second too many of them have no tags.
	weeklyCheckPublishedPercent = 98
	weeklyCheckUntaggedPercent  = 20

	// weeklyCheckDailyDays is how many days may pass since the last complete daily
	// read before the weekly check warns.
	weeklyCheckDailyDays = 2

	// dailyStopBatches is how many batches of pages in a row must have a median id
	// under a daily view's mark before the walk stops. One batch of late drafts, which
	// carry old ids, can sit among new listings and look like the mark.
	dailyStopBatches = 2
)

// weeklyGameTagPages is the most pages the weekly newest views of the game tags
// read in one light run. It is a budget of its own: GAMES_MAX_PAGES bounds the
// popular sample and is not touched. A variable so a test can lower it.
var weeklyGameTagPages int64 = 12000

// dailyViews are the newest views a daily read walks, by the key of their mark in
// the daily state.
var dailyViews = []fetcher.Catalog{fetcher.CatalogGames, fetcher.CatalogAssets}

func dailyViewKeys() []string {
	keys := make([]string, len(dailyViews))
	for i, v := range dailyViews {
		keys[i] = string(v)
	}
	return keys
}

// dailyEnabled says whether the daily reads, the weekly game tag views and the
// weekly check are on. They are part of the light crawl: with LIGHT_CRAWL off
// nothing here runs.
func dailyEnabled(cfg crawlConfig) bool { return cfg.lightCrawl && cfg.dailyNew }

// The network steps of the daily features, variables so a test makes no request.
var (
	lightDaily     = realDailyRead
	lightGameViews = realGameTagViews // func(*crawler, time.Time) gameTagViewsResult
)

// dailyDue says whether a daily read is due at now: the last complete read of
// both views is a day old or older, and a read that did not complete was not
// tried in the last six hours. A state that was never written is due.
func dailyDue(s storage.DailyState, now time.Time) bool {
	if last := s.LastComplete(dailyViewKeys()...); !last.IsZero() && now.Sub(last) < dailyEvery {
		return false
	}
	if !s.TriedAt.IsZero() && now.Sub(s.TriedAt) < dailyRetryAfter {
		return false
	}
	return true
}

// dailyIsDue is dailyDue for the scheduler: false at once when the daily reads
// are off, without reading the state.
func dailyIsDue(cfg crawlConfig, now time.Time) bool {
	if !dailyEnabled(cfg) {
		return false
	}
	s, _ := storage.GetDaily()
	return dailyDue(s, now)
}

// decideTickAction is decideCrawlAction with the daily read: a crawl that is due
// goes first, and does the daily read as its first step, so the daily read runs
// alone only when nothing else is due. daily is false when the reads are off or not due.
func decideTickAction(hasData bool, age, interval time.Duration, daily bool) crawlAction {
	if action := decideCrawlAction(hasData, age, interval); action != actionNone {
		return action
	}
	if hasData && daily {
		return actionDaily
	}
	return actionNone
}

// runScheduledDaily is the scheduler's daily read. It waits for the read as the
// scheduler waits for a crawl. A catalog scan that holds the catalog is not a
// failure: the read waits for the next check, and says so at most every
// busyWarnEvery. No failure of the read is the scheduler's to back off from.
func runScheduledDaily(busyLogged *time.Time) {
	done := make(chan error, 1)
	if !startScrapeWith(fetchAndStoreDaily, func(err error) { done <- err }) {
		return
	}
	err := <-done
	switch {
	case err == nil:
	case err == errCatalogBusy:
		if now := time.Now(); busyLogged.IsZero() || now.Sub(*busyLogged) >= busyWarnEvery {
			*busyLogged = now
			logging.Info("Daily read: a catalog scan holds the catalog; trying again at the next check")
		}
	default:
		logging.Error("Daily read failed: %v", err)
	}
}

// fetchAndStoreDaily is a daily read on its own: it holds the catalog scan lock for
// its length, as a light run does, and never touches the published data. A read
// that does not complete is logged and is not an error.
func fetchAndStoreDaily() error {
	if err := storage.EnsureWritable(); err != nil {
		return fmt.Errorf("storage.EnsureWritable: %w", err)
	}
	unlock, ok, err := storage.LockCatalogScan()
	if err != nil {
		return fmt.Errorf("storage.LockCatalogScan: %w", err)
	}
	if !ok {
		return errCatalogBusy
	}
	defer unlock()
	lightDaily(time.Now())
	return nil
}

// dailyResult is what a daily read brought back.
type dailyResult struct {
	// views holds what each view's read did, by the key of its mark.
	views map[string]dailyViewResult
}

// dailyViewResult is one view's part of a daily read.
type dailyViewResult struct {
	pages    int64
	listings int
	added    int
	// complete says the view was read without a failed page, its listings are
	// stored, and its mark moved.
	complete bool
}

// complete says every view was read completely.
func (r dailyResult) complete() bool {
	for _, v := range dailyViews {
		if !r.views[string(v)].complete {
			return false
		}
	}
	return true
}

// realDailyRead walks the newest view of the games and of the assets, back to each
// view's mark, and stores what it finds in the catalog. The mark and the time of a
// view move only after its listings are stored, and only when no page of it failed,
// so a failed view is read again from the old mark and covers the gap. It makes no
// index build, holds one view (at most 7,200 listings) in memory at a time, and
// never fails: what went wrong is in the log and in the result.
func realDailyRead(now time.Time) dailyResult {
	res := dailyResult{views: map[string]dailyViewResult{}}
	state, _ := storage.GetDaily()
	finish := func() {
		state.TriedAt = now
		if err := storage.PutDaily(state); err != nil {
			logging.Warning("Daily read: the marks could not be saved, the next read starts from the old ones: %v", err)
		}
	}
	defer finish()

	cfg := loadCrawlConfig()
	_, itemsPerPage, err := lightProbe(context.Background())
	if err != nil {
		logging.Error("Daily read: could not size a browse page, nothing is read: %v", err)
		return res
	}
	for _, cat := range dailyViews {
		key := string(cat)
		mark := state.Views[key].Mark
		v, first := readDailyView(cfg, itemsPerPage, cat, mark, now)
		res.views[key] = v
		if !v.complete {
			continue
		}
		if state.Views == nil {
			state.Views = map[string]storage.DailyView{}
		}
		state.Views[key] = storage.DailyView{Mark: first, At: now}
		if err := storage.PutDaily(state); err != nil {
			logging.Warning("Daily read: the mark of %s could not be saved, the next read starts from the old one: %v", key, err)
		}
	}
	logging.Info("Daily read: %s", describeDaily(res))
	return res
}

// describeDaily is the one log line of a daily read.
func describeDaily(r dailyResult) string {
	var parts []string
	for _, v := range dailyViews {
		x := r.views[string(v)]
		state := "complete"
		if !x.complete {
			state = "not complete, its mark stays"
		}
		share := 0
		if x.listings > 0 {
			share = x.added * 100 / x.listings
		}
		parts = append(parts, fmt.Sprintf("%s: %d pages, %d listings, %d new (%d%%), %s", v.Path(), x.pages, x.listings, x.added, share, state))
	}
	return strings.Join(parts, "; ")
}

// readDailyView reads one newest view and stores its listings. first is the median
// id of page 1, the view's next mark; complete says the mark may move to it.
func readDailyView(cfg crawlConfig, itemsPerPage int64, cat fetcher.Catalog, mark uint64, now time.Time) (res dailyViewResult, first uint64) {
	s := fetcher.Slice{Catalog: cat, Sort: fetcher.SortNewest, Count: fetcher.MaxPagesPerView * itemsPerPage, StopBelowID: mark}
	c := newCrawler(cfg, cat, itemsPerPage, s.Count, 0, 1)
	w := c.runNewestSliceStop(s, dailyStopBatches)
	res.pages = c.pagesFetched.Load()
	res.listings = len(c.assets)
	first = c.newestFirstPageMedian()

	if med, ignored := newestSortIgnored(first, mark); ignored {
		logging.Warning("Daily read of %s: page 1 has median id %d, below the last read's %d: the site seems to ignore the newest sort. Nothing is stored and the mark stays.", cat.Path(), med, mark)
		return res, 0
	}
	switch {
	case w.passedMark || w.exhausted:
	case w.finished && mark > 0:
		logging.Warning("Daily read of %s: page %d was reached without passing the mark %d, so listings may have been missed; the sitemap read finds them once it lists them, and a manual catalog-scan can then read them", cat.Path(), s.PagesToFetch(itemsPerPage), mark)
	}

	recs := browseRecords(c.assets)
	var storeErr error
	if len(recs) > 0 {
		storeErr = storage.WithCatalog(func(cl *storage.Catalog) error {
			var err error
			res.added, _, err = cl.PutSighted(recs, now)
			return err
		})
		if storeErr != nil {
			logging.Error("Daily read of %s: the %d listings could not be stored: %v", cat.Path(), len(recs), storeErr)
		}
	}
	switch {
	case storeErr != nil:
	case w.failedPages > 0 || c.halted():
		logging.Warning("Daily read of %s: %d pages did not read%s; the mark stays so the next read covers the gap", cat.Path(), w.failedPages, haltedSuffix(c))
	case first == 0:
		logging.Warning("Daily read of %s: no listing with an id came back, the mark stays", cat.Path())
	default:
		res.complete = true
	}
	return res, first
}

func haltedSuffix(c *crawler) string {
	if c.halted() {
		return " (" + c.haltReason() + ")"
	}
	return ""
}

// gameTagViewsResult is what the weekly newest views of the game tags did.
type gameTagViewsResult struct {
	views, doneBefore int
	pages, listings   int64
	added             int
	budgetReached     bool
	// complete says every known tag's view was read and stored, so the mark moved.
	complete bool
}

// weeklyViewTags is the games tags the tag cache holds, the biggest first.
func weeklyViewTags() []models.Tag {
	all, _, err := storage.GetTags()
	if err != nil {
		return nil
	}
	var tags []models.Tag
	for _, t := range all {
		if t.Slug != "" && models.ValidTagSlug(t.Slug) && tagInCatalog(t, fetcher.CatalogGames) {
			tags = append(tags, t)
		}
	}
	sort.SliceStable(tags, func(i, j int) bool {
		if tags[i].Count != tags[j].Count {
			return tags[i].Count > tags[j].Count
		}
		return tags[i].Slug < tags[j].Slug
	})
	return tags
}

// lastTried is when a tag view was last tried. A state saved before the try time
// existed holds only the complete time, which stands in for it.
func lastTried(v storage.DailyView) time.Time {
	if !v.Tried.IsZero() {
		return v.Tried
	}
	return v.At
}

// realGameTagViews reads the newest view of every known game tag, back to the mark
// of the last complete weekly read, and stores each listing with the tag it was
// seen under (the catalog unites a listing's tags across views). A view that is
// finished is kept in the light checkpoint's done set. The pages come from a budget
// of their own, weeklyGameTagPages for the whole run, kept in the checkpoint too.
//
// Every tag has a mark of its own (storage.DailyState.Tags): the median id of page 1
// of that tag's view at the last read of it that was complete and stored, and the
// view stops where it passes that mark. With no mark a view reads
// fetcher.LightNoMarkPages pages. The mark moves when its view is stored, and to the
// value of the read that covered it, so a failed view keeps its mark and the others
// are not held back, and a restart that reads a view again can only read less. The
// tags are read the longest untried first (never-tried ones before all, and a try
// that failed counts), so a tag the budget did not reach is the first in the next
// run, and a tag that keeps failing does not hold the healthy ones up.
//
// The checkpoint is written at its usual interval and once at the end: it holds
// every asset of the light run, so writing it after every view would write gigabytes
// a week. A restart between two writes reads some finished views again, and stops
// at their marks.
func realGameTagViews(c *crawler, now time.Time) gameTagViewsResult {
	var res gameTagViewsResult
	tags := weeklyViewTags()
	if len(tags) == 0 {
		logging.Info("Weekly game tag views: no game tags are known, so none is read")
		return res
	}
	state, _ := storage.GetDaily()
	sort.SliceStable(tags, func(i, j int) bool {
		ai, aj := lastTried(state.Tags[tags[i].Slug]), lastTried(state.Tags[tags[j].Slug])
		if !ai.Equal(aj) {
			return ai.Before(aj)
		}
		return false
	})
	noteTry := func(slug string, complete bool, mark uint64) {
		if state.Tags == nil {
			state.Tags = map[string]storage.DailyView{}
		}
		v := state.Tags[slug]
		v.Tried = now
		if complete {
			v.At = now
			if mark > 0 {
				v.Mark = mark
			}
		}
		state.Tags[slug] = v
		if err := storage.PutDaily(state); err != nil {
			logging.Warning("Weekly game tag views: the state of the tag %s could not be saved, the next run reads it from the old one: %v", slug, err)
		}
	}
	ipp := c.itemsPerPage
	cfg := c.cfg
	incomplete := false
	failedRow := 0
	defer c.checkpoint(true)

	for _, t := range tags {
		s := fetcher.Slice{Catalog: fetcher.CatalogGames, Sort: fetcher.SortNewest, Tags: []string{t.Slug}, Count: t.Count}
		if s.Count <= 0 {
			s.Count = fetcher.MaxPagesPerView * ipp
		}
		mark := state.Tags[t.Slug].Mark
		if mark > 0 {
			s.StopBelowID = mark
		} else {
			s.PageCap = fetcher.LightNoMarkPages
		}
		label := s.Label()
		c.mu.Lock()
		_, done := c.doneSlices[label]
		spent := c.gameTagPages
		c.mu.Unlock()
		if done {
			res.doneBefore++
			continue
		}
		left := weeklyGameTagPages - spent
		if left <= 0 {
			res.budgetReached = true
			break
		}

		// A view that would pass the budget is cut at it, so the run never reads more
		// than weeklyGameTagPages, and is read again by the next run.
		capped := s.PagesToFetch(ipp) > left
		if capped {
			s.PageCap = left
		}
		v := newCrawler(cfg, fetcher.CatalogGames, ipp, s.Count, 0, 1)
		// The failed batches of one view count on in the next, so a site that refuses
		// every page stops the walk after maxFailedBatches in a row, and not after that
		// many in each of the 1,700 views.
		v.failedBatches = failedRow
		w := v.runNewestSlice(s)
		failedRow = v.failedBatches
		pages := v.pagesFetched.Load()
		first := v.firstPageMedian()
		recs := make([]storage.CatalogRecord, 0, len(v.assets))
		for i := range v.assets {
			a := v.assets[i]
			a.Tags = s.Tags
			recs = append(recs, browseRecord(&a))
		}
		var added int
		storeErr := storage.WithCatalog(func(cl *storage.Catalog) error {
			var err error
			added, _, err = cl.PutSighted(recs, now)
			return err
		})
		res.pages += pages
		res.listings += int64(len(recs))
		res.added += added

		c.mu.Lock()
		c.gameTagPages += pages
		c.mu.Unlock()
		res.views++
		switch {
		case storeErr != nil:
			logging.Error("Weekly game tag views: the listings of %s could not be stored: %v", label, storeErr)
			incomplete = true
			noteTry(t.Slug, false, 0)
		case capped && w.finished:
			res.budgetReached = true
			incomplete = true
		case w.failedPages > 0 || v.halted():
			logging.Warning("Weekly game tag views: %d pages of %s did not read%s; the view is read again by the next run", w.failedPages, label, haltedSuffix(v))
			incomplete = true
			noteTry(t.Slug, false, 0)
		default:
			// Only a view cut at the 200-page limit can hide listings: a short tag that
			// ends at its last page has been read to its end.
			if w.finished && mark > 0 && s.PagesToFetch(ipp) >= fetcher.MaxPagesPerView {
				logging.Warning("Weekly game tag views: %s reached its last page (%d) without passing its mark %d, so listings may have been missed; the sitemap read finds them once it lists them, and a manual catalog-scan can then read them", label, s.PagesToFetch(ipp), mark)
			}
			// The mark is saved before the view counts as done, so a restart between
			// the two reads the view again from a mark that already covers it.
			noteTry(t.Slug, first > 0, first)
			c.mu.Lock()
			c.doneSlices[label] = struct{}{}
			c.mu.Unlock()
		}
		c.checkpoint(false)
		if storeErr != nil || v.failedTooOften() || res.budgetReached {
			break
		}
	}
	if res.budgetReached {
		logging.Warning("Weekly game tag views: the budget of %d pages was reached; the views that remain are read by a later run, longest untried first", weeklyGameTagPages)
	}
	res.complete = !incomplete && !res.budgetReached
	logging.Info("Weekly game tag views: %d tags, %d read now and %d already done, %d pages, %d listings (%d new), complete: %t",
		len(tags), res.views, res.doneBefore, res.pages, res.listings, res.added, res.complete)
	return res
}

// storedNewAssets is the assets a daily or weekly browse read found that the
// published list does not hold and this run did not see: they join the weekly
// list through the same merge as a sighted asset, behind every asset the root view
// ranked (the rank rank). An asset that only the full catalog scan knows (Found is
// zero) stays out, as does one the sitemap listed once and has since dropped. A
// catalog that is missing or cannot be read adds none.
func storedNewAssets(published, sighted []models.Asset, rank int64, games *idSet, drop map[string]struct{}) []models.Asset {
	if !storage.CatalogExists() {
		return nil
	}
	known := make(map[string]struct{}, len(published)+len(sighted))
	for i := range published {
		known[published[i].GameId] = struct{}{}
	}
	for i := range sighted {
		known[sighted[i].GameId] = struct{}{}
	}
	c, err := storage.OpenCatalogReadOnly()
	if err != nil {
		logging.Warning("Weekly update: the catalog could not be read, the stored new assets are not added: %v", err)
		return nil
	}
	defer c.Close()
	meta, err := c.Meta()
	if err != nil {
		logging.Warning("Weekly update: the catalog could not be read, the stored new assets are not added: %v", err)
		return nil
	}
	var out []models.Asset
	category := string(fetcher.CatalogAssets)
	err = c.EachRecordLinked(func(rec storage.CatalogRecord, inSitemap, hasLink bool) error {
		if !rec.IsFound() || rec.Outcome != storage.CatalogOK || rec.Recheck || rec.Category != category || rec.Title == "" {
			return nil
		}
		if !inSitemap && !meta.FoundCountsAsListed(rec, hasLink) {
			return nil
		}
		id, ok := numericID(rec.ID)
		if !ok {
			return nil
		}
		if games != nil && games.has(id) {
			return nil
		}
		if _, ok := fetcher.ValidGameLink(rec.Link); !ok {
			return nil
		}
		if _, removed := drop[rec.ID]; removed {
			return nil
		}
		if _, dup := known[rec.ID]; dup {
			return nil
		}
		known[rec.ID] = struct{}{}
		out = append(out, models.Asset{
			GameId: rec.ID, Title: rec.Title, Author: rec.Author, Description: rec.Description, Link: rec.Link, ThumbUrl: rec.Thumb,
			Tags: strings.Fields(rec.Slugs), Price: rec.Price, PayWhatYouWant: rec.PayWhatYouWant,
			InvPopularity: rank, Kind: models.KindAssets,
		})
		return nil
	})
	if err != nil {
		logging.Warning("Weekly update: reading the catalog failed, the stored new assets are not added: %v", err)
		return nil
	}
	if len(out) > 0 {
		logging.Info("Weekly update: %d assets the daily reads found are added to the list", len(out))
	}
	return out
}

// clearRemovedFound clears the found mark of the assets a light run removed.
//
// A removed asset keeps its record in the catalog, and the mark is what would add it
// again at the next run, since the sitemap may never have listed it. Clearing it
// leaves the record; only a browse read that shows the listing again finds it again.
func clearRemovedFound(prev []models.Asset, drop map[string]struct{}) {
	if len(drop) == 0 || !storage.CatalogExists() {
		return
	}
	var links []string
	for i := range prev {
		if _, ok := drop[prev[i].GameId]; ok && prev[i].Link != "" {
			links = append(links, prev[i].Link)
		}
	}
	if len(links) == 0 {
		return
	}
	err := storage.WithCatalog(func(c *storage.Catalog) error {
		n, err := c.ClearFound(links)
		if n > 0 {
			logging.Info("Light crawl: %d removed assets are no longer marked as found, so they are not added again", n)
		}
		return err
	})
	if err != nil {
		logging.Warning("Light crawl: the found marks of the removed assets could not be cleared, they may be added again: %v", err)
	}
}

// checkInput is what the weekly check compares.
type checkInput struct {
	now          time.Time
	assets       lightMergeStats
	assetsBefore int
	gamesBefore  int
	// gamesIDs holds the numeric ids of the games published before the run.
	gamesIDs *idSet
}

// weeklyCheck compares the published data with what the run started from and with
// what the daily reads found, logs the result and its warnings, and returns it for
// the history record. It reads local data only (assets.json and catalog.db), and
// never fails: a warning is for the operator, and the gates that come before the
// publish are what keep a bad list out.
func weeklyCheck(in checkInput, state storage.DailyState) *models.WeeklyCheck {
	chk := &models.WeeklyCheck{
		AssetsBefore: int64(in.assetsBefore), AssetsAdded: int64(in.assets.added), AssetsRemoved: int64(in.assets.removed + in.assets.toGames),
		GamesBefore: int64(in.gamesBefore),
	}

	found := newIDSet(1 << 10)
	since := max(state.WeeklyAt.Unix(), 1)
	var foundN int64
	if storage.CatalogExists() {
		err := withCatalogReadOnly(func(c *storage.Catalog) error {
			return c.EachRecord(func(rec storage.CatalogRecord, _ bool) error {
				if rec.IsFound() && rec.Found >= since {
					if id, ok := numericID(rec.ID); ok && !found.add(id) {
						foundN++
					}
				}
				return nil
			})
		})
		if err != nil {
			logging.Warning("Weekly check: the catalog could not be read for the new listings: %v", err)
		}
	}
	chk.DailyFound = foundN

	published := newIDSet(max(in.assetsBefore+in.gamesBefore, 1<<16))
	var gamesMatched int64
	err := storage.StreamAssets(func(a *models.Asset) error {
		id, ok := numericID(a.GameId)
		if a.KindOrAsset() == models.KindGames {
			chk.GamesAfter++
			if ok && in.gamesIDs != nil && in.gamesIDs.has(id) {
				gamesMatched++
			}
		} else if a.IsAsset() {
			chk.AssetsAfter++
		}
		untagged := len(a.Tags) == 0
		if untagged {
			chk.Untagged++
		}
		if ok {
			published.add(id)
			if found.has(id) {
				chk.DailyPublished++
				if untagged {
					chk.UntaggedNew++
				}
			}
		}
		return nil
	})
	if err != nil {
		logging.Warning("Weekly check: the published list could not be read: %v", err)
	}
	if in.gamesIDs != nil {
		chk.GamesAdded = chk.GamesAfter - gamesMatched
		chk.GamesRemoved = int64(in.gamesIDs.n) - gamesMatched
	}

	if storage.CatalogExists() {
		err := withCatalogReadOnly(func(c *storage.Catalog) error {
			gaps, err := c.SitemapGaps(published.has)
			if len(gaps) > 0 {
				chk.SitemapGaps = make(map[string]int64, len(gaps))
				for k, v := range gaps {
					chk.SitemapGaps[k] = int64(v)
				}
			}
			return err
		})
		if err != nil {
			logging.Warning("Weekly check: the sitemap's links could not be compared with the published list: %v", err)
		}
	}

	if last := state.LastComplete(dailyViewKeys()...); last.IsZero() {
		chk.DailyNever = true
	} else {
		chk.DailyAgeHours = in.now.Sub(last).Hours()
	}

	warn := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		chk.Warnings = append(chk.Warnings, msg)
		logging.Warning("Weekly check: %s", msg)
	}
	if chk.DailyFound > 0 && chk.DailyPublished*100 < chk.DailyFound*weeklyCheckPublishedPercent {
		warn("only %d of the %d new listings the daily reads found are published (%.1f%%, under %d%%)",
			chk.DailyPublished, chk.DailyFound, 100*float64(chk.DailyPublished)/float64(chk.DailyFound), weeklyCheckPublishedPercent)
	}
	if chk.DailyPublished > 0 && chk.UntaggedNew*100 > chk.DailyPublished*weeklyCheckUntaggedPercent {
		warn("%d of the %d new published listings have no tags (%.1f%%, over %d%%)",
			chk.UntaggedNew, chk.DailyPublished, 100*float64(chk.UntaggedNew)/float64(chk.DailyPublished), weeklyCheckUntaggedPercent)
	}
	switch {
	case chk.DailyNever:
		warn("no complete daily read has ever finished")
	case chk.DailyAgeHours > weeklyCheckDailyDays*24:
		warn("the last complete daily read was %.1f days ago, over %d", chk.DailyAgeHours/24, weeklyCheckDailyDays)
	}

	logging.Info("Weekly check: assets %d -> %d (+%d, -%d); games %d -> %d (+%d, -%d); the daily reads found %d new listings and %d are published; %d published listings have no tags (%d of the new ones); sitemap links neither published nor queued: %s; last complete daily read: %s",
		chk.AssetsBefore, chk.AssetsAfter, chk.AssetsAdded, chk.AssetsRemoved, chk.GamesBefore, chk.GamesAfter, chk.GamesAdded, chk.GamesRemoved,
		chk.DailyFound, chk.DailyPublished, chk.Untagged, chk.UntaggedNew, describeGaps(chk.SitemapGaps), describeDailyAge(chk))
	return chk
}

func describeGaps(g map[string]int64) string {
	if len(g) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(g))
	for k := range g {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, g[k])
	}
	return strings.Join(parts, ", ")
}

func describeDailyAge(c *models.WeeklyCheck) string {
	if c.DailyNever {
		return "never"
	}
	return fmt.Sprintf("%.1f hours ago", c.DailyAgeHours)
}

// withCatalogReadOnly opens the catalog for reading, runs fn and closes it.
func withCatalogReadOnly(fn func(*storage.Catalog) error) error {
	c, err := storage.OpenCatalogReadOnly()
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(c)
}
