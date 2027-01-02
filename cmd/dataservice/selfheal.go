package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"sync"
	"time"

	"itchgrep/internal/logging"
	"itchgrep/internal/spool"
	"itchgrep/internal/storage"

	"github.com/blevesearch/bleve/v2"
	bolterrors "go.etcd.io/bbolt/errors"
)

// maxIndexStaleAttempts is how many starts may try to repair a marked index
// before the marker is dropped. The marker is only a hint that the two files may
// disagree; a repair that fails three starts running fails for a reason a fourth
// attempt will not change, and every attempt costs minutes of rebuilding.
const maxIndexStaleAttempts = 3

// indexOpenLockTimeout bounds how long indexNeedsRebuild waits for the
// published index's bbolt lock before concluding someone else already holds
// it. Long enough that a slow disk does not misread as "in use"; short
// enough that a genuinely wedged open still returns well inside a human's
// patience for a startup log to say something.
//
// It is a variable so that the test of a held lock does not wait it out.
var indexOpenLockTimeout = "5s"

// selfHealIndexFormat is run once at startup, before scheduleCrawls starts
// its own loop. It exists for one deploy in particular: the move from bleve
// v1 (upsidedown/boltdb) to v2 (scorch) leaves production with an index on
// disk that this binary's bleve.Open cannot read at all - v2 registers no
// upsidedown reader - while assets.json is still fresh. Left alone,
// scheduleCrawls would see a recent publish and wait up to CRAWL_INTERVAL
// (as long as a week) before the next crawl fixed it, and the webserver would
// 503 the entire time. This closes that gap by rebuilding the index from
// what is already published, in minutes, without waiting for or triggering a
// fresh crawl.
//
// It also repairs an index left disagreeing with assets.json by a publish that
// failed half way (see publishGames), which is recorded as a marker file.
//
// It doubles as corruption recovery: bleve.Open fails the same way for a
// half-written index directory (killed mid-publish, a disk fault) as it does
// for a wrong-format one, and the fix is identical either way - rebuild from
// the last known-good assets.json.
func selfHealIndexFormat() error {
	if _, err := storage.GetAssetsUpdateTime(); err != nil {
		// Nothing has ever published on this volume. That is scheduleCrawls'
		// job - it starts the first crawl unconditionally - and there is no
		// assets.json here to rebuild an index from even if we wanted to.
		return nil
	}

	needsRebuild, reason := indexNeedsRebuild(storage.IndexPath())
	if !needsRebuild {
		// A publish that wrote its index and then could not write assets.json, and
		// could not repair that on the spot, left a marker, and so did a webserver
		// that could not open the index: the index opens fine here but is not
		// what is served.
		if err := repairMarkedIndex(0); err != nil {
			return err
		}
		return checkListingsAtStart()
	}

	logging.Info("Published index is unusable (%s); rebuilding as scorch from assets.json - this takes minutes, the webserver keeps serving the old data meanwhile", reason)
	if err := rebuildIndexFromPublishedData(); err != nil {
		return fmt.Errorf("rebuildIndexFromPublishedData: %w", err)
	}
	if storage.IndexMarkedStale() {
		if err := storage.ClearIndexStale(); err != nil {
			logging.Warning("Rebuilt the index but could not remove the %s marker; the next start will rebuild again: %v", storage.IndexStaleFileName, err)
		}
	}
	logging.Info("Self-heal rebuild complete")
	return nil
}

// indexMarkerCheckEvery is how often watchIndexMarker looks for the marker. One
// stat of one file, so it can be often: a webserver that could not open the
// index serves nothing until the repair, and the repair waits for this look.
var indexMarkerCheckEvery = 30 * time.Second

// indexRepairLockWait is how long the scheduled repair waits for the publish
// lock. A process holding it is publishing, and the marker is looked at again
// afterwards: its publish may well clear it.
var indexRepairLockWait = time.Minute

