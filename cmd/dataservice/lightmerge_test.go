package main

import (
	"fmt"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func streamOf(assets ...models.Asset) func(func(*models.Asset) error) error {
	return func(fn func(*models.Asset) error) error {
		for i := range assets {
			a := assets[i]
			if err := fn(&a); err != nil {
				return err
			}
		}
		return nil
	}
}

func publishedAsset(id string) models.Asset {
	return models.Asset{
		GameId: id, Title: "Old " + id, Author: "old-author", Description: "old description",
		Link: "https://old.itch.io/" + id, ThumbUrl: "https://img/old" + id, Tags: []string{"fonts", "icons"},
		Price: "$5.00", PayWhatYouWant: true, InvPopularity: 40, InvRecency: 3,
		FirstSeen: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Kind: models.KindAssets,
	}
}

func byID(assets []models.Asset) map[string]models.Asset {
	m := map[string]models.Asset{}
	for _, a := range assets {
		m[a.GameId] = a
	}
	return m
}

func TestMergeLightFieldPrecedence(t *testing.T) {
	published := publishedAsset("1")
	seenNow := models.Asset{
		GameId: "1", Title: "New title", Author: "new-author", Description: "new description",
		Link: "https://new.itch.io/1", ThumbUrl: "https://img/new1", Tags: []string{"icons", "sprites"},
		Price: "", PayWhatYouWant: false, InvPopularity: 7, InvRecency: 2,
	}

	got, stats, err := mergeLight(streamOf(published), lightRun{sighted: []models.Asset{seenNow}, rootDepth: 200}, nil, nil)

	require.NoError(t, err)
	require.Len(t, got, 1)
	m := got[0]
	assert.Equal(t, "New title", m.Title)
	assert.Equal(t, "new-author", m.Author)
	assert.Equal(t, "new description", m.Description)
	assert.Equal(t, "https://new.itch.io/1", m.Link)
	assert.Equal(t, "https://img/new1", m.ThumbUrl)
	assert.Empty(t, m.Price, "a price that became empty is free now, not the old price")
	assert.False(t, m.PayWhatYouWant)
	assert.Equal(t, []string{"fonts", "icons", "sprites"}, m.Tags, "the union of the tags")
	assert.EqualValues(t, 7, m.InvPopularity, "this run's root page")
	assert.EqualValues(t, 2, m.InvRecency, "this run's newest page")
	assert.Equal(t, published.FirstSeen, m.FirstSeen, "the first-seen date is the publish's to stamp")
	assert.Equal(t, models.KindAssets, m.Kind)
	assert.Equal(t, lightMergeStats{updated: 1}, stats)
}

func TestMergeLightRanksOfAnAssetSightedOutsideTheRoot(t *testing.T) {
	inRoot := publishedAsset("1")
	inRoot.InvPopularity = 30
	deep := publishedAsset("2")
	deep.InvPopularity = 450
	unranked := publishedAsset("3")
	unranked.InvPopularity = 0
	sightedOnly := func(id string) models.Asset {
		return models.Asset{GameId: id, Title: "Old " + id, InvPopularity: 200 + 9}
	}

	got, _, err := mergeLight(streamOf(inRoot, deep, unranked),
		lightRun{sighted: []models.Asset{sightedOnly("1"), sightedOnly("2"), sightedOnly("3")}, rootDepth: 200}, nil, nil)

	require.NoError(t, err)
	m := byID(got)
	assert.EqualValues(t, 201, m["1"].InvPopularity, "it left the root view: one past its depth, not the slice rank")
	assert.EqualValues(t, 450, m["2"].InvPopularity, "a published slice rank stands")
	assert.EqualValues(t, 209, m["3"].InvPopularity, "no published rank: today's slice rank")
	assert.Zero(t, m["1"].InvRecency, "not in the newest view this run")
}

func TestMergeLightKeepsUnsightedAssets(t *testing.T) {
	a, b := publishedAsset("1"), publishedAsset("2")
	a.InvPopularity, a.InvRecency = 900, 0
	b.InvPopularity, b.InvRecency = 900, 0

	got, stats, err := mergeLight(streamOf(a, b), lightRun{rootDepth: 200}, nil, nil)

	require.NoError(t, err)
	assert.Equal(t, []models.Asset{a, b}, got, "equal in every field, tags and price included")
	assert.Equal(t, lightMergeStats{kept: 2}, stats)
}

func TestMergeLightDemotesAnAssetThatLeftTheRoot(t *testing.T) {
	left := publishedAsset("1")
	left.InvPopularity, left.InvRecency = 12, 5

	got, stats, err := mergeLight(streamOf(left), lightRun{rootDepth: 200}, nil, nil)

	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.EqualValues(t, 201, got[0].InvPopularity, "an unsighted root rank is no longer true")
	assert.Zero(t, got[0].InvRecency)
	assert.Equal(t, "Old 1", got[0].Title, "everything else stands")
	assert.Equal(t, lightMergeStats{updated: 1}, stats)
}

func TestMergeLightWithNoRootReadDemotesNothing(t *testing.T) {
	a := publishedAsset("1")
	a.InvRecency = 0

	got, _, err := mergeLight(streamOf(a), lightRun{}, nil, nil)

	require.NoError(t, err)
	assert.Equal(t, []models.Asset{a}, got)
}

func TestMergeLightLetsAnUnsightedAssetBecomeAGame(t *testing.T) {
	moved, stays, gone := publishedAsset("1"), publishedAsset("2"), publishedAsset("3")
	sightedAndInGames := models.Asset{GameId: "2", Title: "Old 2", InvPopularity: 5}
	games := map[string]struct{}{"1": {}, "2": {}}

	got, stats, err := mergeLight(streamOf(moved, stays, gone), lightRun{sighted: []models.Asset{sightedAndInGames}, rootDepth: 200},
		map[string]struct{}{"3": {}}, games)

	require.NoError(t, err)
	m := byID(got)
	assert.NotContains(t, m, "1", "unsighted and in the games sample: the game wins")
	assert.Contains(t, m, "2", "a sighted asset stays an asset")
	assert.NotContains(t, m, "3", "dropped")
	assert.Equal(t, 1, stats.toGames)
	assert.Equal(t, 1, stats.removed)
}

func TestMergeLightNeverDropsASightedAsset(t *testing.T) {
	a := publishedAsset("1")

	got, stats, err := mergeLight(streamOf(a), lightRun{sighted: []models.Asset{{GameId: "1", Title: "T", InvPopularity: 3}}, rootDepth: 200},
		map[string]struct{}{"1": {}}, nil)

	require.NoError(t, err)
	assert.Len(t, got, 1)
	assert.Zero(t, stats.removed)
}

func TestMergeLightAddsNewAssetsAndSkipsDuplicates(t *testing.T) {
	a := publishedAsset("1")
	fresh := models.Asset{GameId: "9", Title: "Fresh", InvPopularity: 230, InvRecency: 1, Tags: []string{"fonts"}, Kind: models.KindAssets}
	game := publishedAsset("5")
	game.Kind = models.KindGames

	got, stats, err := mergeLight(streamOf(a, a, game), lightRun{sighted: []models.Asset{fresh}, rootDepth: 200}, nil, nil)

	require.NoError(t, err)
	require.Len(t, got, 3-1-1+1, "the duplicate once, the published game left to the games feed, the new asset added")
	assert.Equal(t, fresh, got[len(got)-1], "a new asset is what the sighting says")
	assert.Equal(t, 1, stats.added)
}

func TestMergeLightOfNothingChangesNothing(t *testing.T) {
	var pub []models.Asset
	for i := 0; i < 50; i++ {
		a := publishedAsset(fmt.Sprint(i))
		a.InvPopularity, a.InvRecency = 300+int64(i), 0
		pub = append(pub, a)
	}

	got, stats, err := mergeLight(streamOf(pub...), lightRun{rootDepth: 200}, nil, nil)

	require.NoError(t, err)
	assert.Equal(t, pub, got)
	assert.Equal(t, lightMergeStats{kept: 50}, stats)
	assert.Zero(t, stats.updated+stats.added+stats.removed+stats.toGames)
}

func TestMergeLightStopsOnAStreamError(t *testing.T) {
	boom := fmt.Errorf("disk gone")

	_, _, err := mergeLight(func(func(*models.Asset) error) error { return boom }, lightRun{}, nil, nil)

	assert.ErrorIs(t, err, boom)
}
