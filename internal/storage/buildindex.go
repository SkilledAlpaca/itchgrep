package storage

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"itchgrep/internal/listings"
	"itchgrep/internal/logging"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/blevesearch/bleve/v2"
)

// indexBatchSize is how many documents BuildIndex accumulates in one
// bleve.Batch before flushing it to disk.
const indexBatchSize = 1500

// BuildIDKey is the key under which the index records the build id that its
// listings.dat carries too (see listings.BuildID).
var BuildIDKey = []byte("itchgrep-listings-build")

// BuildIndex builds a fresh index at StagingIndexPath from assets and
// rates and returns how many documents it wrote. Shared by the dataservice's
// publishes (assets fresh off a crawl, then the games), its
// rebuildIndexFromPublishedData (assets already on disk) and cmd/fixture
// (generated ones). They disagree about where the assets and rates come from
// and what to do once the index is built (a crawl also writes assets.json,
// stats and history; a rebuild does not), but never about how a document is
// derived or batched, so that part exists exactly once.
//
// The caller owns PublishIndex(): building and publishing are kept
// separate so a caller that wants to inspect or discard a build without
// publishing it - a test, primarily - can.
func BuildIndex(assets []models.Asset, rates money.Rates) (count int, err error) {
	return BuildIndexFrom(SliceSource(assets), rates)
}

// BuildIndexFrom is BuildIndex for a list that is read from a source, one
// listing at a time, and more than once, so that the list is not held in
// memory. Its index and listings.dat hold what BuildIndex's hold for the same
// listings (the build id and the author key are random, so they differ by
// design), and its memory does not grow with the length of the text: what it
// keeps for each listing is a few numbers, and the sorts it needs go through
// files in the data directory's temporary folder.
func BuildIndexFrom(src AssetSource, rates money.Rates) (count int, err error) {
	// Built at the staging path, which sits beside the published index so
	// that publishing is a rename rather than a copy. A previous run killed
	// between creating this and publishing it would leave the directory
	// behind, and bleve.New refuses to open a path that already exists.
	staging := StagingIndexPath()
	if err := os.RemoveAll(staging); err != nil {
		return 0, fmt.Errorf("clearing stale staging index at %s: %w", staging, err)
	}
	// bleve.New defaults to the scorch backend (index_meta.json records
	// "index_type":"scorch") since bleve v2; that default is relied on here
	// rather than pinned explicitly, because scorch is also the only backend
	// v2 ships a writer for. The legacy upsidedown/boltdb format this
	// replaced stored three copies of every field nobody read - see
	// internal/storage's IndexMapping for what changed and why.
	newIndex, err := bleve.New(staging, IndexMapping())
	// On any failure below, the half-built index must not be left where the
	// next run would trip over it - but on success it has to survive this
	// function returning, for the caller to publish. Named return plus a
	// defer that checks it (rather than an unconditional one, which the
	// staging directory this function built would not survive) is what makes
	// that distinction; PublishIndex renames the directory away on success,
	// so a defer that fired unconditionally would be racing it to delete the
	// very thing about to be published.
	defer func() {
		if err != nil {
			os.RemoveAll(staging)
		}
	}()
	if err != nil {
		return 0, fmt.Errorf("bleve.New: %w", err)
	}
	logging.Info("Created new empty index at %s", staging)

	// The games' page readings are merged here as well as in PutAssets, so an
	// index built from a list that predates them still carries the tags. On a
	// copy: the caller's list is not ours to rewrite.
	//
	// Prepared exactly as PutAssets prepares the list it writes (genre tags, then
	// the readings), so that the listings file below holds what assets.json will.
	assets, err := Prepare(src)
	if err != nil {
		return 0, err
	}

	// indexing the assets in batches
	//
	// Every write is checked, including the batch flushes and the close. They
	// are what actually put documents on disk, so a failure ignored here does
	// not produce a visible error - it produces a smaller index that publishes
	// successfully and replaces a complete one, and the only symptom is assets
	// that stop being findable.
	//
	// Each asset is turned into its smaller indexed form (IndexedAsset, with
	// the folded author and title it carries) only as it is added to a batch.
	// Converting the whole list first held a second copy of every listing
	// until the build finished.
	b := newIndex.NewBatch()
	assetsIndexed := 0
	unpriced := 0
	total := assets.Len()
	// The popularity of every listing, in the order of the source, is what
	// listings.dat is ordered by below: eight bytes a listing.
	pops := make([]int64, 0, total)
	err = assets.Each(func(i int, asset *models.Asset) error {
		priceUSD, priced := asset.PriceUSD(rates)
		if !priced {
			unpriced++
		}
		pops = append(pops, asset.InvPopularity)
		doc := models.NewIndexedAsset(*asset, priceUSD)
		if err := b.Index(doc.GameId, doc); err != nil {
			return fmt.Errorf("indexing asset %s: %w", doc.GameId, err)
		}
		assetsIndexed++
		// Flushed in batches rather than one bleve.Batch per document (too
		// many small writes to be efficient) or one for the whole run (holds
		// every document in memory at once). indexBatchSize is a round
		// number chosen as a middle ground between the two, not a tuned one.
		if i%indexBatchSize == 0 && i != 0 {
			logging.Info("Batching assets: %d/%d", i, total)
			if err := newIndex.Batch(b); err != nil {
				return fmt.Errorf("writing batch at asset %d: %w", i, err)
			}
			b.Reset()
		}
		return nil
	})
	if err != nil {
		newIndex.Close() // clean up the failed new index
		return 0, err
	}
	if unpriced > 0 {
		// Worth logging rather than swallowing: a jump here means itch.io is
		// showing a currency format money.Parse does not know, and those assets
		// are silently absent from every price filter until it does.
		logging.Warning("Could not price %d/%d assets in dollars; they will not match price filters", unpriced, total)
	}
	if err := newIndex.Batch(b); err != nil { // the remainder
		newIndex.Close()
		return 0, fmt.Errorf("writing final batch: %w", err)
	}
	// The same random id goes into the index and into listings.dat, so that the
	// webserver can tell a listings.dat that belongs to this index from one that
	// merely has the same number of listings (a file restored from a backup, or
	// left by another build).
	build := listings.NewBuildID()
	if err := newIndex.SetInternal(BuildIDKey, []byte(build.String())); err != nil {
		newIndex.Close()
		return 0, fmt.Errorf("recording the build id in the new index: %w", err)
	}
	if err := newIndex.Close(); err != nil {
		return 0, fmt.Errorf("closing new index: %w", err)
	}
	if err := writeListings(staging, assets, pops, rates, build); err != nil {
		return 0, err
	}
	logging.Info("Successfully indexed %d assets", assetsIndexed)
	return assetsIndexed, nil
}

