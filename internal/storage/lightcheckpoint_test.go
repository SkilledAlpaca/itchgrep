package storage

import (
	"os"
	"path/filepath"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fileExists(t *testing.T, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(Dir(), name))
	return err == nil
}

func TestLightCheckpointHasItsOwnFile(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	full := Checkpoint{Phase: PhaseGames, Assets: []models.Asset{{GameId: "g1"}}, DoneSlices: []string{"games/root"}}
	light := Checkpoint{Phase: PhaseLight, Assets: []models.Asset{{GameId: "a1"}, {GameId: "a2"}}, DoneSlices: []string{"root"}, Part: 3, Parts: 8}

	require.NoError(t, PutCheckpoint(full))
	before, err := os.ReadFile(filepath.Join(Dir(), CheckpointFileName))
	require.NoError(t, err)
	require.NoError(t, PutCheckpoint(light))

	after, err := os.ReadFile(filepath.Join(Dir(), CheckpointFileName))
	require.NoError(t, err)
	assert.Equal(t, before, after, "writing the light checkpoint leaves checkpoint.json as it was")
	assert.True(t, fileExists(t, CheckpointLightFileName))

	got, _, err := GetCheckpointFor(PhaseLight)
	require.NoError(t, err)
	assert.Equal(t, PhaseLight, got.Phase)
	assert.Len(t, got.Assets, 2)
	assert.Equal(t, 3, got.Part)
	assert.Equal(t, 8, got.Parts)
	plain, _, err := GetCheckpoint()
	require.NoError(t, err)
	assert.Equal(t, PhaseGames, plain.PhaseOrAssets(), "the plain reader still reads checkpoint.json")

	lightBefore, err := os.ReadFile(filepath.Join(Dir(), CheckpointLightFileName))
	require.NoError(t, err)
	require.NoError(t, PutCheckpoint(Checkpoint{Phase: PhaseAssets, Assets: []models.Asset{{GameId: "x"}}}))
	lightAfter, err := os.ReadFile(filepath.Join(Dir(), CheckpointLightFileName))
	require.NoError(t, err)
	assert.Equal(t, lightBefore, lightAfter, "and the reverse: a full crawl's checkpoint leaves the light one alone")
}

func TestDeleteCheckpointForTouchesOnlyItsFile(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, PutCheckpoint(Checkpoint{Phase: PhaseGames, Assets: []models.Asset{{GameId: "g1"}}}))
	require.NoError(t, PutCheckpoint(Checkpoint{Phase: PhaseLight, Assets: []models.Asset{{GameId: "a1"}}}))

	require.NoError(t, DeleteCheckpointFor(PhaseLight))

	assert.False(t, fileExists(t, CheckpointLightFileName))
	assert.True(t, fileExists(t, CheckpointFileName))
	_, _, err := GetCheckpointFor(PhaseLight)
	assert.Error(t, err)
	assert.NoError(t, DeleteCheckpointFor(PhaseLight), "deleting what is not there is not an error")

	require.NoError(t, PutCheckpoint(Checkpoint{Phase: PhaseLight, Assets: []models.Asset{{GameId: "a1"}}}))
	require.NoError(t, DeleteCheckpointFor(PhaseGames))
	assert.False(t, fileExists(t, CheckpointFileName))
	assert.True(t, fileExists(t, CheckpointLightFileName))
}

func TestAFileThatIsNotALightCheckpointIsNotOne(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, writeJSON(CheckpointLightFileName, Checkpoint{Version: CheckpointVersion, Phase: PhaseAssets, Assets: []models.Asset{{GameId: "a"}}}))

	_, _, err := GetCheckpointFor(PhaseLight)

	assert.Error(t, err, "a file in the light checkpoint's place that says another phase is not read as one")
}

func TestAnOlderBuildReadsNeitherTheNewFieldsNorTheLightFile(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, PutCheckpoint(Checkpoint{Phase: PhaseLight, Assets: []models.Asset{{GameId: "a"}}, Part: 2, Parts: 8}))

	raw, err := os.ReadFile(filepath.Join(Dir(), CheckpointLightFileName))
	require.NoError(t, err)

	assert.Contains(t, string(raw), `"Phase":"light"`)
	assert.False(t, fileExists(t, CheckpointFileName), "an older build, which reads checkpoint.json only, finds nothing to resume")

	require.NoError(t, PutCheckpoint(Checkpoint{Assets: []models.Asset{{GameId: "a"}}}))
	plain, err := os.ReadFile(filepath.Join(Dir(), CheckpointFileName))
	require.NoError(t, err)
	assert.NotContains(t, string(plain), "Part", "a checkpoint of a full crawl carries no light fields")
}
