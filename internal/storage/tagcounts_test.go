package storage

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fixedTagCountsClock(t *testing.T, at time.Time) {
	t.Helper()
	old := tagCountsNow
	tagCountsNow = func() time.Time { return at }
	t.Cleanup(func() { tagCountsNow = old })
}

func listingsWithTag(kind, tag string, n int, pop int64) []models.Asset {
	out := make([]models.Asset, n)
	for i := range out {
		out[i] = models.Asset{GameId: fmt.Sprintf("%s-%s-%d", kind, tag, i), Kind: kind, Tags: []string{tag}, InvPopularity: pop}
	}
	return out
}

func TestTagCountsISOWeekIsUTC(t *testing.T) {
	assert.Equal(t, "2026-W53", tagCountsWeek(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)))
	assert.Equal(t, "2026-W53", tagCountsWeek(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, "2027-W01", tagCountsWeek(time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)))
	la := time.FixedZone("la", -8*3600)
	assert.Equal(t, "2027-W01", tagCountsWeek(time.Date(2027, 1, 3, 20, 0, 0, 0, la)), "Sunday evening in California is Monday in UTC")
}

func TestTagCounterSplitsKindsAndUnrankedAndNormalizes(t *testing.T) {
	c := newTagCounter()
	for i := 0; i < TagCountsMinListings; i++ {
		c.add(&models.Asset{Kind: "", Tags: []string{"Pixel-Art", "pixel-art", "bad tag", " 2d "}})
		c.add(&models.Asset{Kind: models.KindAssets, Tags: []string{"pixel-art"}})
		c.add(&models.Asset{Kind: models.KindGames, InvPopularity: 5, Tags: []string{"pixel-art", "nsfw"}})
		c.add(&models.Asset{Kind: models.KindGames, InvPopularity: models.UnrankedPopularity, Tags: []string{"pixel-art"}})
		c.add(&models.Asset{Kind: models.KindGames, InvPopularity: models.UnrankedPopularity + 9})
	}

	w := c.week(time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC))
	assert.Equal(t, TagCountsVersion, w.Version)
	assert.Equal(t, "2026-W10", w.Week)
	assert.Equal(t, int64(10), w.Assets.Listings)
	assert.Equal(t, map[string]int64{"pixel-art": 10, "2d": 5}, w.Assets.Tags, "a tag twice on one listing counts once; a slug no page accepts is left out")
	assert.Equal(t, int64(2), w.Assets.DistinctTags)
	assert.Equal(t, int64(5), w.Games.Listings)
	assert.Equal(t, map[string]int64{"pixel-art": 5, "nsfw": 5}, w.Games.Tags, "explicit tags are stored like any other")
	assert.Equal(t, int64(10), w.GamesUnranked.Listings, "a listing with no tags still counts")
	assert.Equal(t, map[string]int64{"pixel-art": 5}, w.GamesUnranked.Tags)
}

func TestTagCounterDropsRareTagsButKeepsTheDistinctCount(t *testing.T) {
	c := newTagCounter()
	for _, a := range listingsWithTag(models.KindAssets, "common", 5, 0) {
		c.add(&a)
	}
	for _, a := range listingsWithTag(models.KindAssets, "rare", 4, 0) {
		c.add(&a)
	}
	w := c.week(time.Now())
	assert.Equal(t, map[string]int64{"common": 5}, w.Assets.Tags)
	assert.Equal(t, int64(2), w.Assets.DistinctTags)
	assert.Equal(t, int64(9), w.Assets.Listings)
}

func TestPutAssetsRecordsTheWeekAndALaterPublishReplacesIt(t *testing.T) {
	useTempDir(t)
	fixedTagCountsClock(t, time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))

	require.NoError(t, PutAssets(listingsWithTag(models.KindAssets, "a", 6, 0)))
	weeks, err := GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	require.Len(t, weeks, 1)
	assert.Equal(t, "2026-W10", weeks[0].Week)
	assert.Equal(t, map[string]int64{"a": 6}, weeks[0].Assets.Tags)

	fixedTagCountsClock(t, time.Date(2026, 3, 6, 10, 0, 0, 0, time.UTC))
	require.NoError(t, PutAssets(listingsWithTag(models.KindAssets, "b", 7, 0)))
	weeks, err = GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	require.Len(t, weeks, 1, "the same week keeps one entry")
	assert.Equal(t, map[string]int64{"b": 7}, weeks[0].Assets.Tags)
	assert.True(t, weeks[0].Time.Equal(time.Date(2026, 3, 6, 10, 0, 0, 0, time.UTC)))

	fixedTagCountsClock(t, time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC))
	require.NoError(t, PutAssets(listingsWithTag(models.KindAssets, "c", 5, 0)))
	weeks, err = GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	require.Len(t, weeks, 2)
	assert.Equal(t, []string{"2026-W10", "2026-W11"}, []string{weeks[0].Week, weeks[1].Week}, "oldest first")
}

