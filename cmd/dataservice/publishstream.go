package main

import (
	"errors"
	"os"
	"path/filepath"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/spool"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
)

// Every publish builds the list it publishes in a spool file, in the temporary
// folder of the data directory, and not in memory (ADR 0015): the listings are
// streamed from the published assets.json, from the crawl's own results and from
// the catalog's sorted games into the file, and the index, listings.dat and
// assets.json are then built from the file, which can be read more than once.
// What a publish keeps in memory about the list is a few numbers or an id for
// each listing, never its text.

// listWriter writes the list of one publish. Every listing goes through
// cleanAuthors' rule on its way in.
type listWriter struct {
	w *storage.AssetFileWriter
	// details are the page details every listing takes on its way in (ADR 0022).
	details *storage.DetailTable
	// released says the writer has let go of the details table.
	released bool
	// run is the publish the details table belongs to.
	run *spool.Run
	// catalogErr is why the catalog's details are not in the table, nil when they
	// are. It stays after release, so a publish that needs the catalog can ask at
	// any time.
	catalogErr error
}

func newListWriter(run *spool.Run, name string) (*listWriter, error) {
	details, catalogErr, err := detailsFor(run)
	if err != nil {
		return nil, err
	}
	w, err := storage.NewAssetFileWriter(run.Path(name))
	if err != nil {
		releaseDetails(run)
		return nil, err
	}
	return &listWriter{w: w, details: details, run: run, catalogErr: catalogErr}, nil
}

// release lets go of the details table, once. The list is finished or dropped, so
// no listing is added after it, and the table does not stay in memory through the
// index build.
func (l *listWriter) release() {
	if !l.released {
		l.released = true
		l.details = nil
		releaseDetails(l.run)
	}
}

// add writes a, with the author replaced as cleanAuthors replaces it and the
// page details the publish knows for it, and leaves a as it was given.
func (l *listWriter) add(a *models.Asset) error {
	c := *a
	c.Author = fetcher.SafeAuthor(c.Author, c.Link)
	if id, ok := numericID(c.GameId); ok {
		l.details.Apply(id, &c)
	}
	return l.w.Add(&c)
}

// addRaw writes a as it is.
func (l *listWriter) addRaw(a *models.Asset) error { return l.w.Add(a) }

func (l *listWriter) Len() int { return l.w.Len() }

// finish ends the file and opens it for reading.
func (l *listWriter) finish() (*storage.AssetFile, error) {
	defer l.release()
	return l.w.Finish()
}

// abort drops the file. It is for the failure paths: the run's folder is removed
// anyway, and this closes the handle first.
func (l *listWriter) abort() {
	l.release()
	l.w.Abort()
}

// publishedBytes is the size of the published assets.json, which is what the
// estimate of the space a publish needs starts from. Zero when there is none.
func publishedBytes() int64 {
	fi, err := os.Stat(filepath.Join(storage.Dir(), storage.DataFileName))
	if err != nil {
		return 0
	}
	return fi.Size()
}

// catalogBytes is the size of catalog.db, or zero.
func catalogBytes() int64 {
	fi, err := os.Stat(storage.CatalogPath())
	if err != nil {
		return 0
	}
	return fi.Size()
}

// checkSpoolSpace is the early refusal: before any temporary file is written, the
// volume has to have room for the spool file and the sort that makes it. The
// published listings are the base of the estimate. readsCatalog says the publish
// reads scanned games from catalog.db, and then a catalog that is larger than
// the published list (a full scan merged into a small dataset) raises it; a
// publish that never reads the catalog (a crawl publish, an index rebuild,
// catalog-publish -remove-scanned) is not asked to have room for it.
func checkSpoolSpace(what string, readsCatalog bool) error {
	est := publishedBytes()
	if readsCatalog {
		est = max(est, catalogBytes()*6/10)
	}
	return storage.CheckSpoolSpace(est, what)
}

// checkBuildSpace is the second refusal, made when the list is built and its
// size is known, before the index build starts and before anything published is
// touched.
func checkBuildSpace(list *storage.AssetFile, what string) error {
	return storage.CheckBuildSpace(list.Size(), what)
}

