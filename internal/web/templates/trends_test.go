package templates

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func day(m time.Month, d int) time.Time { return time.Date(2026, m, d, 3, 0, 0, 0, time.UTC) }

var tagMarkup = regexp.MustCompile(`<[^>]*>`)

var inlineMarkup = regexp.MustCompile(`</?time[^>]*>`)

func plain(body string) string {
	body = inlineMarkup.ReplaceAllString(body, "")
	return strings.Join(strings.Fields(html.UnescapeString(tagMarkup.ReplaceAllString(body, " "))), " ")
}

func anyPage(string) bool { return true }

func week(at time.Time, assets, games TrendSet) TrendWeek {
	return TrendWeek{Date: at, Assets: assets, Games: games}
}

func set(listings int64, tags map[string]int64) TrendSet {
	return TrendSet{Listings: listings, Tags: tags}
}

func slugs(rows []TrendRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Slug)
	}
	return out
}

func TestTrendsWithNoWeeksShowTheLiveTagsAndSayWhenTrendsStart(t *testing.T) {
	live := week(time.Time{}, set(0, map[string]int64{"2d": 50, "3d": 20}), set(0, map[string]int64{"puzzle": 9}))
	tr := NewTrends(nil, live, anyPage)

	assert.Equal(t, TrendsNoCounts, tr.State)
	assert.Equal(t, []string{"2d", "3d"}, slugs(tr.Assets.Used))
	assert.Equal(t, []string{"puzzle"}, slugs(tr.Games.Used))
	assert.Empty(t, tr.Assets.Rising)
	assert.Empty(t, tr.Assets.New)
	assert.False(t, tr.Compared())
	assert.True(t, tr.Live())
}

func TestTrendsWithOneWeekShowTheMostUsedAndTheNextUpdate(t *testing.T) {
	w := week(day(time.December, 28), set(100, map[string]int64{"2d": 80, "3d": 80, "a": 5}), set(10, map[string]int64{"puzzle": 7}))
	tr := NewTrends([]TrendWeek{w}, TrendWeek{}, anyPage)

	assert.Equal(t, TrendsFirstWeek, tr.State)
	assert.Equal(t, "Dec 28, 2026", tr.LatestText())
	assert.Equal(t, "Jan 4, 2027", tr.NextText())
	assert.Equal(t, []string{"2d", "3d", "a"}, slugs(tr.Assets.Used), "ties break by name")
	assert.False(t, tr.Live())
	for _, r := range tr.Assets.Used {
		assert.False(t, r.HasChange, "one week has nothing to compare with")
	}
}

func TestTrendsCompareTheNewestWeekWithTheOneBeforeIt(t *testing.T) {
	older := week(day(time.December, 21), set(1000, map[string]int64{"grow": 100, "steady": 400, "shrink": 300, "gone": 60}), set(0, nil))
	newer := week(day(time.December, 28), set(1100, map[string]int64{"grow": 150, "steady": 400, "shrink": 270, "fresh": 55}), set(0, nil))
	tr := NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)

	require.Equal(t, TrendsCompared, tr.State)
	assert.True(t, tr.Compared())
	assert.Equal(t, 7, tr.Days)
	assert.True(t, tr.Weekly())
	assert.Equal(t, "Dec 21, 2026", tr.PreviousText())
	assert.Equal(t, []string{"grow"}, slugs(tr.Assets.Rising), "steady and shrinking tags are not rising; fresh is new")
	assert.Equal(t, 50.0, tr.Assets.Rising[0].Percent)
	assert.Equal(t, "+50%", tr.Assets.Rising[0].PercentText())

	assert.Equal(t, []string{"fresh"}, slugs(tr.Assets.New))
	assert.Equal(t, int64(55), tr.Assets.New[0].Count)

	used := map[string]TrendRow{}
	for _, r := range tr.Assets.Used {
		used[r.Slug] = r
	}
	assert.Equal(t, "−10%", used["shrink"].PercentText(), "a tag that shrank says so, with a real minus sign")
	assert.Equal(t, "0%", used["steady"].PercentText())
	assert.False(t, used["fresh"].HasChange, "no earlier count to compare with")
	assert.Equal(t, "—", used["fresh"].PercentText())
}