// indexRepairRetryAfter is how long the scheduled repair leaves a marker alone
// after a try that failed or found the publish lock busy.
var indexRepairRetryAfter = 5 * time.Minute

// indexRepairNotBefore is when the scheduled repair may try again. Only
// touched by the one goroutine running repairMarkedIndexIfDue.
var indexRepairNotBefore time.Time

// watchIndexMarker repairs a marked index from the scheduler's side while the
// process runs, not only at start: a webserver that could not open the index
// leaves the marker long after this process started.
func watchIndexMarker(ctx context.Context) {
	for sleepOrDone(ctx, indexMarkerCheckEvery) {
		repairMarkedIndexIfDue()
		checkListingsIfDue()
	}
}

// repairMarkedIndexIfDue repairs the index the marker names, unless a crawl, a
// games publish or a game details rebuild is running (they hold the crawl
// guard, and every writer holds the publish lock) or a try failed lately. It
// never repairs one marker twice: a repair that works clears the marker, and
// one that fails is retried after indexRepairRetryAfter, at most
// maxIndexStaleAttempts times in all (repairMarkedIndex).
func repairMarkedIndexIfDue() {
	if !storage.IndexMarkedStale() || time.Now().Before(indexRepairNotBefore) {
		return
	}
	if !scrapeInProgress.CompareAndSwap(false, true) {
		return
	}
	defer scrapeInProgress.Store(false)
	switch err := repairMarkedIndex(indexRepairLockWait); {
	case errors.Is(err, spool.ErrNoSpace):
		indexRepairNotBefore = time.Now().Add(noSpaceRetryAfter)
		logNoSpaceRefusal("index repair", err)
	case err != nil:
		indexRepairNotBefore = time.Now().Add(indexRepairRetryAfter)
		logging.Error("The scheduled index repair failed, trying again in %s: %v", indexRepairRetryAfter, err)
	}
}

// noSpaceRetryAfter is how long a scheduled repair that the disk refused is left
// alone. A refusal is cheap and does not count as an attempt, so it only waits
// for room to appear.
var noSpaceRetryAfter = 30 * time.Minute

// noSpaceLogEvery is how often a scheduled repair repeats the same refusal in
// the log: one line when it starts, then one every few hours while it lasts.
const noSpaceLogEvery = 6 * time.Hour

var (
	noSpaceLogMu   sync.Mutex
	noSpaceLogLast = map[string]time.Time{}
)

// logNoSpaceRefusal logs a repair that was refused for lack of disk space, as a
// warning, at most once every noSpaceLogEvery for each kind of repair.
func logNoSpaceRefusal(what string, err error) {
	noSpaceLogMu.Lock()
	defer noSpaceLogMu.Unlock()
	if last, ok := noSpaceLogLast[what]; ok && time.Since(last) < noSpaceLogEvery {
		return
	}
	noSpaceLogLast[what] = time.Now()
	logging.Warning("The scheduled %s was refused for lack of disk space and does not count as an attempt; trying again in %s, and saying so again in %s if it lasts: %v", what, noSpaceRetryAfter, noSpaceLogEvery, err)
}

