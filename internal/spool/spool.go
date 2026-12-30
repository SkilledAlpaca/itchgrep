// Package spool holds the temporary files a publish keeps on disk so that it
// does not keep the listings in memory: one folder of the data directory,
// divided into one subfolder per run, with a record file format, an external
// sort that merges a bounded number of files at a time, and a check that the
// volume has room for what a publish is about to write.
//
// The folder is in the data directory and not in /tmp, which can be memory and
// is shared with every other process. Every run keeps a lock on a file beside
// its subfolder for as long as it lives, so that the cleanup at the next start
// removes what a process that died left behind and never a folder that a
// running process still uses: the lock is an flock, which the system drops when
// the process ends however it ends.
package spool

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// RootName is the folder of temporary files, inside the data directory.
const RootName = "publish-tmp"

// lockSuffix is the name of the lock file that sits beside a run's folder.
const lockSuffix = ".lock"

// orphanAge is how old a run folder with no lock file must be before the cleanup
// removes it. A run makes its lock file before its folder, so one is not
// expected; the age only keeps the cleanup away from a folder being made.
const orphanAge = time.Minute

// Root is the temporary folder of the data directory dataDir.
func Root(dataDir string) string { return filepath.Join(dataDir, RootName) }

// Run is the folder of one publish or repair. Close removes it.
type Run struct {
	dir      string
	lockPath string
	lock     *os.File
}

// NewRun makes a new folder for one run in the data directory's temporary
// folder, and locks it as in use until Close or the end of the process.
func NewRun(dataDir string) (*Run, error) {
	root := Root(dataDir)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("spool: %w", err)
	}
	return NewRunAt(root)
}

// NewRunAt is NewRun for a folder that already exists and is not the data
// directory's: the run's folder and its lock file are made in parent.
func NewRunAt(root string) (*Run, error) {
	var lastErr error
	for try := 0; try < newRunTries; try++ {
		r, retry, err := newRunOnce(root)
		if err == nil {
			return r, nil
		}
		lastErr = err
		if !retry {
			break
		}
	}
	return nil, lastErr
}

// newRunTries is how many names NewRunAt tries when a cleanup of the folder
// runs at the same moment and takes the lock file it just made.
const newRunTries = 8

// newRunOnce makes one run under a new name. retry says the failure was the
// race with CleanStale (which can take the new lock file before it is locked, or
// delete it), for which another name is the answer.
func newRunOnce(root string) (r *Run, retry bool, err error) {
	name := fmt.Sprintf("run-%d-%d", os.Getpid(), time.Now().UnixNano())
	lockPath := filepath.Join(root, name+lockSuffix)
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return nil, errors.Is(err, os.ErrExist), fmt.Errorf("spool: %w", err)
	}
	if afterLockFileMade != nil {
		afterLockFileMade(lockPath)
	}
	fail := func(retry bool, err error) (*Run, bool, error) {
		lock.Close()
		os.Remove(lockPath)
		return nil, retry, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fail(errors.Is(err, syscall.EWOULDBLOCK), fmt.Errorf("spool: locking %s: %w", lockPath, err))
	}
	// A cleanup that listed the folder after the file was made may have locked
	// it first, or locked it and deleted it: then the lock held here is on a file
	// no name leads to, and a later cleanup would take the folder of a live run.
	if !sameFile(lock, lockPath) {
		lock.Close()
		return nil, true, fmt.Errorf("spool: %s was removed while it was being locked", lockPath)
	}
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return fail(false, fmt.Errorf("spool: %w", err))
	}
	return &Run{dir: dir, lockPath: lockPath, lock: lock}, false, nil
}

// afterLockFileMade and afterListed are called by tests, to put a cleanup in the
// two windows where it can meet a run being made: after the lock file exists and
// before it is locked, and after CleanStale has listed the folder.
var (
	afterLockFileMade func(lockPath string)
	afterListed       func(root string)
)

