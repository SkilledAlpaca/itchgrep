package main

import (
	"fmt"
	"os"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/blevesearch/bleve/v2"
)

// buildLegacyIndex writes the index a build from before games existed wrote: a
// document has no Kind and no Genre field at all, as a document indexed then had
// none, so the webserver's capability checks see an old index. The dataset a
// -legacy run writes is the live site before its first games phase: assets only,
// history records with no games status, stats with no games.
func buildLegacyIndex(assets []models.Asset, rates money.Rates) error {
	staging := storage.StagingIndexPath()
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	index, err := bleve.New(staging, storage.IndexMapping())
	if err != nil {
		return fmt.Errorf("bleve.New: %w", err)
	}
	batch := index.NewBatch()
	for _, a := range assets {
		usd, _ := a.PriceUSD(rates)
		d := models.NewIndexedAsset(a, usd)
		doc := map[string]any{
			"GameId": d.GameId, "Title": d.Title, "Author": d.Author, "AuthorKey": d.AuthorKey,
			"Description": d.Description, "Tags": d.Tags, "TagSlugs": d.TagSlugs, "Pricing": d.Pricing,
			"SortTitle": d.SortTitle, "InvPopularity": d.InvPopularity, "RecencyRank": d.RecencyRank,
			"PriceUSD": d.PriceUSD, "FirstSeenUnix": d.FirstSeenUnix,
		}
		if err := batch.Index(a.GameId, doc); err != nil {
			index.Close()
			return err
		}
	}
	if err := index.Batch(batch); err != nil {
		index.Close()
		return err
	}
	return index.Close()
}
