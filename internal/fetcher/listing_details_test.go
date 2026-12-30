package fetcher

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fixedNow(t *testing.T) {
	t.Helper()
	prev := listingNow
	listingNow = func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { listingNow = prev })
}

func unix(y int, m time.Month, d, h, min int) int64 {
	return time.Date(y, m, d, h, min, 0, 0, time.UTC).Unix()
}

func withRows(page string, rows ...string) string {
	return strings.Replace(page, "</tbody>", strings.Join(rows, "")+"</tbody>", 1)
}

func row(label, value string) string {
	return fmt.Sprintf("<tr><td>%s</td><td>%s</td></tr>", label, value)
}

func abbr(title, text string) string {
	return fmt.Sprintf(`<abbr title="%s">%s</abbr>`, title, text)
}

func detailRows() []string {
	return []string{
		row("Updated", abbr("10 December 2026 @ 09:10 UTC", "20 days ago")),
		row("Published", abbr("3 March 2024 @ 18:00 UTC", "2 years ago")),
		row("Release date", abbr("1 February 2024 @ 00:00 UTC", "2 years ago")),
		row("Platforms", link("/games/platform-windows", "Windows")+", "+link("/games/platform-osx", "macOS")+", "+link("/games/platform-linux", "Linux")+", "+link("/games/html5", "HTML5")),
		row("Made with", link("/games/made-with-pixijs", "PixiJS")),
		row("Asset license", link("/games/license-cc-by", "Creative Commons Attribution")),
		row("Code license", "MIT"),
		row("Average session", "A few minutes"),
		row("Languages", link("/games/lang-en", "English")+", "+link("/games/lang-de", "German")),
		row("Inputs", link("/games/input-mouse", "Mouse")+", "+link("/games/input-keyboard", "Keyboard")),
		row("Accessibility", link("/games/accessibility-one-button", "One button")),
		row("Mentions", link("/games/mention", "Not stored")),
		row("Jams", link("/jam/1", "Not stored")),
	}
}

func ratedOpts() pageOpts {
	o := gameOpts()
	o.ratings = 9165
	return o
}

func TestParseListingReadsThePageDetails(t *testing.T) {
	fixedNow(t)
	l, outcome := parse(t, withRows(listingPage(ratedOpts()), detailRows()...))
	require.Equal(t, ListingOK, outcome)

	assert.Equal(t, 45, l.Score)
	assert.Equal(t, 9165, l.Ratings)
	assert.Equal(t, "Released", l.Status)
	assert.Equal(t, "Windows,macOS,Linux,HTML5", l.Platforms)
	assert.Equal(t, "PixiJS", l.Engine)
	assert.Equal(t, "Creative Commons Attribution; MIT", l.License)
	assert.Equal(t, "A few minutes", l.Session)
	assert.Equal(t, "English,German", l.Languages)
	assert.Equal(t, "Mouse,Keyboard", l.Inputs)
	assert.Equal(t, "One button", l.Accessibility)
	assert.Equal(t, unix(2026, 12, 10, 9, 10), l.Updated)
	assert.Equal(t, unix(2024, 3, 3, 18, 0), l.Published)
	assert.Equal(t, unix(2024, 2, 1, 0, 0), l.Released)
}

func TestParseListingDetailsNeverChangeTheOtherFields(t *testing.T) {
	fixedNow(t)
	plain, o1 := parse(t, listingPage(ratedOpts()))
	rich, o2 := parse(t, withRows(listingPage(ratedOpts()), detailRows()...))
	require.Equal(t, ListingOK, o1)
	require.Equal(t, ListingOK, o2)
	rich.Score, rich.Status, rich.Platforms, rich.Engine, rich.License, rich.Session = plain.Score, plain.Status, plain.Platforms, plain.Engine, plain.License, plain.Session
	rich.Languages, rich.Inputs, rich.Accessibility = plain.Languages, plain.Inputs, plain.Accessibility
	rich.Published, rich.Updated, rich.Released = plain.Published, plain.Updated, plain.Released
	assert.Equal(t, plain, rich, "the details rows change nothing but the detail fields")
	assert.Equal(t, "Released", plain.Status)
	assert.Equal(t, 45, plain.Score)
}

func TestParseListingScore(t *testing.T) {
	cases := []struct {
		name  string
		value string // the JSON of ratingValue
		want  int
	}{
		{"a string", `"4.8"`, 48},
		{"a number", `4.8`, 48},
		{"a whole number", `5`, 50},
		{"the lowest", `"0.1"`, 1},
		{"zero is none", `"0"`, 0},
		{"above five", `"5.1"`, 0},
		{"negative", `"-1"`, 0},
		{"not a number", `"great"`, 0},
		{"NaN as a word", `"NaN"`, 0},
		{"infinity as a word", `"Inf"`, 0},
		{"a huge number", `1e308`, 0},
		{"an object", `{"x":1}`, 0},
		{"null", `null`, 0},
		{"a list", `[4.5]`, 0},
		{"spaces", `" 3.25 "`, 33},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			page := strings.Replace(listingPage(ratedOpts()), `"ratingValue":"4.5"`, `"ratingValue":`+c.value, 1)
			l, outcome := parse(t, page)
			require.Equal(t, ListingOK, outcome)
			assert.Equal(t, c.want, l.Score)
			assert.Equal(t, 9165, l.Ratings, "the rating count is read as before")
		})
	}
}

