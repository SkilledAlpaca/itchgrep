// Package standby decides when a second, warm web server opens its public port.
//
// The standby runs the same binary with the same data as the main server and
// listens on the public port only while the main server is not serving. Both
// containers answer to one name on the Compose network, so a client that is
// refused by the standby tries the main server's address next, and a client
// that finds the main server gone is answered by the standby. See
// docs/architecture/decisions/0013-standby-web-server.md.
package standby

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	// DefaultInterval is how often the main server is probed.
	DefaultInterval = 250 * time.Millisecond
	// DefaultHealthyFor is how long the main server must answer in a row before
	// the standby gives the port up.
	DefaultHealthyFor = 3 * time.Second
	// DefaultDrainTimeout bounds how long requests in progress may take to finish
	// once the port is given up.
	DefaultDrainTimeout = 8 * time.Second
	// DefaultProbeTimeout is how long one probe may take before it counts as a
	// failure.
	DefaultProbeTimeout = time.Second
)

// Config is what a Controller needs. Probe, Ready and NewServer are required.
type Config struct {
	// Addr is the address to listen on while open.
	Addr string
	// NewServer builds the server for one open period. A server cannot be used
	// again after Shutdown, so every opening gets a new one.
	NewServer func() *http.Server
	// Listen opens the port. It defaults to net.Listen.
	Listen func(network, addr string) (net.Listener, error)
	// Probe returns nil when the main server answers its health check with 200.
	// It must give up when ctx ends.
	Probe func(ctx context.Context) error
	// Ready reports whether this process has data to serve. A standby that has
	// not loaded stays closed.
	Ready func() bool
	// Now is the clock. It defaults to time.Now.
	Now func() time.Time
	// Interval is the time between probes.
	Interval time.Duration
	// ProbeTimeout is the longest one probe may take.
	ProbeTimeout time.Duration
	// HealthyFor is how long the main server must answer without a failure
	// before the port closes.
	HealthyFor time.Duration
	// DrainTimeout bounds the wait for requests in progress.
	DrainTimeout time.Duration
	// Logf receives one line per change of state and per new kind of error.
	Logf func(format string, args ...any)
}

// Controller opens and closes the standby's public port.
type Controller struct {
	cfg Config

	mu           sync.Mutex
	ln           net.Listener
	srv          *http.Server
	healthySince time.Time
	lastListenEr string

	drains sync.WaitGroup
}

// New builds a Controller, filling in defaults for what cfg leaves unset.
func New(cfg Config) *Controller {
	if cfg.Listen == nil {
		cfg.Listen = net.Listen
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.ProbeTimeout <= 0 {
		cfg.ProbeTimeout = DefaultProbeTimeout
	}
	if cfg.HealthyFor <= 0 {
		cfg.HealthyFor = DefaultHealthyFor
	}
	if cfg.DrainTimeout <= 0 {
		cfg.DrainTimeout = DefaultDrainTimeout
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Controller{cfg: cfg}
}

// Open reports whether the public port is open.
func (c *Controller) Open() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.srv != nil
}

// Tick probes the main server once and opens or closes the port as needed.
//
// While closed, the first failed probe opens the port if data is loaded. While
// open, the port closes once the main server has answered for HealthyFor
// without a failure in between, so a main server that flaps never takes the
// port away for good.
func (c *Controller) Tick(ctx context.Context) {
	pctx, cancel := context.WithTimeout(ctx, c.cfg.ProbeTimeout)
	err := c.cfg.Probe(pctx)
	cancel()
	if ctx.Err() != nil {
		return
	}
	now := c.cfg.Now()

	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		if c.srv == nil {
			c.healthySince = time.Time{}
			return
		}
		if c.healthySince.IsZero() {
			c.healthySince = now
		}
		if now.Sub(c.healthySince) >= c.cfg.HealthyFor {
			c.cfg.Logf("Main server has been healthy for %v; closing the public port", c.cfg.HealthyFor)
			c.closeLocked()
		}
		return
	}

	c.healthySince = time.Time{}
	if c.srv != nil {
		return
	}
	if !c.cfg.Ready() {
		return
	}
	c.openLocked(err)
}

func (c *Controller) openLocked(cause error) {
	ln, err := c.cfg.Listen("tcp", c.cfg.Addr)
	if err != nil {
		if msg := err.Error(); msg != c.lastListenEr {
			c.lastListenEr = msg
			c.cfg.Logf("Main server is not serving but the public port cannot be opened, retrying: %v", err)
		}
		return
	}
	c.lastListenEr = ""
	srv := c.cfg.NewServer()
	c.ln, c.srv = ln, srv
	c.cfg.Logf("Main server is not serving (%v); opened the public port %s", cause, c.cfg.Addr)
	go func() {
		err := srv.Serve(ln)
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.srv == srv {
			c.cfg.Logf("Public listener failed, will reopen if still needed: %v", err)
			c.ln, c.srv = nil, nil
			c.drain(srv)
		}
	}()
}

// closeLocked stops accepting at once, which frees the port for a reopening,
// and lets requests in progress finish in the background.
func (c *Controller) closeLocked() {
	ln, srv := c.ln, c.srv
	c.ln, c.srv = nil, nil
	c.healthySince = time.Time{}
	if srv == nil {
		return
	}
	ln.Close()
	c.drain(srv)
}

func (c *Controller) drain(srv *http.Server) {
	c.drains.Add(1)
	go func() {
		defer c.drains.Done()
		ctx, cancel := context.WithTimeout(context.Background(), c.cfg.DrainTimeout)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			srv.Close()
		}
	}()
}

// Run probes on a timer until ctx ends, then closes the port, waits for
// requests in progress (up to DrainTimeout), and returns.
func (c *Controller) Run(ctx context.Context) {
	ticker := time.NewTicker(c.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			c.Stop()
			return
		case <-ticker.C:
			c.Tick(ctx)
		}
	}
}

// Stop closes the port if it is open and waits for requests in progress.
func (c *Controller) Stop() {
	c.mu.Lock()
	c.closeLocked()
	c.mu.Unlock()
	c.drains.Wait()
}
