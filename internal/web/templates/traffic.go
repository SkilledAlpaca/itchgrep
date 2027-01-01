package templates

import (
	"fmt"
	"strings"
	"time"

	"itchgrep/internal/metrics"
	"itchgrep/pkg/models"
)

// Traffic is the public /stats page's view model for the search counter, in
// the style of Coverage and Freshness: a pure-Go read of a metrics.Snapshot
// resolved against a clock passed in, so a test can pin "now" instead of
// waiting on the wall clock. See internal/metrics for what is and is not
// counted - this type adds no numbers of its own, only the daily series.
type Traffic struct {
	snap metrics.Snapshot
	now  time.Time
}

// NewTraffic builds the view model for a snapshot as of now.
func NewTraffic(s metrics.Snapshot, now time.Time) Traffic {
	return Traffic{snap: s, now: now}
}

const secondsInDay = 24 * 60 * 60

// SearchDay is one UTC day of the search counter.
type SearchDay struct {
	Day   time.Time
	Count uint64
	// Limit is the tab a count by tab belongs to ("assets" or "games"), empty
	// for the total.
	Limit string
}

// Label is "Oct 31, 2026: 1,234 searches", the tooltip and the table's text.
func (d SearchDay) Label() string {
	noun := "searches"
	if d.Count == 1 {
		noun = "search"
	}
	if d.Limit != "" {
		noun += " limited to " + d.Limit
	}
	return fmt.Sprintf("%s: %s %s", d.Day.Format("Jan 2, 2006"), humanizeCount(d.Count), noun)
}

// SearchSeries is every day from the first one with a record up to today, at
// most models.DaysKept of them, oldest first. A day inside that span with no
// record is a day with no searches, and is listed with a zero.
type SearchSeries struct {
	Days    []SearchDay
	Total   uint64
	Peak    uint64
	PeakDay time.Time // zero when no day has a search

	// Limit is the tab this series counts, empty for the total. Since is the
	// first day of a series by tab: the day counting by tab began.
	Limit string
	Since time.Time
}

// Phrase names what the series counts: "searches" for the total, "searches
// limited to games" for a tab.
func (s SearchSeries) Phrase() string {
	if s.Limit == "" {
		return "searches"
	}
	return "searches limited to " + s.Limit
}

// countPhrase is Phrase agreeing with a count: "1 search limited to games".
func (s SearchSeries) countPhrase() string {
	p := s.Phrase()
	if s.Total == 1 {
		p = strings.Replace(p, "searches", "search", 1)
	}
	return humanizeCount(s.Total) + " " + p
}

// Empty reports that no day has a record at all, which is not the same as a
// span of days that all counted zero.
func (s SearchSeries) Empty() bool { return len(s.Days) == 0 }

// Summary is the visible gist of the series, for readers who skip the chart.
func (s SearchSeries) Summary() string {
	switch {
	case s.Empty():
		return "No " + s.Phrase() + " recorded yet."
	case s.Total == 0 && s.Limit != "":
		return "No " + s.Phrase() + " have been counted yet."
	case s.Total == 0:
		return "No searches were recorded on any of these days."
	}
	return fmt.Sprintf("%s %s. Busiest day: %s, with %s.",
		s.countPhrase(), s.Window(), s.PeakDay.Format("Jan 2"), humanizeCount(s.Peak))
}

// Window is the span the counts cover, named by what it really is: "since Oct
// 31, 2026" while fewer than models.DaysKept days are counted, and "in the last
// 90 days" once the window is full.
func (s SearchSeries) Window() string {
	switch {
	case s.Empty():
		return "so far"
	case len(s.Days) >= models.DaysKept:
		return "in the last " + itoa(models.DaysKept) + " days"
	}
	return "since " + s.Days[0].Day.Format("Jan 2, 2006")
}

// Notes are the sentences under the chart's summary: when counting by tab
// began, when that applies, then how the days are cut and what is counted.
func (s SearchSeries) Notes() string {
	notes := "Days are in UTC; today is still counting. Counts include bots."
	if n := s.CountingNote(); n != "" {
		return n + " " + notes
	}
	return notes
}

