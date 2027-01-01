package cache

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListingsByIDKeepTheAskedOrderAndCountWhatIsMissingOrHidden(t *testing.T) {
	assets := explicitListingAssets(40)
	explicit := explicitIDs(assets)
	require.NotEmpty(t, explicit)
	var hiddenID, plainA, plainB string
	for _, a := range assets {
		switch {
		case explicit[a.GameId] && hiddenID == "":
			hiddenID = a.GameId
		case !explicit[a.GameId] && plainA == "":
			plainA = a.GameId
		case !explicit[a.GameId] && plainB == "":
			plainB = a.GameId
		}
	}
	fromFile, fromJSON := bothLoads(t, assets)

	for name, c := range map[string]*Cache{"listings.dat": fromFile, "assets.json": fromJSON} {
		got, err := c.ListingsByID([]string{plainB, "999999999", hiddenID, plainA}, true)
		require.NoError(t, err, name)
		require.Len(t, got.Assets, 2, name)
		assert.Equal(t, plainB, got.Assets[0].GameId, name+": the order asked for")
		assert.Equal(t, plainA, got.Assets[1].GameId, name)
		assert.Equal(t, 1, got.Missing, name)
		assert.Equal(t, 1, got.ExplicitHidden, name)

		shown, err := c.ListingsByID([]string{plainB, hiddenID}, false)
		require.NoError(t, err, name)
		assert.Len(t, shown.Assets, 2, name)
		assert.Zero(t, shown.ExplicitHidden, name)
	}
}

func TestListingsByIDBeforeTheFirstLoadIsNotReady(t *testing.T) {
	_, err := NewCache(36).ListingsByID([]string{"1"}, true)
	assert.ErrorIs(t, err, ErrNotReady)
}