func TestParseListingScoreNeedsARatingCount(t *testing.T) {
	o := gameOpts()
	o.ratings = 5
	page := listingPage(o)
	noCount := strings.Replace(page, `,"ratingCount":5`, ``, 1)
	l, outcome := parse(t, noCount)
	require.Equal(t, ListingOK, outcome)
	assert.Zero(t, l.Ratings)
	assert.Zero(t, l.Score, "a score with no count is dropped")

	zeroCount := strings.Replace(page, `"ratingCount":5`, `"ratingCount":0`, 1)
	l, _ = parse(t, zeroCount)
	assert.Zero(t, l.Score)

	l, _ = parse(t, listingPage(gameOpts()))
	assert.Zero(t, l.Score, "a page without a rating has none")
}

func TestParseListingScoreFallsBackToThePanelsRatingRow(t *testing.T) {
	page := listingPage(ratedOpts())
	page = strings.Replace(page, `"ratingValue":"4.5",`, ``, 1)
	page = strings.Replace(page, `<span class="star_value">4.5</span>`, `Rated 4.8 out of 5 stars <span>(9,165 total ratings)</span>`, 1)
	l, outcome := parse(t, page)
	require.Equal(t, ListingOK, outcome)
	assert.Equal(t, 48, l.Score)
	assert.Equal(t, 9165, l.Ratings)

	bad := strings.Replace(page, "Rated 4.8 out of 5", "Rated 9.9 out of 5", 1)
	l, _ = parse(t, bad)
	assert.Zero(t, l.Score)
}

func TestParseListingDates(t *testing.T) {
	fixedNow(t)
	cases := []struct {
		name string
		cell string
		want int64
	}{
		{"the abbr title", abbr("10 December 2026 @ 09:10 UTC", "20 days ago"), unix(2026, 12, 10, 9, 10)},
		{"a day with a leading zero", abbr("05 January 2024 @ 23:59 UTC", "x"), unix(2024, 1, 5, 23, 59)},
		{"a date without a time", abbr("5 January 2024", "x"), unix(2024, 1, 5, 0, 0)},
		{"plain text", "5 January 2024", unix(2024, 1, 5, 0, 0)},
		{"the first day allowed", abbr("1 January 2010 @ 00:00 UTC", "x"), unix(2010, 1, 1, 0, 0)},
		{"before 2010", abbr("31 December 2009 @ 23:59 UTC", "x"), 0},
		{"year zero", abbr("1 January 0001 @ 00:00 UTC", "x"), 0},
		{"within a year ahead", abbr("1 June 2027 @ 00:00 UTC", "x"), unix(2027, 6, 1, 0, 0)},
		{"more than a year ahead", abbr("1 February 2028 @ 00:00 UTC", "x"), 0},
		{"far ahead", abbr("1 January 9999 @ 00:00 UTC", "x"), 0},
		{"not a day", abbr("31 February 2024 @ 00:00 UTC", "x"), 0},
		{"garbage", abbr("soon", "20 days ago"), 0},
		{"a relative text only", "20 days ago", 0},
		{"an empty title", abbr("", ""), 0},
		{"a huge title", abbr(strings.Repeat("9", 100000), "x"), 0},
		{"a bad title and a good text", abbr("nonsense", "5 January 2024"), unix(2024, 1, 5, 0, 0)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, outcome := parse(t, withRows(listingPage(gameOpts()), row("Updated", c.cell)))
			require.Equal(t, ListingOK, outcome)
			assert.Equal(t, c.want, l.Updated)
			assert.Equal(t, "Moss Garden", l.Title)
		})
	}
}

func TestParseListingDuplicateRowsTakeTheFirst(t *testing.T) {
	fixedNow(t)
	page := withRows(listingPage(gameOpts()),
		row("Platforms", "Windows"), row("Platforms", "Linux"),
		row("Updated", abbr("1 March 2024 @ 10:00 UTC", "x")), row("Updated", abbr("2 March 2025 @ 10:00 UTC", "x")),
		row("Status", "In development"))
	l, outcome := parse(t, page)
	require.Equal(t, ListingOK, outcome)
	assert.Equal(t, "Windows", l.Platforms)
	assert.Equal(t, unix(2024, 3, 1, 10, 0), l.Updated)
	assert.Equal(t, "Released", l.Status, "the panel's own Status row comes first")
}