// Series lays the snapshot's daily ring out as one run of UTC days ending
// today. All arithmetic is on UTC epoch days, so it reads the same whatever
// zone the server or the viewer is in. A bucket dated after today (clock
// skew) or older than the window is ignored.
func (t Traffic) Series() SearchSeries {
	today := t.now.UTC().Unix() / secondsInDay
	oldest := today - models.DaysKept + 1

	counts := make(map[int64]uint64, models.DaysKept)
	first := today + 1
	for _, d := range t.snap.Days {
		if d.EpochDay < oldest || d.EpochDay > today {
			continue
		}
		counts[d.EpochDay] = d.Searches
		if d.EpochDay < first {
			first = d.EpochDay
		}
	}
	var s SearchSeries
	if len(counts) == 0 {
		return s
	}
	for day := first; day <= today; day++ {
		n := counts[day]
		when := time.Unix(day*secondsInDay, 0).UTC()
		s.Days = append(s.Days, SearchDay{Day: when, Count: n})
		s.Total += n
		// Ascending, with >=, so a tie goes to the most recent day.
		if n > 0 && n >= s.Peak {
			s.Peak = n
			s.PeakDay = when
		}
	}
	return s
}

// TabSeries lays out the searches limited to one tab ("assets" or "games"),
// from the day counting by tab began up to today. Most searches use the All tab
// and are only in the total, so these counts are small beside it. Empty when no
// start day is recorded, which a snapshot from before this version is.
func (t Traffic) TabSeries(kind string) SearchSeries {
	s := SearchSeries{Limit: kind}
	today := t.now.UTC().Unix() / secondsInDay
	since := t.snap.TabsSince
	if since <= 0 || since > today {
		return s
	}
	if oldest := today - models.DaysKept + 1; since < oldest {
		since = oldest
	}
	s.Since = time.Unix(t.snap.TabsSince*secondsInDay, 0).UTC()
	counts := make(map[int64]uint64, models.DaysKept)
	for _, d := range t.snap.Days {
		if d.EpochDay < since || d.EpochDay > today {
			continue
		}
		if kind == models.KindGames {
			counts[d.EpochDay] = d.GameSearches
		} else {
			counts[d.EpochDay] = d.AssetSearches
		}
	}
	for day := since; day <= today; day++ {
		n := counts[day]
		when := time.Unix(day*secondsInDay, 0).UTC()
		s.Days = append(s.Days, SearchDay{Day: when, Count: n, Limit: kind})
		s.Total += n
		if n > 0 && n >= s.Peak {
			s.Peak = n
			s.PeakDay = when
		}
	}
	return s
}

// SinceLabel is the day counting by tab began, in the interface's date form.
func (s SearchSeries) SinceLabel() string {
	if s.Since.IsZero() {
		return ""
	}
	return s.Since.Format("Jan 2, 2006")
}

// chartSeries is the series for one choice of the Stats filter: the total for
// "all", the searches limited to a tab for "assets" and "games".
func (t Traffic) chartSeries(key string) SearchSeries {
	switch key {
	case models.KindAssets, models.KindGames:
		return t.TabSeries(key)
	}
	return t.Series()
}

// Title names the searches chart. The tabs are named for what they count,
// because most searches use the All tab and appear only in the total.
func (s SearchSeries) Title() string {
	if s.Limit == "" {
		return "Searches per Day"
	}
	return "Searches Limited to " + strings.ToUpper(s.Limit[:1]) + s.Limit[1:]
}

// Column is the numbers table's heading for the count.
func (s SearchSeries) Column() string {
	if s.Limit == "" {
		return "Searches"
	}
	return "Searches limited to " + s.Limit
}

// EmptyText is the sentence in place of a chart with nothing to draw.
func (s SearchSeries) EmptyText() string {
	if s.Limit == "" {
		return "No searches are recorded yet, so there is nothing to chart."
	}
	text := "No " + s.Phrase() + " have been counted yet."
	if since := s.SinceLabel(); since != "" {
		text += " Counting by tab began on " + since + "."
	}
	return text + " Most searches use the All tab and appear only in the total."
}

// CountingNote says, under a chart by tab, when counting began and why the
// numbers are small beside the total. Nothing for the total, whose summary
// already names the first day.
func (s SearchSeries) CountingNote() string {
	if s.Limit == "" {
		return ""
	}
	return "Counting by tab began on " + s.SinceLabel() + ", so earlier days are not shown. Most searches use the All tab and appear only in the total."
}

// showChoice is one entry of the Stats filter.
type showChoice struct{ Key, Label string }

// chartShows lists the choices of the filter: only "all" while the index holds
// no games, in which case the filter is not drawn at all.
func chartShows(h History) []showChoice {
	if len(h.GamePoints()) == 0 {
		return []showChoice{{"all", "All"}}
	}
	return []showChoice{{"all", "All"}, {models.KindAssets, "Assets"}, {models.KindGames, "Games"}}
}
