package templates

import (
	"fmt"
	"strings"
	"time"

	"itchgrep/pkg/models"
)

// History is the /stats page's per-crawl log, in the style of Coverage and
// Traffic: a pure formatting layer over what storage.GetHistory returned, with
// deltas resolved at render time against the clock a test can pin.
type History struct {
	rows []models.CrawlRecord // newest first
	// derived marks rows[0] as the row WithServed added, not a crawl record.
	derived bool
}

// Served is what the webserver is serving now: the counts of the loaded dataset
// and when it was published. A catalog publish (catalog-publish in
// cmd/dataservice) changes the served counts without a crawl, and only a crawl
// writes history.json, so the page adds one row for the difference.
type Served struct {
	Indexed, Games int64
	When           time.Time
}

// WithServed adds one derived row, dated when the served data was published, when
// the served counts differ from the newest record's. Nothing is added to an empty
// history, for a served asset count of zero, or when the counts agree, which is
// also what makes the row vanish once a crawl records them. A games count of zero
// is unknown, not a change. The row is never dated before the newest record, so
// the chart cannot run backwards.
func (h History) WithServed(s Served) History {
	if len(h.rows) == 0 || h.derived || s.Indexed <= 0 {
		return h
	}
	newest := h.rows[0]
	var newestGames int64
	if hasPublishedGames(newest) {
		newestGames = newest.GamesIndexed
	}
	if s.Indexed == newest.Indexed && (s.Games <= 0 || s.Games == newestGames) {
		return h
	}
	when := s.When
	if when.Before(newest.When) {
		when = newest.When
	}
	rec := models.CrawlRecord{When: when, Indexed: s.Indexed}
	if s.Games > 0 {
		rec.GamesIndexed, rec.GamesStatus = s.Games, models.GamesStatusFresh
	}
	rows := make([]models.CrawlRecord, 0, len(h.rows)+1)
	rows = append(rows, rec)
	rows = append(rows, h.rows...)
	return History{rows: rows, derived: true}
}

// NewHistory takes the persisted history, oldest first as storage.GetHistory
// returns it, and orders it for display.
func NewHistory(records []models.CrawlRecord) History {
	rows := make([]models.CrawlRecord, len(records))
	for i, r := range records {
		rows[len(records)-1-i] = r
	}
	return History{rows: rows}
}

// Empty reports whether there is anything to show. A deploy before this
// feature shipped, or one with no crawl since, has nothing recorded - the
// section is omitted entirely rather than rendered empty.
func (h History) Empty() bool { return len(h.rows) == 0 }

// Rows returns one row per recorded crawl, newest first.
func (h History) Rows() []HistoryRow {
	rows := make([]HistoryRow, len(h.rows))
	for i, rec := range h.rows {
		row := HistoryRow{rec: rec, derived: h.derived && i == 0}
		// The previous entry is the next-older one, i.e. the following index
		// in this newest-first slice - not h.rows[0], which is always the
		// newest crawl of all.
		if i+1 < len(h.rows) {
			row.prev = &h.rows[i+1]
		}
		rows[i] = row
	}
	return rows
}

// historyShown is how many of the newest updates the page lists; the rest sit
// in the table behind its disclosure.
const historyShown = 5

// Recent returns the n newest rows, with their deltas resolved against the
// full history, so the fifth row still compares with the sixth.
func (h History) Recent(n int) []HistoryRow {
	rows := h.Rows()
	if len(rows) > n {
		rows = rows[:n]
	}
	return rows
}

// HistoryRow is one crawl's line and detail block on /stats.
type HistoryRow struct {
	rec  models.CrawlRecord
	prev *models.CrawlRecord // nil for the oldest recorded crawl
	// derived is the row WithServed added: counts of the served data, with none
	// of a crawl's own figures.
	derived bool
}

// Derived reports whether the row stands for the served data between two crawls,
// so the crawl-only columns have nothing to show.
// A record a catalog publish wrote (Source "catalog") is the same: counts only.
func (r HistoryRow) Derived() bool { return r.derived || r.rec.IsImport() }

