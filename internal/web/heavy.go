package web

import (
	"context"
	"net/http"
	"time"

	"itchgrep/internal/cache"
)

// A rendered tag list is 2.2-2.4 MB, and a page that lists every tag about the
// same plus the page around it. The search slots bound how many are being
// rendered; this bounds how many exist, rendered and waiting for a client to
// take them. A slow or silent reader would otherwise hold its copy until the
// write times out, and a few hundred of them are a gigabyte.
//
// heavyResponses places at about 3 MB each (a body with its page, and a copy
// evicted from the body cache while it is still being written) is under 100 MB
// held. The Go heap runs at about twice what is live before it collects, so the
// process grows by about 200 MB at the limit, a tenth of the container's 2 GB,
// next to the 32 MB the body cache keeps. (With 64 places, 400 readers that
// never read took the container to 1.38 GB.) Nothing else needs a place: the
// pages visitors browse are 60-80 KB, and a visitor wants a full list once.
//
// This counts only while the write waits for the client, so it depends on the
// cap on each connection's send buffer (limitSendBuffer in cmd/webserver).
const heavyResponses = 32

// heavyWait is how long a request waits for a place before it is refused, the
// same as a search waits for a slot.
const heavyWait = 2 * time.Second

// Writing a heavy response must finish at the speed of a slow phone, 400 kbps
// (50 KB/s), and no later: a body gets heavyWriteBase plus its length at that
// rate, so a 2.4 MB list may take 53 s and a small one a few seconds. Slower than
// that, the connection is cut and the place is given back. Without it the
// server's WriteTimeout (60 s) is the limit, which is no shorter for a small
// body and does not start again for a client that trickles.
const (
	heavyWriteBase   = 5 * time.Second
	heavyBytesPerSec = 50_000
)

// heavyPlaces is the set of places for heavy responses. It is separate from the
// search slots so that clients that do not read cannot keep searches out, and
// the two are always taken in the same order: a place first, then a slot. A
// request holding a slot never waits for a place, so the two cannot wait on each
// other.
type heavyPlaces struct {
	places chan struct{}
	wait   time.Duration
}

func newHeavyPlaces(n int, wait time.Duration) *heavyPlaces {
	return &heavyPlaces{places: make(chan struct{}, n), wait: wait}
}

// acquire takes a place, waiting up to the limit's wait, and returns what gives
// it back. A refusal is cache.ErrBusy, the same answer a full set of search
// slots gives. A caller that needs no place (needed false) gets a release that
// does nothing.
func (p *heavyPlaces) acquire(ctx context.Context, needed bool) (release func(), err error) {
	if !needed {
		return func() {}, nil
	}
	select {
	case p.places <- struct{}{}:
		return func() { <-p.places }, nil
	default:
	}
	t := time.NewTimer(p.wait)
	defer t.Stop()
	select {
	case p.places <- struct{}{}:
		return func() { <-p.places }, nil
	case <-t.C:
		return func() {}, cache.ErrBusy
	case <-ctx.Done():
		return func() {}, ctx.Err()
	}
}

// inUse is the number of places taken, for tests.
func (p *heavyPlaces) inUse() int { return len(p.places) }

// writeHeavy writes a heavy response body under a write deadline sized to it.
// A writer that cannot take a deadline (a test recorder) is written to as is.
func writeHeavy(w http.ResponseWriter, body []byte) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(heavyDeadline(len(body))))
	_, _ = w.Write(body)
}

func heavyDeadline(n int) time.Duration {
	return heavyWriteBase + time.Duration(n)*time.Second/heavyBytesPerSec
}
