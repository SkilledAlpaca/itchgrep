package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"itchgrep/internal/listings"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildable(n int) []models.Asset {
	out := make([]models.Asset, n)
	for i := range out {
		out[i] = models.Asset{
			GameId: fmt.Sprint(500 + i), Title: fmt.Sprintf("Thing %d", i), Author: "Ann",
			Tags: []string{"b", "a", "b"}, InvPopularity: int64(n - i), Genre: "Action", Kind: models.KindGames,
		}
	}
	return out
}

func TestBuildIndexLeavesTheCallersListAsItWas(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := buildable(40)
	before, err := json.Marshal(assets)
	require.NoError(t, err)
	tags := assets[0].Tags

	_, err = BuildIndex(assets, money.Fallback())
	require.NoError(t, err)

	after, err := json.Marshal(assets)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "neither the order nor a tag was changed")
	assert.Equal(t, []string{"b", "a", "b"}, tags)
	assert.Equal(t, 40, len(assets))
}

func TestBuildIndexGivesTheIndexAndItsListingsOneBuildID(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := buildable(40)

	n, err := BuildIndex(assets, money.Fallback())
	require.NoError(t, err)
	require.Equal(t, 40, n)
	staging := StagingIndexPath()

	id, count, err := listings.Check(filepath.Join(staging, listings.FileName))
	require.NoError(t, err, "the file written is a whole one")
	assert.Equal(t, 40, count)
	sideID, sideCount, err := ReadListingsBuild(staging)
	require.NoError(t, err)
	assert.Equal(t, id, sideID)
	assert.Equal(t, 40, sideCount)
	idx, err := bleve.Open(staging)
	require.NoError(t, err)
	defer idx.Close()
	raw, err := idx.GetInternal(BuildIDKey)
	require.NoError(t, err)
	assert.Equal(t, id.String(), string(raw))
}

func TestTwoBuildsOfTheSameListsHaveDifferentBuildIDs(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := buildable(5)
	_, err := BuildIndex(assets, money.Fallback())
	require.NoError(t, err)
	a, _, err := ReadListingsBuild(StagingIndexPath())
	require.NoError(t, err)
	_, err = BuildIndex(assets, money.Fallback())
	require.NoError(t, err)
	b, _, err := ReadListingsBuild(StagingIndexPath())
	require.NoError(t, err)
	assert.NotEqual(t, a, b)
}

func TestAListTheFormatCannotHoldPublishesTheIndexWithoutListings(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := buildable(5)
	assets[2].GameId = "not-a-number"

	n, err := BuildIndex(assets, money.Fallback())

	require.NoError(t, err)
	assert.Equal(t, 5, n)
	assert.NoFileExists(t, filepath.Join(StagingIndexPath(), listings.FileName))
	_, _, err = ReadListingsBuild(StagingIndexPath())
	assert.ErrorIs(t, err, ErrListingsUnsupported, "recorded, so that a missing file is told from one that was never possible")
}

func TestAListingsBuildFileThatIsNotOneIsAnError(t *testing.T) {
	dir := t.TempDir()
	for _, body := range []string{"", "zz 5", "00000000000000000000000000000001 x", "00000000000000000000000000000000 5"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, ListingsBuildFileName), []byte(body), 0o644))
		_, _, err := ReadListingsBuild(dir)
		assert.Error(t, err, "%q", body)
	}
}
