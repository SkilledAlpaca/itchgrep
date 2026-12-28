// Package metrics is an in-process, no-PII tally of traffic, built to answer
// the public /stats page without ever reading a log line.
//
// logging.Init() sends everything to stdout, so in a container there
// is no log file to read - the lines live in Docker's json-file driver,
// reachable only via the Docker socket, which the distroless image has no
// client for and must never be given. Parsing would also mean re-reading text
// containing client IPs on every page view, one bug away from rendering PII
// on a public page - and there is no raw query text in that stream to leak in
// the first place; see internal/cache/search.go's describe(), which logs only
// whether a query was present, never its content. Counters cannot leak what
// they never store.
//
// It is a separate package from internal/web, rather than living alongside
// the handlers, so the dependency stays one-directional: cmd -> web ->
// metrics -> storage. web and its templates read a Counters; nothing here
// reads back into web.
package metrics

import (
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
)

// daysKept is the width of the ring the /stats searches-per-day chart reads.
const daysKept = models.DaysKept

const secondsPerDay = 24 * 60 * 60

// The route patterns RecordRequest classifies by, matching chi's own
// registration in cmd/webserver/main.go's rate-limited group exactly. Every
// route in that group must have one of these - see
// TestEveryRateLimitedRouteHasABreakdownClassification in
// cmd/webserver/router_test.go, which walks the real router to enforce it -
// and everything else (robots.txt, sitemap.xml, an unmatched path, ...)
// falls into routeOther, so the /stats breakdown is exhaustive by
// construction rather than an approximation that quietly stops summing to
// Total.
const (
	routeIndex   = "/"
	routeResults = "/results"
	routeAbout   = "/about"
	routeStats   = "/stats"
	routeStatic  = "/static/*"
	routeNew     = "/new"
	routeFeed    = "/feed"
	routeTag     = "/tag/{slug}"
	routeSaved   = "/saved"
	routePrivacy = "/privacy"
)

// Counters is the live, concurrently-updated state. sync/atomic for the
// scalars, since the request path is the one genuinely concurrent place in
// this server; one small mutex for the daily ring alone, because a bucket
// rollover is a read-compare-write that atomics cannot express.
type Counters struct {
	started   time.Time // process start, for uptime
	firstSeen time.Time // when counting began - can predate this process

	// base holds the totals restored from disk at startup. Kept separate from
	// the atomics below, rather than seeded into them, so a restart is never
	// mistaken for the moment counting began: firstSeen and base come from the
	// same restore and stay consistent with each other.
	base Snapshot

	total, index, results, about, stats, static atomic.Uint64
	newRoute, feed, tag, saved, privacy, other  atomic.Uint64
	searches                                    atomic.Uint64
	probes                                      atomic.Uint64 // internal only: feeds the aggregate log line, never the page

	mu   sync.Mutex // guards days only
	days [daysKept]models.DayBucket

	// tabsSince is the UTC epoch day counting by tab began (see
	// models.Traffic.TabsSince). Set once in New or Restore, never changed.
	tabsSince int64
}

// Snapshot is a point-in-time, immutable read of the counters - what the
// template layer and the persistence layer both work from, so neither has to
// touch an atomic or take the ring's mutex directly.
type Snapshot struct {
	Started   time.Time
	FirstSeen time.Time

	Total, Index, Results, About, Stats, Static uint64
	New, Feed, Tag, Saved, Privacy, Other       uint64
	Searches                                    uint64

	Days [daysKept]models.DayBucket

	// TabsSince is the UTC epoch day counting by tab began.
	TabsSince int64
}

// New starts a Counters with nothing restored: counting begins now.
func New() *Counters {
	now := time.Now()
	return &Counters{started: now, firstSeen: now, tabsSince: now.UTC().Unix() / secondsPerDay}
}