func TestRisingNeedsAtLeast100ListingsAndNewAtLeast50(t *testing.T) {
	older := week(day(time.December, 21), set(10000, map[string]int64{"small": 40, "mid": 60, "big": 100, "huge": 1000}), set(0, nil))
	newer := week(day(time.December, 28), set(10000, map[string]int64{"small": 90, "mid": 99, "big": 101, "huge": 1001}), set(0, nil))
	tr := NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)

	assert.Equal(t, []string{"big", "huge"}, slugs(tr.Assets.Rising), "mid has 99 now, small was new")
	assert.Equal(t, []string{"small"}, slugs(tr.Assets.New), "small went from 40 to 90, past 50")
	assert.NotContains(t, slugs(tr.Assets.New), "mid", "mid had 60 already")
}

func TestARisingTagThatWasNewIsListedAsNewNotRising(t *testing.T) {
	older := week(day(time.December, 21), set(10000, map[string]int64{"x": 10}), set(0, nil))
	newer := week(day(time.December, 28), set(10000, map[string]int64{"x": 400}), set(0, nil))
	tr := NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)

	assert.Empty(t, tr.Assets.Rising, "+3900% off a base of 10 is not growth, it is a new tag")
	assert.Equal(t, []string{"x"}, slugs(tr.Assets.New))
}

func TestRisingTiesBreakByCountThenName(t *testing.T) {
	older := week(day(time.December, 21), set(10000, map[string]int64{"a": 100, "b": 200, "c": 200, "d": 400}), set(0, nil))
	newer := week(day(time.December, 28), set(10000, map[string]int64{"a": 150, "b": 300, "c": 300, "d": 600}), set(0, nil))
	tr := NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)

	assert.Equal(t, []string{"d", "b", "c", "a"}, slugs(tr.Assets.Rising), "all +50%: more listings first, then the name")
}

func TestAtMostTenRowsAreKeptPerList(t *testing.T) {
	older := map[string]int64{}
	newer := map[string]int64{}
	for i := 0; i < 40; i++ {
		s := fmt.Sprintf("tag%02d", i)
		older[s] = 200
		newer[s] = int64(200 + i + 1)
	}
	tr := NewTrends([]TrendWeek{week(day(time.December, 21), set(10000, older), set(0, nil)), week(day(time.December, 28), set(10000, newer), set(0, nil))}, TrendWeek{}, anyPage)

	assert.Len(t, tr.Assets.Used, TrendRows)
	assert.Len(t, tr.Assets.Rising, TrendRows)
	assert.Equal(t, "tag39", tr.Assets.Rising[0].Slug)
	assert.Equal(t, "tag39", tr.Assets.Used[0].Slug)
}

func TestExplicitTagsAreNeverListed(t *testing.T) {
	older := week(day(time.December, 21), set(10000, map[string]int64{"nsfw": 100, "ok": 100}), set(0, nil))
	newer := week(day(time.December, 28), set(10000, map[string]int64{"nsfw": 900, "hentai": 500, "ok": 150, "adult": 60}), set(0, nil))
	tr := NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)

	for _, list := range [][]TrendRow{tr.Assets.Used, tr.Assets.Rising, tr.Assets.New} {
		for _, r := range list {
			assert.NotContains(t, []string{"nsfw", "hentai", "adult"}, r.Slug)
		}
	}
	assert.Equal(t, []string{"ok"}, slugs(tr.Assets.Used))
}

