package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stuckClient is a client that has stopped reading: its first write waits until
// the test lets it go, and then fails as a write to a closed connection does.
// It records the write deadline the handler asked for.
type stuckClient struct {
	*httptest.ResponseRecorder
	started  chan struct{}
	let      chan struct{}
	once     sync.Once
	mu       sync.Mutex
	deadline time.Time
}

func newStuckClient() *stuckClient {
	return &stuckClient{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), let: make(chan struct{})}
}

func (s *stuckClient) SetWriteDeadline(t time.Time) error {
	s.mu.Lock()
	s.deadline = t
	s.mu.Unlock()
	return nil
}

func (s *stuckClient) Write(b []byte) (int, error) {
	s.once.Do(func() { close(s.started) })
	<-s.let
	return 0, errors.New("write: broken pipe")
}

func heavyRouter(h *handler) *chi.Mux {
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/results", h.HandleResults)
	r.Get("/results/tags", h.HandleResultsTags)
	r.Get("/tag/{slug}", h.HandleTag)
	return r
}

func TestClientsThatStopReadingFillTheHeavyPlacesAndNothingElse(t *testing.T) {
	c := loadedLikeCache(t)
	t.Cleanup(func() { _ = c.Close() })
	h := NewHandler(c, 0, nil)
	h.heavy = newHeavyPlaces(3, 20*time.Millisecond)
	r := heavyRouter(h)

	var wg sync.WaitGroup
	stuck := []*stuckClient{}
	for i, path := range []string{"/results/tags?price=free", "/?alltags=1", "/tag/2d?alltags=1"} {
		s := newStuckClient()
		stuck = append(stuck, s)
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.ServeHTTP(s, httptest.NewRequest(http.MethodGet, path, nil))
		}()
		<-s.started
		assert.Equal(t, i+1, h.heavy.inUse())
	}

	for _, path := range []string{"/results/tags", "/?alltags=1", "/results?alltags=1", "/tag/2d?alltags=1"} {
		w := get(t, r, path)
		assert.Equal(t, http.StatusServiceUnavailable, w.Code, "%s: the places are all held, so it is refused", path)
		assert.Equal(t, "2", w.Header().Get("Retry-After"), path)
	}
	for _, path := range []string{"/", "/results?q=pixel", "/results?tags=2d", "/tag/2d"} {
		assert.Equal(t, http.StatusOK, get(t, r, path).Code, "%s still answers", path)
	}

	for _, s := range stuck {
		s.mu.Lock()
		d := time.Until(s.deadline)
		s.mu.Unlock()
		assert.Greater(t, d, heavyWriteBase-time.Second, "a write deadline was set")
		assert.Less(t, d, heavyWriteBase+time.Second, "and it is sized to a small body, not to the server's minute")
	}

	close(stuck[0].let)
	require.Eventually(t, func() bool { return h.heavy.inUse() == 2 }, 2*time.Second, 5*time.Millisecond, "a client that goes away gives its place back")
	assert.Equal(t, http.StatusOK, get(t, r, "/results/tags").Code, "and the next heavy response is served")
	close(stuck[1].let)
	close(stuck[2].let)
	wg.Wait()
	assert.Zero(t, h.heavy.inUse())
}

func TestTheWriteDeadlineLetsASlowPhoneFinishTheWholeList(t *testing.T) {
	const kbps400 = 50_000
	for _, size := range []int{2_400_000, 3_000_000} {
		needed := time.Duration(size) * time.Second / kbps400
		assert.Greater(t, heavyDeadline(size), needed, "%d bytes at 400 kbps take %v", size, needed)
	}
	assert.Less(t, heavyDeadline(1_000), 10*time.Second, "a small body does not keep its place for a minute")
}

func TestAPlaceIsTakenBeforeASlotAndNeverWaitedForWhileHoldingOne(t *testing.T) {
	c := loadedLikeCache(t)
	t.Cleanup(func() { _ = c.Close() })
	h := NewHandler(c, 0, nil)
	h.heavy = newHeavyPlaces(1, 20*time.Millisecond)
	c.SetSearchLimit(1, 20*time.Millisecond)
	r := heavyRouter(h)

	s := newStuckClient()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r.ServeHTTP(s, httptest.NewRequest(http.MethodGet, "/results/tags?price=free", nil))
	}()
	<-s.started
	assert.Equal(t, http.StatusOK, get(t, r, "/results?q=pixel").Code, "the writer holds a place and no slot, so a search with a single slot is served")
	close(s.let)
	wg.Wait()
}
