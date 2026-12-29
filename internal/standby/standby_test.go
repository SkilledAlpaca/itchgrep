package standby

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// rig is a Controller over a loopback port chosen by the OS, with a probe, a
// readiness flag and a clock the test sets by hand.
type rig struct {
	ctl     *Controller
	clock   *fakeClock
	mainOK  atomic.Bool
	ready   atomic.Bool
	built   atomic.Int32
	handler http.Handler

	mu   sync.Mutex
	addr string
}

func newRig(t *testing.T, handler http.Handler) *rig {
	t.Helper()
	r := &rig{clock: &fakeClock{t: time.Unix(1000, 0)}, handler: handler}
	r.mainOK.Store(true)
	r.ready.Store(true)
	r.ctl = New(Config{
		Addr: "test",
		NewServer: func() *http.Server {
			r.built.Add(1)
			return &http.Server{Handler: r.handler}
		},
		Listen: func(network, _ string) (net.Listener, error) {
			ln, err := net.Listen(network, "127.0.0.1:0")
			if err == nil {
				r.mu.Lock()
				r.addr = ln.Addr().String()
				r.mu.Unlock()
			}
			return ln, err
		},
		Probe: func(context.Context) error {
			if r.mainOK.Load() {
				return nil
			}
			return errors.New("main is down")
		},
		Ready:        r.ready.Load,
		Now:          r.clock.Now,
		HealthyFor:   3 * time.Second,
		DrainTimeout: 2 * time.Second,
	})
	t.Cleanup(r.ctl.Stop)
	return r
}

func (r *rig) address() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.addr
}

// tick runs one probe cycle and then moves the clock on by the probe interval.
func (r *rig) tick() {
	r.ctl.Tick(context.Background())
	r.clock.Advance(DefaultInterval)
}

func (r *rig) tickFor(d time.Duration) {
	for n := int(d / DefaultInterval); n > 0; n-- {
		r.tick()
	}
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "standby") })
}

func get(t *testing.T, addr string) (string, error) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}

func TestStaysClosedWhileMainAnswers(t *testing.T) {
	r := newRig(t, okHandler())
	r.tickFor(10 * time.Second)
	assert.False(t, r.ctl.Open())
	assert.Zero(t, r.built.Load())
}

func TestOpensOnTheFirstFailedProbe(t *testing.T) {
	r := newRig(t, okHandler())
	r.tickFor(time.Second)
	r.mainOK.Store(false)
	r.tick()
	require.True(t, r.ctl.Open())

	body, err := get(t, r.address())
	require.NoError(t, err)
	assert.Equal(t, "standby", body)
}

func TestDoesNotOpenBeforeItsDataIsLoaded(t *testing.T) {
	r := newRig(t, okHandler())
	r.ready.Store(false)
	r.mainOK.Store(false)
	r.tickFor(5 * time.Second)
	assert.False(t, r.ctl.Open())

	r.ready.Store(true)
	r.tick()
	assert.True(t, r.ctl.Open())
}

func TestClosesAfterMainHasBeenHealthyForThreeSeconds(t *testing.T) {
	r := newRig(t, okHandler())
	r.mainOK.Store(false)
	r.tick()
	require.True(t, r.ctl.Open())
	addr := r.address()

	r.mainOK.Store(true)
	r.tickFor(2750 * time.Millisecond)
	assert.True(t, r.ctl.Open(), "still inside the three seconds")
	r.tick()
	r.tick()
	assert.False(t, r.ctl.Open())

	_, err := get(t, addr)
	assert.Error(t, err, "the port is closed, so a client moves on to the next address")
}

func TestAMainServerThatFlapsKeepsTheStandbyOpen(t *testing.T) {
	r := newRig(t, okHandler())
	r.mainOK.Store(false)
	r.tick()
	require.True(t, r.ctl.Open())

	for range 10 {
		r.mainOK.Store(true)
		r.tickFor(2500 * time.Millisecond)
		r.mainOK.Store(false)
		r.tick()
		require.True(t, r.ctl.Open())
	}
	assert.EqualValues(t, 1, r.built.Load(), "a failure while open does not rebuild the server")

	r.mainOK.Store(true)
	r.tickFor(3500 * time.Millisecond)
	assert.False(t, r.ctl.Open())
}

func TestOpensAgainWithANewServerAfterClosing(t *testing.T) {
	r := newRig(t, okHandler())
	for round := 1; round <= 3; round++ {
		r.mainOK.Store(false)
		r.tick()
		require.True(t, r.ctl.Open(), "round %d", round)
		body, err := get(t, r.address())
		require.NoError(t, err)
		assert.Equal(t, "standby", body)

		r.mainOK.Store(true)
		r.tickFor(4 * time.Second)
		require.False(t, r.ctl.Open(), "round %d", round)
	}
	assert.EqualValues(t, 3, r.built.Load())
}

func TestARequestInProgressFinishesAfterThePortCloses(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		io.WriteString(w, "finished")
	}))
	r.mainOK.Store(false)
	r.tick()
	require.True(t, r.ctl.Open())
	addr := r.address()

	type result struct {
		body string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		body, err := get(t, addr)
		done <- result{body, err}
	}()
	<-started

	r.mainOK.Store(true)
	r.tickFor(4 * time.Second)
	require.False(t, r.ctl.Open())

	_, err := net.DialTimeout("tcp", addr, time.Second)
	assert.Error(t, err, "new connections are refused while the old request drains")

	select {
	case <-done:
		t.Fatal("the request ended before it was released")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	res := <-done
	require.NoError(t, res.err)
	assert.Equal(t, "finished", res.body)
}

