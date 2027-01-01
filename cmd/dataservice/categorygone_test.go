package main

import (
	"testing"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func publishedTools(ids ...string) []models.Asset {
	var out []models.Asset
	for _, id := range ids {
		out = append(out, models.Asset{GameId: id, Title: "Tool " + id, Kind: models.KindTools, InvPopularity: unrankedPopularityFor(1)})
	}
	return out
}

func goneRecord(id, outcome string) storage.CatalogRecord {
	r := record(id, "tools", 1)
	r.Outcome = outcome
	return r
}

func TestACrawlPublishDropsTheCategoryListingsTheCatalogMarksGoneOrNoindex(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 1), publishedTools("7001", "7002", "7003", "7004", "7005"))
	seedCatalogRecords(t, record("7001", "tools", 1), goneRecord("7002", storage.CatalogGone), goneRecord("7003", storage.CatalogNoIndex),
		goneRecord("7004", storage.CatalogFailed), record("8001", "games", 1))

	require.NoError(t, publishCrawl(assetEntries("n", 2), nil, nil))
	assert.Equal(t, []string{"7001", "7004", "7005"}, kindOf(publishedAll(t), models.KindTools),
		"the gone and the noindex one go; a failed read says nothing and a listing the catalog lacks stays")
}

func TestACatalogThatWouldEmptyACategoryDropsNoneOfIt(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 1), publishedTools("7001", "7002", "7003", "7004"))
	seedCatalogRecords(t, record("7001", "tools", 1), goneRecord("7002", storage.CatalogGone), goneRecord("7003", storage.CatalogGone), goneRecord("7004", storage.CatalogGone))

	require.NoError(t, publishCrawl(assetEntries("n", 2), nil, nil))
	assert.Equal(t, []string{"7001", "7002", "7003", "7004"}, kindOf(publishedAll(t), models.KindTools), "three of four gone would leave under half: all stay")
}

func TestACatalogThatCannotBeReadDropsNoCategoryListing(t *testing.T) {
	for name, damage := range damages {
		t.Run(name, func(t *testing.T) {
			fakePhases(t, nil, nil)
			seedPublished(t, assetEntries("a", 1), publishedTools("7001", "7002", "7003", "7004"))
			seedBigCatalog(t, 800)
			damage(t)
			require.NoError(t, publishCrawl(assetEntries("n", 2), nil, nil))
			assert.Equal(t, []string{"7001", "7002", "7003", "7004"}, kindOf(publishedAll(t), models.KindTools))
		})
	}
}
