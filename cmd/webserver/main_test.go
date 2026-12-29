package main

import (
	"io"
	"itchgrep/internal/web"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolvePortDefaultsTo8080(t *testing.T) {
	t.Setenv("PORT", "")
	assert.Equal(t, ":8080", resolvePort())
}

func TestResolvePortUsesEnv(t *testing.T) {
	t.Setenv("PORT", "9090")
	assert.Equal(t, ":9090", resolvePort())
}

// TestCheckHealthz covers what the "-healthcheck" flag actually runs: the
// same GET a container orchestrator would make, against a real listener, so
// this is what fails first if docker-compose.yml's healthcheck stanza and
// this flag ever drift apart on path or status expectations.
func TestCheckHealthzSucceedsOn200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/healthz", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	assert.NoError(t, checkHealthz(portFromTestServerURL(t, srv.URL), time.Second))
}

func TestCheckHealthzFailsOnNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	assert.Error(t, checkHealthz(portFromTestServerURL(t, srv.URL), time.Second))
}

func TestCheckHealthzFailsWhenNothingIsListening(t *testing.T) {
	// Port 1 is a privileged port nothing in a test sandbox is listening on;
	// this exercises the connection-refused path, not just a bad status.
	assert.Error(t, checkHealthz(":1", 200*time.Millisecond))
}

// portFromTestServerURL extracts ":<port>" from an httptest.Server's URL, so
// checkHealthz - which only ever dials 127.0.0.1 - can be pointed at it.
func portFromTestServerURL(t *testing.T, url string) string {
	t.Helper()
	i := len(url) - 1
	for i >= 0 && url[i] != ':' {
		i--
	}
	return url[i:]
}

func TestHealthcheckPortFollowsTheMode(t *testing.T) {
	t.Setenv("PORT", "8080")
	t.Setenv("HEALTH_PORT", "")
	t.Setenv("STANDBY_OF", "")
	assert.Equal(t, ":8080", healthcheckPort())

	t.Setenv("STANDBY_OF", "http://webserver-main:8080/healthz")
	assert.Equal(t, ":8081", healthcheckPort())

	t.Setenv("HEALTH_PORT", "9000")
	assert.Equal(t, ":9000", healthcheckPort())
}

// TestDrainAndShutdownKeepsServingWhileHealthzSaysStopping is the main server's
// side of the deploy: for the drain delay /healthz is 503 and a page still
// answers, then the listener closes.
func TestDrainAndShutdownKeepsServingWhileHealthzSaysStopping(t *testing.T) {
	t.Cleanup(func() { web.SetDraining(false) })
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", web.HandleHealthz)
	mux.HandleFunc("/page", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "page") })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	base := "http://" + ln.Addr().String()

	status := func(path string) (int, error) {
		c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second}
		resp, err := c.Get(base + path)
		if err != nil {
			return 0, err
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}
	code, err := status("/healthz")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)

	const delay = 400 * time.Millisecond
	done := make(chan error, 1)
	begin := time.Now()
	go func() { done <- drainAndShutdown(srv, delay, time.Second) }()

	require.Eventually(t, func() bool { c, _ := status("/healthz"); return c == http.StatusServiceUnavailable }, time.Second, 10*time.Millisecond)
	code, err = status("/page")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code, "everything else is still served during the drain")

	require.NoError(t, <-done)
	assert.GreaterOrEqual(t, time.Since(begin), delay)
	_, err = status("/page")
	assert.Error(t, err, "the listener is closed after the delay")
}

func TestStoppingFitsInDockersDefaultStopTimeout(t *testing.T) {
	assert.Less(t, drainDelay+shutdownTimeout, 9*time.Second)
}
