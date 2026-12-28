package templates

import (
	"fmt"
	"math"

	"itchgrep/pkg/models"
)

// Coverage is how much of itch.io's catalog the served index holds.
//
// It is shown because the alternative is worse than saying nothing: a site
// reporting "96,903 assets" with no denominator invites the reading that this
// is the whole catalog, and a search that finds nothing then looks like proof
// the asset does not exist rather than that it was never indexed.
//
// Indexed and Catalog are assets alone, and Percent is only ever that
// fraction. Games are a popularity-bounded sample of a catalog some twenty
// times larger, so they are stated as a plain count (GamesIndexed) and never
// folded into a percentage.
type Coverage struct {
	Indexed      int64
	Catalog      int64
	GamesIndexed int64
}

// NewCoverage takes the figures a crawl recorded.
func NewCoverage(s models.Stats) Coverage {
	return Coverage{Indexed: s.Indexed, Catalog: s.Catalog, GamesIndexed: s.GamesIndexed}
}

// HasGames reports whether the served index holds any games to state a count
// for. False for a dataset published before games were indexed.
func (c Coverage) HasGames() bool { return c.GamesIndexed > 0 }

// GamesLabel states the games the index holds as a plain count. It claims
// nothing about which games: the bounded games phase collects a sample that
// leans toward the popular end of the catalog, and the count is all that is
// certain about it. Empty when there are none.
func (c Coverage) GamesLabel() string {
	if !c.HasGames() {
		return ""
	}
	return fmt.Sprintf("%s games", humanizeCount(c.GamesIndexed))
}

// Known reports whether there is anything to state. False for an index built
// before crawls recorded their completeness, and false for a catalog total of
// zero, which would otherwise divide into an infinite percentage.
func (c Coverage) Known() bool {
	return c.Indexed > 0 && c.Catalog > 0
}

// Percent is the covered fraction, rounded to whole points.
//
// Clamped at 100 because the two numbers are measured at different moments: the
// catalog total is read when the crawl starts and the indexed count when it
// finishes, so a catalog that shrinks mid-crawl can produce more than 100%.
// That is an artifact of the measurement, not a discovery.
func (c Coverage) Percent() int {
	if !c.Known() {
		return 0
	}
	pct := int(math.Round(float64(c.Indexed) / float64(c.Catalog) * 100))
	if pct > 100 {
		return 100
	}
	return pct
}

// Label is the whole of what the masthead says. Deliberately one short clause:
// this is a caveat sitting under the index age, not a paragraph.
func (c Coverage) Label() string {
	if !c.Known() {
		return ""
	}
	return fmt.Sprintf("%d%% of catalog indexable", c.Percent())
}

// Detail spells the rounded percentage out on hover, so the figure is checkable
// without spending a line on it.
func (c Coverage) Detail() string {
	if !c.Known() {
		return ""
	}
	return fmt.Sprintf("%s of %s assets on itch.io were reachable and indexed",
		humanizeCount(c.Indexed), humanizeCount(c.Catalog))
}

// humanizeCount groups thousands with commas. It is the one count formatter in
// this package - the sidebar facet counts, /stats' traffic figures and the
// history table all go through it, so a bare "96903" never turns up beside a
// "96,903" formatted a different way. Generic over the two integer widths the
// callers hold (the index's int64 counts, the metrics' uint64 counters) so none
// of them needs a conversion wrapper.
func humanizeCount[N ~int | ~int64 | ~uint64](n N) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	var out []byte
	for i, digit := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, digit)
	}
	return string(out)
}

// Sentence says what the index holds, in plain words: the share of itch.io's
// assets it has indexed as a percentage, and the games as a count through
// GamesLabel. Empty when neither is known.
func (c Coverage) Sentence() string {
	switch {
	case c.Known() && c.HasGames():
		return fmt.Sprintf("%d%% of itch.io’s assets indexed, plus %s", c.Percent(), c.GamesLabel())
	case c.Known():
		return fmt.Sprintf("%d%% of itch.io’s assets indexed", c.Percent())
	case c.HasGames():
		return "Includes " + c.GamesLabel()
	}
	return ""
}
