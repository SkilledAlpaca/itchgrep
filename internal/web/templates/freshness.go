package templates

import (
	"strings"
	"time"
)

// staleAfter is when an index with no rebuild schedule stops being described
// neutrally and starts being flagged.
//
// Deliberately generous. A crawl is triggered by hand and takes hours, so a
// two-day-old index is normal operation, not a fault - and an indicator that is
// amber most of the time teaches people to ignore it, which costs the one
// occasion it matters. A week means the crawl has actually stopped happening.
const staleAfter = 7 * 24 * time.Hour

// staleGrace is how far past its due time a scheduled rebuild may run before
// the warning shows. The default schedule is exactly a week, so the index
// reaches staleAfter at the same moment its rebuild comes due; without slack
// for the scheduler's quarter-hourly check and the hours a crawl takes, the
// banner would cry "stopped" during every healthy weekly rebuild.
const staleGrace = 24 * time.Hour

// Freshness is how old the served index is, resolved at render time.
//
// It exists so the templates never call time.Now() themselves: the age has to
// be computed from a clock somebody can pin in a test, or the only way to check
// the wording of "3 days ago" is to wait three days.
type Freshness struct {
	// Updated is when the assets now being served were crawled. Zero when
	// nothing has loaded yet, which is not the same as "published at the epoch".
	Updated time.Time
	Age     time.Duration

	// Crawled and CrawlAge are the same for the crawl alone, when a catalog
	// publish has moved Updated past it (WithCatalogPublish). The schedule, the
	// stale warning and the cadence follow them: an import shows a newer date
	// but does not move the next update. Zero Crawled means Updated is the crawl.
	Crawled  time.Time
	CrawlAge time.Duration

	// Due is when the next rebuild is expected, and Until how far off that is.
	// Both are zero when scheduled rebuilds are switched off, which is a real
	// configuration and not a failure to know.
	Due   time.Time
	Until time.Duration
}

// NewFreshness measures an index published at updated against the clock now.
//
// interval is how often the crawl rebuilds; zero means it only rebuilds when
// triggered by hand, in which case no due date is claimed. The webserver is
// told the same interval the dataservice runs on rather than inferring one
// from the gap between publications, which would be a guess dressed up as a
// schedule the first time a crawl was triggered manually.
func NewFreshness(updated, now time.Time, interval time.Duration) Freshness {
	if updated.IsZero() {
		return Freshness{}
	}
	age := now.Sub(updated)
	// A published timestamp slightly in the future is a clock skew between
	// whoever wrote the file and whoever is serving it, not a prediction.
	// Clamping keeps it out of the wording rather than rendering "-1 hours".
	if age < 0 {
		age = 0
	}
	f := Freshness{Updated: updated, Age: age, Crawled: updated, CrawlAge: age}
	if interval > 0 {
		f.Due = updated.Add(interval)
		f.Until = f.Due.Sub(now)
	}
	return f
}

// WithCatalogPublish makes the date the site shows the later of the crawl and the
// last catalog publish at. The due date, the stale warning and the cadence stay
// on the crawl. A zero or earlier time, or an unknown freshness, changes nothing.
func (f Freshness) WithCatalogPublish(at, now time.Time) Freshness {
	if !f.Known() || at.IsZero() || !at.After(f.Updated) {
		return f
	}
	if at.After(now) {
		at = now
	}
	if !at.After(f.Updated) {
		return f
	}
	f.Updated, f.Age = at, now.Sub(at)
	return f
}

// crawled is the crawl's own date, which is Updated unless a catalog publish
// has moved it.
func (f Freshness) crawled() time.Time {
	if f.Crawled.IsZero() {
		return f.Updated
	}
	return f.Crawled
}

func (f Freshness) crawlAge() time.Duration {
	if f.Crawled.IsZero() {
		return f.Age
	}
	return f.CrawlAge
}

// DueKnown reports whether there is a scheduled rebuild to announce.
func (f Freshness) DueKnown() bool { return f.Known() && !f.Due.IsZero() }

// DueDateTime is the machine-readable form for the <time> element's attribute.
func (f Freshness) DueDateTime() string {
	if !f.DueKnown() {
		return ""
	}
	return f.Due.UTC().Format(time.RFC3339)
}

