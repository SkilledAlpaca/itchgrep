package models

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListingDayPrefersPublishedThenReleasedThenFound(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	day := func(y int, m time.Month, d int) int64 { return time.Date(y, m, d, 15, 0, 0, 0, time.UTC).Unix() }
	pub, rel, found := day(2024, 1, 5), day(2023, 6, 1), day(2025, 3, 3)
	dayNo := func(unix int64) int { return int(unix / 86400) }

	assert.Equal(t, dayNo(pub), ListingDay(pub, rel, found, now))
	assert.Equal(t, dayNo(rel), ListingDay(0, rel, found, now))
	assert.Equal(t, dayNo(found), ListingDay(0, 0, found, now))
	assert.Zero(t, ListingDay(0, 0, 0, now))
	assert.Zero(t, ListingDay(-5, 0, 0, now), "a negative time is not a date")
}

func TestListingDayNeverLooksPastNow(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour).Unix()
	past := now.Add(-48 * time.Hour).Unix()
	assert.Equal(t, int(past/86400), ListingDay(future, future, past, now), "future dates are passed over")
	assert.Zero(t, ListingDay(future, future, future, now), "and when only future dates are known there is none")
	assert.Equal(t, int(now.Unix()/86400), ListingDay(now.Unix(), 0, 0, now), "now itself is allowed")
	assert.Zero(t, DatedDay(1<<40, time.Unix(1<<41, 0)), "a day past what sixteen bits hold is not stored")
}

func TestDatedIsADetailAndIsCarriedByCopyDetails(t *testing.T) {
	assert.True(t, Asset{Dated: 19000}.HasDetails())
	var a Asset
	a.CopyDetails(Asset{Dated: 19000})
	assert.Equal(t, 19000, a.Dated)
	a.CopyDetails(Asset{})
	assert.Zero(t, a.Dated, "a newer read replaces the whole set")
}

func TestDatedIsOmittedFromTheJSONWhenUnknown(t *testing.T) {
	b, err := json.Marshal(Asset{GameId: "1"})
	require.NoError(t, err)
	assert.NotContains(t, string(b), "Dated")
	b, err = json.Marshal(Asset{GameId: "1", Dated: 19000})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"Dated":19000`)
}