// repairMarkedIndex rebuilds the index from the published assets.json when a
// marker says the two disagree or the webserver could not open the index. It
// does nothing without a marker. wait is how long to wait for the publish lock
// (zero is storage.PublishLockWait).
//
// It holds the publish lock and looks at the marker again under it: a publish
// that ran meanwhile has cleared it, or replaced the index the marker was about
// (storage.IndexStaleObsolete), and then there is nothing to repair. The index
// is published first and assets.json rewritten last, as in a rebuild-index, so a
// webserver that has data loaded notices (it watches assets.json's time) and
// reopens the index. assets.json's content is what it was and the crawl time
// does not come from it, so the "Last index" date does not move.
//
// A repair that keeps failing is not retried for ever: each try notes itself in
// the marker, and after maxIndexStaleAttempts the marker is dropped and the next
// crawl, which replaces both files, is what repairs it.
func repairMarkedIndex(wait time.Duration) error {
	if !storage.IndexMarkedStale() {
		return nil
	}
	unlock, err := storage.LockPublish("index repair", wait)
	if err != nil {
		return fmt.Errorf("storage.LockPublish: %w", err)
	}
	defer unlock()

	if !storage.IndexMarkedStale() {
		return nil
	}
	if storage.IndexStaleObsolete() {
		logging.Info("The %s marker is about an index that a publish has replaced since; dropping it", storage.IndexStaleFileName)
		clearIndexStaleMarker()
		return nil
	}
	attempts, err := storage.NoteIndexStaleAttempt()
	if err != nil {
		logging.Warning("Could not record the repair attempt in the %s marker: %v", storage.IndexStaleFileName, err)
	} else if attempts > maxIndexStaleAttempts {
		logging.Error("The index repair has been tried %d times and never finished; giving up on the %s marker until the next crawl replaces the index and assets.json", attempts-1, storage.IndexStaleFileName)
		clearIndexStaleMarker()
		return nil
	}

	logging.Info("The index and assets.json may disagree, or the webserver could not open the index (%s marker); rebuilding the index from assets.json - this takes minutes, the webserver keeps serving the old data meanwhile", storage.IndexStaleFileName)
	if err := rebuildFromPublished(false, true); err != nil {
		if errors.Is(err, spool.ErrNoSpace) {
			// Refused before anything was built or published: the disk is the
			// problem and not the repair, so the try does not count, and the marker
			// stays for when there is room.
			if uerr := storage.UndoIndexStaleAttempt(); uerr != nil {
				logging.Warning("Could not take back the repair attempt in the %s marker: %v", storage.IndexStaleFileName, uerr)
			}
		}
		return fmt.Errorf("rebuildPublished: %w", err)
	}
	clearIndexStaleMarker()
	logging.Info("Index repair complete")
	return nil
}

// indexNeedsRebuild reports whether the index at dir is something other than
// an openable scorch index, and why. It is the pure decision selfHealIndexFormat
// acts on, pulled out so it can be tested against a handful of directory
// fixtures without running bleve.New over real data.
//
// This must NEVER do a plain bleve.Open(dir) on the published index: the
// webserver holds it open for the life of its process (internal/cache/cache.go),
// and scorch's bbolt lock defaults to an indefinite wait - a second opener
// with no timeout blocks forever, taking scheduleCrawls and /trigger-fetch
// down with it.
//
// index_meta.json is checked first, off disk with no lock involved at all: a
// missing directory, an unreadable or unparseable meta file, or a
// non-"scorch" index_type all decide "rebuild" without ever touching bbolt -
// this alone covers a v1 upsidedown/boltdb index (which has no matching
// index_type this binary's registry understands the same way) and a
// half-written index directory.
//
// Only once the meta file itself claims to be a healthy scorch index is an
// actual open attempted, and even then with bolt_timeout set rather than
// bleve.Open's indefinite default. A timeout error means exactly one thing on
// this stack: the webserver already has the index open, which proves it is
// openable and therefore fine - never "needs rebuild". Any other open error
// (corruption, a mapping mismatch) does mean rebuild.
func indexNeedsRebuild(dir string) (needsRebuild bool, reason string) {
	indexType, err := readIndexMetaType(dir)
	if err != nil {
		return true, fmt.Sprintf("reading %s/index_meta.json: %v", dir, err)
	}
	if indexType != "scorch" {
		return true, fmt.Sprintf("index_meta.json reports index_type=%q, not scorch", indexType)
	}

	idx, err := openIndexRecovering(dir)
	if err != nil {
		if errors.Is(err, bolterrors.ErrTimeout) {
			// Someone else holds the lock - on this stack that can only be
			// the webserver's own permanent open - so the index itself is
			// fine and there is nothing to rebuild.
			return false, ""
		}
		return true, fmt.Sprintf("bleve.OpenUsing %s: %v", dir, err)
	}
	defer idx.Close()
	return false, ""
}

