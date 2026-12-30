package storage

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"itchgrep/internal/logging"
)

// publishLockFileName is the lock every writer of the index and assets.json
// holds around its build and publish. The file's contents say who holds it and
// are only for the message a waiting process prints; the lock itself is the
// flock on the open file.
const publishLockFileName = "publish.lock"

// PublishLockWait is how long a process waits for the publish lock before it
// gives up. A build and publish of the full dataset takes a few minutes, so this
// is long enough to queue behind one and short enough that a wedged holder is
// reported rather than waited on for ever. A variable so a test can shorten it.
var PublishLockWait = 30 * time.Minute

// ErrPublishLockBusy is returned by LockPublish when the lock stayed held for
// the whole wait.
var ErrPublishLockBusy = errors.New("another process is building or publishing the index")

const publishLockPoll = 250 * time.Millisecond

// LockPublish takes the cross-process lock around building and publishing the
// index and assets.json: the dataservice's crawl and games publishes, its
// rebuilds and the game details stage's, the rebuild-index and game-tags
// commands. Two builds at once share one staging directory, and the second
// publishes what the first was still writing.
//
// what names the caller for the message of whoever has to wait. It waits up to
// wait (PublishLockWait when zero) for the lock and then fails with
// ErrPublishLockBusy having changed nothing. The lock is an flock, so it goes
// when unlock is called or the process ends, however it ends; a killed holder
// never leaves it held.
//
// Holding the lock, the staging directory belongs to the caller, so a leftover
// one from a process that was killed mid-build is removed here. Callers hold the
// lock for the whole of a build and publish and must not take it again from
// inside: a second lock in the same process waits for the first.
func LockPublish(what string, wait time.Duration) (unlock func(), err error) {
	if wait <= 0 {
		wait = PublishLockWait
	}
	if err := os.MkdirAll(Dir(), 0o755); err != nil {
		return nil, fmt.Errorf("os.MkdirAll: %w", err)
	}
	f, err := os.OpenFile(pathTo(publishLockFileName), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening the publish lock file: %w", err)
	}

	deadline := time.Now().Add(wait)
	announced := false
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("flock: %w", err)
		}
		holder := holderOf(f)
		if !announced {
			logging.Warning("%s: waiting for the publish lock, held by %s; giving up after %s", what, holder, wait.Round(time.Second))
			announced = true
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, fmt.Errorf("%s: %w (held by %s for more than %s); nothing was changed", what, ErrPublishLockBusy, holder, wait.Round(time.Second))
		}
		time.Sleep(min(publishLockPoll, time.Until(deadline)))
	}

	if err := f.Truncate(0); err == nil {
		fmt.Fprintf(f, "%s (pid %d) since %s\n", what, os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	}
	if err := os.RemoveAll(StagingIndexPath()); err != nil {
		logging.Warning("Could not remove a leftover staging index at %s: %v", StagingIndexPath(), err)
	}
	// The temporary files of a publish that died are no use to anyone either; a
	// run that is still going holds its own lock and is left alone.
	CleanSpool()
	return func() {
		f.Truncate(0)
		f.Close()
	}, nil
}

func holderOf(f *os.File) string {
	buf := make([]byte, 256)
	n, _ := f.ReadAt(buf, 0)
	if s := strings.TrimSpace(string(buf[:n])); s != "" {
		return s
	}
	return "another process"
}

// CleanStaging removes a leftover staging index when nobody holds the publish
// lock, which is how a process killed mid-build leaves one. It reports whether
// one was there. A held lock means the staging directory is in use and is left
// alone. The dataservice runs it at start, so the leftover (hundreds of
// megabytes at full size) does not sit on the volume until the next publish.
func CleanStaging() (removed bool) {
	if _, err := os.Stat(StagingIndexPath()); err != nil {
		return false
	}
	unlock, err := LockPublish("startup cleanup", time.Millisecond)
	if err != nil {
		return false
	}
	unlock()
	return true
}
