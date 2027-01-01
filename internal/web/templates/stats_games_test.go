package templates

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/metrics"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rec(day, assets int, games int64, status string) models.CrawlRecord {
	return models.CrawlRecord{When: time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC), Indexed: int64(assets), Catalog: 400000, GamesIndexed: games, GamesStatus: status}
}

func statsHTML(t *testing.T, recs []models.CrawlRecord, snap metrics.Snapshot) string {
	t.Helper()
	return render(t, StatsPage(NewTraffic(snap, gridNow), NewHistory(recs), Coverage{}, Freshness{}))
}

func TestStatsFilterIsRadiosWithoutScriptingAndOnlyWithGames(t *testing.T) {
	none := statsHTML(t, []models.CrawlRecord{rec(1, 1000, 0, ""), rec(8, 1100, 0, "")}, metrics.Snapshot{})
	assert.NotContains(t, none, "chart-show", "no games, no filter")
	assert.Equal(t, 2, strings.Count(none, "chart-variant v-all"), "one version of each chart")
	assert.NotContains(t, none, "v-games")

	off := statsHTML(t, []models.CrawlRecord{rec(1, 1000, 0, ""), rec(8, 1100, 5, models.GamesStatusOff)}, metrics.Snapshot{})
	assert.NotContains(t, off, "chart-show", "an update with games off has no games to show")

	with := statsHTML(t, []models.CrawlRecord{rec(1, 1000, 0, ""), rec(8, 1100, 900, models.GamesStatusFresh)}, metrics.Snapshot{})
	assert.Contains(t, with, `<legend>Show</legend>`)
	for _, v := range []string{"all", "assets", "games"} {
		assert.Contains(t, with, `<input type="radio" name="chart-show" id="show-`+v+`" value="`+v+`"`)
		assert.Equal(t, 2, strings.Count(with, "chart-variant v-"+v), "both charts have a version for "+v)
	}
	assert.Equal(t, 1, strings.Count(with, " checked>")+strings.Count(with, " checked/>"), "All is the one checked")
	assert.NotRegexp(t, `\sstyle=`, with)
	assert.NotContains(t, with, "<script")
	assert.NotRegexp(t, `\son[a-z]+=`, with)

	ids := regexp.MustCompile(` id="([^"]+)"`).FindAllStringSubmatch(with, -1)
	seen := map[string]bool{}
	for _, m := range ids {
		assert.False(t, seen[m[1]], "duplicate id "+m[1])
		seen[m[1]] = true
	}
}

func TestListingsChartGamesStartAtTheirFirstPointAndNeverAtZero(t *testing.T) {
	recs := []models.CrawlRecord{rec(1, 1000, 0, ""), rec(8, 1100, 0, ""), rec(15, 1200, 900, models.GamesStatusFresh), rec(22, 1300, 900, models.GamesStatusKept), rec(29, 1400, 950, models.GamesStatusOff)}
	h := NewHistory(recs)
	pts := h.GamePoints()
	require.Len(t, pts, 2, "no record before games, none for a phase that was off; kept still counts")
	assert.EqualValues(t, 900, pts[0].Indexed)

	c := NewLinesChart("all", h.Points(), pts)
	require.Len(t, c.Panels, 2)
	assets, games := c.Panels[0], c.Panels[1]
	assert.Len(t, assets.Dots, 5)
	assert.Len(t, games.Dots, 2, "two games points, not five")
	assert.Greater(t, games.Dots[0].X, 0.0, "the games line starts where games did, not at the left edge")
	assert.Equal(t, []string{"Assets", "Games"}, c.Headers)
	assert.Contains(t, assets.Dots[2].Tip, "Dec 15, 2026: 1,200 assets, 900 games")
	assert.NotContains(t, assets.Dots[0].Tip, "games")
	assert.Equal(t, assets.Dots[2].Tip, games.Dots[0].Tip, "the games point tells the same update")
	assert.Equal(t, 2, games.Dots[0].Link, "and names the update it belongs to")
	assert.Equal(t, "900", games.LastLabel)
	assert.Equal(t, "1,400", assets.LastLabel)
	assert.Equal(t, "–", func() string {
		if c.Rows[4].Missing2 {
			return "–"
		}
		return ""
	}(), "the oldest date has no games count")
	assert.Equal(t, "900", c.Rows[2].Value2)
}

