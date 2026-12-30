package storage

import (
	"testing"

	"itchgrep/internal/spool"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheSpaceNeededToBuildCoversTheNewIndexListingsAndAssetsJSON(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	const spoolBytes = 800 << 20
	// The new index, listings.dat and assets.json came to 4.45 times the spool
	// file at full size and 5.84 times on 250,000 synthetic listings: a volume
	// with that much free and no margin must be refused, and one with some to
	// spare accepted.
	free := func(n float64) func() {
		return spool.SetFreeBytesForTest(func(string) (uint64, error) { return uint64(n * spoolBytes), nil })
	}
	restore := free(5.84)
	assert.ErrorIs(t, CheckBuildSpace(spoolBytes, "the test"), spool.ErrNoSpace, "5.84 times the spool file is what the build can take, with nothing to spare")
	restore()
	restore = free(6.5)
	assert.NoError(t, CheckBuildSpace(spoolBytes, "the test"))
	restore()

	restore = free(1.0)
	err := CheckAssetsSpace(spoolBytes, "the test")
	restore()
	require.ErrorIs(t, err, spool.ErrNoSpace)
	assert.Contains(t, err.Error(), "assets.json")
	restore = free(2.5)
	defer restore()
	assert.NoError(t, CheckAssetsSpace(spoolBytes, "the test"))
}

func TestUndoIndexStaleAttemptTakesBackOnlyTheLastAttempt(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, MarkIndexStale("a publish was cut short"))
	n, err := NoteIndexStaleAttempt()
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	n, err = NoteIndexStaleAttempt()
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	require.NoError(t, UndoIndexStaleAttempt())
	n, err = NoteIndexStaleAttempt()
	require.NoError(t, err)
	assert.Equal(t, 2, n, "one attempt was taken back, so the next is the second again")

	require.NoError(t, ClearIndexStale())
	assert.NoError(t, UndoIndexStaleAttempt(), "no marker is no error")
	require.NoError(t, MarkIndexStale("x"))
	require.NoError(t, UndoIndexStaleAttempt())
	assert.True(t, IndexMarkedStale(), "a marker with no attempt is left alone")
}
