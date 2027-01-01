package main

import (
	"errors"
	"os"
	"sync"

	"itchgrep/internal/logging"
	"itchgrep/internal/spool"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
)

// The page details and the six more categories (ADR 0022).
//
// Details travel with the listings. Every publish gives each listing it writes
// the details the data holds for it: those already on the published list, and
// those the catalog has read, the later read winning. So a weekly crawl that
// knows nothing of details, a light run, a games publish, a rebuild and a
// catalog publish all keep what was published, with or without catalog.db.
//
// The categories (tools, books, comics, soundtracks, physical games, game mods)
// come from the catalog like the scanned games do, but only when catalog-publish
// is run with -categories. Every other publish carries the ones already published,
// as it carries the scanned games.

// detailCache keeps the table of the publish in progress. A run is one publish, so
// the first list of a run builds the table and the others of it share it. The
// table is held while a list writer of the run is open and released when the last
// one is finished or aborted (releaseDetails), so it does not stay in memory
// through the index build.
var detailCache struct {
	mu    sync.Mutex
	run   *spool.Run
	table *storage.DetailTable
	users int
	// catalogErr is why the catalog's details were left out, nil when they were
	// added or there is no catalog.
	catalogErr error
}

// detailsFor is the details table of the publish that run belongs to, and why the
// catalog's details were left out of it (nil when they were not). The caller holds
// the publish lock, so the published list and the catalog do not change under it.
// Every call is matched by one releaseDetails of the same run. The reason travels
// with the caller, as the table may be let go before the caller asks.
func detailsFor(run *spool.Run) (*storage.DetailTable, error, error) {
	detailCache.mu.Lock()
	defer detailCache.mu.Unlock()
	if detailCache.run == run && detailCache.table != nil {
		detailCache.users++
		return detailCache.table, detailCache.catalogErr, nil
	}
	detailCache.run, detailCache.table, detailCache.users, detailCache.catalogErr = nil, nil, 0, nil
	table, catalogErr, err := buildDetails()
	if err != nil {
		return nil, nil, err
	}
	detailCache.run, detailCache.table, detailCache.users, detailCache.catalogErr = run, table, 1, catalogErr
	return table, catalogErr, nil
}

// releaseDetails ends one use of the table of run; the last one drops it. A release
// for a run that does not hold the table (an earlier run's) leaves it alone.
func releaseDetails(run *spool.Run) {
	detailCache.mu.Lock()
	defer detailCache.mu.Unlock()
	if detailCache.run != run {
		return
	}
	if detailCache.users--; detailCache.users <= 0 {
		detailCache.run, detailCache.table, detailCache.users, detailCache.catalogErr = nil, nil, 0, nil
	}
}

// buildDetailTable is buildDetails for a caller that does not need to know why the
// catalog was left out.
func buildDetailTable() (*storage.DetailTable, error) {
	table, _, err := buildDetails()
	return table, err
}

