package main

import (
	"os"
	"testing"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCrawlTotalDistrustsAClaimFarBelowThePreviousPublish(t *testing.T) {
	cases := []struct {
		name                      string
		claimed, catalog, indexed int64
		floor                     float64
		wantTotal                 int64
		wantAdjusted              bool
	}{
		{"claim 100 against 1500", 100, 1500, 1440, 0.75, 1500, true},
		{"claim zero", 0, 1500, 1440, 0.75, 1500, true},
		{"indexed above the catalog", 100, 1000, 1440, 0.75, 1440, true},
		{"claim just under the floor", 1124, 1500, 1440, 0.75, 1500, true},
		{"claim at the floor", 1125, 1500, 1440, 0.75, 1125, false},
		{"claim above the previous", 1700, 1500, 1440, 0.75, 1700, false},
		{"nothing published before", 100, 0, 0, 0.75, 100, false},
		{"floor zero accepts the claim", 100, 1500, 1440, 0, 100, false},
	}
	for _, c := range cases {
		total, adjusted := crawlTotal(c.claimed, c.catalog, c.indexed, c.floor)
		assert.Equal(t, c.wantTotal, total, c.name)
		assert.Equal(t, c.wantAdjusted, adjusted, c.name)
	}
}

func TestCheckNotShrunkRefusesUnderTheFloorOfThePreviousCount(t *testing.T) {
	assert.Error(t, checkNotShrunk(288, 1440, 0.75))
	assert.Error(t, checkNotShrunk(1079, 1440, 0.75))
	assert.NoError(t, checkNotShrunk(1080, 1440, 0.75))
	assert.NoError(t, checkNotShrunk(1500, 1440, 0.75))
	assert.NoError(t, checkNotShrunk(5, 0, 0.75), "nothing published before")
	assert.NoError(t, checkNotShrunk(5, 1440, 0), "a floor of zero accepts a real shrink")
}

func TestAShrunkCrawlIsRefusedAndThePreviousDataStaysLive(t *testing.T) {
	fakePhases(t, assetEntries("new", 288), nil)
	seedPublished(t, assetEntries("old", 1440), nil)
	require.NoError(t, storage.PutStats(models.Stats{Indexed: 1440, Catalog: 1500}))

	err := fetchAndStoreAssets()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "below COVERAGE_FLOOR")
	assets, _ := publishedKinds(t)
	assert.Len(t, assets, 1440, "assets.json is the previous one")
	assert.Equal(t, "old0", assets[0].GameId)
	_, statErr := os.Stat(storage.IndexPath())
	assert.True(t, os.IsNotExist(statErr), "no index was published over the previous one")
	st, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 1440, st.Indexed, "the stats still describe what is live")
}

func TestAnOperatorAcceptsARealShrinkWithAZeroFloor(t *testing.T) {
	fakePhases(t, assetEntries("new", 288), nil)
	seedPublished(t, assetEntries("old", 1440), nil)
	t.Setenv("COVERAGE_FLOOR", "0")

	require.NoError(t, fetchAndStoreAssets())

	assets, _ := publishedKinds(t)
	assert.Len(t, assets, 288)
}

func TestAShrunkCrawlWithGamesCountsOnlyAssetsAgainstTheFloor(t *testing.T) {
	fakePhases(t, assetEntries("new", 1100), nil)
	seedPublished(t, assetEntries("old", 1440), gameEntries("g", 5000))

	require.NoError(t, fetchAndStoreAssets(), "1,100 of 1,440 assets is above three quarters; the games do not count")
}

func TestPresizingIsBoundedWhateverTheCountPageClaims(t *testing.T) {
	assert.LessOrEqual(t, expectedEntries(90_000_000, 0, 36), int64(maxPresize))
	assert.LessOrEqual(t, expectedEntries(90_000_000, 5000, 36), int64(maxPresize))
	assert.LessOrEqual(t, expectedEntries(0, 1<<62, 1<<62), int64(maxPresize), "no overflow from a hostile page size")
	assert.LessOrEqual(t, expectedEntries(1<<62, 0, 36), int64(maxPresize))
	assert.EqualValues(t, 1000, expectedEntries(1000, 5000, 36))
}
