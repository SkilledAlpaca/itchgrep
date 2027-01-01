package listings

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withDetails(n int) []models.Asset {
	assets := sample(n)
	for i := range assets {
		if i%3 != 0 {
			continue
		}
		a := &assets[i]
		a.Score, a.Ratings = 30+i%21, 1+i
		a.Platforms = []string{"windows", "linux"}[:1+i%2]
		a.Engines = []string{fmt.Sprint("E", i%4)}
		a.Licenses = []string{[]string{"MIT", "CC0"}[i%2]}
		a.Session = models.Sessions[i%len(models.Sessions)].Slug
		a.Inputs = []string{"keyboard"}
		a.Languages = []string{"en", "pt-br"}[:1+i%2]
		a.Access = []string{"subtitles"}
	}
	return assets
}

func detailsOf(t *testing.T, c *Columns) *DetailColumns {
	t.Helper()
	require.NotNil(t, c.Details)
	return c.Details
}

func TestDetailColumnsAreComputedFromTheListings(t *testing.T) {
	assets := withDetails(30)
	cols := Compute(len(assets), func(i int) *models.Asset { return &assets[i] }, money.Fallback())
	d := detailsOf(t, cols)
	require.Len(t, d.Score, 30)
	assert.EqualValues(t, assets[0].Score, d.Score[0])
	assert.EqualValues(t, assets[0].Ratings, d.Ratings[0])
	assert.EqualValues(t, 0, d.Score[1], "a listing with no details has none")
	assert.EqualValues(t, 1<<uint(models.FacetIndex(models.Platforms, "windows")), d.Platforms[0])
	assert.EqualValues(t, 1+models.FacetIndex(models.Sessions, assets[3].Session), d.Session[3])
	assert.EqualValues(t, 0, d.Session[1])
	assert.Equal(t, 4, len(d.Engines), "four different engines")
	assert.Equal(t, 2, len(d.Licenses))
	bit := -1
	for b, n := range d.Engines {
		if n == "E0" {
			bit = b
		}
	}
	require.GreaterOrEqual(t, bit, 0)
	assert.NotZero(t, d.Engine[0]&(1<<uint(bit)))
}

func TestNoDetailColumnsWhenNoListingHasDetails(t *testing.T) {
	assets := sample(20)
	cols := Compute(len(assets), func(i int) *models.Asset { return &assets[i] }, money.Fallback())
	assert.Nil(t, cols.Details)
}

func TestTheVocabularyOfEnginesAndLicensesIsCapped(t *testing.T) {
	assets := sample(200)
	for i := range assets {
		assets[i].Engines = []string{fmt.Sprintf("Engine %02d", i%40)}
		assets[i].Score, assets[i].Ratings = 40, 10
		assets[i].Licenses = []string{fmt.Sprintf("License %02d", i%20)}
	}
	for i := 0; i < 40; i++ {
		assets[i].Engines = []string{"Common"}
		assets[i].Licenses = []string{"Common"}
	}
	cols := Compute(len(assets), func(i int) *models.Asset { return &assets[i] }, money.Fallback())
	d := detailsOf(t, cols)
	assert.Len(t, d.Engines, models.MaxServedEngines)
	assert.Len(t, d.Licenses, models.MaxServedLicenses)
	assert.Equal(t, "Common", d.Engines[0], "the most common name has the first bit")
	assert.Equal(t, "Common", d.Licenses[0])
	assert.EqualValues(t, 1, d.Engine[0])
	var over int
	for i := range assets {
		if d.Engine[i] == 0 {
			over++
		}
	}
	assert.Greater(t, over, 0, "a listing whose only engine is past the cap has none")
}

func TestTheDetailsFileRoundTripsAndTheListingsFileStaysVersionTwo(t *testing.T) {
	fixedKey(t)
	assets := withDetails(50)
	path := writeSample(t, assets)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.EqualValues(t, 2, binary.LittleEndian.Uint32(raw[8:]), "an older build must still open listings.dat")

	f, cols, err := Open(path)
	require.NoError(t, err)
	defer f.Close()
	assert.NoError(t, f.DetailsProblem)
	want := Compute(len(assets), func(i int) *models.Asset { return &assets[i] }, money.Fallback())
	assert.Equal(t, want, cols)
	require.NotNil(t, cols.Details)
	_, err = os.Stat(filepath.Join(filepath.Dir(path), DetailsFileName))
	assert.NoError(t, err)
}

func TestNoDetailsFileIsWrittenWithoutDetails(t *testing.T) {
	fixedKey(t)
	path := writeSample(t, sample(20))
	_, err := os.Stat(filepath.Join(filepath.Dir(path), DetailsFileName))
	assert.True(t, os.IsNotExist(err))
	f, cols, err := Open(path)
	require.NoError(t, err)
	defer f.Close()
	assert.Nil(t, cols.Details)
	assert.NoError(t, f.DetailsProblem)
}

func TestADamagedDetailsFileLeavesTheListingsUsableWithoutDetails(t *testing.T) {
	fixedKey(t)
	path := writeSample(t, withDetails(50))
	dpath := filepath.Join(filepath.Dir(path), DetailsFileName)
	raw, err := os.ReadFile(dpath)
	require.NoError(t, err)
	raw[len(raw)/2] ^= 0xff
	require.NoError(t, os.WriteFile(dpath, raw, 0o644))

	f, cols, err := Open(path)
	require.NoError(t, err, "the listings are fine")
	defer f.Close()
	assert.Nil(t, cols.Details)
	assert.ErrorIs(t, f.DetailsProblem, ErrCorrupt)
	_, _, err = Check(path)
	assert.ErrorIs(t, err, ErrCorrupt, "the check of a published index names the damaged file")
}

func TestADetailsFileFromAnotherBuildIsRefused(t *testing.T) {
	fixedKey(t)
	a := writeSample(t, withDetails(50))
	b := writeSample(t, withDetails(50))
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(b), DetailsFileName))
	require.NoError(t, err)
	copy(raw[24:40], []byte("some other build"))
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(a), DetailsFileName), raw, 0o644))
	f, cols, err := Open(a)
	require.NoError(t, err)
	defer f.Close()
	assert.Nil(t, cols.Details)
	assert.Error(t, f.DetailsProblem)
}

func TestTheKindOfEveryCategoryIsInTheFlagsAndOnlyGamesSetTheGamesFlag(t *testing.T) {
	assets := sample(12)
	kinds := append([]string{models.KindAssets, models.KindGames}, models.MoreKinds...)
	for i := range assets {
		assets[i].Kind = kinds[i%len(kinds)]
	}
	cols := Compute(len(assets), func(i int) *models.Asset { return &assets[i] }, money.Fallback())
	for i := range assets {
		assert.Equal(t, assets[i].KindOrAsset(), KindOfFlags(cols.Flags[i]), "listing %d", i)
		assert.Equal(t, assets[i].Kind == models.KindGames, cols.Flags[i]&FlagGames != 0)
	}
	assert.Equal(t, models.KindAssets, KindOfFlags(0))
	assert.Equal(t, models.KindGames, KindOfFlags(FlagGames))
}