// writeListings puts listings.dat beside the index in dir, so that publishing
// the index by a rename publishes the listings with it (see package listings).
// The webserver then reads the listings' text from it, a page at a time, rather
// than holding all of it. A list the format cannot hold is not a failure: the
// index is published without the file, and the webserver reads assets.json as
// it does for any index that has none.
func writeListings(dir string, assets AssetSource, pops []int64, rates money.Rates, build listings.BuildID) error {
	// In popularity order, the way the webserver numbers them: stable, so that
	// listings of one popularity stay in the order assets.json lists them.
	order := make([]int32, len(pops))
	for i := range order {
		order[i] = int32(i)
	}
	slices.SortStableFunc(order, func(a, b int32) int {
		return cmp.Compare(pops[a], pops[b])
	})
	run, err := NewSpoolRun()
	if err != nil {
		return fmt.Errorf("writing %s: %w", listings.FileName, err)
	}
	defer run.Close()
	err = listings.WriteStream(filepath.Join(dir, listings.FileName), orderedSource{src: assets, order: order}, rates, build, run)
	if errors.Is(err, listings.ErrUnsupported) {
		logging.Warning("Publishing without %s, the webserver will read assets.json: %v", listings.FileName, err)
		// Recorded, so that the data service's check can tell a list that cannot
		// have a listings.dat from one whose listings.dat has gone missing.
		if werr := os.WriteFile(filepath.Join(dir, ListingsBuildFileName), []byte(listingsUnsupported+"\n"), 0o644); werr != nil {
			return fmt.Errorf("writing %s: %w", ListingsBuildFileName, werr)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("writing %s: %w", listings.FileName, err)
	}
	// A third word says a details file was written with this listings.dat, so the
	// data service can tell one that has gone missing from one that never was. A
	// build that does not know the word reads the first two and ignores it, and
	// the files of a publish that wrote no details file never have it.
	line := fmt.Sprintf("%s %d", build, len(order))
	if _, err := os.Stat(filepath.Join(dir, listings.DetailsFileName)); err == nil {
		line += " " + listingsHaveDetails
	}
	if err := os.WriteFile(filepath.Join(dir, ListingsBuildFileName), []byte(line+"\n"), 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", ListingsBuildFileName, err)
	}
	logging.Info("Wrote %s for %d listings", listings.FileName, len(order))
	return nil
}

// ListingsBuildFileName is the small text file beside listings.dat that says
// which build it belongs to and how many listings it holds: the build id (the one
// the index also holds, see BuildIDKey) and the count. The data service reads
// it to check listings.dat against its index without opening the index, which
// the webserver holds locked.
const ListingsBuildFileName = "listings.build"

// listingsUnsupported is what the file holds for a list that listings.dat
// cannot hold (see listings.ErrUnsupported).
const listingsUnsupported = "unsupported"

// listingsHaveDetails is the word listings.build holds after the count when a
// details file was written beside listings.dat.
const listingsHaveDetails = "details"

// ListingsBuildHasDetails reports whether listings.build in dir says a details
// file was written with the listings. A file with no such word, such as every one
// written before details existed, says no.
func ListingsBuildHasDetails(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, ListingsBuildFileName))
	if err != nil {
		return false
	}
	f := strings.Fields(string(raw))
	return len(f) >= 3 && f[2] == listingsHaveDetails
}