func TestATagWithoutAPageIsNamedButNotLinked(t *testing.T) {
	older := week(day(time.December, 21), set(10000, map[string]int64{"here": 100, "gone": 100}), set(0, nil))
	newer := week(day(time.December, 28), set(10000, map[string]int64{"here": 150, "gone": 200}), set(0, nil))
	tr := NewTrends([]TrendWeek{older, newer}, TrendWeek{}, func(s string) bool { return s == "here" })

	for _, r := range tr.Assets.Rising {
		assert.Equal(t, r.Slug == "here", r.Link, r.Slug)
	}
	body := render(t, TrendsPage(tr))
	assert.Contains(t, body, `href="/tag/here"`)
	assert.NotContains(t, body, `href="/tag/gone"`)
	assert.Contains(t, body, "Gone")
}

func TestAGapOfSeveralWeeksSaysTheRealDates(t *testing.T) {
	older := week(day(time.December, 7), set(10000, map[string]int64{"a": 100}), set(0, nil))
	newer := week(day(time.December, 28), set(10000, map[string]int64{"a": 120}), set(0, nil))
	tr := NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)

	assert.Equal(t, 21, tr.Days)
	assert.False(t, tr.Weekly())
	body := plain(render(t, TrendsPage(tr)))
	assert.Contains(t, body, "compared with Dec 7, 2026, 21 days earlier")
	assert.Contains(t, body, "since Dec 7, 2026")
	assert.NotContains(t, body, "past week")
	assert.NotContains(t, body, "since last week")
	assert.NotContains(t, body, "this week")
	assert.Contains(t, body, "Change since Dec 7, 2026")
}

func TestAWeeklyGapSaysWeek(t *testing.T) {
	older := week(day(time.December, 21), set(10000, map[string]int64{"a": 100}), set(0, nil))
	newer := week(day(time.December, 28), set(10000, map[string]int64{"a": 120}), set(0, nil))
	body := plain(render(t, TrendsPage(NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage))))

	assert.Contains(t, body, "Counts from the update on Dec 28, 2026, compared with Dec 21, 2026. Updated weekly.")
	assert.Contains(t, body, "over the past week")
	assert.Contains(t, body, "Change in listings since last week, in percent.")
	assert.NotContains(t, body, "days earlier")
}

func TestABigChangeInTheTotalHidesRisingAndNewForThatKind(t *testing.T) {
	older := week(day(time.December, 21), set(1000, map[string]int64{"a": 200}), set(1000, map[string]int64{"g": 200}))
	newer := week(day(time.December, 28), set(1300, map[string]int64{"a": 400}), set(1100, map[string]int64{"g": 260}))
	tr := NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)

	assert.True(t, tr.Assets.Shifted, "30% more listings")
	assert.Empty(t, tr.Assets.Rising)
	assert.Empty(t, tr.Assets.New)
	assert.False(t, tr.Games.Shifted, "10% more is normal")
	assert.Equal(t, []string{"g"}, slugs(tr.Games.Rising))

	body := plain(render(t, TrendsPage(tr)))
	assert.Contains(t, body, "The number of assets changed by 30% since Dec 21, 2026, from 1,000 to 1,300.")
	assert.Contains(t, body, "rising tags are hidden for assets")
	assert.Contains(t, body, "new tags are hidden for assets")
	assert.NotContains(t, body, "games changed by")
	for _, r := range tr.Assets.Used {
		assert.False(t, r.HasChange, "the change column would mislead as well")
	}
}

func TestExactlyTwentyFivePercentIsStillComparable(t *testing.T) {
	older := week(day(time.December, 21), set(1000, map[string]int64{"a": 200}), set(0, nil))
	newer := week(day(time.December, 28), set(1250, map[string]int64{"a": 400}), set(0, nil))
	assert.False(t, NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage).Assets.Shifted)

	newer = week(day(time.December, 28), set(750, map[string]int64{"a": 400}), set(0, nil))
	assert.False(t, NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage).Assets.Shifted, "a drop of 25% too")
	newer = week(day(time.December, 28), set(749, map[string]int64{"a": 400}), set(0, nil))
	assert.True(t, NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage).Assets.Shifted)
}

