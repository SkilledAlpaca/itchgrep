package templates

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	"itchgrep/pkg/models"
)

// The Tag Trends page: the tags that grew the most between two weekly counts,
// the tags on the most listings, and the tags that are new. This file turns the
// stored counts into the few rows the page draws, so everything the page claims
// is decided here and tested, and the template only lays it out.
const (
	// TrendRows is how many rows a list keeps. The page holds nothing else of
	// the counts: not the other tags, not the other weeks.
	TrendRows = 10

	// TrendRisingMinListings is how many listings a tag needs now to be listed
	// as rising, and TrendNewMinListings how many it needs to count as new.
	// Below the first, a few listings are a large percent; the second is the
	// size at which a tag is more than one person's invention.
	TrendRisingMinListings = 100
	TrendNewMinListings    = 50

	// trendShiftPercent is how much the number of listings of a kind may change
	// between the two weeks before growth stops meaning anything: a bigger index
	// makes almost every tag grow.
	trendShiftPercent = 25

	// weeklyMinDays and weeklyMaxDays are the gaps the page may call "a week".
	weeklyMinDays = 5
	weeklyMaxDays = 9
)

// TrendSet is the tag counts of one kind of listing in one week.
type TrendSet struct {
	Listings int64
	Tags     map[string]int64
}

// TrendWeek is one stored week. Date is when its counts were taken.
type TrendWeek struct {
	Date   time.Time
	Assets TrendSet
	Games  TrendSet
}

// TrendsState is how much the page has to compare.
type TrendsState int

const (
	// TrendsNoCounts: nothing is stored yet. The page lists the most used tags
	// of the index being served.
	TrendsNoCounts TrendsState = iota
	// TrendsFirstWeek: one week is stored, so there is nothing to compare with.
	TrendsFirstWeek
	// TrendsCompared: two weeks or more; the newest is compared with the one before.
	TrendsCompared
)

// TrendRow is one tag in a list.
type TrendRow struct {
	Slug string
	Name string
	// Link is whether the tag has a page to link to.
	Link  bool
	Count int64
	// Prev is the count in the earlier week, when HasChange.
	Prev      int64
	HasChange bool
	// Percent is the change since the earlier week.
	Percent float64
	// Bar is the length of the row's bar, in percent of its scale.
	Bar float64
	// Rank is the row's place in its list, set for the page.
	Rank int
}

func (r TrendRow) ranked(n int) TrendRow {
	r.Rank = n
	return r
}

func (k TrendKind) hasChange() bool {
	for _, r := range k.Used {
		if r.HasChange {
			return true
		}
	}
	return false
}

// StartNote says when rising and new tags start, for the notice shown until
// there are two weekly counts. The date is the second count: a week after the
// stored one, or, when none is stored, a week after the next update (the
// first count). Without that date the sentence just leaves it out.
func (t Trends) StartNote() string {
	switch t.State {
	case TrendsFirstWeek:
		return "itchgrep saved its first tag counts on " + t.LatestText() + ". Rising and new tags start after the next weekly update, about " + t.NextText() + "."
	case TrendsNoCounts:
		if !t.NextUpdate.IsZero() {
			return "Rising and new tags start after two weekly updates, about " + t.NextUpdate.UTC().AddDate(0, 0, 7).Format(trendDate) + "."
		}
	}
	return "Rising and new tags start after two weekly updates."
}

// UsedNote is the one line under Most Used Tags.
func (t Trends) UsedNote() string {
	if t.Live() {
		return "Listings with each tag in the current index."
	}
	return "Listings with each tag at the " + t.LatestText() + " update."
}

// TrendsTitle and TrendsDescription are the page's title and meta description.
const (
	TrendsTitle       = "itch.io Tag Trends: Rising, Most Used, and New — itchgrep"
	TrendsDescription = "See which itch.io tags are growing fastest, which are used on the most listings, and which are new, for game assets and games. Counts update weekly."
)

