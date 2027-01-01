package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"itchgrep/internal/listings"
	"itchgrep/internal/logging"
	"itchgrep/internal/spool"
	"itchgrep/internal/storage"
)

// listingsCheckEvery is how often the scheduled self-check reads listings.dat
// end to end. It is one sequential read of a file about the size of assets.json,
// so it is cheap beside a crawl, and a damaged file otherwise stays damaged until
// a page happens to need the bad record.
var listingsCheckEvery = 6 * time.Hour

// listingsRetryAfter is how long a listings.dat that a rebuild could not make
// usable is left alone while the data is unchanged. The rebuild takes minutes and
// would give the same file again: a list the format cannot hold (an id that is
// not a number) is the usual reason.
var listingsRetryAfter = 24 * time.Hour

// listingsCheckNotBefore is when the scheduled check next looks.
var listingsCheckNotBefore time.Time

// listingsProblem says why the listings.dat published beside the index in dir
// cannot be used, or "" when it can: present, readable end to end with every
// checksum good (a stream, so little memory), and written by the same build as
// the index (the build id and count in listings.build, written with it).
func listingsProblem(dir string) string {
	path := filepath.Join(dir, listings.FileName)
	want, wantN, berr := storage.ReadListingsBuild(dir)
	_, serr := os.Stat(path)
	if errors.Is(berr, storage.ErrListingsUnsupported) {
		// A list the format cannot hold has no listings.dat on purpose, and
		// rebuilding it would give the same answer.
		if serr == nil {
			return "there is a " + listings.FileName + " beside an index that says it has none"
		}
		return ""
	}
	if serr != nil {
		if errors.Is(serr, fs.ErrNotExist) {
			return "there is no " + listings.FileName
		}
		return serr.Error()
	}
	id, n, err := listings.Check(path)
	if err != nil {
		return err.Error()
	}
	if berr != nil {
		return fmt.Sprintf("the index records no build for it (%v)", berr)
	}
	if id != want || n != wantN {
		return fmt.Sprintf("it is from build %s with %d listings, the index's is %s with %d", id, n, want, wantN)
	}
	// A details file that was written with this build and is gone is damage: the
	// page details would be off until the next publish. Only a build that wrote one
	// says so (listings.build), so today's files, which have none, are not tripped,
	// and a rebuild that writes no details file records none, so this is asked once.
	if storage.ListingsBuildHasDetails(dir) {
		if _, err := os.Stat(filepath.Join(dir, listings.DetailsFileName)); errors.Is(err, fs.ErrNotExist) {
			return "there is no " + listings.DetailsFileName + " though the index's build wrote one"
		}
	}
	return ""
}

// publishedData names the published assets.json by size and time, for the guard.
func publishedData() string {
	fi, err := os.Stat(filepath.Join(storage.Dir(), storage.DataFileName))
	if err != nil {
		return "none"
	}
	return fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())
}

// errCrawlBusy is what checkListings returns when it found a problem and a crawl,
// a games publish or a game details rebuild holds the crawl guard, so that the
// repair waits for the next look and does not stop them.
var errCrawlBusy = errors.New("a crawl or rebuild is running")

// checkListings repairs the published listings.dat when it is not usable: it
// rebuilds the index from assets.json, which writes a new listings.dat with it,
// and rewrites assets.json last so that a running webserver notices and loads
// the new files. A data directory from before listings.dat existed has none,
// and gets one this way. wait is how long to wait for the publish lock (zero is
// storage.PublishLockWait).
//
// The look itself only reads, and holds neither the crawl guard nor the publish
// lock: the guard is taken for a rebuild only, and when it is let go a game
// details stage that stepped aside for it is started again. The repair is the
// stale-marker repair's own path (rebuildPublished with the marker, then
// PutAssets, then the marker is cleared), so a repair that stops between the two
// writes is finished by the next start and a running webserver is told.
//
// It does nothing for a fresh volume. It is not repeated without end: each
// attempt is written to disk before the rebuild starts (storage.ListingsRepair),
// one that fails or is killed still counts, and after maxIndexStaleAttempts the
// check leaves the file alone until assets.json changes (the count starts again)
// or a day has passed. A rebuild that finishes and still leaves an unusable file
// uses up the attempts at once.
func checkListings(wait time.Duration) error {
	if _, err := storage.GetAssetsUpdateTime(); err != nil {
		return nil
	}
	dir := storage.IndexPath()
	if _, err := os.Stat(dir); err != nil {
		// No index to hold one; the index checks have their own repair.
		return nil
	}
	if listingsProblem(dir) == "" {
		if rec := storage.ReadListingsRepair(); rec != (storage.ListingsRepair{}) {
			if err := storage.ClearListingsRepair(); err != nil {
				logging.Warning("Could not remove the %s record: %v", storage.ListingsRepairFileName, err)
			}
		}
		return nil
	}
	if listingsRepairExhausted() {
		return nil
	}
	if !scrapeInProgress.CompareAndSwap(false, true) {
		return errCrawlBusy
	}
	err := repairListings(dir, wait)
	scrapeInProgress.Store(false)
	// A game details stage that stepped aside for this repair asks to be started
	// again, and nothing else would.
	startPendingGameTags()
	return err
}