func TestAKindThatHadNoListingsBeforeIsShiftedNotADivision(t *testing.T) {
	older := week(day(time.December, 21), set(0, nil), set(0, nil))
	newer := week(day(time.December, 28), set(500, map[string]int64{"a": 300}), set(0, nil))
	tr := NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)

	assert.True(t, tr.Assets.Shifted)
	assert.False(t, tr.Games.Shifted, "nothing before and nothing now")
	assert.Empty(t, tr.Games.Used)
	body := render(t, TrendsPage(tr))
	assert.Contains(t, body, "from 0 to 500")
}

func TestBarsStartAtZeroAndShareOneScale(t *testing.T) {
	older := week(day(time.December, 21), set(10000, map[string]int64{"a": 100, "b": 100}), set(0, nil))
	newer := week(day(time.December, 28), set(10000, map[string]int64{"a": 134, "b": 120}), set(0, nil))
	tr := NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)

	require.Len(t, tr.Assets.Rising, 2)
	assert.InDelta(t, 85.0, tr.Assets.Rising[0].Bar, 0.01, "34% on a 0 to 40 axis")
	assert.InDelta(t, 50.0, tr.Assets.Rising[1].Bar, 0.01)
	assert.Equal(t, []string{"0%", "20%", "40%"}, tr.Assets.RisingTicks)
	assert.Equal(t, []string{"0", "70", "140"}, tr.Assets.UsedTicks)
}

func TestTickScaleKeepsTheMiddleLabelExact(t *testing.T) {
	for _, tc := range []struct {
		max  float64
		hi   float64
		half string
	}{
		{34, 40, "20"}, {9, 10, "5"}, {120344, 140000, "70K"}, {205691, 240000, "120K"},
		{0, 1, "0.5"}, {1, 1, "0.5"}, {3, 3, "1.5"}, {2400, 2400, "1.2K"},
	} {
		hi := niceTop(tc.max)
		assert.Equal(t, tc.hi, hi, "max %v", tc.max)
		assert.GreaterOrEqual(t, hi, tc.max)
		assert.Equal(t, tc.half, tickLabel(hi/2, false), "max %v", tc.max)
	}
}

func TestTrendsPageHasOnePageTitleAndTableViews(t *testing.T) {
	older := week(day(time.December, 21), set(10000, map[string]int64{"a": 100}), set(10000, map[string]int64{"g": 100}))
	newer := week(day(time.December, 28), set(10000, map[string]int64{"a": 140}), set(10000, map[string]int64{"g": 120}))
	body := render(t, TrendsPage(NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)))

	assert.Equal(t, 1, strings.Count(body, "<h1"))
	assert.Contains(t, body, `<h1 class="page-title">Tag Trends</h1>`)
	assert.Equal(t, 4, strings.Count(body, `<details class="chart-numbers">`), "each chart has a table view: rising and used, for both kinds")
	assert.Contains(t, body, `<caption class="visually-hidden">`)
	assert.Contains(t, body, `scope="col"`)
	assert.NotRegexp(t, `\sstyle=`, body, "the CSP forbids inline style")
	assert.NotRegexp(t, `\son[a-z]+=`, body)
	assert.NotContains(t, body, "<script")
	assert.Contains(t, body, `class="trend-bar"`)
	assert.Contains(t, body, `width="100.0%"`, "the longest bar of a list fills its scale")
}

func TestTrendsPageEarlyStateIsStillUseful(t *testing.T) {
	w := week(day(time.December, 28), set(100, map[string]int64{"2d": 80}), set(10, map[string]int64{"puzzle": 7}))
	raw := render(t, TrendsPage(NewTrends([]TrendWeek{w}, TrendWeek{}, anyPage)))
	body := plain(raw)

	assert.Contains(t, body, "Trends need two weekly counts")
	assert.Contains(t, raw, `href="/tag/2d"`)
	assert.Contains(t, body, "itchgrep saved its first tag counts on Dec 28, 2026. Rising and new tags start after the next weekly update, about Jan 4, 2027.")
	assert.NotContains(t, body, "Not enough data yet")
	assert.Contains(t, body, "Listings with each tag at the Dec 28, 2026 update.")
}