// When is the publish date in UTC, coarse on purpose: this is a log entry, not
// a timestamp anyone needs to the minute. app.js rewrites it to the reader's
// date from DateTime, as it does the "Updated" line.
func (r HistoryRow) When() string { return r.rec.When.UTC().Format("Jan 2, 2006") }

// DateTime is the machine-readable form of When.
func (r HistoryRow) DateTime() string { return r.rec.When.UTC().Format(time.RFC3339) }

// Indexed is the published asset count.
func (r HistoryRow) Indexed() string { return humanizeCount(r.rec.Indexed) }

// DeltaLabel is the change in indexed assets since the previous recorded
// crawl, or a note that there is no previous one to compare against.
func (r HistoryRow) DeltaLabel() string {
	if r.prev == nil {
		return "first recorded crawl"
	}
	return formatDelta(r.rec.Indexed - r.prev.Indexed)
}

// formatDelta signs a change with a real minus sign, not a hyphen: an
// unfamiliar glyph in the negative case is a smaller cost than a figure that
// misreads as a range or a hyphenated word at a glance.
func formatDelta(delta int64) string {
	if delta < 0 {
		return "−" + humanizeCount(-delta)
	}
	return "+" + humanizeCount(delta)
}

// CoverageLabel is the crawl's own coverage reading, independent of whatever
// the site is currently serving - so an old row still says what it covered at
// the time, even after later crawls and catalog growth have moved on.
func (r HistoryRow) CoverageLabel() string {
	if r.rec.Catalog <= 0 {
		return "unknown"
	}
	pct := float64(r.rec.Indexed) / float64(r.rec.Catalog) * 100
	return fmt.Sprintf("%.1f%% of %s", pct, humanizeCount(r.rec.Catalog))
}

// GamesCount is the games the crawl published, as a bare number for a number
// column. Empty for a record written before games were indexed, and for one
// whose games phase was switched off.
func (r HistoryRow) GamesCount() string {
	if !hasPublishedGames(r.rec) {
		return ""
	}
	return humanizeCount(r.rec.GamesIndexed)
}

// GamesDeltaLabel is the change in published games since the previous recorded
// crawl, signed like DeltaLabel. Empty when it is not known: this crawl or the
// one before it published no games count, or there is no one before it.
func (r HistoryRow) GamesDeltaLabel() string {
	if r.prev == nil || !hasPublishedGames(r.rec) || !hasPublishedGames(*r.prev) {
		return ""
	}
	return formatDelta(r.rec.GamesIndexed - r.prev.GamesIndexed)
}

// hasPublishedGames reports whether a record states a number of games that were
// live: not a record from before games, not one with the phase off, and not one
// whose count is zero. A zero is what a pending, failed or kept phase leaves on
// the very first launch, when there were no games to carry over, and it means
// "none published yet", never "zero games".
func hasPublishedGames(rec models.CrawlRecord) bool {
	switch rec.GamesStatus {
	case "", models.GamesStatusOff:
		return false
	}
	return rec.GamesIndexed > 0
}

// GamesOutcome says what the games phase did when it did not simply replace the
// games. Empty when it did, and for a record from before games were indexed.
// "Previous games kept" is only said when there were previous games.
func (r HistoryRow) GamesOutcome() string {
	hadGames := r.rec.GamesIndexed > 0
	switch r.rec.GamesStatus {
	case models.GamesStatusOff:
		return "games off"
	case models.GamesStatusKept:
		if !hadGames {
			return "games phase found too few, none published"
		}
		return "previous games kept"
	case models.GamesStatusFailed:
		if !hadGames {
			return "games phase failed, none published"
		}
		return "games phase failed, previous games kept"
	case models.GamesStatusPending:
		return "games phase running"
	}
	return ""
}

// GamesMissing is what a dash in the games column stands for, for a screen
// reader: the phase was off, still running, or published nothing, or the record
// predates games.
func (r HistoryRow) GamesMissing() string {
	switch r.rec.GamesStatus {
	case models.GamesStatusOff:
		return "games off"
	case models.GamesStatusPending:
		return "games phase running"
	case models.GamesStatusKept, models.GamesStatusFailed, models.GamesStatusFresh:
		return "no games published"
	}
	return "not recorded"
}

