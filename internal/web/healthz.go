package web

import (
	"net/http"
	"sync/atomic"

	"itchgrep/internal/cache"
)

// draining is set when the process has been asked to stop and is still serving
// for a moment, so that /healthz can say it is leaving before the listener
// closes. See SetDraining.
var draining atomic.Bool

// SetDraining makes /healthz answer 503 (true) or 200 again (false). The
// server sets it on SIGTERM and keeps serving everything else for a short
// time, which gives the standby (see internal/standby) time to notice and open
// its port before this one closes.
func SetDraining(on bool) { draining.Store(on) }

// HandleHealthz answers a container/orchestrator liveness probe: 200 the
// moment the router is up, with no dependency on the cache having loaded. The
// one exception is the short drain after SIGTERM (SetDraining), when it
// answers 503 "stopping".
// The cache can legitimately stay unready for hours on a first run (see
// initializeCache in cmd/webserver/main.go) and /results already reports that
// with its own 503 - a liveness check that failed on the same condition would
// have Docker restart-loop a webserver that is working exactly as designed.
//
// Cache-Control: no-store because a health check answer must never be served
// stale from anything in front of this origin.
func HandleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if draining.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("stopping"))
		return
	}
	w.Write([]byte("ok"))
}

// HandleReadyz is HandleHealthz's opposite number: it DOES depend on the
// cache, answering 200 "ready" only once a published dataset has actually
// loaded, and 503 "no data" for as long as it has not (see
// cache.ErrNotReady, and initializeCache in cmd/webserver/main.go, for why
// that can legitimately last hours on a first run).
//
// Deliberately not wired into docker-compose.yml's healthcheck: that stays
// /healthz precisely so a webserver working as designed - up, but still
// waiting on the first crawl - is never restart-looped, and so a freshly
// started `--profile public` stack's cloudflared (gated on
// service_healthy) still comes up while the crawl is in progress. /readyz
// exists for an operator, or an external uptime monitor, that wants to tell
// "the process is up" apart from "the site actually has something to serve".
//
// Mounted beside /healthz, outside the rate-limited group and inside
// probes.go's liveRoutes (so it is never mistaken for a scanner probe) - the
// same treatment /healthz gets, for the same reason: a monitoring probe must
// never compete with real visitors for rate-limit budget.
func (h *handler) HandleReadyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if h.cache.DataUpdatedTime().IsZero() || !h.cache.Ready() {
		w.Header().Set("Retry-After", retryAfterSeconds)
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("no data"))
		return
	}
	// How the data was loaded, for an operator: the body stays "ready" for the
	// monitors that match it, and a refused update never makes the answer a 503,
	// since the data being served is still good.
	setStatusHeaders(w, h.cache.Status())
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("ready"))
}

// setStatusHeaders shows how the data was loaded and whether the newest publish
// was refused (see cache.Status).
func setStatusHeaders(w http.ResponseWriter, st cache.Status) {
	w.Header().Set("X-Listings-Source", st.Source)
	if st.Refused != "" {
		w.Header().Set("X-Update-Refused", "yes")
		w.Header().Set("X-Update-Refused-Reason", st.Refused)
	}
}
