package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/spool"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The merge puts the games the full catalog scan found into the published
// dataset (ADR 0017). It is called by the games publish and by catalog-publish,
// so both produce the same list: the assets, the games the crawl sampled, and
// then the scanned games after them. The scanned games are never held in memory
// (ADR 0015): they are built one at a time from the catalog into a sort that
// keeps its runs in the temporary folder, and come out in the order they are
// published.

const (
	// catalogTagFloor and catalogTagShare set how many scanned games must carry a
	// tag that is not in itch.io's games vocabulary for it to be kept: the larger
	// of the floor and one in every 20,000 scanned games. The floor is what the
	// game details stage uses for the sampled games (models.MinSharedGameTag); the
	// share keeps the bar in proportion when two million games are scanned, so
	// one-off labels do not fill the tag list.
	catalogTagFloor = models.MinSharedGameTag
	catalogTagShare = 20000

	// catalogMaxRatings is the largest ratings count the popularity can tell apart.
	catalogMaxRatings = 999_999
)

// unrankedPopularityFor is the InvPopularity of a scanned game with this many
// ratings. It is above every ranked game, and a game with more ratings is below
// (comes before) one with fewer.
func unrankedPopularityFor(ratings int) int64 {
	return models.UnrankedPopularity + 1_000_000 - int64(min(max(ratings, 0), catalogMaxRatings))
}

// catalogTagThreshold is how many scanned games must share a tag outside the
// vocabulary for it to be kept.
func catalogTagThreshold(scanned int) int {
	return max(catalogTagFloor, scanned/catalogTagShare)
}

// numericID is a listing's id as a number, or false for anything but digits. An
// id with a leading zero is no id of itch.io's, and refusing it lets two ids
// compare by length and then as text.
func numericID(id string) (uint64, bool) {
	if id == "" || len(id) > 12 || id[0] == '0' {
		return 0, false
	}
	n, err := strconv.ParseUint(id, 10, 64)
	return n, err == nil
}

// errNoCatalog says the catalog file is not there.
var errNoCatalog = errors.New("there is no catalog file")

// fewerError says the catalog now yields far fewer scanned games than the
// published dataset holds.
type fewerError struct {
	found, previous int
	// kind is the catalog that came up short, empty for the scanned games.
	kind string
}

func (e *fewerError) Error() string {
	if e.kind != "" && e.kind != models.KindGames {
		_, plural := models.KindNoun(e.kind)
		return fmt.Sprintf("the catalog yields %d %s, under half of the %d already published", e.found, plural, e.previous)
	}
	return fmt.Sprintf("the catalog yields %d scanned games, under half of the %d already published", e.found, e.previous)
}

// mergePolicy is what the merge knows about the scanned games already published.
type mergePolicy struct {
	// previous is how many scanned games the published dataset holds. A catalog
	// that yields under half as many is not trusted: it may be a damaged or
	// replaced file, and publishing it would drop most of what is live.
	previous int

	// allowFewer turns that check off.
	allowFewer bool

	// release is called when the previous scanned games are no longer needed: the
	// catalog is going to be used. May be nil.
	release func()

	// unlisted is what to do with a published scanned game the sitemap no longer
	// lists. Nil drops them all, as every publish but a light run's does.
	unlisted *unlistedPolicy

	// kind is the catalog to read: models.KindGames when empty, or one of
	// models.MoreKinds (ADR 0022).
	kind string

	// seenCount and seenBuild are the ids the count pass and the build pass have
	// taken, shared by the catalogs of one publish so that an id is published once
	// whichever catalog's record claims it first. Nil means a set of their own.
	seenCount, seenBuild *idSet
}

// categoryOf is the catalog's category slug for kind (games when empty).
func categoryOf(kind string) string {
	if kind == "" || kind == models.KindGames {
		return storage.CatalogCategoryGames
	}
	return models.CategoryOfKind(kind)
}

// unlistedPolicy makes a publish count, and optionally keep, the published
// scanned games the sitemap has dropped (missing from the last two complete
// reads), instead of dropping them without a word.
type unlistedPolicy struct {
	// published holds the ids of the scanned games the published dataset holds.
	published *idSet
	// keep keeps those games in this publish; false drops them as usual.
	keep bool
	// found is how many of them the catalog has, set by catalogScanned.
	found int
}