// PercentText is the change as the page writes it, or a dash when the tag has
// no earlier count to compare with.
func (r TrendRow) PercentText() string {
	if !r.HasChange {
		return "—"
	}
	return percentText(r.Percent)
}

// BarWidth is the bar's width as an SVG length.
func (r TrendRow) BarWidth() string { return fmt.Sprintf("%.1f%%", r.Bar) }

// TrendKind is the lists of one kind of listing.
type TrendKind struct {
	Label string
	Noun  string

	Used   []TrendRow
	Rising []TrendRow
	New    []TrendRow

	UsedTicks   []string
	RisingTicks []string

	// Shifted is set when the number of listings changed by more than a quarter
	// between the two weeks. Rising and new tags are then left out.
	Shifted  bool
	Before   int64
	Now      int64
	ShiftPct int
}

// ShiftedText says why rising and new tags are hidden, with the real numbers.
func (k TrendKind) ShiftedText(since string) string {
	if k.Before == 0 {
		return fmt.Sprintf("The number of %s went from 0 to %s since %s.", k.Noun, humanizeCount(k.Now), since)
	}
	return fmt.Sprintf("The number of %s changed by %d%% since %s, from %s to %s.", k.Noun, k.ShiftPct, since, humanizeCount(k.Before), humanizeCount(k.Now))
}

// Trends is everything the page shows.
type Trends struct {
	State TrendsState
	// Unavailable is set when the stored counts could not be read.
	Unavailable bool

	// Latest and Previous are the dates of the two weeks compared; Latest alone
	// when there is one week; both zero when there are none.
	Latest   time.Time
	Previous time.Time
	// Days is the gap between them.
	Days int

	// NextUpdate is when the next update is due, when that is known. It only
	// dates the notice shown before any week is stored.
	NextUpdate time.Time

	Assets TrendKind
	Games  TrendKind
}

// Compared reports whether rising and new tags can be shown.
func (t Trends) Compared() bool { return t.State == TrendsCompared }

// Live reports whether the most used tags come from the index being served
// rather than from a stored week.
func (t Trends) Live() bool { return t.State == TrendsNoCounts }

// Weekly reports whether the two weeks are about a week apart, so the page may
// say "this week". Any other gap is named by its dates.
func (t Trends) Weekly() bool {
	return !t.Compared() || (t.Days >= weeklyMinDays && t.Days <= weeklyMaxDays)
}

const trendDate = "Jan 2, 2006"

func (t Trends) LatestText() string   { return t.Latest.UTC().Format(trendDate) }
func (t Trends) PreviousText() string { return t.Previous.UTC().Format(trendDate) }

// NextText is when the next update is due: a week after the newest counts.
func (t Trends) NextText() string { return t.Latest.UTC().AddDate(0, 0, 7).Format(trendDate) }

// LatestISO and PreviousISO are the dates for a time element.
func (t Trends) LatestISO() string   { return t.Latest.UTC().Format("2006-01-02") }
func (t Trends) PreviousISO() string { return t.Previous.UTC().Format("2006-01-02") }

// GapText is how far apart the two weeks are, when that is not a week.
func (t Trends) GapText() string {
	if t.Weekly() {
		return ""
	}
	if t.Days == 1 {
		return ", 1 day earlier"
	}
	return fmt.Sprintf(", %d days earlier", t.Days)
}

// Since is the period of the comparison in words: "over the past week" for a
// weekly gap, otherwise "since" and the earlier date.
func (t Trends) Since() string {
	if t.Weekly() {
		return "over the past week"
	}
	return "since " + t.PreviousText()
}

// ChangeCaption is the label under a change axis.
func (t Trends) ChangeCaption() string {
	if t.Weekly() {
		return "Change in listings since last week, in percent."
	}
	return "Change in listings since " + t.PreviousText() + ", in percent."
}

