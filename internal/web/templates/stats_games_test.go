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
	require.NotNil(t, c.Games)
	assert.Len(t, c.Dots, 5)
	assert.Len(t, c.Games.Dots, 2, "two games points, not five")
	assert.Greater(t, c.Games.Dots[0].X, 0.0, "the games line starts where games did, not at the left edge")
	assert.Equal(t, []string{"Assets", "Games"}, c.Headers)
	assert.Contains(t, c.Dots[2].Tip, "Dec 15, 2026: 1,200 assets, 900 games")
	assert.NotContains(t, c.Dots[0].Tip, "games")
	assert.Equal(t, "Games 900", c.Games.LastLabel)
	assert.Equal(t, "Assets 1,400", c.LastLabel)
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
	assert.Contains(t, all.Summary, "Games were first indexed on Dec 27, 2026.")
	require.Len(t, all.Games.Dots, 1)
	assert.Empty(t, all.Games.Segs, "one point draws no line")

	only := NewLinesChart("games", h.Points(), h.GamePoints())
	assert.Contains(t, only.Summary, "Games were first indexed on Dec 27, 2026")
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

	assert.Nil(t, assets.Games)
	assert.Nil(t, games.Games)
	assert.Equal(t, "100K", all.Floor, "the shared axis starts at the lowest value, and says so")
	assert.Equal(t, "250K", games.Floor)
	assert.Equal(t, "100K", assets.Floor)
	assert.Equal(t, "The scale starts at 250K, not at zero.", games.FloorNote())
	assert.Less(t, all.Games.LastY, all.LastY, "games are larger than assets here, so their line is higher on the page")
	assert.Equal(t, []string{"Games"}, games.Headers)
	assert.Equal(t, "350,000", games.Rows[0].Value)
}

func TestStatsPageDrawsEveryVariantAndNamesTheLines(t *testing.T) {
	recs := []models.CrawlRecord{rec(1, 1000, 0, ""), rec(8, 1100, 900, models.GamesStatusFresh), rec(15, 1200, 950, models.GamesStatusFresh)}
	html := statsHTML(t, recs, metrics.Snapshot{})
	assert.Equal(t, 3, strings.Count(html, "<h2 id=\"chart-assets-h-"))
	assert.Contains(t, html, `<ul class="chart-legend">`)
	assert.Equal(t, 1, strings.Count(html, `<ul class="chart-legend">`), "the legend is for the version with two lines")
	assert.Contains(t, html, `<th scope="col" class="num">Games</th>`)
	assert.Contains(t, html, "<h2 id=\"chart-assets-h-all\">Listings in the Index</h2>")
	assert.Contains(t, html, `class="series games"`)
	assert.Contains(t, html, `>Games 950</text>`)
	assert.Contains(t, html, `>Assets 1,200</text>`)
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
