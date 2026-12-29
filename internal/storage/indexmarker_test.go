package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func boltFile(t *testing.T, content string) os.FileInfo {
	t.Helper()
	path := filepath.Join(IndexPath(), "store", "root.bolt")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	fi, err := os.Stat(path)
	require.NoError(t, err)
	return fi
}

// moveIndexAside makes way for a new index while keeping the old files, as a
// publish does. Deleting them would free their inodes, and ext4 gives a freed
// inode to the next file created.
func moveIndexAside(t *testing.T) {
	t.Helper()
	require.NoError(t, os.Rename(IndexPath(), filepath.Join(t.TempDir(), "replaced")))
}

func TestAnUnopenableMarkerNamesTheFileAndGoesObsoleteWhenTheIndexIsReplaced(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	fi := boltFile(t, "damaged")

	require.NoError(t, MarkIndexUnopenable("the webserver could not open the index", fi))
	assert.True(t, IndexMarkedStale())
	assert.False(t, IndexStaleObsolete())

	moveIndexAside(t)
	boltFile(t, "published afterwards")
	assert.True(t, IndexStaleObsolete(), "a publish put a different file in place")
}

func TestAnUnopenableMarkerNeverReplacesAPublishMarker(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	fi := boltFile(t, "x")
	require.NoError(t, MarkIndexStale("assets publish in progress"))

	require.NoError(t, MarkIndexUnopenable("could not open", fi))

	data, err := os.ReadFile(filepath.Join(Dir(), IndexStaleFileName))
	require.NoError(t, err)
	assert.Equal(t, "assets publish in progress\n", string(data))
	moveIndexAside(t)
	boltFile(t, "other")
	assert.False(t, IndexStaleObsolete(), "a marker that names no file is always acted on")
}

func TestEnsureWritableFailsEarlyWhenThePublishLockCannotBeOpened(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, os.Mkdir(filepath.Join(Dir(), publishLockFileName), 0o755))

	err := EnsureWritable()

	require.Error(t, err)
	assert.Contains(t, err.Error(), publishLockFileName)
	assert.Contains(t, err.Error(), "cannot be opened for writing")
}

func TestEnsureWritableRefusesAReadOnlyPublishLockWhenNotRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a read-only file anyway; the directory test above covers this run")
	}
	t.Setenv("DATA_DIR", t.TempDir())
	lock := filepath.Join(Dir(), publishLockFileName)
	require.NoError(t, os.WriteFile(lock, nil, 0o444))

	err := EnsureWritable()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot be opened for writing")
}

func TestEnsureWritableCreatesThePublishLockAndLeavesAHeldLockAlone(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, EnsureWritable())
	_, err := os.Stat(filepath.Join(Dir(), publishLockFileName))
	require.NoError(t, err, "created when missing")

	unlock, err := LockPublish("holder", time.Second)
	require.NoError(t, err)
	defer unlock()

	require.NoError(t, EnsureWritable(), "a lock someone holds is not a fault")
	_, err = LockPublish("second", 300*time.Millisecond)
	assert.ErrorIs(t, err, ErrPublishLockBusy, "and it is still held")
}