// ExactUTC is the moment the index was published, to the minute: "Dec 27, 2026,
// 7:49 PM UTC". Empty when there is none.
func (f Freshness) ExactUTC() string {
	if !f.Known() {
		return ""
	}
	return f.Updated.UTC().Format("Jan 2, 2006, 3:04 PM") + " UTC"
}

// Known reports whether there is a published dataset to describe. False while
// the server is still loading one, when saying anything about freshness would
// be inventing it.
func (f Freshness) Known() bool { return !f.Updated.IsZero() }

// Stale reports whether the index is old enough to be worth flagging.
//
// When a rebuild schedule is known, staleness is measured against it: an index
// is only suspect once its rebuild is overdue by more than a crawl explains,
// however old the schedule lets it get. Without one there is no due date to
// miss, and the absolute staleAfter cutoff stands in.
func (f Freshness) Stale() bool {
	if !f.Known() {
		return false
	}
	if f.DueKnown() {
		return f.Until <= -staleGrace
	}
	return f.crawlAge() >= staleAfter
}

// Label is the human reading of the age.
//
// Coarse on purpose. These pages are served with max-age=300, so a shared cache
// can hand out this string for five minutes after it was rendered; minute-level
// precision would be precision the response cannot honor. Hours and days
// survive that window intact.
func (f Freshness) Label() string {
	switch {
	case !f.Known():
		return "unknown"
	case f.Age < time.Hour:
		return "less than an hour ago"
	case f.Age < 2*time.Hour:
		return "an hour ago"
	case f.Age < 24*time.Hour:
		return numberWord(int(f.Age.Hours())) + " hours ago"
	case f.Age < 48*time.Hour:
		return "yesterday"
	default:
		return numberWord(int(f.Age.Hours()/24)) + " days ago"
	}
}

// Absolute is the exact publication time, shown on hover and to screen readers
// so the rounded label above is never the only thing on offer.
func (f Freshness) Absolute() string {
	if !f.Known() {
		return ""
	}
	return f.Updated.UTC().Format("2 January 2006, 15:04 UTC")
}

// DateTime is the machine-readable form for the <time> element's attribute.
func (f Freshness) DateTime() string {
	if !f.Known() {
		return ""
	}
	return f.Updated.UTC().Format(time.RFC3339)
}

// StaleAt is the moment the index becomes stale: the first instant Stale
// reports true. Written into the page (data-stale-at) so app.js can decide
// against the visitor's clock, because the server-rendered answer is only right
// at the moment it was rendered and a cached or revalidated copy is read later.
func (f Freshness) StaleAt() string {
	if !f.Known() {
		return ""
	}
	if f.DueKnown() {
		return f.Due.Add(staleGrace).UTC().Format(time.RFC3339)
	}
	return f.crawled().Add(staleAfter).UTC().Format(time.RFC3339)
}

// Date is the publication day in the one date form the interface uses ("Nov 12,
// 2026"), in UTC because the server cannot know the reader's zone.
func (f Freshness) Date() string {
	if !f.Known() {
		return ""
	}
	return f.Updated.UTC().Format("Jan 2, 2006")
}

// DueDate is the day the next rebuild is expected, in the same form.
func (f Freshness) DueDate() string {
	if !f.DueKnown() {
		return ""
	}
	return f.Due.UTC().Format("Jan 2, 2006")
}

// Cadence says how often the index is rebuilt, in plain words, from the gap
// between the last publish and the next due time, which is the configured
// interval. Empty when no schedule is known.
func (f Freshness) Cadence() string {
	if !f.DueKnown() {
		return ""
	}
	d := f.Due.Sub(f.crawled())
	switch {
	case d >= 6*24*time.Hour && d <= 8*24*time.Hour:
		return "about once a week"
	case d >= 22*time.Hour && d <= 26*time.Hour:
		return "about once a day"
	case d < 2*24*time.Hour:
		return "about every " + numberWord(int((d+30*time.Minute)/time.Hour)) + " hours"
	}
	return "about every " + numberWord(int((d+12*time.Hour)/(24*time.Hour))) + " days"
}

// RatesDate is the day of the exchange rates in the interface's date form ("Dec
// 24, 2026"). The snapshot stores an ISO date; text that is not one is shown as
// it is, since a date that reads oddly is still better than a conversion with no
// date at all, and an empty one gives an empty string.
func RatesDate(iso string) string {
	day, err := time.Parse("2006-01-02", iso)
	if err != nil {
		return strings.TrimSpace(iso)
	}
	return day.Format("Jan 2, 2006")
}