func TestTrendsBeforeTwoWeeksShowOnlyTheNoticeAndTheMostUsedTags(t *testing.T) {
	live := week(time.Time{}, set(0, map[string]int64{"2d": 50}), set(0, map[string]int64{"puzzle": 9}))
	one := week(day(time.December, 28), set(100, map[string]int64{"2d": 80}), set(10, map[string]int64{"puzzle": 7}))
	unavailable := NewTrends(nil, live, anyPage)
	unavailable.Unavailable = true
	for name, tr := range map[string]Trends{
		"none":        NewTrends(nil, live, anyPage),
		"one week":    NewTrends([]TrendWeek{one}, TrendWeek{}, anyPage),
		"unavailable": unavailable,
	} {
		body := render(t, TrendsPage(tr))
		assert.Contains(t, body, `aria-labelledby="t-used"`, name)
		assert.Contains(t, body, `class="trend-banner"`, name)
		assert.NotContains(t, body, `id="t-rising"`, name)
		assert.NotContains(t, body, `id="t-new"`, name)
		assert.NotContains(t, body, "Rising Tags", name)
		assert.NotContains(t, body, "New Tags", name)
		assert.NotContains(t, body, "Not enough data yet", name)
		assert.Equal(t, 1, strings.Count(body, "Listings with each tag in the current index.")+strings.Count(body, "Listings with each tag at the"), name, "one line, not one per column")
		assert.NotContains(t, body, "Bars start at zero", name)
		assert.NotContains(t, body, `class="trend-axis"`, name)
	}
}

func TestTrendsAfterTwoWeeksShowAllThreeSections(t *testing.T) {
	older := week(day(time.December, 21), set(1000, map[string]int64{"grow": 100, "fresh": 10}), set(0, nil))
	newer := week(day(time.December, 28), set(1100, map[string]int64{"grow": 150, "fresh": 55}), set(0, nil))
	body := render(t, TrendsPage(NewTrends([]TrendWeek{older, newer}, TrendWeek{}, anyPage)))
	for _, id := range []string{"t-rising", "t-used", "t-new"} {
		assert.Contains(t, body, `id="`+id+`"`)
	}
	assert.Less(t, strings.Index(body, `id="t-rising"`), strings.Index(body, `id="t-used"`))
	assert.Less(t, strings.Index(body, `id="t-used"`), strings.Index(body, `id="t-new"`))
	assert.Contains(t, body, `class="trend-axis"`, "the change axis keeps its caption")
}

func TestTrendsNoticeSaysWhenTrendsStart(t *testing.T) {
	live := week(time.Time{}, set(0, map[string]int64{"2d": 50}), set(0, nil))
	none := NewTrends(nil, live, anyPage)
	assert.Equal(t, "Rising and new tags start after two weekly updates.", none.StartNote(), "no date without a next update")
	none.NextUpdate = time.Date(2027, 1, 5, 6, 0, 0, 0, time.UTC)
	assert.Equal(t, "Rising and new tags start after two weekly updates, about Jan 12, 2027.", none.StartNote())
	assert.Contains(t, plain(render(t, TrendsPage(none))), "Rising and new tags start after two weekly updates, about Jan 12, 2027.")
}

func TestMostUsedTagsKeepsWhatScreenReadersNeed(t *testing.T) {
	live := week(time.Time{}, set(0, map[string]int64{"2d": 50}), set(0, map[string]int64{"puzzle": 9}))
	body := render(t, TrendsPage(NewTrends(nil, live, anyPage)))
	assert.Equal(t, 2, strings.Count(body, `<caption class="visually-hidden">Most used`), "each table keeps its caption")
	assert.Regexp(t, `<span class="visually-hidden">\s*listings</span>`, body, "each count says what it counts")
	assert.Contains(t, body, `class="trend-ticks" aria-hidden="true"`, "the axis labels are decoration over the numbers")
	assert.Equal(t, 2, strings.Count(body, "<h3>"), "each column is named")
}