// Restore reads traffic.json and resumes counting from it, falling back to
// New on any error - a missing file is normal on first boot and on any
// deploy before this existed, not a fault worth logging as one.
func Restore() *Counters {
	c := New()

	t, err := storage.GetTraffic()
	if err != nil {
		return c
	}

	if !t.FirstSeen.IsZero() {
		c.firstSeen = t.FirstSeen
	}
	if t.TabsSince > 0 {
		c.tabsSince = t.TabsSince
	}
	c.base = Snapshot{
		Total: t.Total, Index: t.Index, Results: t.Results,
		About: t.About, Stats: t.Stats, Static: t.Static,
		New: t.New, Feed: t.Feed, Tag: t.Tag, Saved: t.Saved, Privacy: t.Privacy, Other: t.Other,
		Searches: t.Searches,
	}

	c.restoreDays(t.Days, time.Now())
	return c
}

// restoreDays reloads the persisted ring, keeping only the days still inside
// the window as of now: a server down for a quarter must not draw old days
// back onto the current grid.
func (c *Counters) restoreDays(days [daysKept]models.DayBucket, now time.Time) {
	oldest := now.UTC().Unix()/secondsPerDay - daysKept + 1
	for _, db := range days {
		if db.EpochDay == 0 || db.EpochDay < oldest {
			continue
		}
		c.days[db.EpochDay%daysKept] = db
	}
}

// RecordRequest tallies one completed request. routePattern comes from chi's
// route table (chi.RouteContext(r.Context()).RoutePattern(), read after
// dispatch), so an attacker cannot mint a label by requesting an arbitrary
// path - anything that did not match a route arrives here as "". search says
// whether the request asked for a first page of results narrowed by a query or
// a filter (the caller decides; see web.isSearchRequest), a boolean derived and
// discarded; the query text itself is never stored anywhere in this package.
//
// A nil receiver is a no-op, so the request path can call this unconditionally
// even where a *Counters is optional.
func (c *Counters) RecordRequest(routePattern string, search bool, status int) {
	c.RecordRequestTab(routePattern, search, status, "")
}

// RecordRequestTab is RecordRequest that also knows which tab a search was
// limited to: models.KindAssets, models.KindGames, or "" for the All tab (and
// for any search that names no tab). The tab is one of those three constants,
// chosen by the caller, never text from the request.
func (c *Counters) RecordRequestTab(routePattern string, search bool, status int, tab string) {
	if c == nil {
		return
	}
	c.total.Add(1)
	switch routePattern {
	case routeIndex:
		c.index.Add(1)
	case routeResults:
		c.results.Add(1)
	case routeAbout:
		c.about.Add(1)
	case routeStats:
		c.stats.Add(1)
	case routeStatic:
		c.static.Add(1)
	case routeNew:
		c.newRoute.Add(1)
	case routeFeed:
		c.feed.Add(1)
	case routeTag:
		c.tag.Add(1)
	case routeSaved:
		c.saved.Add(1)
	case routePrivacy:
		c.privacy.Add(1)
	default:
		// Everything not classified above - robots.txt, sitemap.xml,
		// opensearch.xml, security.txt, an unmatched path arriving as "" -
		// so the breakdown on /stats is exhaustive by construction: every
		// request lands in exactly one named bucket, never silently in none
		// of them.
		c.other.Add(1)
	}

	// A search is a query actually answered against the catalog: a 200 (not a
	// 3xx canonical redirect, which is followed by the request that does the
	// work, nor a 503 while the index loads or a 400) for the first page of
	// results narrowed by a query or a filter. Load-more pages and a bare
	// currency or sort change are the same search continued or re-displayed,
	// and the caller has already left them out of search. "/", "/results" and
	// "/tag/{slug}" are the routes that render results. The daily grid below
	// is bumped in the same branch, so it and the total share one definition.
	if search && status == http.StatusOK &&
		(routePattern == routeIndex || routePattern == routeResults || routePattern == routeTag) {
		c.searches.Add(1)
		c.bumpDay(time.Now(), tab)
	}
}

