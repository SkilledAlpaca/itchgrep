package spool

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestARecordWithAChangedByteFailsItsChecksumInTheReaderAndByOffset(t *testing.T) {
	var b bytes.Buffer
	require.NoError(t, WriteRecord(&b, []byte("hello world")))
	good := bytes.Clone(b.Bytes())

	payload, err := ParseRecord(good)
	require.NoError(t, err)
	assert.Equal(t, "hello world", string(payload))

	for i := range good {
		bad := bytes.Clone(good)
		bad[i] ^= 0x20
		_, perr := ParseRecord(bad)
		assert.Error(t, perr, "a change at byte %d of the record is found by offset", i)
		_, rerr := NewRecordReader(bytes.NewReader(bad), 16).Next()
		assert.Error(t, rerr, "a change at byte %d of the record is found by the reader", i)
	}
	bad := bytes.Clone(good)
	bad[3] ^= 1
	_, err = ParseRecord(bad)
	assert.ErrorIs(t, err, ErrChecksum)
}

func TestADamagedLengthPrefixDoesNotAllocateWhatItClaims(t *testing.T) {
	var hdr [binary.MaxVarintLen64]byte
	claims := uint64(MaxRecord - 1)
	n := binary.PutUvarint(hdr[:], claims)
	data := append(hdr[:n:n], []byte("only a few bytes follow")...)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := NewRecordReader(bytes.NewReader(data), 16).Next()
	runtime.ReadMemStats(&after)

	require.ErrorIs(t, err, ErrShort)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(8<<20), "the claimed %d bytes were not allocated", claims)

	n = binary.PutUvarint(hdr[:], 1<<40)
	_, err = NewRecordReader(bytes.NewReader(hdr[:n]), 16).Next()
	assert.ErrorIs(t, err, ErrShort, "a length over the limit is refused outright")
}

func TestALongRecordIsReadWhole(t *testing.T) {
	long := bytes.Repeat([]byte("0123456789"), 400_000)
	var b bytes.Buffer
	require.NoError(t, WriteRecord(&b, []byte("short")))
	require.NoError(t, WriteRecord(&b, long))
	require.NoError(t, WriteRecord(&b, []byte("after")))
	r := NewRecordReader(bytes.NewReader(b.Bytes()), 1<<10)
	got, err := r.Next()
	require.NoError(t, err)
	assert.Equal(t, "short", string(got))
	got, err = r.Next()
	require.NoError(t, err)
	assert.True(t, bytes.Equal(long, got))
	got, err = r.Next()
	require.NoError(t, err)
	assert.Equal(t, "after", string(got))
}

// cutRunAtAPair truncates the run file at path after keep pairs of the fixed
// width the test writes (a key and a value of 8 bytes each), which is a clean
// record boundary: the file reads without an error and only the count is short.
func cutRunAtAPair(t *testing.T, path string, keep int) {
	t.Helper()
	var one bytes.Buffer
	require.NoError(t, writePair(&one, make([]byte, 8), make([]byte, 8)))
	require.NoError(t, os.Truncate(path, int64(keep*one.Len())))
}

func addNumbered(t *testing.T, s *Sorter, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		var k, v [8]byte
		binary.BigEndian.PutUint64(k[:], uint64(i))
		binary.BigEndian.PutUint64(v[:], uint64(i))
		require.NoError(t, s.Add(k[:], v[:]))
	}
}

func TestARunFileCutAtARecordBoundaryIsAnErrorAtTheFinalMerge(t *testing.T) {
	run, err := NewRun(t.TempDir())
	require.NoError(t, err)
	defer run.Close()
	s := NewSorter(run, "t", 1000, 0)
	addNumbered(t, s, 500)
	require.Greater(t, len(s.runs), 1, "the pairs went to several runs")
	require.NoError(t, s.spill())
	cutRunAtAPair(t, s.runs[1].path, 3)

	it, err := s.Finish()
	if err == nil {
		defer it.Close()
		for err == nil {
			var ok bool
			_, _, ok, err = it.Next()
			if !ok {
				break
			}
		}
	}
	require.Error(t, err, "pairs went missing and the sort said nothing")
	assert.ErrorIs(t, err, ErrShort)
}

func TestARunFileCutAtARecordBoundaryIsAnErrorWhenRunsAreMergedToAFile(t *testing.T) {
	run, err := NewRun(t.TempDir())
	require.NoError(t, err)
	defer run.Close()
	s := NewSorter(run, "t", 1000, 2)
	addNumbered(t, s, 500)
	require.Greater(t, len(s.runs), 3, "more runs than one pass can merge")
	require.NoError(t, s.spill())
	cutRunAtAPair(t, s.runs[0].path, 2)

	_, err = s.Finish()
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrShort)
}