func TestReopensWhileAnEarlierServerIsStillDraining(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("slow") == "1" {
			once.Do(func() { close(started) })
			<-release
		}
		io.WriteString(w, "ok")
	}))
	r.mainOK.Store(false)
	r.tick()
	slowAddr := r.address()
	go func() {
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get("http://" + slowAddr + "/?slow=1")
		if err == nil {
			resp.Body.Close()
		}
	}()
	<-started

	r.mainOK.Store(true)
	r.tickFor(4 * time.Second)
	require.False(t, r.ctl.Open())

	r.mainOK.Store(false)
	r.tick()
	require.True(t, r.ctl.Open())
	body, err := get(t, r.address())
	require.NoError(t, err)
	assert.Equal(t, "ok", body)
	close(release)
}

func TestARequestThatNeverFinishesIsCutOffAtTheDrainTimeout(t *testing.T) {
	started := make(chan struct{})
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		close(started)
		<-req.Context().Done()
	}))
	r.ctl.cfg.DrainTimeout = 200 * time.Millisecond
	r.mainOK.Store(false)
	r.tick()
	go get(t, r.address())
	<-started

	begin := time.Now()
	r.ctl.Stop()
	assert.Less(t, time.Since(begin), 2*time.Second)
}

func TestAPortStillInUseIsRetriedOnTheNextProbe(t *testing.T) {
	var attempts atomic.Int32
	r := newRig(t, okHandler())
	real := r.ctl.cfg.Listen
	r.ctl.cfg.Listen = func(network, addr string) (net.Listener, error) {
		if attempts.Add(1) <= 3 {
			return nil, errors.New("address already in use")
		}
		return real(network, addr)
	}
	r.mainOK.Store(false)
	r.tick()
	assert.False(t, r.ctl.Open())
	r.tick()
	r.tick()
	assert.False(t, r.ctl.Open())
	r.tick()
	assert.True(t, r.ctl.Open())
	assert.EqualValues(t, 4, attempts.Load())
}

func TestARealPortInUseIsNotAnError(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer taken.Close()

	var logged []string
	var mu sync.Mutex
	ctl := New(Config{
		Addr:      taken.Addr().String(),
		NewServer: func() *http.Server { return &http.Server{Handler: okHandler()} },
		Probe:     func(context.Context) error { return errors.New("down") },
		Ready:     func() bool { return true },
		Logf: func(f string, a ...any) {
			mu.Lock()
			defer mu.Unlock()
			logged = append(logged, f)
		},
	})
	for range 5 {
		ctl.Tick(context.Background())
	}
	assert.False(t, ctl.Open())
	mu.Lock()
	defer mu.Unlock()
	assert.Len(t, logged, 1, "the same failure is logged once, not every 250 ms")
}

func TestStopWhileClosedReturnsAtOnce(t *testing.T) {
	r := newRig(t, okHandler())
	begin := time.Now()
	r.ctl.Stop()
	assert.Less(t, time.Since(begin), time.Second)
	assert.False(t, r.ctl.Open())
}

func TestStopWhileOpenClosesThePortAndWaitsForRequests(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		io.WriteString(w, "finished")
	}))
	r.mainOK.Store(false)
	r.tick()
	addr := r.address()
	got := make(chan string, 1)
	go func() {
		body, _ := get(t, addr)
		got <- body
	}()
	<-started

	stopped := make(chan struct{})
	go func() {
		r.ctl.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("Stop returned with a request in progress")
	case <-time.After(150 * time.Millisecond):
	}
	assert.False(t, r.ctl.Open())
	close(release)
	<-stopped
	assert.Equal(t, "finished", <-got)
}

func TestRunStopsOnContextEndInEitherState(t *testing.T) {
	for _, mainDown := range []bool{false, true} {
		r := newRig(t, okHandler())
		r.ctl.cfg.Interval = 5 * time.Millisecond
		r.mainOK.Store(!mainDown)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			r.ctl.Run(ctx)
			close(done)
		}()
		if mainDown {
			require.Eventually(t, r.ctl.Open, 2*time.Second, 5*time.Millisecond)
		} else {
			time.Sleep(50 * time.Millisecond)
		}
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("Run did not return with main down = %v", mainDown)
		}
		assert.False(t, r.ctl.Open())
	}
}

func TestHTTPProbe(t *testing.T) {
	status := atomic.Int32{}
	status.Store(http.StatusOK)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()

	probe := HTTPProbe(srv.URL + "/healthz")
	assert.NoError(t, probe(context.Background()))

	status.Store(http.StatusServiceUnavailable)
	assert.Error(t, probe(context.Background()), "a draining main server is not serving")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	assert.Error(t, HTTPProbe(srv.URL+"/slow")(ctx), "a probe that hangs counts as a failure")

	url := srv.URL
	srv.Close()
	assert.Error(t, HTTPProbe(url+"/healthz")(context.Background()), "refused")
	assert.Error(t, HTTPProbe("http://no-such-name.invalid:8080/healthz")(context.Background()), "name not found")
}

func TestHealthHandlerNamesTheState(t *testing.T) {
	r := newRig(t, okHandler())
	h := HealthHandler(r.ctl)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "ok closed", w.Body.String())

	r.mainOK.Store(false)
	r.tick()
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "ok open", w.Body.String())
}
