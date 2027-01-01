package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func putWeeks(t *testing.T, start time.Time, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		fixedTagCountsClock(t, start.AddDate(0, 0, 7*i))
		require.NoError(t, PutAssets(listingsWithTag(models.KindAssets, "a", 5+i, 0)))
	}
}

func TestGetRecentTagCountsReadsOnlyTheNewestWeeks(t *testing.T) {
	useTempDir(t)
	putWeeks(t, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), 6)

	weeks, err := GetRecentTagCounts(2)
	require.NoError(t, err)
	require.Len(t, weeks, 2)
	assert.Equal(t, int64(9), weeks[0].Assets.Tags["a"], "oldest of the two first")
	assert.Equal(t, int64(10), weeks[1].Assets.Tags["a"])
	assert.Less(t, weeks[0].Week, weeks[1].Week)
}

func TestGetRecentTagCountsWithFewerWeeksThanAsked(t *testing.T) {
	useTempDir(t)
	weeks, err := GetRecentTagCounts(2)
	require.NoError(t, err)
	assert.Empty(t, weeks, "no folder is no weeks and no error")

	putWeeks(t, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), 1)
	weeks, err = GetRecentTagCounts(2)
	require.NoError(t, err)
	assert.Len(t, weeks, 1)
}

func TestGetRecentTagCountsSkipsADamagedNewestWeek(t *testing.T) {
	dir := useTempDir(t)
	putWeeks(t, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), 3)
	bad := writeWeekFile(t, dir, "2026-W30.json.gz", []byte("not gzip"), false)

	weeks, err := GetRecentTagCounts(2)
	require.NoError(t, err)
	require.Len(t, weeks, 2, "the two newest readable weeks, not one short")
	assert.Equal(t, "2026-W04", weeks[1].Week)
	_, err = os.Stat(bad)
	assert.True(t, os.IsNotExist(err), "kept aside like GetTagCounts does")
	matches, _ := filepath.Glob(bad + ".corrupt-*")
	assert.Len(t, matches, 1)
}

func TestGetRecentTagCountsAsksForNothingWhenNIsNotPositive(t *testing.T) {
	useTempDir(t)
	putWeeks(t, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), 2)
	weeks, err := GetRecentTagCounts(0)
	require.NoError(t, err)
	assert.Empty(t, weeks)
}

func TestTagCountsStampMovesWithTheNewestWeek(t *testing.T) {
	useTempDir(t)
	assert.Equal(t, "", TagCountsStamp(), "nothing stored")

	putWeeks(t, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), 1)
	first := TagCountsStamp()
	assert.NotEmpty(t, first)
	assert.Contains(t, first, "2026-W02")

	putWeeks(t, time.Date(2026, 1, 12, 0, 0, 0, 0, time.UTC), 1)
	assert.NotEqual(t, first, TagCountsStamp())
}

func TestPutTagCountsWeekWritesWhatGetReads(t *testing.T) {
	useTempDir(t)
	w := TagCountsWeek{Version: TagCountsVersion, Week: "2026-W10", Time: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC),
		Assets: TagCountSet{Listings: 9, Tags: map[string]int64{"x": 9}}}
	require.NoError(t, PutTagCountsWeek(w))
	got, err := GetRecentTagCounts(1)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, fmt.Sprint(w.Assets.Tags), fmt.Sprint(got[0].Assets.Tags))
}
