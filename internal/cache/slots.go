package cache

import (
	"context"
	"errors"
	"runtime"
	"time"
)

// ErrBusy is returned when every search slot stayed taken for the whole wait
// (searchSlotWait). It means the server is working at its limit, not that
// anything is broken: the same request is fine a moment later, and the web
// layer answers it with a 503 and a Retry-After.
var ErrBusy = errors.New("cache: search capacity is busy")

// searchSlotWait is how long a request waits for a search slot before giving
// up. Long enough to ride out a burst of searches that each take tens of
// milliseconds, short enough that a flood is refused quickly instead of
// building a queue of parked requests, each holding its memory.
const searchSlotWait = 2 * time.Second

// minSearchSlots is the fewest searches allowed at once, so a host with one or
// two cores still serves a few visitors in parallel while the first waits on
// the disk.
const minSearchSlots = 4

// defaultSearchSlots is how many searches may run in the index at once: one per
// GOMAXPROCS, at least minSearchSlots. A search is CPU work, so more than one per
// core only slows every other request on the machine. Measured in a four-CPU
// container under 300 concurrent many-word searches, one, two, four, and eight
// per core all finished about the same number of searches (374, 407, 410, and
// 423 in 60 seconds) while the front page took 6, 11, 24, and 43 ms at the
// median. Each search also holds memory in proportion to the page it asks for
// and the match set it counts, so the bound on concurrency is a bound on
// memory too.
func defaultSearchSlots() int {
	return max(minSearchSlots, runtime.GOMAXPROCS(0))
}

// searchSlots is a counting semaphore over index searches.
type searchSlots struct {
	slots chan struct{}
	wait  time.Duration
}

func newSearchSlots(n int, wait time.Duration) *searchSlots {
	return &searchSlots{slots: make(chan struct{}, max(n, 1)), wait: wait}
}

// acquire takes a slot, waiting up to the configured time. It returns ctx's
// error at once when the caller goes away, ErrBusy when the wait runs out, and
// otherwise a release function the caller must call exactly once.
func (s *searchSlots) acquire(ctx context.Context) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release = func() { <-s.slots }
	select {
	case s.slots <- struct{}{}:
		return release, nil
	default:
	}
	timer := time.NewTimer(s.wait)
	defer timer.Stop()
	select {
	case s.slots <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, ErrBusy
	}
}

// inUse is the number of slots taken, for tests and diagnostics.
func (s *searchSlots) inUse() int { return len(s.slots) }

// SetSearchLimit replaces the search slots with n slots and the given wait. It
// is for tests and for a caller that wants a different limit than the default;
// it must not be called while searches are running.
func (c *Cache) SetSearchLimit(n int, wait time.Duration) {
	c.slots = newSearchSlots(n, wait)
}

// AcquireSearchSlot takes one search slot, as a search does, and returns what
// gives it back. For other work as heavy as a search (rendering the whole tag
// list), and for tests that hold the server at its limit. The caller must not
// search while it holds one.
func (c *Cache) AcquireSearchSlot(ctx context.Context) (release func(), err error) {
	return c.slots.acquire(ctx)
}
