package cache

import (
	"errors"
	"os"
	"testing"
	"time"

	"itchgrep/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPanickingOpenLeavesTheStaleMarkerForTheDataservice(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := fixtures()
	require.NoError(t, storage.PutAssets(assets))
	replaceIndexDir(t, assets)
	var calls int
	withOpener(t, panickingOpen(&calls))

	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.Error(t, c.RefreshDataCache())

	assert.True(t, storage.IndexMarkedStale(), "the dataservice cannot see the damage itself: its open times out on the file this process holds")
	assert.False(t, storage.IndexStaleObsolete(), "the marker names the file this process holds, which is still the published one")

	replaceIndexDir(t, assets)
	assert.True(t, storage.IndexStaleObsolete(), "a publish that replaces the index outdates it")
}

func TestAFailedMarkIsLoggedOnceAndDoesNotBreakTheRefresh(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := fixtures()
	require.NoError(t, storage.PutAssets(assets))
	replaceIndexDir(t, assets)
	var calls, marks int
	withOpener(t, panickingOpen(&calls))
	orig := markIndexUnopenable
	markIndexUnopenable = func(string, os.FileInfo) error {
		marks++
		return errors.New("read-only file system")
	}
	t.Cleanup(func() { markIndexUnopenable = orig })

	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NotPanics(t, func() { require.Error(t, c.RefreshDataCache()) })
	assert.True(t, c.markWarned)

	replaceIndexDir(t, assets)
	touchAssets(t, time.Now().Add(time.Minute))
	require.NotPanics(t, func() { require.Error(t, c.RefreshDataCache()) })
	assert.Equal(t, 2, marks, "each poisoned file is marked")
	assert.True(t, c.markWarned, "and the failure was reported by the first only")
}
