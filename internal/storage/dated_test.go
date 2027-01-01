package storage

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itchgrep/pkg/models"
)

func TestReadGivesTheDateOfARecordWithoutDetails(t *testing.T) {
	v := NewDetailVocab()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	v.SetNow(now)
	v.Freeze()

	a, ok := v.Read(CatalogRecord{Found: 1_700_000_000})
	require.True(t, ok)
	assert.Equal(t, 1_700_000_000/86400, a.Dated)
	assert.False(t, a.Rated())

	a, ok = v.Read(CatalogRecord{Sighted: 1_700_000_000})
	require.True(t, ok, "Found is cleared after a publish and Sighted stays")
	assert.Equal(t, 1_700_000_000/86400, a.Dated)

	_, ok = v.Read(CatalogRecord{})
	assert.False(t, ok)
	_, ok = v.Read(CatalogRecord{Found: now.Add(time.Hour).Unix()})
	assert.False(t, ok, "a date in the future is nothing")

	a, ok = v.Read(CatalogRecord{Details: CatalogDetailsVersion, Published: 1_700_000_000, Released: 1_600_000_000, Found: 1_710_000_000})
	require.True(t, ok)
	assert.Equal(t, 1_700_000_000/86400, a.Dated)
}

func TestDetailTableDatesFillInOnlyWhatTheDetailsLeaveOpen(t *testing.T) {
	tab := NewDetailTable()
	withDate := models.Asset{Score: 40, Ratings: 5, Dated: 19000}
	noDate := models.Asset{Score: 41, Ratings: 5}
	tab.Add(1, 0, &withDate)
	tab.Add(2, 0, &noDate)
	tab.AddDate(1, 10, 19500)
	tab.AddDate(2, 10, 19500)
	tab.AddDate(2, 20, 19600)
	tab.AddDate(3, 10, 19700)
	tab.AddDate(4, 10, 0)
	tab.Finish()

	var a models.Asset
	require.True(t, tab.Apply(1, &a))
	assert.Equal(t, 19000, a.Dated, "the details' own date stands")
	a = models.Asset{}
	require.True(t, tab.Apply(2, &a))
	assert.Equal(t, 41, a.Score)
	assert.Equal(t, 19600, a.Dated, "the latest read of the day fills the gap")
	a = models.Asset{Score: 7}
	require.True(t, tab.Apply(3, &a))
	assert.Equal(t, 7, a.Score, "a date alone touches nothing else")
	assert.Equal(t, 19700, a.Dated)
	assert.False(t, tab.Apply(4, &a))
}

func TestTheAssetCodecKeepsTheDate(t *testing.T) {
	in := models.Asset{GameId: "5", Title: "T", Dated: 19123}
	var out models.Asset
	require.NoError(t, decodeAsset(encodeAsset(nil, &in), &out))
	assert.Equal(t, 19123, out.Dated)
}