// BeforeHeading and ChangeHeading are the table headings that name the earlier
// week and the change since it.
func (t Trends) BeforeHeading() string {
	if t.Weekly() {
		return "Last week"
	}
	return t.PreviousText()
}

func (t Trends) ChangeHeading() string {
	if t.Weekly() {
		return "Change this week"
	}
	return "Change since " + t.PreviousText()
}

// NewSince is the period of the New Tags list.
func (t Trends) NewSince() string {
	if t.Weekly() {
		return "this week"
	}
	return "since " + t.PreviousText()
}

// NewTrends builds the page's lists from the stored weeks, oldest first, of
// which only the last two are read. live is the most used tags of the index
// being served, used only when no week is stored. hasPage says whether a tag
// has a page to link to; nil says all do.
func NewTrends(weeks []TrendWeek, live TrendWeek, hasPage func(string) bool) Trends {
	if hasPage == nil {
		hasPage = func(string) bool { return true }
	}
	t := Trends{}
	switch len(weeks) {
	case 0:
		t.State = TrendsNoCounts
		t.Assets = kindOf("Assets", "assets", live.Assets, TrendSet{}, false, hasPage)
		t.Games = kindOf("Games", "games", live.Games, TrendSet{}, false, hasPage)
		return t
	case 1:
		t.State = TrendsFirstWeek
		t.Latest = weeks[0].Date
		t.Assets = kindOf("Assets", "assets", weeks[0].Assets, TrendSet{}, false, hasPage)
		t.Games = kindOf("Games", "games", weeks[0].Games, TrendSet{}, false, hasPage)
		return t
	}
	newer, older := weeks[len(weeks)-1], weeks[len(weeks)-2]
	t.State = TrendsCompared
	t.Latest, t.Previous = newer.Date, older.Date
	t.Days = civilDays(older.Date, newer.Date)
	t.Assets = kindOf("Assets", "assets", newer.Assets, older.Assets, true, hasPage)
	t.Games = kindOf("Games", "games", newer.Games, older.Games, true, hasPage)
	return t
}

// civilDays is the number of calendar days from a to b, in UTC.
func civilDays(a, b time.Time) int {
	a, b = a.UTC(), b.UTC()
	da := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
	db := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
	return int(math.Round(db.Sub(da).Hours() / 24))
}