func TestListingsChartOneGamesPointIsAMarkerWithASentence(t *testing.T) {
	recs := []models.CrawlRecord{rec(1, 1000, 0, ""), rec(27, 1300, 900, models.GamesStatusFresh)}
	h := NewHistory(recs)
	all := NewLinesChart("all", h.Points(), h.GamePoints())
	assert.Contains(t, all.Summary.String(), "Games were first indexed on Dec 27, 2026.")
	require.Len(t, all.Panels, 2)
	require.Len(t, all.Panels[1].Dots, 1)
	assert.Empty(t, all.Panels[1].Segs, "one point draws no line")
	assert.Equal(t, 100.0, all.Panels[1].Dots[0].X, "it sits at its update's place on the shared time axis")

	only := NewLinesChart("games", h.Points(), h.GamePoints())
	assert.Contains(t, only.Summary.String(), "Games were first indexed on Dec 27, 2026")
	require.Len(t, only.Dots, 1)
	assert.Equal(t, 50.0, only.Dots[0].X)
	assert.Equal(t, "Dec 27, 2026: 900 games", only.Dots[0].Tip)
	assert.Equal(t, "games", only.Class)
	assert.Equal(t, "", only.Floor, "a single value starts at zero without a claim")
}

func TestListingsChartAxisFitsTheChosenLineAndSaysWhenItIsNotZero(t *testing.T) {
	var recs []models.CrawlRecord
	for i := 0; i < 6; i++ {
		recs = append(recs, rec(1+i*5, 100000+i*10000, int64(250000+i*20000), models.GamesStatusFresh))
	}
	h := NewHistory(recs)
	all := NewLinesChart("all", h.Points(), h.GamePoints())
	assets := NewLinesChart("assets", h.Points(), h.GamePoints())
	games := NewLinesChart("games", h.Points(), h.GamePoints())

	assert.False(t, assets.Stacked())
	assert.False(t, games.Stacked())
	require.Len(t, all.Panels, 2)
	assert.Equal(t, "100K", all.Panels[0].Floor, "each panel has its own scale, and says so")
	assert.Equal(t, "250K", all.Panels[1].Floor)
	assert.Equal(t, "The Assets scale starts at 100K, not at zero. The Games scale starts at 250K, not at zero.", all.FloorNote())
	assert.Equal(t, "250K", games.Floor)
	assert.Equal(t, "100K", assets.Floor)
	assert.Equal(t, "The scale starts at 250K, not at zero.", games.FloorNote())
	assert.Equal(t, []string{"Games"}, games.Headers)
	assert.Equal(t, "350,000", games.Rows[0].Value)
}

func TestStatsPageDrawsEveryVariantAndNamesTheLines(t *testing.T) {
	recs := []models.CrawlRecord{rec(1, 1000, 0, ""), rec(8, 1100, 900, models.GamesStatusFresh), rec(15, 1200, 950, models.GamesStatusFresh)}
	html := statsHTML(t, recs, metrics.Snapshot{})
	assert.Equal(t, 3, strings.Count(html, "<h2 id=\"chart-assets-h-"))
	assert.NotContains(t, html, "chart-legend", "each panel is titled, so there is no legend")
	assert.Contains(t, html, `<th scope="col" class="num">Games</th>`)
	assert.Contains(t, html, "<h2 id=\"chart-assets-h-all\">Listings in the Index</h2>")
	assert.Contains(t, html, `class="series games"`)
	assert.Contains(t, html, `>Games</text>`)
	assert.Contains(t, html, `>Assets</text>`)
	assert.Contains(t, html, `>950</text>`)
	assert.Contains(t, html, `>1,200</text>`)
}

func TestAllViewIsTwoPanelsWithOneNameOneDescriptionAndOneTable(t *testing.T) {
	recs := []models.CrawlRecord{rec(1, 1000, 0, ""), rec(8, 1100, 900, models.GamesStatusFresh), rec(15, 1200, 950, models.GamesStatusFresh)}
	html := statsHTML(t, recs, metrics.Snapshot{})
	all := html[strings.Index(html, `chart-variant v-all`):]
	all = all[:strings.Index(all, `</section>`)]
	assert.Equal(t, 2, strings.Count(all, "<svg "), "two panels")
	assert.Equal(t, 1, strings.Count(all, `role="img"`), "one name for the chart")
	assert.Equal(t, 1, strings.Count(all, `aria-describedby=`), "one description")
	assert.Equal(t, 1, strings.Count(all, "data-chart"), "one chart to the keyboard")
	assert.Equal(t, 2, strings.Count(all, "data-panel"))
	assert.Equal(t, 1, strings.Count(all, `Show the numbers`), "one table")
	assert.Equal(t, 3, strings.Count(all, `class="xl"`), "the dates sit under the lower panel only")
	assert.Equal(t, 2, strings.Count(all, `class="ptitle"`))
	assert.Equal(t, 5, strings.Count(all, ` data-i="`), "the upper panel's markers carry their own index, the games' the update's")
	assert.Equal(t, 5, strings.Count(all, `data-tip="`), "every marker has a tip, the games points included")

	only := html[strings.Index(html, `chart-variant v-assets`):]
	only = only[:strings.Index(only, `</section>`)]
	assert.Equal(t, 1, strings.Count(only, "<svg "), "the Assets view is one full chart")
	assert.NotContains(t, only, "data-panel")
}