// RecordProbe tallies one request the probe filter turned away before it ever
// reached routing. Internal only: it feeds the aggregate log line in
// StartSnapshotter, never the public page - see stats.templ.
func (c *Counters) RecordProbe() {
	if c == nil {
		return
	}
	c.probes.Add(1)
}

// bumpDay records one search against the bucket for now's UTC day, resetting
// that slot first if it belongs to a different day than what is stored there
// - the ring is daysKept slots wide but time keeps moving, so slot N belongs
// to whichever day last wrote it.
func (c *Counters) bumpDay(now time.Time, tab string) {
	epochDay := now.UTC().Unix() / secondsPerDay
	c.mu.Lock()
	defer c.mu.Unlock()
	b := &c.days[epochDay%daysKept]
	if b.EpochDay != epochDay {
		*b = models.DayBucket{EpochDay: epochDay}
	}
	b.Searches++
	switch tab {
	case models.KindAssets:
		b.AssetSearches++
	case models.KindGames:
		b.GameSearches++
	}
}

// Snapshot returns the current totals: restored history plus everything
// tallied since. A nil receiver reads as the zero Snapshot, so a handler with
// no metrics configured (see internal/web/handlers_test.go) renders a page
// with nothing on it rather than panicking.
func (c *Counters) Snapshot() Snapshot {
	if c == nil {
		return Snapshot{}
	}
	c.mu.Lock()
	days := c.days
	c.mu.Unlock()
	return Snapshot{
		Started:   c.started,
		FirstSeen: c.firstSeen,
		Total:     c.base.Total + c.total.Load(),
		Index:     c.base.Index + c.index.Load(),
		Results:   c.base.Results + c.results.Load(),
		About:     c.base.About + c.about.Load(),
		Stats:     c.base.Stats + c.stats.Load(),
		Static:    c.base.Static + c.static.Load(),
		New:       c.base.New + c.newRoute.Load(),
		Feed:      c.base.Feed + c.feed.Load(),
		Tag:       c.base.Tag + c.tag.Load(),
		Saved:     c.base.Saved + c.saved.Load(),
		Privacy:   c.base.Privacy + c.privacy.Load(),
		Other:     c.base.Other + c.other.Load(),
		Searches:  c.base.Searches + c.searches.Load(),
		Days:      days,
		TabsSince: c.tabsSince,
	}
}

func (c *Counters) toTraffic() models.Traffic {
	s := c.Snapshot()
	return models.Traffic{
		FirstSeen: s.FirstSeen,
		Total:     s.Total, Index: s.Index, Results: s.Results,
		About: s.About, Stats: s.Stats, Static: s.Static,
		New: s.New, Feed: s.Feed, Tag: s.Tag, Saved: s.Saved, Privacy: s.Privacy, Other: s.Other,
		Searches:  s.Searches,
		Days:      s.Days,
		TabsSince: s.TabsSince,
	}
}

// PersistNow writes the current counters to disk immediately, outside the
// snapshotter's own ticker. cmd/webserver calls this once on graceful
// shutdown, after srv.Shutdown returns, so a clean stop never loses a count -
// only a hard kill (docker kill -9, an OOM) still loses up to the
// snapshotter's interval, same as before this existed.
func (c *Counters) PersistNow() error {
	if c == nil {
		return nil
	}
	return storage.PutTraffic(c.toTraffic())
}

// StartSnapshotter persists the counters every interval and, when the probe
// count moved since the last tick, logs one aggregate line for it - the
// backstop's only visible trace, since ProbeFilter itself logs nothing per
// request.
func (c *Counters) StartSnapshotter(every time.Duration) {
	go func() {
		var lastProbes uint64
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for range ticker.C {
			if err := c.PersistNow(); err != nil {
				logging.Error("Failed to persist traffic counters: %v", err)
			}
			if p := c.probes.Load(); p != lastProbes {
				logging.Info("blocked %d scanner probes", p-lastProbes)
				lastProbes = p
			}
		}
	}()
}