func kindOf(label, noun string, now, before TrendSet, compare bool, hasPage func(string) bool) TrendKind {
	k := TrendKind{Label: label, Noun: noun, Now: now.Listings, Before: before.Listings}
	if compare {
		change := now.Listings - before.Listings
		if change < 0 {
			change = -change
		}
		k.Shifted = change*100 > before.Listings*trendShiftPercent
		if before.Listings > 0 {
			k.ShiftPct = int(math.Round(float64(change) * 100 / float64(before.Listings)))
		}
	}
	showChange := compare && !k.Shifted

	type cand struct {
		slug      string
		now, prev int64
		hasPrev   bool
	}
	var all []cand
	for slug, n := range now.Tags {
		if models.IsExplicitTag(slug) || n <= 0 {
			continue
		}
		p, ok := before.Tags[slug]
		all = append(all, cand{slug, n, p, ok && p > 0})
	}
	row := func(c cand) TrendRow {
		r := TrendRow{Slug: c.slug, Name: TagName(c.slug), Link: hasPage(c.slug), Count: c.now}
		if showChange && c.hasPrev {
			r.HasChange, r.Prev = true, c.prev
			r.Percent = float64(c.now-c.prev) * 100 / float64(c.prev)
		}
		return r
	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].now != all[j].now {
			return all[i].now > all[j].now
		}
		return all[i].slug < all[j].slug
	})
	var maxUsed int64
	for i, c := range all {
		if i == TrendRows {
			break
		}
		k.Used = append(k.Used, row(c))
		maxUsed = max(maxUsed, c.now)
	}
	hi := niceTop(float64(maxUsed))
	for i := range k.Used {
		k.Used[i].Bar = barOf(float64(k.Used[i].Count), hi)
	}
	k.UsedTicks = ticksOf(hi, false)

	if !showChange {
		return k
	}

	var rising, fresh []cand
	for _, c := range all {
		switch {
		case c.now >= TrendNewMinListings && (!c.hasPrev || c.prev < TrendNewMinListings):
			fresh = append(fresh, c)
		case c.hasPrev && c.prev >= TrendNewMinListings && c.now >= TrendRisingMinListings && c.now > c.prev:
			rising = append(rising, c)
		}
	}
	sort.Slice(rising, func(i, j int) bool {
		a, b := rising[i], rising[j]
		if l, r := (a.now-a.prev)*b.prev, (b.now-b.prev)*a.prev; l != r {
			return l > r
		}
		if a.now != b.now {
			return a.now > b.now
		}
		return a.slug < b.slug
	})
	var maxPct float64
	for i, c := range rising {
		if i == TrendRows {
			break
		}
		r := row(c)
		k.Rising = append(k.Rising, r)
		maxPct = max(maxPct, r.Percent)
	}
	hi = niceTop(maxPct)
	for i := range k.Rising {
		k.Rising[i].Bar = barOf(k.Rising[i].Percent, hi)
	}
	k.RisingTicks = ticksOf(hi, true)

	sort.Slice(fresh, func(i, j int) bool {
		if fresh[i].now != fresh[j].now {
			return fresh[i].now > fresh[j].now
		}
		return fresh[i].slug < fresh[j].slug
	})
	for i, c := range fresh {
		if i == TrendRows {
			break
		}
		r := row(c)
		r.HasChange = false
		k.New = append(k.New, r)
	}
	return k
}

// niceTop is the end of a bar axis: the least of a short list of round numbers
// that is at least max. Every one has a round half, so the middle label of the
// axis is exact.
func niceTop(max float64) float64 {
	if !(max > 0) || math.IsInf(max, 0) {
		return 1
	}
	base := math.Pow(10, math.Floor(math.Log10(max)))
	for _, m := range []float64{1, 1.2, 1.4, 1.6, 2, 2.4, 3, 4, 5, 6, 8, 10} {
		if top := m * base; top >= max*(1-1e-12) {
			return math.Round(top*1e6) / 1e6
		}
	}
	return 10 * base
}

// barOf is a value as a share of its axis, with a floor so a small value still
// shows a mark.
func barOf(v, hi float64) float64 {
	if v <= 0 || hi <= 0 {
		return 0
	}
	return math.Min(100, math.Max(0.8, v/hi*100))
}

func ticksOf(hi float64, percent bool) []string {
	return []string{tickLabel(0, percent), tickLabel(hi/2, percent), tickLabel(hi, percent)}
}

// tickLabel writes an axis value in the few characters a tick has: 60K, 1.2M,
// 40%.
func tickLabel(v float64, percent bool) string {
	trim := func(x float64) string { return strconv.FormatFloat(math.Round(x*1000)/1000, 'f', -1, 64) }
	if percent {
		return trim(v) + "%"
	}
	switch {
	case v >= 1e6:
		return trim(v/1e6) + "M"
	case v >= 1e3:
		return trim(v/1e3) + "K"
	}
	return trim(v)
}

// percentText writes a change: a rounded whole percent with its sign, one
// decimal under one percent, and a real minus sign.
func percentText(p float64) string {
	switch {
	case p == 0 || math.IsNaN(p):
		return "0%"
	case math.Abs(p) < 1:
		return signed(p) + strconv.FormatFloat(math.Abs(p), 'f', 1, 64) + "%"
	}
	n := int64(math.Round(math.Abs(p)))
	return signed(p) + humanizeCount(n) + "%"
}

func signed(p float64) string {
	if p < 0 {
		return "−"
	}
	return "+"
}