func TestTrendsPageWithNothingStoredUsesTheCurrentIndex(t *testing.T) {
	live := week(time.Time{}, set(0, map[string]int64{"2d": 50}), set(0, nil))
	body := render(t, TrendsPage(NewTrends(nil, live, anyPage)))

	assert.Contains(t, body, "Trends have not started yet")
	assert.Contains(t, body, "Listings with each tag in the current index.")
	assert.Contains(t, body, `href="/tag/2d"`)
	assert.Contains(t, body, "No tag counts yet.", "games had none")
}

func TestTrendsWithoutTwoWeeksNeverPrintsADate(t *testing.T) {
	live := week(time.Time{}, set(0, map[string]int64{"2d": 50}), set(0, nil))
	body := plain(render(t, TrendsPage(NewTrends(nil, live, anyPage))))
	assert.NotContains(t, body, "0001")
	assert.NotContains(t, body, "grew the most in percent", "rising tags wait for two weeks")
	assert.NotContains(t, body, "Tags that are new")
}

func TestNoStateOfTheTrendsPageEverPrintsAZeroDate(t *testing.T) {
	live := week(time.Time{}, set(900, map[string]int64{"2d": 500, "pixel-art": 300}), set(900, map[string]int64{"cozy": 400}))
	one := week(day(time.December, 28), set(1000, map[string]int64{"a": 200}), set(1000, map[string]int64{"g": 200}))
	old := week(day(time.December, 21), set(1000, map[string]int64{"a": 200}), set(1000, map[string]int64{"g": 200}))
	moved := week(day(time.December, 28), set(1500, map[string]int64{"a": 400}), set(1000, map[string]int64{"g": 260}))
	gap := week(day(time.December, 28), set(1000, map[string]int64{"a": 400}), set(1000, map[string]int64{"g": 260}))
	older := week(day(time.November, 23), set(1000, map[string]int64{"a": 200}), set(1000, map[string]int64{"g": 200}))

	unavailable := NewTrends(nil, live, anyPage)
	unavailable.Unavailable = true
	states := map[string]Trends{
		"none":        NewTrends(nil, live, anyPage),
		"one week":    NewTrends([]TrendWeek{one}, TrendWeek{}, anyPage),
		"unavailable": unavailable,
		"compared":    NewTrends([]TrendWeek{old, gap}, TrendWeek{}, anyPage),
		"moved":       NewTrends([]TrendWeek{old, moved}, TrendWeek{}, anyPage),
		"gap":         NewTrends([]TrendWeek{older, gap}, TrendWeek{}, anyPage),
	}
	for name, tr := range states {
		body := render(t, TrendsPage(tr))
		assert.NotContains(t, body, "0001", name)
		assert.NotContains(t, body, "Jan 1, 1", name)
	}
}

func TestBarsStartSquareAtTheZeroLine(t *testing.T) {
	live := week(time.Time{}, set(900, map[string]int64{"2d": 500}), set(900, nil))
	body := render(t, TrendsPage(NewTrends(nil, live, anyPage)))
	assert.Contains(t, body, `class="trend-zero"`)
	assert.Contains(t, body, `<rect class="trend-bar" x="0" y="0" width="50%" height="6">`, "a square patch over the rounded start")
}

func TestTrendsPageWhenTheFilesCannotBeRead(t *testing.T) {
	live := week(time.Time{}, set(0, map[string]int64{"2d": 50}), set(0, nil))
	tr := NewTrends(nil, live, anyPage)
	tr.Unavailable = true
	body := render(t, TrendsPage(tr))

	assert.Contains(t, body, "Tag counts can’t be read right now")
	assert.Contains(t, body, `href="/tag/2d"`)
}

func TestPercentTextRounds(t *testing.T) {
	for _, tc := range []struct {
		p    float64
		want string
	}{
		{34.4, "+34%"}, {34.5, "+35%"}, {0, "0%"}, {0.4, "+0.4%"}, {-0.4, "−0.4%"}, {-3, "−3%"}, {1000, "+1,000%"},
	} {
		assert.Equal(t, tc.want, percentText(tc.p), "%v", tc.p)
	}
}
