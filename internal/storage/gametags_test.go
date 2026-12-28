package storage

import (
	"os"
	"path/filepath"
	"testing"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGameTagsRoundTripAndMissingFile(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assert.Empty(t, GetGameTags().Games)

	f := models.NewGameTagFile()
	f.Games["1"] = models.GameTagReading{Slugs: "a b", At: 5, Outcome: models.GameTagOK}
	require.NoError(t, PutGameTags(f))
	assert.Equal(t, f.Games, GetGameTags().Games)
}

func TestACorruptGameTagsFileIsMovedAsideAndReadAsEmpty(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, GameTagsFileName), []byte("{not json"), 0o644))

	assert.Empty(t, GetGameTags().Games)
	matches, _ := filepath.Glob(filepath.Join(dir, GameTagsFileName+".corrupt-*"))
	assert.Len(t, matches, 1)
	require.NoError(t, PutGameTags(models.NewGameTagFile()), "a write after the corruption is not refused")
}

func TestPutAssetsAndBuildIndexMergeThePageReadings(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	f := models.NewGameTagFile()
	f.Games["g1"] = models.GameTagReading{Slugs: "pixel-art roguelike", Outcome: models.GameTagOK}
	require.NoError(t, PutGameTags(f))
	require.NoError(t, PutTags([]models.Tag{{Slug: "pixel-art", Catalog: models.KindGames}, {Slug: "roguelike", Catalog: models.KindAssets}}))

	games := []models.Asset{{GameId: "g1", Kind: models.KindGames, Genre: "Action", Tags: []string{"mine"}}}
	require.NoError(t, PutAssets(games))
	assert.Equal(t, []string{"mine"}, games[0].Tags, "the caller's list is left as it was")

	got, err := GetAssets()
	require.NoError(t, err)
	assert.Equal(t, []string{"action", "mine", "pixel-art"}, got[0].Tags, "roguelike is only in the assets vocabulary and is shared by one game")

	n, err := BuildIndex(got, money.Fallback())
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

func TestLockGameTagsIsExclusive(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	unlock, ok, err := LockGameTags()
	require.NoError(t, err)
	require.True(t, ok)
	_, ok2, err := LockGameTags()
	require.NoError(t, err)
	assert.False(t, ok2)
	unlock()
	unlock3, ok3, err := LockGameTags()
	require.NoError(t, err)
	assert.True(t, ok3)
	unlock3()
}
