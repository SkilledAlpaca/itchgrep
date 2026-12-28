package storage

import (
	"fmt"
	"os"
	"slices"

	"itchgrep/internal/logging"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/blevesearch/bleve/v2"
)

// indexBatchSize is how many documents BuildIndex accumulates in one
// bleve.Batch before flushing it to disk.
const indexBatchSize = 1500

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
	assets = slices.Clone(assets)
	ApplyGameTags(assets)

	// convert the assets to IndexedAssets, which are smaller and used for indexing
	unpriced := 0
	smolAssets := make([]models.IndexedAsset, len(assets))
	for i, asset := range assets {
		priceUSD, priced := asset.PriceUSD(rates)
		if !priced {
			unpriced++
		}
		smolAssets[i] = models.NewIndexedAsset(asset, priceUSD)
	}
	if unpriced > 0 {
		// Worth logging rather than swallowing: a jump here means itch.io is
		// showing a currency format money.Parse does not know, and those assets
		// are silently absent from every price filter until it does.
		logging.Warning("Could not price %d/%d assets in dollars; they will not match price filters", unpriced, len(assets))
	}

	// indexing the assets in batches
	//
	// Every write is checked, including the batch flushes and the close. They
	// are what actually put documents on disk, so a failure ignored here does
	// not produce a visible error - it produces a smaller index that publishes
	// successfully and replaces a complete one, and the only symptom is assets
	// that stop being findable.
	b := newIndex.NewBatch()
	assetsIndexed := 0
	for i, asset := range smolAssets {
		if err := b.Index(asset.GameId, asset); err != nil {
			newIndex.Close() // clean up the failed new index
			return 0, fmt.Errorf("indexing asset %s: %w", asset.GameId, err)
		}
		assetsIndexed++
		// Flushed in batches rather than one bleve.Batch per document (too
		// many small writes to be efficient) or one for the whole run (holds
		// every document in memory at once). indexBatchSize is a round
		// number chosen as a middle ground between the two, not a tuned one.
		if i%indexBatchSize == 0 && i != 0 {
			logging.Info("Batching assets: %d/%d", i, len(smolAssets))
			if err := newIndex.Batch(b); err != nil {
				newIndex.Close()
				return 0, fmt.Errorf("writing batch at asset %d: %w", i, err)
			}
			b.Reset()
		}
	}
	if err := newIndex.Batch(b); err != nil { // the remainder
		newIndex.Close()
		return 0, fmt.Errorf("writing final batch: %w", err)
	}
	if err := newIndex.Close(); err != nil {
		return 0, fmt.Errorf("closing new index: %w", err)
	}
	logging.Info("Successfully indexed %d assets", assetsIndexed)
	return assetsIndexed, nil
}
