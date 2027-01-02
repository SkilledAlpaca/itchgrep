package main

import (
	"context"
	"errors"
	"itchgrep/internal/cache"
	"itchgrep/internal/config"
	"itchgrep/internal/logging"
	"itchgrep/internal/metrics"
	"itchgrep/internal/standby"
	"itchgrep/internal/web"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// standbyRefreshInterval is how often the standby looks for a newer publish.
// The main server notices a publish when a request arrives; the standby gets
// no requests, so it asks on a timer, and a publish is loaded long before the
// standby is needed.
const standbyRefreshInterval = 30 * time.Second

// refreshEvery keeps c current without requests until ctx ends.
func refreshEvery(ctx context.Context, c *cache.Cache, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.EnsureFresh()
		}
	}
}

// runStandby is main for a process started with STANDBY_OF. It serves the same
// pages as the main server from the same data, but listens on the public port
// only while the main server's health check at probeURL is failing (see
// internal/standby). Its health check, for Compose, is on its own port.
//
// It never writes traffic.json: the counters start empty and are never
// persisted, so only the main server's history is on /stats.
func runStandby(c *cache.Cache, probeURL string) {
	m := metrics.New()
	limiter := web.NewLimiter()
	h := web.NewHandler(c, config.CrawlInterval(), m)
	h.SetEdgeTTL(edgeTTL())
	router := newRouter(h, m, limiter)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	port := resolvePort()
	ctl := standby.New(standby.Config{
		Addr:         port,
		NewServer:    func() *http.Server { return newHTTPServer(port, router) },
		Probe:        standby.HTTPProbe(probeURL),
		Ready:        func() bool { return c.Ready() && !c.DataUpdatedTime().IsZero() },
		DrainTimeout: shutdownTimeout,
		Logf:         func(format string, args ...any) { logging.Info(format, args...) },
	})

	healthPort := resolveHealthPort()
	health := &http.Server{
		Addr:              healthPort,
		Handler:           standby.HealthHandler(ctl),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := health.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.Fatal("Standby health server failed: %v", err)
		}
	}()

	go refreshEvery(ctx, c, standbyRefreshInterval)

	logging.Info("Standby started: public port %s stays closed while %s answers; health on %s", port, probeURL, healthPort)
	ctl.Run(ctx)

	logging.Info("Standby shutdown signal received")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	health.Shutdown(shutdownCtx)
	logging.Info("Standby shutdown complete")
}