// checkAssetsSpace is the third refusal, made once the index is built and just
// before it is published: assets.json has to follow the index, and a disk that
// filled during the build must stop the publish while the published data is
// still untouched. On a refusal the unpublished index is removed (the stale
// marker is not left yet, and the run's folder goes with the caller's Close).
func checkAssetsSpace(list *storage.AssetFile, what string) error {
	err := storage.CheckAssetsSpace(list.Size(), what)
	if err != nil {
		if rerr := os.RemoveAll(storage.StagingIndexPath()); rerr != nil {
			logging.Warning("Could not remove the unpublished index %s: %v", storage.StagingIndexPath(), rerr)
		}
	}
	return err
}

// publishedSummary is what one pass over the published assets.json keeps: the
// ids of the assets and, when asked for, of the ranked games (the ids a scanned
// game may not use), and how many listings of each kind there are.
type publishedSummary struct {
	assetIDs  map[string]struct{}
	rankedIDs map[string]struct{}
	nAssets   int
	nRanked   int
	nScanned  int
	// nMore is how many listings of each of models.MoreKinds are published, in
	// that order. They are not copied: a publish adds the categories as
	// carryCategories or catalogCategories say.
	nMore [models.NumKinds - 2]int
}

// copyPublishedAssets reads the published assets.json once. The assets are
// written to assets as they come, in the order of the file. The ranked games are
// written to ranked when it is not nil, and are only counted otherwise; the games
// only the scan found are only counted. A published dataset is the assets and
// then the games, but nothing here depends on it: the order of each kind is the
// file's.
func copyPublishedAssets(assets, ranked *listWriter) (publishedSummary, error) {
	sum := publishedSummary{assetIDs: map[string]struct{}{}}
	if ranked != nil {
		sum.rankedIDs = map[string]struct{}{}
	}
	err := storage.StreamAssets(func(a *models.Asset) error {
		switch {
		case a.IsMore():
			sum.nMore[models.KindIndex(a.Kind)-2]++
		case a.IsAsset():
			sum.nAssets++
			sum.assetIDs[a.GameId] = struct{}{}
			return assets.add(a)
		case a.Unranked():
			sum.nScanned++
		default:
			sum.nRanked++
			if ranked != nil {
				sum.rankedIDs[a.GameId] = struct{}{}
				return ranked.add(a)
			}
		}
		return nil
	})
	return sum, err
}

// withoutTaken is games minus those whose id is taken, as withoutAssetIDs is
// for lists in memory, and keeps the same warning.
func withoutTaken(games []models.Asset, taken map[string]struct{}) []models.Asset {
	kept := make([]models.Asset, 0, len(games))
	for _, g := range games {
		if _, clash := taken[g.GameId]; clash {
			continue
		}
		kept = append(kept, g)
	}
	if dropped := len(games) - len(kept); dropped > 0 {
		logging.Warning("Dropping %d games whose id is also an asset's; the asset is kept", dropped)
	}
	return kept
}

// gamesFeed gives a publish the games to carry over, one at a time.
type gamesFeed func(fn func(g *models.Asset) error) error

// sliceFeed is a feed over games in memory.
func sliceFeed(games []models.Asset) gamesFeed {
	return func(fn func(g *models.Asset) error) error {
		for i := range games {
			g := games[i]
			if err := fn(&g); err != nil {
				return err
			}
		}
		return nil
	}
}

// publishedGamesFeed is a feed of the games in the published assets.json, in
// the order of the file.
func publishedGamesFeed() gamesFeed {
	return func(fn func(g *models.Asset) error) error {
		return storage.StreamAssets(func(a *models.Asset) error {
			if a.KindOrAsset() != models.KindGames {
				return nil
			}
			return fn(a)
		})
	}
}