func TestStackedPanelsShareTheTimeAxisAndKeepTheirOwnScales(t *testing.T) {
	var recs []models.CrawlRecord
	recs = append(recs, rec(1, 100000, 0, ""))
	recs = append(recs, rec(15, 150000, 92387, models.GamesStatusFresh))
	recs = append(recs, rec(29, 178832, 92282, models.GamesStatusFresh))
	h := NewHistory(recs).WithServed(Served{Indexed: 178832, Games: 838665, When: time.Date(2026, 12, 31, 0, 2, 0, 0, time.UTC)})
	c := NewLinesChart("all", h.Points(), h.GamePoints())
	require.Len(t, c.Panels, 2)
	assets, games := c.Panels[0], c.Panels[1]

	assert.Equal(t, assets.Dots[3].X, games.Dots[2].X, "the same update is at the same place in both")
	assert.Equal(t, 100.0, games.Dots[2].X)
	assert.Equal(t, "0", games.Ticks[len(games.Ticks)-1].Label, "a jump from 92K to 839K is drawn from zero")
	assert.Equal(t, "", games.Floor)
	assert.Equal(t, "1M", games.Ticks[0].Label)
	assert.Equal(t, "Games", games.Title)
	assert.Equal(t, "Assets", assets.Title)
	assert.Equal(t, "838,665", games.LastLabel)
	assert.NotEqual(t, assets.Ticks[0].Label, games.Ticks[0].Label, "each has its own scale")
	assert.Greater(t, games.Dots[2].Y, 0.0)
	assert.Less(t, games.Dots[2].Y, games.Dots[1].Y, "the games rise on the page")
	assert.InDelta(t, panelTop+panelPlotH+chartAxisH+panelTop+panelPlotH+panelFoot, assets.SVGHeight()+games.SVGHeight(), 0.01)
	assert.InDelta(t, chartHeight, assets.SVGHeight()+games.SVGHeight(), 8, "the panels together are about one chart tall")
	require.Len(t, c.XL, 3)
}

func TestMarkersOfCloseUpdatesAreDrawnSmall(t *testing.T) {
	var recs []models.CrawlRecord
	for i := 0; i < 17; i++ {
		recs = append(recs, models.CrawlRecord{When: time.Date(2026, 9, 1+i*7, 0, 0, 0, 0, time.UTC), Indexed: int64(100000 + i*5000), GamesIndexed: 92000, GamesStatus: models.GamesStatusFresh})
	}
	spread := NewHistory(recs)
	assert.False(t, NewLinesChart("all", spread.Points(), spread.GamePoints()).Dense, "weekly updates do not touch")

	close := NewHistory(recs).WithServed(Served{Indexed: 178832, Games: 838665, When: recs[16].When.Add(48 * time.Hour)})
	c := NewLinesChart("all", close.Points(), close.GamePoints())
	assert.True(t, c.Dense, "two days after a weekly update is under a few percent of the width")
	assert.Equal(t, "3", c.Panels[0].DotR())
	assert.Equal(t, "3", c.Panels[1].DotR())
	assert.Equal(t, "5", NewLinesChart("all", spread.Points(), spread.GamePoints()).Panels[0].DotR())
	html := render(t, StatsPage(NewTraffic(metrics.Snapshot{}, gridNow), close, Coverage{}, Freshness{}))
	assert.Contains(t, html, `r="3"`)
}

func TestTwoOrThreePointsStillDrawBothPanels(t *testing.T) {
	two := NewHistory([]models.CrawlRecord{rec(1, 1000, 500, models.GamesStatusFresh), rec(8, 1100, 800, models.GamesStatusFresh)})
	c := NewLinesChart("all", two.Points(), two.GamePoints())
	require.Len(t, c.Panels, 2)
	assert.Len(t, c.Panels[0].Segs, 1)
	assert.Len(t, c.Panels[1].Segs, 1)
	assert.Len(t, c.XL, 2, "first and last date, no middle for two points")
	assert.Equal(t, "start", c.XL[0].Anchor)
	assert.Equal(t, "end", c.XL[1].Anchor)

	three := NewHistory([]models.CrawlRecord{rec(1, 1000, 500, models.GamesStatusFresh), rec(8, 1100, 800, models.GamesStatusFresh), rec(15, 1200, 800, models.GamesStatusFresh)})
	c = NewLinesChart("all", three.Points(), three.GamePoints())
	assert.Len(t, c.Panels[1].Segs, 2)
	assert.Len(t, c.XL, 3)
	for _, p := range c.Panels {
		for _, d := range p.Dots {
			assert.GreaterOrEqual(t, d.Y, panelTop)
			assert.LessOrEqual(t, d.Y, panelTop+panelPlotH)
		}
	}
}

