package main

import (
	"context"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	dayPublished = 1_700_000_000 // 2023-11-14
	dayReleased  = 1_650_000_000 // 2022-04-15
	dayFound     = 1_720_000_000 // 2024-07-03
)

func dayOf(unix int64) int { return int(unix / 86400) }

func TestEveryKindGetsOneDatePublishedFromTheCatalog(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 1), gameEntries("5", 1))
	future := time.Now().Add(48 * time.Hour).Unix()

	pub := record("8001", "games", 2)
	pub.Published, pub.Released = dayPublished, dayReleased
	rel := record("8002", "games", 2)
	rel.Released = dayReleased
	futureRel := record("8003", "games", 2)
	futureRel.Released = future
	futurePub := record("7001", "tools", 2)
	futurePub.Published, futurePub.Released = future, dayReleased
	foundOnly := record("7002", "books", 2)
	foundOnly.Found = dayFound
	none := record("8004", "games", 2)
	for _, r := range []*storage.CatalogRecord{&pub, &rel, &futureRel, &futurePub} {
		r.Details = storage.CatalogDetailsVersion
	}
	seedCatalogRecords(t, pub, rel, futureRel, futurePub, foundOnly, none)
	require.NoError(t, catalogPublishCommand([]string{"-categories"}, context.Background()))

	all := publishedAll(t)
	assert.Equal(t, dayOf(dayPublished), pick(all, "8001").Dated, "Published wins")
	assert.Equal(t, dayOf(dayReleased), pick(all, "8002").Dated, "else Released")
	assert.Zero(t, pick(all, "8003").Dated, "a Released date in the future is not a date")
	assert.Equal(t, dayOf(dayReleased), pick(all, "7001").Dated, "a Published date in the future is passed over for Released")
	assert.Equal(t, dayOf(dayFound), pick(all, "7002").Dated, "else the day a browse read found it")
	assert.Zero(t, pick(all, "8004").Dated, "never a guess")
	for _, a := range all {
		assert.LessOrEqual(t, int64(a.Dated), time.Now().Unix()/86400, a.GameId)
	}
	for _, id := range []string{"8001", "8002", "7002"} {
		assert.True(t, pick(all, id).FirstSeen.IsZero(), "games and categories keep no FirstSeen: %s", id)
	}
}

func TestADateAloneNeverRemovesPublishedDetails(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	asset := models.Asset{GameId: "9001", Title: "Pack", InvPopularity: 1, Score: 30, Ratings: 5, Platforms: []string{"web"}}
	seedPublished(t, []models.Asset{asset}, gameEntries("5", 1))
	rec := record("9001", "game-assets", 0)
	rec.Found = dayFound
	rec.At = 1_900_000_000
	seedCatalogRecords(t, rec)

	require.NoError(t, publishCrawl([]models.Asset{{GameId: "9001", Title: "Pack", InvPopularity: 1}}, nil, nil))
	got := pick(publishedAll(t), "9001")
	assert.Equal(t, 30, got.Score)
	assert.Equal(t, []string{"web"}, got.Platforms)
	assert.Equal(t, dayOf(dayFound), got.Dated)
}

func TestThePublishedDateSurvivesLaterPublishesWithoutACatalog(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	game := models.Asset{GameId: "8001", Title: "Game", Kind: models.KindGames, InvPopularity: 1, Dated: dayOf(dayPublished)}
	seedPublished(t, assetEntries("a", 1), []models.Asset{game})
	carried := game
	carried.Dated = 0
	require.NoError(t, publishCrawl([]models.Asset{{GameId: "a1", Title: "Pack", InvPopularity: 1}}, nil, []models.Asset{carried}))
	assert.Equal(t, dayOf(dayPublished), pick(publishedAll(t), "8001").Dated)
	require.NoError(t, rebuildPublished(false))
	assert.Equal(t, dayOf(dayPublished), pick(publishedAll(t), "8001").Dated)
}