// publishedDetails is a table of the details the published list holds, not
// finished.
//
// A missing published list is a first publish. Only a published list that is
// there and cannot be read is an error, because publishing without it would drop
// every detail.
func publishedDetails() (*storage.DetailTable, error) {
	table := storage.NewDetailTable()
	err := storage.StreamAssets(func(a *models.Asset) error {
		if a.HasDetails() {
			if id, ok := numericID(a.GameId); ok {
				table.Add(id, 0, a)
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return table, nil
}

// buildDetails reads the details of the published list and of the catalog.
//
// A catalog that is missing is left out, and so is one that cannot be read, at
// the open or at any page of it: that is logged, the partly filled table is
// dropped and the table is made again from the published list alone, so the
// details already published are kept as they are, which is the safe reading. The
// second result says why the catalog was left out.
func buildDetails() (table *storage.DetailTable, catalogErr, err error) {
	table, err = publishedDetails()
	if err != nil {
		return nil, nil, err
	}
	c, err := storage.OpenCatalogReadOnly()
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		catalogErr = err
	default:
		catalogErr = addCatalogDetails(c, table)
		c.Close()
		if catalogErr != nil {
			table, err = publishedDetails()
			if err != nil {
				return nil, nil, err
			}
		}
	}
	if catalogErr != nil {
		logging.Warning("The catalog cannot be read (%v); this publish keeps the page details already published and adds none", catalogErr)
	}
	table.Finish()
	return table, catalogErr, nil
}

// addCatalogDetails puts the details of every catalog record that has them in the
// table, read at the time of the page. Two passes: the first counts the engine
// and license names, which the second normalizes to the most common (see
// storage.DetailVocab).
func addCatalogDetails(c *storage.Catalog, table *storage.DetailTable) error {
	vocab := storage.NewDetailVocab()
	if err := c.EachRecord(func(rec storage.CatalogRecord, _ bool) error {
		if rec.HasDetails() && rec.Outcome == storage.CatalogOK {
			vocab.Count(rec)
		}
		return nil
	}); err != nil {
		return err
	}
	vocab.Freeze()
	return c.EachRecord(func(rec storage.CatalogRecord, _ bool) error {
		if rec.Outcome != storage.CatalogOK {
			return nil
		}
		id, ok := numericID(rec.ID)
		if !ok {
			return nil
		}
		if a, ok := vocab.Read(rec); ok {
			if rec.HasDetails() {
				table.Add(id, rec.At, &a)
			} else {
				table.AddDate(id, rec.At, a.Dated)
			}
		}
		return nil
	})
}

// carryCategories writes the categories the published list holds to list, as the
// weekly crawl and the games publish carry the scanned games. An id in taken (an
// asset or a game of this publish) or in skip (a scanned game of this publish)
// keeps its place, and the category listing is dropped. After catalog-publish
// -remove-scanned none are carried.
//
// A category listing the catalog now marks gone or noindex is dropped as a scanned
// game is, when the catalog can be read. The guard of the games applies: a
// category that would keep under half of what it holds is left whole and a warning
// says so, so a bad catalog cannot empty it.
func carryCategories(list *listWriter, taken map[string]struct{}, skip *idSet) (int, error) {
	removed := scannedGamesRemoved()
	var gone *idSet
	if !removed {
		gone = goneCategoryIDs()
	}
	var held, goneHeld [models.NumKinds - 2]int
	if gone != nil {
		_ = storage.StreamAssets(func(a *models.Asset) error {
			if a.IsMore() {
				k := models.KindIndex(a.Kind) - 2
				held[k]++
				if id, ok := numericID(a.GameId); ok && gone.has(id) {
					goneHeld[k]++
				}
			}
			return nil
		})
		for k := range held {
			if goneHeld[k] > 0 && (held[k]-goneHeld[k])*2 < held[k] {
				logging.Warning("The catalog marks %d of the %d published %s listings gone or noindex, which would leave under half: they are all kept", goneHeld[k], held[k], models.MoreKinds[k])
				goneHeld[k] = 0
			}
		}
	}
	carried, dropped, clashes, goneDropped := 0, 0, 0, 0
	err := storage.StreamAssets(func(a *models.Asset) error {
		if !a.IsMore() {
			return nil
		}
		if removed {
			dropped++
			return nil
		}
		if gone != nil && goneHeld[models.KindIndex(a.Kind)-2] > 0 {
			if id, ok := numericID(a.GameId); ok && gone.has(id) {
				goneDropped++
				return nil
			}
		}
		if _, clash := taken[a.GameId]; clash {
			clashes++
			return nil
		}
		if id, ok := numericID(a.GameId); ok && skip != nil && skip.has(id) {
			clashes++
			return nil
		}
		carried++
		return list.add(a)
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return carried, err
	}
	if clashes > 0 {
		logging.Warning("Dropping %d category listings whose id is also an asset's or a game's; that listing is kept", clashes)
	}
	if goneDropped > 0 {
		logging.Info("Dropping %d category listings the catalog marks gone or noindex", goneDropped)
	}
	if dropped > 0 {
		logging.Warning("The scanned games and categories were removed with catalog-publish -remove-scanned (%s): this publish drops the %d category listings it held", removedScannedPath(), dropped)
	}
	return carried, nil
}

// goneCategoryIDs is the ids of the catalog records of the six categories whose
// page is now gone or asks not to be indexed. It is nil when the catalog is
// missing or cannot be read (a warning says so for the second), when nothing is
// dropped.
func goneCategoryIDs() *idSet {
	c, err := storage.OpenCatalogReadOnly()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logging.Warning("The catalog cannot be read (%v); the category listings are carried as published", err)
		}
		return nil
	}
	defer c.Close()
	categories := map[string]bool{}
	for _, k := range models.MoreKinds {
		categories[categoryOf(k)] = true
	}
	gone := newIDSet(1 << 10)
	err = c.EachRecord(func(rec storage.CatalogRecord, _ bool) error {
		if (rec.Outcome == storage.CatalogGone || rec.Outcome == storage.CatalogNoIndex) && !rec.Recheck && categories[rec.Category] {
			if id, ok := numericID(rec.ID); ok {
				gone.add(id)
			}
		}
		return nil
	})
	if err != nil {
		logging.Warning("The catalog cannot be read (%v); the category listings are carried as published", err)
		return nil
	}
	return gone
}

// categoryRead is one category read from the catalog.
type categoryRead struct {
	kind string
	feed *scannedGames
}

// catalogCategories reads the six categories from the catalog, in the order of
// models.MoreKinds. previous is how many of each are published: a category the
// catalog yields under half as many of is refused as the scanned games are,
// unless allowFewer, and the error names it. An id that a game, an asset or an
// earlier category has is left out of the later ones (the shared sets).
func catalogCategories(run *spool.Run, taken map[string]struct{}, previous [models.NumKinds - 2]int, allowFewer bool, seenCount, seenBuild *idSet) ([]categoryRead, error) {
	var out []categoryRead
	for i, kind := range models.MoreKinds {
		feed, err := catalogScanned(run, taken, mergePolicy{kind: kind, previous: previous[i], allowFewer: allowFewer, seenCount: seenCount, seenBuild: seenBuild})
		if err != nil {
			for _, r := range out {
				r.feed.close()
			}
			return nil, err
		}
		out = append(out, categoryRead{kind: kind, feed: feed})
	}
	return out, nil
}