// ErrListingsUnsupported is returned by ReadListingsBuild for an index built from
// a list that listings.dat cannot hold: it has none on purpose.
var ErrListingsUnsupported = errors.New("storage: the list cannot be held in listings.dat")

// ReadListingsBuild reads ListingsBuildFileName in the index directory dir.
func ReadListingsBuild(dir string) (listings.BuildID, int, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ListingsBuildFileName))
	if err != nil {
		return listings.BuildID{}, 0, err
	}
	if strings.TrimSpace(string(raw)) == listingsUnsupported {
		return listings.BuildID{}, 0, ErrListingsUnsupported
	}
	var id string
	var n int
	if _, err := fmt.Sscanf(string(raw), "%s %d", &id, &n); err != nil {
		return listings.BuildID{}, 0, fmt.Errorf("%s: %w", ListingsBuildFileName, err)
	}
	b, ok := listings.ParseBuildID(id)
	if !ok {
		return listings.BuildID{}, 0, fmt.Errorf("%s: %q is not a build id", ListingsBuildFileName, id)
	}
	return b, n, nil
}

// ListingsRepairFileName records the data service's attempts to rebuild a
// listings.dat that failed its check: the published data they were made against
// (assets.json's size and time), how many there have been, and when the last
// was. It is written before a rebuild starts, so a rebuild that fails or is
// killed counts, and the count survives a restart.
const ListingsRepairFileName = "listings-repair"

// ListingsRepair is the contents of ListingsRepairFileName.
type ListingsRepair struct {
	Data     string
	Attempts int
	Last     time.Time
}

// ReadListingsRepair reads the record, and returns the zero value when there is
// none or it cannot be read: a lost record only means one more try.
func ReadListingsRepair() ListingsRepair {
	raw, err := os.ReadFile(pathTo(ListingsRepairFileName))
	if err != nil {
		return ListingsRepair{}
	}
	var r ListingsRepair
	var unix int64
	if _, err := fmt.Sscanf(string(raw), "%s %d %d", &r.Data, &r.Attempts, &unix); err != nil {
		return ListingsRepair{}
	}
	r.Last = time.Unix(unix, 0)
	return r
}

// WriteListingsRepair replaces the record.
func WriteListingsRepair(r ListingsRepair) error {
	return writeAtomic(ListingsRepairFileName, fmt.Appendf(nil, "%s %d %d\n", r.Data, r.Attempts, r.Last.Unix()))
}

// ClearListingsRepair removes the record, for a listings.dat that is healthy.
func ClearListingsRepair() error {
	if err := os.Remove(pathTo(ListingsRepairFileName)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
