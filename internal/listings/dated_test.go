package listings

import (
	"testing"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheDateColumnIsComputedAndSurvivesTheDetailsFile(t *testing.T) {
	assets := sample(12)
	assets[2].Dated = 19000
	assets[7].Dated = 20000
	assets[9].Dated = models.MaxDatedDay + 5
	cols := Compute(len(assets), func(i int) *models.Asset { return &assets[i] }, money.Fallback())
	d := detailsOf(t, cols)
	assert.EqualValues(t, 19000, d.Dated[2])
	assert.EqualValues(t, 20000, d.Dated[7])
	assert.EqualValues(t, 0, d.Dated[0])
	assert.EqualValues(t, 0, d.Dated[9], "a day sixteen bits cannot hold is not stored")

	fixedKey(t)
	path := writeSample(t, assets)
	f, back, err := Open(path)
	require.NoError(t, err)
	defer f.Close()
	require.NoError(t, f.DetailsProblem)
	got := back.Details
	require.NotNil(t, got)
	assert.EqualValues(t, 19000, got.Dated[2])
	assert.EqualValues(t, 20000, got.Dated[7])
}