// openIndexRecovering is bleve.OpenUsing with a panic turned into an error:
// bbolt asserts rather than returns on some structural damage ("Page expected to
// be: 8"), and an index like that is exactly one to rebuild, not one to crash
// the dataservice on. Other damage makes bbolt read outside the file it has
// mapped, which ends the process unless the goroutine asks for a panic instead.
func openIndexRecovering(dir string) (idx bleve.Index, err error) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			idx, err = nil, fmt.Errorf("opening the index panicked: %v", r)
		}
	}()
	return openIndex(dir, map[string]interface{}{"bolt_timeout": indexOpenLockTimeout})
}

// openIndex is a variable so a test can stand in an index whose open panics.
var openIndex = bleve.OpenUsing

// readIndexMetaType reads the "index_type" bleve records in index_meta.json
// at the root of an index directory. Read directly off disk rather than
// through an opened Index, because bleve.Index exposes no accessor for its
// own on-disk format - the metadata file is the only place that says so.
func readIndexMetaType(dir string) (string, error) {
	data, err := os.ReadFile(dir + "/index_meta.json")
	if err != nil {
		return "", err
	}
	// boltdb preallocates the file and bleve writes JSON into the front of
	// it, leaving the remainder NUL-padded; json.Unmarshal rejects that
	// trailing padding as trailing garbage if it is not trimmed first.
	data = bytes.TrimRight(data, "\x00")

	var meta struct {
		IndexType string `json:"index_type"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return "", err
	}
	return meta.IndexType, nil
}

// rebuildIndexFromPublishedData rebuilds the search index from the assets and
// exchange rates the last successful crawl already published, without
// recrawling itch.io. Every input storage.BuildIndex needs - the asset list and the
// rate snapshot PriceUSD was converted with - is already on disk; nothing
// this function does depends on state that lives only inside a running
// crawl, which is what makes rebuilding in minutes possible instead of
// needing a fresh six-hour run.
//
// The asset list holds the published games as well as the assets (the games
// phase and the carry-over both write them there), so a rebuild keeps every
// game the site was serving.
func rebuildIndexFromPublishedData() error {
	unlock, err := storage.LockPublish("index rebuild", 0)
	if err != nil {
		return fmt.Errorf("storage.LockPublish: %w", err)
	}
	defer unlock()
	return rebuildPublished(false)
}

// publishRebuiltIndex is storage.PublishIndex for a rebuild, a variable so a test
// can look at the world between the two writes of a rebuild.
var publishRebuiltIndex = storage.PublishIndex

// rebuildPublished is rebuildIndexFromPublishedData. markStale says the caller
// goes on to rewrite assets.json (rebuildIndexOffline): the marker is left
// right before the index is published, the first write, and the caller clears it
// after the last. A rebuild that publishes the index alone writes nothing that
// can disagree with assets.json, so it leaves none.
func rebuildPublished(markStale bool) error { return rebuildFromPublished(markStale, false) }

// rebuildFromPublished is rebuildPublished that can also write assets.json again
// as it was read (rewrite), from the same spool file, so that the published list
// is read from assets.json once and held in the temporary folder, not in memory
// (ADR 0015). The index goes first and assets.json last, as in every publish.
func rebuildFromPublished(markStale, rewrite bool) error {
	run, err := storage.NewSpoolRun()
	if err != nil {
		return err
	}
	defer run.Close()
	if err := checkSpoolSpace("the index rebuild", false); err != nil {
		return err
	}
	list, err := newListWriter(run, "list.assets")
	if err != nil {
		return err
	}
	defer list.abort()
	if err := storage.StreamAssets(list.add); err != nil {
		return fmt.Errorf("storage.GetAssets: %w", err)
	}
	built, err := list.finish()
	if err != nil {
		return err
	}
	defer built.Close()
	if err := checkBuildSpace(built, "the index rebuild"); err != nil {
		return err
	}

	// A missing rates file only happens on an index published before rates
	// were collected at all; falling back keeps the rebuild from failing over
	// a snapshot that is merely stale rather than absent - see doRefresh in
	// internal/cache, which makes the same trade for the same reason.
	rates := storedRates()

	indexed, err := buildIndex(built, rates)
	if err != nil {
		return fmt.Errorf("storage.BuildIndex: %w", err)
	}
	if rewrite {
		if err := checkAssetsSpace(built, "the index rebuild"); err != nil {
			return err
		}
	}

	logging.Info("Publishing rebuilt index to %s", storage.IndexPath())
	if markStale {
		markIndexStaleBeforePublish("rebuild-index")
	}
	if err := publishRebuiltIndex(); err != nil {
		if markStale {
			clearIndexStaleMarker()
		}
		return fmt.Errorf("storage.PublishIndex: %w", err)
	}
	// assets.json is not rewritten unless asked: it is exactly what was just read
	// back out and reindexed, so touching it again would only cost a write for no
	// change in content.
	logging.Info("Rebuilt and published a scorch index for %d assets from existing data", indexed)
	if rewrite {
		if err := storage.PutAssetsFrom(built); err != nil {
			return fmt.Errorf("storage.PutAssets: %w", err)
		}
		purgeAfterPublish("index rebuild")
	}
	return nil
}

// rebuildIndexOffline is the one-step rebuild an operator runs by hand
// ("dataservice rebuild-index", see main): the index from the published
// assets.json and rates, and then assets.json itself, rewritten as it is read
// back (storage.GetAssets and PutAssets give every game its genre as a tag, so
// data crawled before that gets it without a new crawl).
//
// The index goes first and assets.json last, as in every publish (ADR 0005):
// the webserver watches assets.json's time, so rewriting it is what tells a
// running one to load the new index. It holds the publish lock for the whole
// of it (storage.LockPublish), so it can run beside a crawl: it waits for a
// publish in flight, and a publish waits for it.
func rebuildIndexOffline() error {
	if _, err := storage.GetAssetsUpdateTime(); err != nil {
		return fmt.Errorf("nothing is published in %s to rebuild from: %w", storage.Dir(), err)
	}
	unlock, err := storage.LockPublish("rebuild-index", 0)
	if err != nil {
		return fmt.Errorf("storage.LockPublish: %w", err)
	}
	defer unlock()
	if err := rebuildFromPublished(true, true); err != nil {
		return err
	}
	clearIndexStaleMarker()
	return nil
}

// markIndexStaleBeforePublish leaves the stale marker just before the first of
// the two writes of a publish (the index, then assets.json), so a process killed
// between them leaves a marker for the next start to repair from. The caller
// clears it (clearIndexStaleMarker) after the last write. A publish that cannot
// leave the marker goes on: the data directory that refuses it refuses the
// publish as well.
func markIndexStaleBeforePublish(what string) {
	if err := storage.MarkIndexStale(what + " in progress; the index and assets.json may disagree if this was cut short"); err != nil {
		logging.Warning("Could not leave the %s marker before the %s publish: %v", storage.IndexStaleFileName, what, err)
	}
}

// clearIndexStaleMarker removes the marker once both writes of a publish are
// done (or the first one failed and changed nothing). Failing to remove it costs
// one rebuild at the next start, and the marker's attempt limit stops that
// being repeated for ever.
func clearIndexStaleMarker() {
	if err := storage.ClearIndexStale(); err != nil {
		logging.Warning("Could not remove the %s marker; the next start will rebuild the index once: %v", storage.IndexStaleFileName, err)
	}
}