func TestParseListingIgnoresDetailRowsInCreatorContent(t *testing.T) {
	fixedNow(t)
	o := gameOpts()
	o.userHTML = `<table><tr><td>Platforms</td><td>Fake</td></tr><tr><td>Updated</td><td><abbr title="1 March 2024 @ 10:00 UTC">x</abbr></td></tr></table>` +
		`<div class="game_info_panel_widget"><table><tr><td>Status</td><td>Hacked</td></tr><tr><td>Languages</td><td>Klingon</td></tr></table></div>`
	page := listingPage(o)
	page = withRows(page, `<tr><td colspan="2"><div class="user_content"><table><tr><td>Inputs</td><td>Nested</td></tr></table></div></td></tr>`, row("Made with", "Real"))
	l, outcome := parse(t, page)
	require.Equal(t, ListingOK, outcome)
	assert.Equal(t, "Released", l.Status)
	assert.Empty(t, l.Platforms)
	assert.Empty(t, l.Languages)
	assert.Empty(t, l.Inputs, "a row inside creator content that sits inside the panel is not read")
	assert.Zero(t, l.Updated)
	assert.Equal(t, "Real", l.Engine)
}

func TestParseListingCapsAndCleansTheDetails(t *testing.T) {
	fixedNow(t)
	var anchors, plain []string
	for i := 0; i < 1000; i++ {
		anchors = append(anchors, link(fmt.Sprintf("/games/platform-%d", i), fmt.Sprintf("Name%d", i)))
		plain = append(plain, fmt.Sprintf("Lang%d", i%700))
	}
	page := withRows(listingPage(gameOpts()),
		row("Platforms", strings.Join(anchors, ", ")),
		row("Languages", strings.Join(plain, ", ")),
		row("Made with", link("/a", strings.Repeat("É", 500))+link("/b", "Two, parts\x00\x07 here")+link("/c", "  ")+link("/d", "Two, parts here")),
		row("Average session", strings.Repeat("long ", 20000)),
		row("Asset license", "Line\x00 one\n\ttwo"),
		row("Code license", "Line one two"),
		row("Inputs", "a, a, A, , ,"))
	l, outcome := parse(t, page)
	require.Equal(t, ListingOK, outcome)

	parts := strings.Split(l.Platforms, ",")
	assert.Len(t, parts, 20)
	assert.Equal(t, "Name0", parts[0])
	assert.Equal(t, "Name19", parts[19])
	assert.Len(t, strings.Split(l.Languages, ","), 20)

	engines := strings.Split(l.Engine, ",")
	assert.Len(t, engines, 2, "an empty name is dropped, and so is a repeat once it is cleaned")
	assert.Equal(t, 60, len([]rune(engines[0])))
	assert.Equal(t, "Two parts here", engines[1])
	assert.NotContains(t, l.Engine, "\x00")

	assert.LessOrEqual(t, len([]rune(l.Session)), 60)
	assert.NotEmpty(t, l.Session)
	assert.Equal(t, "Line one two", l.License, "the same license text twice is stored once")
	assert.Equal(t, "a,A", l.Inputs)
}

func TestParseListingHugeValuesStayBounded(t *testing.T) {
	fixedNow(t)
	huge := strings.Repeat("x", 400<<10)
	page := withRows(listingPage(gameOpts()), row("Status", huge), row("Platforms", huge), row("Updated", huge))
	l, outcome := parse(t, page)
	require.Equal(t, ListingOK, outcome)
	assert.LessOrEqual(t, len(l.Status), 60)
	assert.LessOrEqual(t, len(l.Platforms), 60)
	assert.Zero(t, l.Updated)
}

func TestParseListingMissingOrOddDetailRowsDoNotChangeTheOutcome(t *testing.T) {
	fixedNow(t)
	odd := []string{
		row("", ""), row("Status", ""), row("Platforms", "<a></a>"), row("Updated", "<abbr></abbr>"),
		"<tr><td>Languages</td></tr>", "<tr><td>Inputs</td><td></td><td>Third</td></tr>",
		row("Rating", "no stars here"), row("RELEASE DATE", abbr("5 May 2025 @ 05:05 UTC", "x")),
	}
	l, outcome := parse(t, withRows(listingPage(ratedOpts()), odd...))
	require.Equal(t, ListingOK, outcome)
	assert.Equal(t, "Moss Garden", l.Title)
	assert.Equal(t, "Released", l.Status, "a later empty Status row does not replace the first")
	assert.Empty(t, l.Platforms)
	assert.Empty(t, l.Languages)
	assert.Equal(t, unix(2025, 5, 5, 5, 5), l.Released, "labels are compared in lower case")
	assert.Equal(t, 45, l.Score)

	for _, kind := range []string{"restricted", "noindex"} {
		o := gameOpts()
		switch kind {
		case "restricted":
			o.noPanel = true
		case "noindex":
			o.robots = "noindex"
		}
		_, outcome := parse(t, listingPage(o))
		assert.NotEqual(t, ListingOK, outcome, kind)
	}
}