// sameFile reports whether path still names the file f has open.
func sameFile(f *os.File, path string) bool {
	a, err := f.Stat()
	if err != nil {
		return false
	}
	b, err := os.Stat(path)
	if err != nil {
		return false
	}
	return os.SameFile(a, b)
}

// Dir is the run's folder.
func (r *Run) Dir() string { return r.dir }

// Path is the path of a file of the run.
func (r *Run) Path(name string) string { return filepath.Join(r.dir, name) }

// Close removes the run's folder and releases its lock. It is safe to call more
// than once, and the folder is removed whether the run succeeded or failed.
func (r *Run) Close() error {
	if r == nil || r.lock == nil {
		return nil
	}
	err := os.RemoveAll(r.dir)
	os.Remove(r.lockPath)
	r.lock.Close()
	r.lock = nil
	return err
}

// CleanStale removes the folders of runs that are no longer running: the ones
// whose lock nobody holds, which is what a process that was killed leaves. A run
// that still holds its lock is left alone. It returns how many folders it
// removed.
func CleanStale(dataDir string) (removed int) {
	root := Root(dataDir)
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	if afterListed != nil {
		afterListed(root)
	}
	locks := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), lockSuffix) {
			locks[strings.TrimSuffix(e.Name(), lockSuffix)] = true
		}
	}
	for name := range locks {
		lockPath := filepath.Join(root, name+lockSuffix)
		f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
		if err != nil {
			continue
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			continue
		}
		// A run that ended and another cleanup that removed it since the listing
		// leave a lock nobody names; there is nothing of it to remove.
		if !sameFile(f, lockPath) {
			f.Close()
			continue
		}
		// Nobody holds it: the run is over, however it ended. The lock is held
		// here while the folder goes, so that nothing else removes it too.
		os.RemoveAll(filepath.Join(root, name))
		os.Remove(lockPath)
		f.Close()
		removed++
	}
	for _, e := range entries {
		if !e.IsDir() || locks[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < orphanAge {
			continue
		}
		// The listing is older than this look: a run that began after it has a
		// lock file now (it makes the file before its folder, and removes it after).
		if _, err := os.Lstat(filepath.Join(root, e.Name()+lockSuffix)); err == nil {
			continue
		}
		if os.RemoveAll(filepath.Join(root, e.Name())) == nil {
			removed++
		}
	}
	return removed
}

// Used is how many bytes the temporary folder holds right now, for reports and
// tests. A missing folder holds none.
func Used(dataDir string) int64 {
	var total int64
	filepath.WalkDir(Root(dataDir), func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// ErrNoSpace is wrapped by the error CheckSpace returns when the volume lacks the
// room, so that a caller can keep the current data online and say why.
var ErrNoSpace = errors.New("not enough free disk space")

// freeBytes is how many bytes a process may still write in dir, a variable so a
// test can fake a full disk.
var freeBytes = func(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// SetFreeBytesForTest replaces the free space measurement and returns a function
// that puts it back.
func SetFreeBytesForTest(f func(dir string) (uint64, error)) (restore func()) {
	old := freeBytes
	freeBytes = f
	return func() { freeBytes = old }
}

// FreeBytes is how many bytes may still be written in dir.
func FreeBytes(dir string) (uint64, error) { return freeBytes(dir) }

// CheckSpace returns an error that wraps ErrNoSpace, and names the figures, when
// the volume of dir has fewer than need bytes free. what says what the space is
// for. A volume whose free space cannot be read gives no error: the check is an
// early refusal, and a write that cannot finish fails by itself.
func CheckSpace(dir string, need uint64, what string) error {
	free, err := freeBytes(dir)
	if err != nil {
		return nil
	}
	if free < need {
		return fmt.Errorf("%w: %s needs about %s and %s is free in %s; nothing was changed and the published data stays online",
			ErrNoSpace, what, formatBytes(need), formatBytes(free), dir)
	}
	return nil
}

func formatBytes(n uint64) string {
	const mb = 1 << 20
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MiB", n/mb)
}