// Notes is the detail table's last column: a light update and its part, a run
// resumed from a checkpoint, and a games phase that did not replace the games,
// since the games column itself shows the number alone.
func (r HistoryRow) Notes() string {
	if r.derived {
		return r.derivedNote()
	}
	if r.rec.IsImport() {
		return "Full catalog import"
	}
	var notes []string
	if r.rec.Mode == models.CrawlModeLight {
		note := "light update"
		if r.rec.Parts > 0 {
			note = fmt.Sprintf("light update, part %d of %d", r.rec.Part+1, r.rec.Parts)
		}
		notes = append(notes, note)
	}
	if r.rec.Resumed {
		notes = append(notes, "resumed from checkpoint")
	}
	if outcome := r.GamesOutcome(); outcome != "" {
		notes = append(notes, outcome)
	}
	return strings.Join(notes, "; ")
}

// derivedNote says what the served data changed since the newest crawl.
func (r HistoryRow) derivedNote() string {
	var before int64
	if r.prev != nil && hasPublishedGames(*r.prev) {
		before = r.prev.GamesIndexed
	}
	switch {
	case r.rec.GamesIndexed > before:
		return "Games added between updates"
	case r.rec.GamesIndexed > 0 && r.rec.GamesIndexed < before:
		return "Games removed between updates"
	}
	return "Assets changed between updates"
}

// DurationLabel is how long the run took, from its own start to publish.
func (r HistoryRow) DurationLabel() string { return formatDuration(r.rec.DurationSeconds) }

func formatDuration(seconds int64) string {
	d := time.Duration(seconds) * time.Second
	hours := int(d / time.Hour)
	minutes := int((d % time.Hour) / time.Minute)
	if hours > 0 {
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	return fmt.Sprintf("%dm", minutes)
}

// NewAssetsLabel is how many game ids this crawl saw for the first time.
func (r HistoryRow) NewAssetsLabel() string { return humanizeCount(r.rec.NewAssets) }

// RemovedAssetsLabel is how many previously published game ids this crawl no
// longer found.
func (r HistoryRow) RemovedAssetsLabel() string { return humanizeCount(r.rec.RemovedAssets) }

// FreePaidLabel is the free/paid split of the published index.
func (r HistoryRow) FreePaidLabel() string {
	paid := r.rec.Indexed - r.rec.FreeAssets
	return fmt.Sprintf("%s free / %s paid", humanizeCount(r.rec.FreeAssets), humanizeCount(paid))
}

// PagesLabel is how many pages this crawl fetched.
func (r HistoryRow) PagesLabel() string { return humanizeCount(r.rec.Pages) }

// SlicesLabel is how many of the planned slices this crawl finished.
//
// Can read as less than 100% on a healthy crawl: the coverage target is
// reached before every slice runs, and the remainder are skipped on purpose
// rather than abandoned - see crawler.done in cmd/dataservice.
func (r HistoryRow) SlicesLabel() string {
	return fmt.Sprintf("%s/%s", humanizeCount(r.rec.SlicesDone), humanizeCount(r.rec.SlicesPlanned))
}

// RefusalsLabel is how many 429s itch.io returned during this crawl.
func (r HistoryRow) RefusalsLabel() string { return humanizeCount(r.rec.Refusals) }

// TagsLabel is the size of the tag universe this crawl planned against.
func (r HistoryRow) TagsLabel() string { return humanizeCount(r.rec.Tags) }

// GamePoints is the published games count at each update that has one, oldest
// first. An update with no games record (from before games were indexed), with
// the games phase off, or whose count is zero (a pending, failed or kept phase on
// the first launch, before any games were published) has no point, so the line
// starts at the first update that published games and is never drawn at zero
// before it. A phase that kept the previous games still counts, because those
// games were live.
func (h History) GamePoints() []HistoryPoint {
	var pts []HistoryPoint
	for i := len(h.rows) - 1; i >= 0; i-- {
		if !hasPublishedGames(h.rows[i]) {
			continue
		}
		pts = append(pts, HistoryPoint{When: h.rows[i].When, Indexed: h.rows[i].GamesIndexed})
	}
	return pts
}
