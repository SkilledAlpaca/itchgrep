package web

import (
	"net"
	"net/http"
	"strconv"
	"strings"

	"itchgrep/internal/web/templates"
)

// wwwHost is the one other name the site answers to, which only exists to be
// sent to the real one.
var wwwHost = "www." + strings.TrimPrefix(templates.BaseURL, "https://")

// canonicalHostMaxAge is how long a browser or a shared cache may keep the
// redirect. The answer depends on the host, the path, and the query, all of
// which any cache keys on, and Vary says so for one that does not. A day lets
// the edge absorb a crawler's repeat visits, and is short enough that
// undoing the redirect is not a long wait.
const canonicalHostMaxAge = 86400

// CanonicalHost sends a request for the www host to the same path and query on
// the canonical origin with a 301, so a page has one address.
//
// The decision is the Host header and nothing else: an exact match with
// wwwHost, whatever the letter case and with or without a port. Every other
// host passes through, which is what keeps local use, the container health
// check (127.0.0.1), and the tunnel working. /healthz and /readyz pass on the
// www host too, so a probe that arrives under that name still gets an answer
// and not a redirect. Only GET and HEAD are redirected: a redirect would turn
// any other method into a GET.
//
// The target is the canonical origin, a constant, followed by the request's own
// escaped path and raw query, so nothing a client sends can change the host it
// is sent to. A path such as //evil.example, an encoded slash, or a backslash
// stays a path on the canonical host.
func CanonicalHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) || !isWWW(r.Host) || isInfraPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		path := r.URL.EscapedPath()
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		target := templates.BaseURL + path
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		if strings.ContainsAny(target, "\r\n") {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}
		h := w.Header()
		h.Set("Location", target)
		h.Set("Cache-Control", "public, max-age="+strconv.Itoa(canonicalHostMaxAge))
		h.Add("Vary", "Host")
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusMovedPermanently)
		if r.Method == http.MethodGet {
			w.Write([]byte("Moved to " + target + "\n"))
		}
	})
}

// isWWW reports whether a Host header names wwwHost: the same name in any case,
// with or without a port. A different name that merely contains it, or ends in
// it, is not.
func isWWW(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.EqualFold(host, wwwHost)
}

// isInfraPath is the probes of the container runtime and of monitors, which
// are answered where they land.
func isInfraPath(path string) bool {
	return path == "/healthz" || path == "/readyz"
}