// previousSnapshot is what a crawl needs to know about the dataset it replaces:
// the assets' ids and first-seen dates, and how many games there were. It is
// read as a stream, so the games and the text of the assets are not held.
type previousSnapshot struct {
	// assets holds, for every published asset, its id and first-seen time, and
	// nothing else (a light run's snapshot adds the link and the recency rank, for
	// the page checks and the newest-listing mark).
	assets []models.Asset
	nGames int
	// nRanked and nScanned split nGames: the games the browse views ranked, and
	// those only the catalog scan found.
	nRanked, nScanned int
	// gameIDs holds the numeric ids of the published games, for a light run's
	// weekly check (ADR 0018) to tell the games a publish added from the ones it
	// removed. Only a light snapshot keeps it.
	gameIDs *idSet
}

// readPreviousSnapshot streams the published assets.json. A missing or unreadable
// file is an error, as GetAssets gave one, for the caller to treat as a first
// publish.
func readPreviousSnapshot() (previousSnapshot, error) {
	return readPreviousSnapshotWith(false)
}

// readPreviousSnapshotWith is readPreviousSnapshot that, when light is set, also
// keeps each asset's link and recency rank.
func readPreviousSnapshotWith(light bool) (previousSnapshot, error) {
	var snap previousSnapshot
	if light {
		snap.gameIDs = newIDSet(1 << 16)
	}
	err := storage.StreamAssets(func(a *models.Asset) error {
		if a.KindOrAsset() == models.KindGames {
			snap.nGames++
			if light {
				if id, ok := numericID(a.GameId); ok {
					snap.gameIDs.add(id)
				}
			}
			if a.Unranked() {
				snap.nScanned++
			} else {
				snap.nRanked++
			}
			return nil
		}
		if a.IsMore() {
			return nil
		}
		kept := models.Asset{GameId: a.GameId, FirstSeen: a.FirstSeen, Kind: a.Kind}
		if light {
			kept.Link, kept.InvRecency = a.Link, a.InvRecency
		}
		snap.assets = append(snap.assets, kept)
		return nil
	})
	return snap, err
}

// hasPublishedAssets reports whether the published list holds any asset that is
// not a game, reading no further than the first one.
func hasPublishedAssets() bool {
	found := false
	_ = storage.StreamAssets(func(a *models.Asset) error {
		if a.IsAsset() {
			found = true
			return errStopStream
		}
		return nil
	})
	return found
}

// errStopStream ends a StreamAssets read early.
var errStopStream = errors.New("stop")

// spoolFailure marks an error of the temporary files (a full disk, a file that
// cannot be written), which a publish must not turn into a quiet fallback.
type spoolFailure struct{ err error }

func (e *spoolFailure) Error() string {
	return "the temporary files could not be written: " + e.err.Error()
}

func (e *spoolFailure) Unwrap() error { return e.err }

func isSpoolFailure(err error) bool {
	var sf *spoolFailure
	return errors.As(err, &sf)
}

// idSet is a set of numbers kept in 8 to 16 bytes each, for the ids of two
// million listings: an open-addressing table that holds no zero.
type idSet struct {
	slots []uint64
	n     int
}

func newIDSet(hint int) *idSet {
	size := 1024
	for size < hint*2 {
		size *= 2
	}
	return &idSet{slots: make([]uint64, size)}
}

func (s *idSet) place(id uint64) int {
	mask := uint64(len(s.slots) - 1)
	h := id * 0x9E3779B97F4A7C15
	return int((h >> 17) & mask)
}

// add puts id in the set and reports whether it was already there. id must not
// be zero.
func (s *idSet) add(id uint64) (already bool) {
	if (s.n+1)*2 > len(s.slots) {
		s.grow()
	}
	i := s.place(id)
	mask := len(s.slots) - 1
	for s.slots[i] != 0 {
		if s.slots[i] == id {
			return true
		}
		i = (i + 1) & mask
	}
	s.slots[i] = id
	s.n++
	return false
}

// has reports whether id is in the set.
func (s *idSet) has(id uint64) bool {
	mask := len(s.slots) - 1
	for i := s.place(id); s.slots[i] != 0; i = (i + 1) & mask {
		if s.slots[i] == id {
			return true
		}
	}
	return false
}

func (s *idSet) grow() {
	old := s.slots
	s.slots = make([]uint64, len(old)*2)
	s.n = 0
	for _, id := range old {
		if id != 0 {
			s.add(id)
		}
	}
}
