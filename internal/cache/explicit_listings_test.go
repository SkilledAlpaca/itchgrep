package cache

import (
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// explicitListingAssets is listingAssets with an explicit tag on about one
// listing in seven.
func explicitListingAssets(n int) []models.Asset {
	out := listingAssets(n)
	for i := range out {
		if i%7 == 2 {
			out[i].Tags = append(out[i].Tags, models.ExplicitTags[i%len(models.ExplicitTags)])
		}
	}
	return out
}

// A dataset read from listings.dat holds no listings in memory, so the explicit
// bits are made from the engine's tag columns. Hiding must come out the same as
// for the dataset read from assets.json, on every path that counts: the front
// page, the engine, the index, the tag page, and the tag counts.
func TestHidingExplicitListingsIsTheSameFromListingsDat(t *testing.T) {
	assets := explicitListingAssets(700)
	explicit := explicitIDs(assets)
	require.NotEmpty(t, explicit)
	fromFile, fromJSON := bothLoads(t, assets)

	assert.Equal(t, len(explicit), fromFile.ExplicitCount())
	assert.Equal(t, fromJSON.ExplicitCount(), fromFile.ExplicitCount())
	assert.NotEmpty(t, fromFile.current().docs.explicit, "the document map carries the explicit bits")
	assert.NotNil(t, fromFile.current().vis)

	requests := []SearchOptions{
		{},
		{Page: 3},
		{Page: 40},
		{Sort: models.SortTitle},
		{Query: "Title 3"},
		{Query: "quoted", WantCatalogs: true},
		{Tags: []string{"tag-1"}, WantCatalogs: true},
		{ExcludeTags: []string{"2d"}},
		{Kind: models.KindGames, WantCatalogs: true},
	}
	var hidden int64
	for _, opts := range requests {
		hide := opts
		hide.HideExplicit = true
		got, err := fromFile.ask(hide)
		require.NoError(t, err, "%+v", opts)
		want, err := fromJSON.ask(hide)
		require.NoError(t, err, "%+v", opts)
		assert.Equal(t, ids(want), ids(got), "%+v", opts)
		assert.Equal(t, want.Total, got.Total, "%+v", opts)
		assert.Equal(t, want.ExplicitMatches, got.ExplicitMatches, "%+v", opts)
		assert.Equal(t, want.Catalogs, got.Catalogs, "%+v", opts)
		assert.Equal(t, bySlug(want.Tags), bySlug(got.Tags), "%+v", opts)
		for _, a := range got.Assets {
			assert.False(t, explicit[a.GameId], "%+v: %s is explicit", opts, a.GameId)
		}

		shown, err := fromFile.ask(opts)
		require.NoError(t, err, "%+v", opts)
		assert.Equal(t, shown.Total-got.Total, got.ExplicitMatches, "%+v", opts)
		hidden += got.ExplicitMatches
	}
	assert.Positive(t, hidden, "some request has something to hide")

	front, err := fromFile.ask(SearchOptions{HideExplicit: true})
	require.NoError(t, err)
	assert.EqualValues(t, len(assets)-len(explicit), front.Total)
	assert.EqualValues(t, len(explicit), front.ExplicitMatches)

	assert.Equal(t, fromJSON.TagListings(1), fromFile.TagListings(1))
	var seen int
	for page := int64(1); page <= int64(len(assets)/36)+2; page++ {
		r, err := fromFile.ask(SearchOptions{HideExplicit: true, Page: page})
		require.NoError(t, err)
		for _, a := range r.Assets {
			assert.False(t, explicit[a.GameId])
			seen++
		}
	}
	assert.Equal(t, len(assets)-len(explicit), seen, "every visible listing is on some page, once")
}

// A listing that is explicit but whose listing record is not held in memory is
// still found as the source of a Similar list, and still forces the list shown.
func TestAnExplicitSimilarSourceFromListingsDatIsNotHidden(t *testing.T) {
	assets := explicitListingAssets(300)
	fromFile, _ := bothLoads(t, assets)
	var source string
	for _, a := range assets {
		if a.Explicit() && len(a.Tags) > 1 {
			source = a.GameId
			break
		}
	}
	require.NotEmpty(t, source)
	r, err := fromFile.ask(SearchOptions{Like: source, HideExplicit: true})
	require.NoError(t, err)
	assert.True(t, r.ExplicitForced)
	assert.False(t, r.ExplicitHidden)
}
