package cache

import (
	"fmt"
	"testing"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// legacyIndex writes an index the way a build before games existed did: no Kind,
// no Genre, no games, and documents that never had those fields.
func legacyIndex(t *testing.T, assets []models.Asset) {
	t.Helper()
	index, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	batch := index.NewBatch()
	for _, a := range assets {
		d := models.NewIndexedAsset(a, priceUSD(a))
		doc := map[string]any{
			"GameId": d.GameId, "Title": d.Title, "Author": d.Author, "AuthorKey": d.AuthorKey,
			"Description": d.Description, "Tags": d.Tags, "TagSlugs": d.TagSlugs, "Pricing": d.Pricing,
			"SortTitle": d.SortTitle, "InvPopularity": d.InvPopularity, "RecencyRank": d.RecencyRank,
		}
		require.NoError(t, batch.Index(a.GameId, doc))
	}
	require.NoError(t, index.Batch(batch))
	require.NoError(t, index.Close())
}

func TestTheWebserverServesAPreGamesDatasetAndTheReloadAfterTheGamesPublish(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	var assets []models.Asset
	for i := 0; i < 5; i++ {
		assets = append(assets, models.Asset{GameId: fmt.Sprint(i), Title: fmt.Sprintf("Pack %d", i), Author: "a", Tags: []string{"pixel-art"}, InvPopularity: int64(i + 1)})
	}
	require.NoError(t, storage.PutAssets(assets))
	legacyIndex(t, assets)

	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())

	assert.True(t, c.Ready())
	assert.False(t, c.HasKind(), "the old index has no Kind field")
	assert.False(t, c.HasGames())
	for _, kind := range []string{"", models.KindAssets} {
		res, err := c.Find(SearchOptions{Kind: kind, Page: 1, Sort: models.SortPopular})
		require.NoError(t, err)
		assert.EqualValues(t, 5, res.Total, "kind %q", kind)
	}
	res, err := c.Find(SearchOptions{Kind: models.KindGames, Page: 1})
	require.NoError(t, err)
	assert.Zero(t, res.Total)

	games := []models.Asset{
		{GameId: "g1", Title: "Game one", Author: "b", Kind: models.KindGames, Genre: "Puzzle", Link: "https://b.itch.io/one", InvPopularity: 300},
		{GameId: "g2", Title: "Game two", Author: "b", Kind: models.KindGames, Genre: "Action", Link: "https://b.itch.io/two", InvPopularity: 301},
	}
	all := append(append([]models.Asset(nil), assets...), games...)
	_, err = storage.BuildIndex(all, storedRates)
	require.NoError(t, err)
	require.NoError(t, c.Close())
	require.NoError(t, storage.PublishIndex())
	require.NoError(t, storage.PutAssets(all))

	c2 := NewCache(36)
	t.Cleanup(func() { _ = c2.Close() })
	require.NoError(t, c2.RefreshDataCache())
	assert.True(t, c2.HasKind())
	assert.True(t, c2.HasGames())
	res, err = c2.Find(SearchOptions{Kind: models.KindGames, Page: 1, Sort: models.SortPopular})
	require.NoError(t, err)
	assert.EqualValues(t, 2, res.Total)
	res, err = c2.Find(SearchOptions{Kind: models.KindAssets, Page: 1})
	require.NoError(t, err)
	assert.EqualValues(t, 5, res.Total)
}

func TestAReloadOverALiveOldIndexPicksUpTheGamesPublish(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := []models.Asset{{GameId: "1", Title: "Pack", Author: "a", Tags: []string{"x"}, InvPopularity: 1}}
	require.NoError(t, storage.PutAssets(assets))
	legacyIndex(t, assets)
	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	require.False(t, c.HasGames())

	all := append(assets, models.Asset{GameId: "g1", Title: "G", Author: "b", Kind: models.KindGames, Genre: "Puzzle", Link: "https://b.itch.io/g", InvPopularity: 300})
	_, err := storage.BuildIndex(all, storedRates)
	require.NoError(t, err)
	require.NoError(t, storage.PublishIndex())
	require.NoError(t, storage.PutAssets(all))

	require.NoError(t, c.RefreshDataCache(), "the running cache reloads in place, as the webserver does on assets.json's change")
	assert.True(t, c.HasGames())
	assert.True(t, c.HasKind())
	res, err := c.Find(SearchOptions{Kind: models.KindGames, Page: 1})
	require.NoError(t, err)
	assert.EqualValues(t, 1, res.Total)
}
