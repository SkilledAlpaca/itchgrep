package storage

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const lockHelperEnv = "ITCHGREP_PUBLISH_LOCK_HELPER"

func TestPublishLockHelperProcess(t *testing.T) {
	if os.Getenv(lockHelperEnv) != "1" {
		t.Skip("helper process")
	}
	unlock, err := LockPublish("helper", time.Second)
	if err != nil {
		os.Exit(3)
	}
	defer unlock()
	os.Stdout.WriteString("locked\n")
	time.Sleep(time.Minute)
}

func startLockHolder(t *testing.T, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestPublishLockHelperProcess")
	cmd.Env = append(os.Environ(), lockHelperEnv+"=1", "DATA_DIR="+dir)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	buf := make([]byte, 7)
	_, err = out.Read(buf)
	require.NoError(t, err)
	require.Equal(t, "locked\n", string(buf))
	return cmd
}

func TestASecondLockerFailsClearlyAfterTheWait(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	unlock, err := LockPublish("first", time.Second)
	require.NoError(t, err)
	defer unlock()

	start := time.Now()
	_, err = LockPublish("second", 300*time.Millisecond)

	require.ErrorIs(t, err, ErrPublishLockBusy)
	assert.Contains(t, err.Error(), "first (pid")
	assert.Contains(t, err.Error(), "nothing was changed")
	assert.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond)
	assert.Less(t, time.Since(start), 3*time.Second)
}

func TestASecondLockerGetsTheLockWhenTheFirstReleasesInTime(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	unlock, err := LockPublish("first", time.Second)
	require.NoError(t, err)
	go func() { time.Sleep(300 * time.Millisecond); unlock() }()

	unlock2, err := LockPublish("second", 5*time.Second)

	require.NoError(t, err)
	unlock2()
}

func TestALockHeldByAnotherProcessBlocksAndAKilledHolderReleasesIt(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	holder := startLockHolder(t, dir)

	_, err := LockPublish("rebuild-index", 400*time.Millisecond)
	require.ErrorIs(t, err, ErrPublishLockBusy)
	assert.Contains(t, err.Error(), "helper (pid")

	require.NoError(t, holder.Process.Kill())
	holder.Wait()

	unlock, err := LockPublish("rebuild-index", 5*time.Second)
	require.NoError(t, err, "a killed process leaves nothing held")
	unlock()
}

func TestTakingTheLockClearsALeftoverStagingIndex(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	require.NoError(t, os.MkdirAll(filepath.Join(StagingIndexPath(), "store"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(StagingIndexPath(), "store", "x"), []byte("half built"), 0o644))

	unlock, err := LockPublish("crawl", time.Second)
	require.NoError(t, err)
	defer unlock()

	_, statErr := os.Stat(StagingIndexPath())
	assert.True(t, os.IsNotExist(statErr))
}

func TestCleanStagingRemovesALeftoverOnlyWhenNobodyIsBuilding(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	holder := startLockHolder(t, dir)
	require.NoError(t, os.MkdirAll(StagingIndexPath(), 0o755))

	assert.False(t, CleanStaging(), "a holder is building into it")
	_, err := os.Stat(StagingIndexPath())
	assert.NoError(t, err)

	holder.Process.Kill()
	holder.Wait()
	require.NoError(t, os.MkdirAll(StagingIndexPath(), 0o755))
	assert.True(t, CleanStaging())
	_, err = os.Stat(StagingIndexPath())
	assert.True(t, os.IsNotExist(err))
}