// listingsRepairExhausted reports whether the attempts recorded for the data as
// it is now have used up maxIndexStaleAttempts and a day has not passed since.
func listingsRepairExhausted() bool {
	rec := storage.ReadListingsRepair()
	if rec.Data != publishedData() || rec.Attempts < maxIndexStaleAttempts {
		return false
	}
	return time.Since(rec.Last) < listingsRetryAfter
}

// repairListings is the rebuild itself, under the publish lock, with the crawl
// guard held by the caller.
func repairListings(dir string, wait time.Duration) error {
	unlock, err := storage.LockPublish("listings repair", wait)
	if err != nil {
		return fmt.Errorf("storage.LockPublish: %w", err)
	}
	defer unlock()
	// A publish that ran while the lock was awaited has replaced the files.
	problem := listingsProblem(dir)
	if problem == "" {
		return nil
	}

	rec := storage.ReadListingsRepair()
	if rec.Data != publishedData() || (rec.Attempts >= maxIndexStaleAttempts && time.Since(rec.Last) >= listingsRetryAfter) {
		rec = storage.ListingsRepair{Data: publishedData()}
	}
	base := rec
	rec.Attempts++
	rec.Last = time.Now()
	if err := storage.WriteListingsRepair(rec); err != nil {
		logging.Warning("Could not record the repair attempt in %s: %v", storage.ListingsRepairFileName, err)
	}

	logging.Info("The published %s cannot be used (%s); rebuilding the index from assets.json (attempt %d of %d) - this takes minutes, the webserver keeps serving the old data meanwhile", listings.FileName, problem, rec.Attempts, maxIndexStaleAttempts)
	// The index is rebuilt under the stale marker, and assets.json is rewritten
	// from the same temporary file (ADR 0015): the list is read once, with its
	// authors cleaned as every writer of assets.json does, and never held.
	if err := rebuildFromPublished(true, true); err != nil {
		if errors.Is(err, spool.ErrNoSpace) {
			// Refused for lack of room before anything was published: not an
			// attempt, so the record goes back to what it was and the repair is
			// tried again when there is room.
			var rerr error
			if base.Attempts == 0 {
				rerr = storage.ClearListingsRepair()
			} else {
				rerr = storage.WriteListingsRepair(base)
			}
			if rerr != nil {
				logging.Warning("Could not take back the repair attempt in %s: %v", storage.ListingsRepairFileName, rerr)
			}
		}
		return fmt.Errorf("rebuildPublished: %w", err)
	}
	// assets.json has a new time now; the attempts carry over to it, so that
	// they are not mistaken for attempts against data that changed.
	rec.Data = publishedData()
	if err := storage.WriteListingsRepair(rec); err != nil {
		logging.Warning("Could not record the repair attempt in %s: %v", storage.ListingsRepairFileName, err)
	}
	clearIndexStaleMarker()
	if problem = listingsProblem(dir); problem != "" {
		rec.Attempts = maxIndexStaleAttempts
		_ = storage.WriteListingsRepair(rec)
		logging.Error("The rebuilt index still has no usable %s (%s); not trying again until the published data changes or %s have passed", listings.FileName, problem, listingsRetryAfter)
		return nil
	}
	_ = storage.ClearListingsRepair()
	logging.Info("Rebuilt %s", listings.FileName)
	return nil
}

// checkListingsAtStart is the check selfHealIndexFormat makes at start, which
// also sets back the scheduled one so that it does not look again 30 seconds
// later.
func checkListingsAtStart() error {
	err := checkListings(0)
	listingsCheckNotBefore = time.Now().Add(listingsCheckEvery)
	return err
}

// checkListingsIfDue is checkListings on the scheduler's side, every
// listingsCheckEvery. It does not wait for a crawl to end to look, only to
// rebuild, and tries again a minute later when it found one running.
func checkListingsIfDue() {
	if time.Now().Before(listingsCheckNotBefore) {
		return
	}
	listingsCheckNotBefore = time.Now().Add(listingsCheckEvery)
	switch err := checkListings(indexRepairLockWait); {
	case errors.Is(err, errCrawlBusy):
		listingsCheckNotBefore = time.Now().Add(listingsBusyRetry)
	case errors.Is(err, spool.ErrNoSpace):
		listingsCheckNotBefore = time.Now().Add(noSpaceRetryAfter)
		logNoSpaceRefusal(listings.FileName+" repair", err)
	case err != nil:
		listingsCheckNotBefore = time.Now().Add(indexRepairRetryAfter)
		logging.Error("The scheduled %s check failed, trying again in %s: %v", listings.FileName, indexRepairRetryAfter, err)
	}
}

// listingsBusyRetry is how long the scheduled check waits when a repair was due
// and a crawl held the crawl guard.
var listingsBusyRetry = time.Minute