func TestTagCountsKeepOnlyTheNewest104Weeks(t *testing.T) {
	useTempDir(t)
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < maxTagCountWeeks+3; i++ {
		fixedTagCountsClock(t, start.AddDate(0, 0, 7*i))
		require.NoError(t, PutAssets(listingsWithTag(models.KindAssets, "a", 5, 0)))
	}
	weeks, err := GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	require.Len(t, weeks, maxTagCountWeeks)
	assert.Equal(t, tagCountsWeek(start.AddDate(0, 0, 7*3)), weeks[0].Week)
	assert.Equal(t, tagCountsWeek(start.AddDate(0, 0, 7*(maxTagCountWeeks+2))), weeks[maxTagCountWeeks-1].Week)
}

func TestGetTagCountsWithNothingStored(t *testing.T) {
	useTempDir(t)
	weeks, err := GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	assert.Empty(t, weeks)
}

func writeWeekFile(t *testing.T, dir, name string, raw []byte, gz bool) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, TagCountsDirName), 0o755))
	p := filepath.Join(dir, TagCountsDirName, name)
	f, err := os.Create(p)
	require.NoError(t, err)
	defer f.Close()
	if gz {
		w := gzip.NewWriter(f)
		_, err = w.Write(raw)
		require.NoError(t, err)
		require.NoError(t, w.Close())
	} else {
		_, err = f.Write(raw)
		require.NoError(t, err)
	}
	return p
}

func TestADamagedWeekFileIsKeptAsideAndTheRestStillRead(t *testing.T) {
	dir := useTempDir(t)
	fixedTagCountsClock(t, time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))
	bad := writeWeekFile(t, dir, "2026-W10.json.gz", []byte("not gzip"), false)
	writeWeekFile(t, dir, "2026-W09.json.gz", []byte(`{"Version":1,"Week":"2026-W09"}`), true)

	weeks, err := GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	require.Len(t, weeks, 1)
	assert.Equal(t, "2026-W09", weeks[0].Week)
	_, err = os.Stat(bad)
	assert.True(t, os.IsNotExist(err), "the damaged file is out of the way")
	matches, _ := filepath.Glob(bad + ".corrupt-*")
	assert.Len(t, matches, 1)

	require.NoError(t, PutAssets(listingsWithTag(models.KindAssets, "a", 5, 0)), "a publish after the damage still works")
	weeks, err = GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	assert.Len(t, weeks, 2)
}

func TestANewerVersionWeekFileIsKeptAsideNotOverwritten(t *testing.T) {
	dir := useTempDir(t)
	fixedTagCountsClock(t, time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))
	newer := writeWeekFile(t, dir, "2026-W10.json.gz", []byte(fmt.Sprintf(`{"Version":%d,"Week":"2026-W10"}`, TagCountsVersion+1)), true)

	weeks, err := GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	assert.Empty(t, weeks)
	matches, _ := filepath.Glob(newer + ".corrupt-*")
	assert.Len(t, matches, 1, "kept for the build that wrote it")

	require.NoError(t, PutAssets(listingsWithTag(models.KindAssets, "a", 5, 0)))
	weeks, err = GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	require.Len(t, weeks, 1)
	assert.Equal(t, TagCountsVersion, weeks[0].Version)
}

func TestAFileTheNameDoesNotMatchTheWeekOfIsKeptAside(t *testing.T) {
	dir := useTempDir(t)
	raw, _ := json.Marshal(TagCountsWeek{Version: TagCountsVersion, Week: "2026-W01"})
	p := writeWeekFile(t, dir, "2026-W10.json.gz", raw, true)
	weeks, err := GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	assert.Empty(t, weeks)
	matches, _ := filepath.Glob(p + ".corrupt-*")
	assert.Len(t, matches, 1)
}

func TestAFailureToRecordNeverFailsThePublish(t *testing.T) {
	dir := useTempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, TagCountsDirName), []byte("a file where the folder goes"), 0o644))

	require.NoError(t, PutAssets(listingsWithTag(models.KindAssets, "a", 5, 0)))
	got, err := GetAssets()
	require.NoError(t, err)
	assert.Len(t, got, 5, "assets.json was written")
}

func TestOtherFilesInTheFolderAreIgnored(t *testing.T) {
	dir := useTempDir(t)
	writeWeekFile(t, dir, "notes.txt", []byte("hi"), false)
	writeWeekFile(t, dir, "2026-W10.json.gz.tmp-123", []byte("half"), false)
	weeks, err := GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	assert.Empty(t, weeks)
}

func TestAnEmptyListStillRecordsAWeek(t *testing.T) {
	useTempDir(t)
	require.NoError(t, PutAssets([]models.Asset{}))
	weeks, err := GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	require.Len(t, weeks, 1)
	assert.Equal(t, int64(0), weeks[0].Assets.Listings)
}

func TestTheGenreTagIsCounted(t *testing.T) {
	useTempDir(t)
	require.NoError(t, PutAssets([]models.Asset{{GameId: "1", Kind: models.KindGames, Genre: "Platformer"}}))
	weeks, err := GetRecentTagCounts(math.MaxInt)
	require.NoError(t, err)
	require.Len(t, weeks, 1)
	assert.Equal(t, int64(1), weeks[0].Games.DistinctTags, "the tag the published list carries is the tag counted")
}