func TestIndexDatesAreWrittenForTheReadersZoneAndSayUTCOnlyWithoutIt(t *testing.T) {
	h := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 178832, Games: 838665, When: importAt})
	snap := snapWith(models.DayBucket{EpochDay: dayOf(gridNow), Searches: 4})
	html := render(t, StatsPage(NewTraffic(snap, gridNow), h, Coverage{}, Freshness{}))

	sum := html[strings.Index(html, `id="chart-assets-sum-all"`):]
	sum = sum[:strings.Index(sum, "</p>")]
	assert.Contains(t, sum, `<time datetime="2026-12-31T00:02:00Z" data-local-date>Dec 31, 2026</time>`, "the summary's dates")
	assert.Contains(t, sum, `<span data-local-note="Dates are in your time zone.">Dates are UTC.</span>`)

	assert.Contains(t, html, `data-when="2026-12-31T00:02:00Z" data-local-date="md"`, "axis labels")
	assert.Regexp(t, `data-tip="Dec 29, 2026: [^"]*" data-when="2026-12-29T06:00:00Z"`, html, "tips")
	assert.Contains(t, html, `<th scope="row"><time datetime="2026-12-31T00:02:00Z" data-local-date>Dec 31, 2026</time></th>`, "both tables")
	assert.Contains(t, html, `<span data-local-note="(your time zone)">(UTC)</span>`)

	searches := html[strings.Index(html, `id="chart-searches-sum-all"`):]
	searches = searches[:strings.Index(searches, "</p>")]
	assert.Contains(t, searches, "Dates are UTC, and today’s count is still growing.", "the searches stay UTC and say so")
	assert.NotContains(t, searches, "data-local")
}

func TestSearchesByTabCountFromTheDayCountingBegan(t *testing.T) {
	today := dayOf(gridNow)
	snap := metrics.Snapshot{TabsSince: today - 2}
	snap.Days[0] = models.DayBucket{EpochDay: today - 2, Searches: 10, AssetSearches: 1, GameSearches: 2}
	snap.Days[1] = models.DayBucket{EpochDay: today, Searches: 7, GameSearches: 3}
	snap.Days[2] = models.DayBucket{EpochDay: today - 5, Searches: 100}
	tr := NewTraffic(snap, gridNow)

	g := tr.TabSeries(models.KindGames)
	require.Len(t, g.Days, 3, "from the day counting began to today")
	assert.EqualValues(t, 5, g.Total)
	assert.Equal(t, "Searches Limited to Games", g.Title())
	assert.Contains(t, g.Days[0].Label(), "2 searches limited to games")
	assert.Contains(t, g.CountingNote(), "Counting by tab began on ")
	assert.Contains(t, g.CountingNote(), "appear only in the total")
	a := tr.TabSeries(models.KindAssets)
	assert.EqualValues(t, 1, a.Total)
	assert.Contains(t, a.Days[0].Label(), "1 search limited to assets")
	assert.EqualValues(t, 117, tr.Series().Total, "the total keeps every search")
}

func TestSearchesByTabBeforeAnyDataShowTheSentenceNotAChart(t *testing.T) {
	recs := []models.CrawlRecord{rec(1, 1000, 900, models.GamesStatusFresh)}
	today := dayOf(gridNow)
	snap := metrics.Snapshot{TabsSince: today}
	snap.Days[0] = models.DayBucket{EpochDay: today, Searches: 4}
	html := statsHTML(t, recs, snap)
	section := html[strings.Index(html, `chart-variant v-games" aria-labelledby="chart-searches-h-games"`):]
	section = section[:strings.Index(section, "</section>")]
	assert.Contains(t, section, "No searches limited to games have been counted yet. Counting by tab began on ")
	assert.NotContains(t, section, "<svg")

	none := NewTraffic(metrics.Snapshot{}, gridNow).TabSeries(models.KindGames)
	assert.True(t, none.Empty(), "a snapshot with no start day has no series")
	assert.Contains(t, none.EmptyText(), "No searches limited to games have been counted yet.")
}

func TestSummaryAgreesWithACountOfOne(t *testing.T) {
	today := dayOf(gridNow)
	snap := metrics.Snapshot{TabsSince: today}
	snap.Days[0] = models.DayBucket{EpochDay: today, Searches: 1, GameSearches: 1}
	assert.Contains(t, NewTraffic(snap, gridNow).TabSeries(models.KindGames).Summary(), "1 search limited to games in one day.")
}