func TestAChangedByteInARunFileIsAnErrorWhenItIsMerged(t *testing.T) {
	run, err := NewRun(t.TempDir())
	require.NoError(t, err)
	defer run.Close()
	s := NewSorter(run, "t", 1000, 0)
	addNumbered(t, s, 500)
	require.NoError(t, s.spill())
	raw, err := os.ReadFile(s.runs[0].path)
	require.NoError(t, err)
	raw[len(raw)/2] ^= 0xff
	require.NoError(t, os.WriteFile(s.runs[0].path, raw, 0o644))

	it, err := s.Finish()
	if err == nil {
		defer it.Close()
		for err == nil {
			var ok bool
			_, _, ok, err = it.Next()
			if !ok {
				break
			}
		}
	}
	require.Error(t, err)
}

func TestACleanupThatLocksTheNewLockFileFirstMakesNewRunTryAnotherName(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(Root(dir), 0o755))
	var held *os.File
	afterLockFileMade = func(lockPath string) {
		afterLockFileMade = nil
		f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
		require.NoError(t, err)
		require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
		held = f
	}
	defer func() { afterLockFileMade = nil }()

	run, err := NewRun(dir)
	require.NoError(t, err, "the cleanup's hold made the first name fail, and the run took another")
	defer run.Close()
	require.NotNil(t, held)
	held.Close()
	assert.DirExists(t, run.Dir())
}

func TestACleanupThatRemovesTheNewLockFileLeavesNoRunWithoutALockName(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(Root(dir), 0o755))
	afterLockFileMade = func(string) {
		afterLockFileMade = nil
		// The cleanup listed the folder after the file was made, locked it, and
		// removed it before the run could lock it.
		CleanStale(dir)
	}
	defer func() { afterLockFileMade = nil }()

	run, err := NewRun(dir)
	require.NoError(t, err)
	defer run.Close()
	require.NoError(t, os.WriteFile(run.Path("live"), []byte("x"), 0o644))
	// A run that has gone on for a while: its folder has not changed for longer
	// than the age at which a folder with no lock file is taken as an orphan.
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(run.Dir(), old, old))

	assert.Equal(t, 0, CleanStale(dir), "a later cleanup finds nothing to take from a live run")
	assert.FileExists(t, run.Path("live"), "the live run's folder is still there")
}

func TestACleanupWorkingFromAnOldListingKeepsAFolderWhoseLockFileCameAfterIt(t *testing.T) {
	dir := t.TempDir()
	root := Root(dir)
	// A run's folder, listed, whose lock file is made after the listing.
	live := filepath.Join(root, "run-77-1")
	require.NoError(t, os.MkdirAll(live, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(live, "keep"), []byte("x"), 0o644))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(live, old, old))
	var lock *os.File
	afterListed = func(string) {
		afterListed = nil
		f, err := os.OpenFile(live+lockSuffix, os.O_CREATE|os.O_RDWR, 0o644)
		require.NoError(t, err)
		require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
		lock = f
	}
	defer func() { afterListed = nil }()

	assert.Equal(t, 0, CleanStale(dir))
	require.NotNil(t, lock)
	defer lock.Close()
	assert.FileExists(t, filepath.Join(live, "keep"), "the folder of a run that holds a lock is not an orphan")
}

func TestRunsMadeBesideCleanersAreNeverBlockedOrTakenWhileTheyLive(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(Root(dir), 0o755))
	deadline := time.Now().Add(2 * time.Second)
	var wg sync.WaitGroup
	var made, failures atomic.Int64
	failed := make(chan string, 16)
	report := func(format string, args ...any) {
		failures.Add(1)
		select {
		case failed <- fmt.Sprintf(format, args...):
		default:
		}
	}

	for c := 0; c < 4; c++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(deadline) {
				CleanStale(dir)
			}
		}()
	}
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(deadline) {
				run, err := NewRun(dir)
				if err != nil {
					report("NewRun: %v", err)
					continue
				}
				marker := run.Path("live")
				if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
					report("the run's folder was taken: %v", err)
				}
				runtime.Gosched()
				time.Sleep(time.Millisecond)
				if _, err := os.Stat(marker); err != nil {
					report("a live run lost its files: %v", err)
				}
				run.Close()
				made.Add(1)
			}
		}()
	}
	wg.Wait()
	close(failed)

	for msg := range failed {
		t.Error(msg)
	}
	assert.Zero(t, failures.Load())
	assert.Greater(t, made.Load(), int64(50), "the runs made progress beside the cleaners")
}
