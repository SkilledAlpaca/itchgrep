package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"itchgrep/internal/listings"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func detailsPath() string { return filepath.Join(storage.IndexPath(), listings.DetailsFileName) }

func assetsWithDetails(n int) []models.Asset {
	out := publishedAssets(n)
	for i := range out {
		out[i].Score, out[i].Ratings, out[i].Platforms = 45, 10+i, []string{"linux"}
	}
	return out
}

func TestADetailsFileThatWasWrittenAndIsMissingIsRebuiltOnce(t *testing.T) {
	rebuilds := published(t, assetsWithDetails(30))
	require.FileExists(t, detailsPath())
	assert.True(t, storage.ListingsBuildHasDetails(storage.IndexPath()))
	assert.Empty(t, listingsProblem(storage.IndexPath()))

	require.NoError(t, os.Remove(detailsPath()))
	assert.Contains(t, listingsProblem(storage.IndexPath()), listings.DetailsFileName)

	require.NoError(t, checkListings(0))
	assert.EqualValues(t, 1, rebuilds.Load())
	assert.FileExists(t, detailsPath())
	assert.Empty(t, listingsProblem(storage.IndexPath()))

	require.NoError(t, checkListings(0))
	assert.EqualValues(t, 1, rebuilds.Load(), "no loop")
}

func TestAMissingDetailsFileIsNoDamageWhenNoneWasWritten(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	assert.NoFileExists(t, detailsPath())
	assert.False(t, storage.ListingsBuildHasDetails(storage.IndexPath()))
	assert.Empty(t, listingsProblem(storage.IndexPath()))
	require.NoError(t, checkListings(0))
	assert.Zero(t, rebuilds.Load())
}

func TestTheBuildRecordOfAnOlderBuildHasNoThirdWordAndTheWordDoesNotUpsetTheTwoItReads(t *testing.T) {
	published(t, assetsWithDetails(30))
	raw, err := os.ReadFile(filepath.Join(storage.IndexPath(), storage.ListingsBuildFileName))
	require.NoError(t, err)
	id, n, err := storage.ReadListingsBuild(storage.IndexPath())
	require.NoError(t, err)
	assert.Equal(t, 30, n)
	assert.Equal(t, id.String()+" 30 details", strings.TrimSpace(string(raw)))

	// A file as today's builds write it: two words, and a missing details file is
	// not damage.
	require.NoError(t, os.WriteFile(filepath.Join(storage.IndexPath(), storage.ListingsBuildFileName), []byte(id.String()+" 30\n"), 0o644))
	require.NoError(t, os.Remove(detailsPath()))
	assert.False(t, storage.ListingsBuildHasDetails(storage.IndexPath()))
	assert.Empty(t, listingsProblem(storage.IndexPath()))
}