// scanSortBudget is how many bytes of scanned games the sort holds in memory
// before it writes a run to disk. Zero is the sorter's default. A test lowers it
// to make a small catalog go through several runs.
var scanSortBudget = 0

// scannedGames is the scanned games a publish adds, in the order they are
// published, read once.
type scannedGames struct {
	each func(fn func(a *models.Asset) error) error
	// n is how many games each gave the last time it ran.
	n int
	// empty says the catalog gave no game at all.
	empty bool
	// closeFn releases what the games are read from, when they were not read to
	// the end.
	closeFn func()
	// ids is the ids this read published, when it keeps them (a read of the
	// catalog does), for the catalogs after it to leave out.
	ids *idSet
}

// emptyScanned adds nothing.
func emptyScanned() *scannedGames {
	return &scannedGames{each: func(func(*models.Asset) error) error { return nil }, empty: true}
}

// close releases the files of the sort, if they are still open.
func (s *scannedGames) close() {
	if s != nil && s.closeFn != nil {
		s.closeFn()
	}
}

// run feeds every game to fn and counts them.
func (s *scannedGames) run(fn func(a *models.Asset) error) error {
	s.n = 0
	return s.each(func(a *models.Asset) error {
		s.n++
		return fn(a)
	})
}

// scannedKey is the sort key of a scanned game: popularity first (a game with
// more ratings first), and among equal popularities the newest id first.
// Ids are digits with no leading zero and are unique, so the numeric order is
// total and the same catalog always gives the same list.
func scannedKey(pop int64, id uint64) []byte {
	key := binary.BigEndian.AppendUint64(nil, uint64(pop)^(1<<63))
	return binary.BigEndian.AppendUint64(key, ^id)
}

// catalogScanned reads the catalog and returns the games to add to a publish, in
// the order they are published. A listing is added when its page was read in
// full (outcome ok), it is a game, the sitemap still lists it (it was in the last
// complete generation or the one before), and its id is not in taken. A missing
// catalog file gives errNoCatalog, a file that cannot be read (damaged, not a
// catalog, locked for too long) its own error, and a catalog that yields under
// half of policy.previous a *fewerError; the caller decides what to publish in
// each case. A failure of the temporary files is a *spoolFailure.
//
// Popularity is unrankedPopularityFor the page's ratings count, and games with
// the same popularity keep the newest id first. The tags of a game are its
// page's slugs that are in the games vocabulary or shared by enough scanned
// games (catalogTagThreshold), at most models.MaxTagsPerGame, the most widely
// shared first.
//
// The catalog is read twice, once to count (the tag threshold depends on how
// many games are scanned) and once to build, and a game is built from its record
// only to be written to the sort. What stays in memory is the set of ids seen,
// the count of each tag slug and the sort's budget.
func catalogScanned(run *spool.Run, taken map[string]struct{}, policy mergePolicy) (*scannedGames, error) {
	kind := policy.kind
	if kind == "" {
		kind = models.KindGames
	}
	category := categoryOf(kind)
	c, err := storage.OpenCatalogReadOnly()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errNoCatalog
		}
		return nil, err
	}
	defer c.Close()

	var unlistedSeen *idSet
	if policy.unlisted != nil {
		unlistedSeen = newIDSet(1 << 10)
	}
	eligible := func(seen *idSet, count bool) func(rec storage.CatalogRecord, listed bool) (uint64, bool) {
		return func(rec storage.CatalogRecord, listed bool) (uint64, bool) {
			if rec.Outcome != storage.CatalogOK || rec.Recheck || rec.Category != category || rec.Title == "" {
				return 0, false
			}
			id, ok := numericID(rec.ID)
			if !ok {
				return 0, false
			}
			if _, clash := taken[rec.ID]; clash {
				return 0, false
			}
			if !listed {
				u := policy.unlisted
				if u == nil || !u.published.has(id) {
					return 0, false
				}
				if count && !unlistedSeen.add(id) {
					u.found++
				}
				if !u.keep {
					return 0, false
				}
			}
			if seen.add(id) {
				return 0, false
			}
			return id, true
		}
	}

	// A game that a daily or weekly browse read found (ADR 0018) counts as listed
	// while the sitemap, which lags the site by days, has not caught up
	// (CatalogMeta.FoundCountsAsListed): without this it would be dropped as
	// unlisted. One the sitemap listed and later dropped is not given that. Age alone
	// never takes it away, because that could remove live games the sitemap misses.
	//
	// The records the sitemap lists go first and these after them, so when two links
	// hold the same id, which can happen after a listing was renamed, the one the
	// sitemap lists claims the id, whichever sorts first. Of several found records
	// that the sitemap does not list, the one a browse read sighted last claims it.
	// The second sweep is made only when the first met such a record, and the ids
	// those records share are looked up in a map that holds only them, never the
	// ids of the whole catalog.
	meta, err := c.Meta()
	if err != nil {
		return nil, err
	}
	sweep := func(granted bool, fn func(rec storage.CatalogRecord, listed bool) error) (skipped bool, err error) {
		err = c.EachRecordLinked(func(rec storage.CatalogRecord, listed, hasLink bool) error {
			g := !listed && rec.IsFound() && meta.FoundCountsAsListed(rec, hasLink)
			if g != granted {
				skipped = skipped || g
				return nil
			}
			return fn(rec, listed || g)
		})
		return skipped, err
	}
	type lastSighting struct {
		at   int64
		link string
	}
	var latest map[uint64]lastSighting
	latestFound := func() error {
		latest = map[uint64]lastSighting{}
		_, err := sweep(true, func(rec storage.CatalogRecord, _ bool) error {
			if rec.Outcome != storage.CatalogOK || rec.Recheck || rec.Category != category || rec.Title == "" {
				return nil
			}
			id, ok := numericID(rec.ID)
			if !ok {
				return nil
			}
			at := rec.Sighted
			if at == 0 {
				at = rec.Found
			}
			if best, have := latest[id]; !have || at > best.at {
				latest[id] = lastSighting{at: at, link: rec.Link}
			}
			return nil
		})
		return err
	}
	each := func(fn func(rec storage.CatalogRecord, listed bool) error) error {
		skipped, err := sweep(false, fn)
		if err != nil || !skipped {
			return err
		}
		if latest == nil {
			if err := latestFound(); err != nil {
				return err
			}
		}
		_, err = sweep(true, func(rec storage.CatalogRecord, listed bool) error {
			if id, ok := numericID(rec.ID); ok {
				if best, have := latest[id]; have && best.link != rec.Link {
					return nil
				}
			}
			return fn(rec, listed)
		})
		return err
	}

	shared := map[string]int{}
	counted := 0
	countSeen := policy.seenCount
	if countSeen == nil {
		countSeen = newIDSet(1 << 16)
	}
	isCounted := eligible(countSeen, true)
	if err := each(func(rec storage.CatalogRecord, listed bool) error {
		if _, ok := isCounted(rec, listed); !ok {
			return nil
		}
		counted++
		for _, s := range strings.Fields(rec.Slugs) {
			shared[s]++
		}
		return nil
	}); err != nil {
		return nil, err
	}
	isCounted = nil
	if !policy.allowFewer && policy.previous > 0 && counted*2 < policy.previous {
		return nil, &fewerError{found: counted, previous: policy.previous, kind: kind}
	}
	if policy.release != nil {
		policy.release()
	}
	if counted == 0 {
		return emptyScanned(), nil
	}
	threshold := catalogTagThreshold(counted)
	vocab := storage.GamesVocabulary()

	sorterName := "scanned"
	if kind != models.KindGames {
		sorterName = "scanned-" + kind
	}
	sorter := spool.NewSorter(run, sorterName, scanSortBudget, 0)
	buildSeen := policy.seenBuild
	if buildSeen == nil {
		buildSeen = newIDSet(counted)
	}
	isBuilt := eligible(buildSeen, false)
	var buf []byte
	if err := each(func(rec storage.CatalogRecord, listed bool) error {
		id, ok := isBuilt(rec, listed)
		if !ok {
			return nil
		}
		var tags []string
		for _, s := range strings.Fields(rec.Slugs) {
			if !models.ValidTagSlug(s) {
				continue
			}
			// An explicit tag is never left out, however few listings share it:
			// it is what keeps the listing from visitors who hide explicit content.
			if _, known := vocab[s]; known || shared[s] >= threshold || models.IsExplicitTag(s) {
				tags = append(tags, s)
			}
		}
		tags = models.CapTags(tags, shared)
		slices.Sort(tags)
		game := models.Asset{
			GameId:         rec.ID,
			Title:          rec.Title,
			Author:         rec.Author,
			Description:    rec.Description,
			Link:           rec.Link,
			ThumbUrl:       rec.Thumb,
			Tags:           tags,
			Price:          rec.Price,
			PayWhatYouWant: rec.PayWhatYouWant,
			InvPopularity:  unrankedPopularityFor(rec.Ratings),
			Kind:           kind,
			Genre:          rec.Genre,
		}
		buf = storage.EncodeAsset(buf[:0], &game)
		if err := sorter.Add(scannedKey(game.InvPopularity, id), buf); err != nil {
			return &spoolFailure{err}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	it, err := sorter.Finish()
	if err != nil {
		return nil, &spoolFailure{err}
	}
	return &scannedGames{ids: buildSeen, closeFn: func() { it.Close() }, each: func(fn func(a *models.Asset) error) error {
		defer it.Close()
		var a models.Asset
		for {
			_, v, ok, err := it.Next()
			if err != nil {
				return &spoolFailure{err}
			}
			if !ok {
				return nil
			}
			if err := storage.DecodeAsset(v, &a); err != nil {
				return &spoolFailure{err}
			}
			if err := fn(&a); err != nil {
				return err
			}
		}
	}}, nil
}

// catalogGamesFor is catalogScanned collected into a list in memory, for tests
// and small callers.
func catalogGamesFor(taken map[string]struct{}, policy mergePolicy) ([]models.Asset, error) {
	run, err := storage.NewSpoolRun()
	if err != nil {
		return nil, err
	}
	defer run.Close()
	part, err := catalogScanned(run, taken, policy)
	if err != nil {
		return nil, err
	}
	var games []models.Asset
	err = part.run(func(a *models.Asset) error {
		games = append(games, *a)
		return nil
	})
	return games, err
}

// previousScannedFeed is the scanned games the published dataset already holds,
// minus those whose id is taken, read from assets.json in its order.
func previousScannedFeed(taken map[string]struct{}) *scannedGames {
	return &scannedGames{each: func(fn func(a *models.Asset) error) error {
		return storage.StreamAssets(func(a *models.Asset) error {
			if a.KindOrAsset() != models.KindGames || !a.Unranked() {
				return nil
			}
			if _, clash := taken[a.GameId]; clash {
				return nil
			}
			return fn(a)
		})
	}}
}

// scannedGamesForPublish is what a publish adds after the assets and the ranked
// games. previousCount is how many games the published dataset holds that only
// the scan found. They are kept, and the fresh sample is still published, when
// the catalog is missing, can't be read, or yields under half as many games as
// are published (unless allowFewer): a damaged file, or a scan saving at the
// wrong moment, must not cost the site two million games. With none published
// before, a missing catalog adds nothing, as before the scan existed. The kept
// games are read from the published assets.json when they are written, which is
// safe because the publish lock is held. A failure of the temporary files is an
// error and not a fallback: the publish stops and the published data stays.
func scannedGamesForPublish(run *spool.Run, taken map[string]struct{}, previousCount, nRanked int, allowFewer bool) (*scannedGames, error) {
	return scannedGamesForPublishWith(run, taken, mergePolicy{previous: previousCount, allowFewer: allowFewer})
}

// scannedGamesForPublishWith is scannedGamesForPublish with the whole policy, for
// a publish that treats the games the sitemap dropped differently.
func scannedGamesForPublishWith(run *spool.Run, taken map[string]struct{}, policy mergePolicy) (*scannedGames, error) {
	previousCount := policy.previous
	if scannedGamesRemoved() {
		logging.Warning("The scanned games were removed with catalog-publish -remove-scanned (%s): this publish adds none, and the %d that were published are dropped. Run catalog-publish without that flag to bring them back", removedScannedPath(), previousCount)
		return emptyScanned(), nil
	}
	scanned, err := catalogScanned(run, taken, policy)
	if err == nil {
		return scanned, nil
	}
	if isSpoolFailure(err) {
		return nil, err
	}
	switch {
	case errors.Is(err, errNoCatalog):
		if previousCount > 0 {
			logging.Warning("There is no catalog file; the publish keeps the scanned games it already holds (up to %d)", previousCount)
		}
	default:
		logging.Warning("The catalog was not used (%v); the publish keeps the scanned games it already holds (up to %d) and adds none", err, previousCount)
	}
	return previousScannedFeed(taken), nil
}

// catalogPublishCommand is "dataservice catalog-publish [-allow-fewer]": merge
// the catalog into the published dataset and republish, with the publish lock
// and the same index-first order as the other publishes (ADR 0005). The assets
// and the ranked games stay as published; the scanned games are replaced by what
// the catalog holds now. It refuses, changing nothing, when the catalog yields
// under half of the scanned games already published, unless -allow-fewer says
// that is meant.
//
// It does not stop for a signal while the index is built: that is one bleve
// build, and stopping part way would leave the staging index to clear.
func catalogPublishCommand(args []string, ctx context.Context) (err error) {
	// With -remove-scanned the choice is kept before the publish starts. If the
	// publish then fails, the operator must know the choice stands: the next games
	// publish will remove the scanned games.
	choiceSaved := false
	defer func() {
		if err != nil && choiceSaved {
			err = fmt.Errorf("%w; the choice to remove the scanned games was saved in %s, so the next games publish will remove them", err, removedScannedPath())
		}
	}()
	fs := flag.NewFlagSet("catalog-publish", flag.ContinueOnError)
	allowFewer := fs.Bool("allow-fewer", false, "publish even when the catalog yields under half of the scanned games already published")
	removeScanned := fs.Bool("remove-scanned", false, "republish without any scanned games or categories, and keep every games publish from adding them back until catalog-publish runs again without this flag")
	categories := fs.Bool("categories", false, "also publish the tools, books, comics, soundtracks, physical games and game mods the scan found, replacing the ones published; without it the ones already published are kept as they are")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *removeScanned && *allowFewer {
		return errors.New("-remove-scanned and -allow-fewer cannot be used together")
	}
	if *removeScanned && *categories {
		return errors.New("-remove-scanned and -categories cannot be used together")
	}
	if !*removeScanned && !storage.CatalogExists() {
		return fmt.Errorf("there is no catalog in %s; run catalog-scan first", storage.Dir())
	}
	if _, err := storage.GetAssetsUpdateTime(); err != nil {
		return fmt.Errorf("nothing is published in %s to merge into: %w", storage.Dir(), err)
	}
	if err := storage.EnsureWritable(); err != nil {
		return err
	}
	unlock, err := storage.LockPublish("catalog publish", 0)
	if err != nil {
		return fmt.Errorf("storage.LockPublish: %w", err)
	}
	defer unlock()

	run, err := storage.NewSpoolRun()
	if err != nil {
		return err
	}
	defer run.Close()
	// Before the first temporary file: a volume that cannot hold the work is
	// refused with the published data untouched.
	if err := checkSpoolSpace("the catalog publish", !*removeScanned); err != nil {
		return err
	}

	list, err := newListWriter(run, "list.assets")
	if err != nil {
		return err
	}
	defer list.abort()
	rankedList, err := newListWriter(run, "ranked.assets")
	if err != nil {
		return err
	}
	defer rankedList.abort()
	sum, err := copyPublishedAssets(list, rankedList)
	if err != nil {
		return fmt.Errorf("storage.GetAssets: %w", err)
	}
	ranked, err := rankedList.finish()
	if err != nil {
		return err
	}
	defer ranked.Close()
	previousCount := sum.nScanned

	var scanned *scannedGames
	var taken map[string]struct{}
	var reads []categoryRead
	seenBuild := newIDSet(1 << 16)
	if *removeScanned {
		// The choice is kept first, under the publish lock, so no games publish
		// can add the scanned games back between here and the end of this one.
		if err := setScannedRemoved(true); err != nil {
			return fmt.Errorf("keeping the choice to remove the scanned games: %w", err)
		}
		choiceSaved = true
		logging.Warning("Removing the %d scanned games from the published dataset; games publishes add none until catalog-publish runs again without -remove-scanned", previousCount)
		scanned = emptyScanned()
	} else {
		taken = make(map[string]struct{}, len(sum.assetIDs)+len(sum.rankedIDs))
		for id := range sum.assetIDs {
			taken[id] = struct{}{}
		}
		for id := range sum.rankedIDs {
			taken[id] = struct{}{}
		}
		seenCount := newIDSet(1 << 16)
		scanned, err = catalogScanned(run, taken, mergePolicy{previous: previousCount, allowFewer: *allowFewer, seenCount: seenCount, seenBuild: seenBuild})
		var fewer *fewerError
		switch {
		case errors.As(err, &fewer):
			return fmt.Errorf("%w; nothing was changed. If that is right, run again with -allow-fewer", err)
		case isSpoolFailure(err):
			return fmt.Errorf("%w; nothing was changed", err)
		case err != nil:
			return fmt.Errorf("the catalog cannot be read, nothing was changed: %w", err)
		}
		if scanned.empty {
			return errors.New("the catalog holds no game that can be published yet, nothing was changed")
		}
		// This publish needs the catalog, so a page of it that the details could
		// not read stops it, as the scanned games' read would have: it must not
		// publish less than the catalog holds.
		if err := list.catalogErr; err != nil {
			scanned.close()
			return fmt.Errorf("the catalog cannot be read for the page details, nothing was changed: %w", err)
		}
		if *categories {
			reads, err = catalogCategories(run, taken, sum.nMore, *allowFewer, seenCount, seenBuild)
			if err != nil {
				if errors.As(err, &fewer) {
					return fmt.Errorf("%w; nothing was changed. If that is right, run again with -allow-fewer", err)
				}
				return fmt.Errorf("the categories cannot be read, nothing was changed: %w", err)
			}
			for _, r := range reads {
				defer r.feed.close()
			}
		}
		if err := setScannedRemoved(false); err != nil {
			return fmt.Errorf("clearing the choice to remove the scanned games: %w", err)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	defer scanned.close()
	// The ranked games, as published, then the scanned ones.
	if err := ranked.Each(func(_ int, a *models.Asset) error { return list.addRaw(a) }); err != nil {
		return err
	}
	if err := scanned.run(list.add); err != nil {
		return err
	}
	nScanned := scanned.n
	nCategories := 0
	if *categories {
		for _, r := range reads {
			if err := r.feed.run(list.add); err != nil {
				return err
			}
			nCategories += r.feed.n
		}
	} else if !*removeScanned {
		if nCategories, err = carryCategories(list, taken, seenBuild); err != nil {
			return err
		}
	}
	built, err := list.finish()
	if err != nil {
		return err
	}
	defer built.Close()
	if err := checkBuildSpace(built, "the catalog publish"); err != nil {
		return err
	}

	nAssets, nRanked := sum.nAssets, sum.nRanked
	logging.Info("Creating index with %d assets, %d ranked games and %d scanned games...", nAssets, nRanked, nScanned)
	if beforeBuildIndex != nil {
		if err := beforeBuildIndex(); err != nil {
			return err
		}
	}
	if _, err := buildIndex(built, storedRates()); err != nil {
		return fmt.Errorf("storage.BuildIndex: %w", err)
	}
	if err := checkAssetsSpace(built, "the catalog publish"); err != nil {
		return err
	}
	logging.Info("Publishing index to %s", storage.IndexPath())
	markIndexStaleBeforePublish("catalog publish")
	if err := publishIndex(); err != nil {
		clearIndexStaleMarker()
		return fmt.Errorf("storage.PublishIndex: %w", err)
	}
	if err := putAssets(built); err != nil {
		return restoreIndexAgreement(fmt.Errorf("storage.PutAssets: %w", err))
	}
	clearIndexStaleMarker()
	logging.Info("Published %d assets, %d games (%d of them scanned) and %d listings in the other categories", nAssets, nRanked+nScanned, nScanned, nCategories)

	recordCatalogPublish(int64(nAssets), int64(nRanked+nScanned), time.Now().UTC(), *removeScanned)
	purgeAfterPublish("catalog publish")
	return nil
}

// recordCatalogPublish makes the public numbers describe what a catalog publish
// put live, so /stats shows it at once and not at the next crawl. The counts go
// into stats.json. A normal publish also sets CatalogPublishedAt there, which the
// site shows as "Last index" and "Updated" when it is later than the crawl; it
// never touches CrawledAt, which the crawl schedule and "Next update" count from,
// so a publish does not postpone the next asset crawl. With countsOnly (the
// -remove-scanned publish) neither date moves.
//
// The same counts go into history.json: a newest record from the same UTC day is
// amended (its time and crawl-only figures are kept, and a games status is only
// filled when empty, so a pending games phase stays pending), and any other day
// gets a record marked as an import (Source "catalog"), which is shown with
// counts only and does not date the crawl schedule.
// Best-effort, like the crawls' own records: a publish that happened is not
// undone by a bookkeeping write that did not. This runs only after the merge's
// own checks (a publish with far fewer listings never gets here).
func recordCatalogPublish(assets, games int64, at time.Time, countsOnly bool) {
	stats, err := storage.GetStats()
	if err != nil {
		stats = models.Stats{}
	}
	stats.Indexed, stats.GamesIndexed = assets, games
	if !countsOnly {
		stats.CatalogPublishedAt = at
	}
	if err := storage.PutStats(stats); err != nil {
		logging.Warning("Storing the counts of the catalog publish failed: %v", err)
	}

	history, _ := storage.GetHistory()
	if n := len(history); n > 0 {
		last := history[n-1]
		if y, m, d := last.When.UTC().Date(); y == at.Year() && m == at.Month() && d == at.Day() {
			err := storage.UpdateLatestHistory(func(r *models.CrawlRecord) {
				r.Indexed, r.GamesIndexed = assets, games
				// A pending games phase stays pending: the crawl has not
				// finished it, and recoverGamesPhase reads this to resume.
				if r.GamesStatus == "" {
					r.GamesStatus = models.GamesStatusFresh
				}
			})
			if err != nil {
				logging.Warning("Amending the crawl history for the catalog publish failed: %v", err)
			}
			return
		}
	}
	rec := models.CrawlRecord{
		When:         at,
		Indexed:      assets,
		Catalog:      stats.Catalog,
		GamesIndexed: games,
		GamesCatalog: stats.GamesCatalog,
		GamesStatus:  models.GamesStatusFresh,
		Source:       models.RecordSourceCatalog,
	}
	if n := len(history); n > 0 {
		// The assets are carried as they were, so their free count is too.
		rec.FreeAssets = history[n-1].FreeAssets
	}
	if err := storage.PutHistory(rec); err != nil {
		logging.Warning("Recording the catalog publish in the crawl history failed: %v", err)
	}
}

// beforeBuildIndex is called by the merging publishes just before the index
// build, with the merged list built. It is nil in the service; a test sets it to
// measure the memory the merge holds, or to stop before the build.
var beforeBuildIndex func() error

// buildIndex is storage.BuildIndexFrom, a variable so a test can make the build
// fail.
var buildIndex = storage.BuildIndexFrom

// scannedRemovedFileName is the small file in the data directory that records
// the choice made with "catalog-publish -remove-scanned": while it exists, no
// publish adds scanned games. Its content is only a note for whoever finds it.
const scannedRemovedFileName = "scanned-games-removed"

func removedScannedPath() string { return filepath.Join(storage.Dir(), scannedRemovedFileName) }

// scannedGamesRemoved reports whether the scanned games were removed on purpose
// and games publishes must not add them back.
func scannedGamesRemoved() bool {
	_, err := os.Stat(removedScannedPath())
	return err == nil
}

// setScannedRemoved keeps the choice, or clears it.
func setScannedRemoved(removed bool) error {
	if removed {
		return os.WriteFile(removedScannedPath(), []byte("catalog-publish -remove-scanned was run: games publishes add no scanned games until catalog-publish runs again without that flag\n"), 0o644)
	}
	if err := os.Remove(removedScannedPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// cleanAuthors replaces an author name that holds an email address with the
// creator's subdomain, or with nothing when the listing has no usable one, in
// every listing that is about to be written to the index and to assets.json. The
// browse pages publish such names too (293 listings in the launch data).
func cleanAuthors(assets []models.Asset) {
	for i := range assets {
		assets[i].Author = fetcher.SafeAuthor(assets[i].Author, assets[i].Link)
	}
}
