package templates

import (
	"strings"
	"testing"
	"time"

	"itchgrep/internal/metrics"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	importAt  = time.Date(2026, 12, 31, 0, 2, 0, 0, time.UTC)
	lastCrawl = time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
)

func crawlsBeforeImport() []models.CrawlRecord {
	return []models.CrawlRecord{
		{When: time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC), Indexed: 170000, Catalog: 202000, GamesIndexed: 92387, GamesStatus: models.GamesStatusFresh},
		{When: lastCrawl, Indexed: 178832, Catalog: 202395, GamesIndexed: 92282, GamesStatus: models.GamesStatusFresh},
	}
}

func TestServedCountsThatMatchTheNewestRecordAddNothing(t *testing.T) {
	h := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 178832, Games: 92282, When: importAt})
	rows := h.Rows()
	require.Len(t, rows, 2)
	assert.False(t, rows[0].Derived())
	assert.Len(t, h.Points(), 2)
	assert.Len(t, h.GamePoints(), 2)
}

func TestServedGamesAboveTheNewestRecordAddADerivedRow(t *testing.T) {
	h := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 178832, Games: 838665, When: importAt})
	rows := h.Rows()
	require.Len(t, rows, 3)
	d := rows[0]
	assert.True(t, d.Derived())
	assert.False(t, rows[1].Derived())
	assert.Equal(t, "Dec 31, 2026", d.When())
	assert.Equal(t, "2026-12-31T00:02:00Z", d.DateTime())
	assert.Equal(t, "178,832", d.Indexed())
	assert.Equal(t, "+0", d.DeltaLabel())
	assert.Equal(t, "838,665", d.GamesCount())
	assert.Equal(t, "Games added between updates", d.Notes())
	assert.Equal(t, "Dec 29, 2026", rows[1].When())

	pts := h.Points()
	require.Len(t, pts, 3)
	assert.EqualValues(t, 178832, pts[2].Indexed)
	assert.Equal(t, importAt, pts[2].When)
	games := h.GamePoints()
	require.Len(t, games, 3)
	assert.EqualValues(t, 838665, games[2].Indexed)

	assert.Len(t, h.Recent(1), 1)
	assert.True(t, h.Recent(1)[0].Derived(), "the newest row is the derived one")
}

func TestServedGamesBelowTheNewestRecordSayRemoved(t *testing.T) {
	h := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 178832, Games: 90000, When: importAt})
	d := h.Rows()[0]
	require.True(t, d.Derived())
	assert.Equal(t, "Games removed between updates", d.Notes())
	assert.Equal(t, "90,000", d.GamesCount())
}

func TestServedAssetsThatDifferAddARowWithTheAssetChange(t *testing.T) {
	h := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 179000, Games: 92282, When: importAt})
	d := h.Rows()[0]
	require.True(t, d.Derived())
	assert.Equal(t, "+168", d.DeltaLabel())
	assert.Equal(t, "Assets changed between updates", d.Notes())
}

func TestServedCountsNeedAHistoryToCompareWith(t *testing.T) {
	h := NewHistory(nil).WithServed(Served{Indexed: 178832, Games: 838665, When: importAt})
	assert.True(t, h.Empty())
	assert.Empty(t, h.Points())
}

func TestServedZeroCountsAddNothing(t *testing.T) {
	h := NewHistory(crawlsBeforeImport()).WithServed(Served{When: importAt})
	assert.Len(t, h.Rows(), 2)
	h = NewHistory(crawlsBeforeImport()).WithServed(Served{Games: 838665, When: importAt})
	assert.Len(t, h.Rows(), 2, "no asset count, no row")

	noGames := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 178832, Games: 0, When: importAt})
	assert.Len(t, noGames.Rows(), 2, "an unknown games count is not a change")
}

func TestServedRowNeverPredatesTheNewestRecord(t *testing.T) {
	early := lastCrawl.Add(-48 * time.Hour)
	h := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 178832, Games: 838665, When: early})
	d := h.Rows()[0]
	require.True(t, d.Derived())
	assert.Equal(t, lastCrawl, d.rec.When)
	zero := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 178832, Games: 838665})
	assert.Equal(t, lastCrawl, zero.Rows()[0].rec.When, "an unknown publish time falls back to the newest record")
}

func TestDerivedRowVanishesOnceACrawlRecordCarriesTheCounts(t *testing.T) {
	recs := append(crawlsBeforeImport(), models.CrawlRecord{When: time.Date(2027, 1, 5, 6, 0, 0, 0, time.UTC), Indexed: 180000, GamesIndexed: 838665, GamesStatus: models.GamesStatusFresh})
	h := NewHistory(recs).WithServed(Served{Indexed: 180000, Games: 838665, When: time.Date(2027, 1, 5, 7, 0, 0, 0, time.UTC)})
	assert.Len(t, h.Rows(), 3)
	assert.False(t, h.Rows()[0].Derived())
}

func TestServedRowAfterARecordWithNoGamesShowsTheGames(t *testing.T) {
	recs := []models.CrawlRecord{{When: lastCrawl, Indexed: 100, GamesStatus: models.GamesStatusOff}}
	h := NewHistory(recs).WithServed(Served{Indexed: 100, Games: 5, When: importAt})
	require.Len(t, h.Rows(), 2)
	assert.Equal(t, "Games added between updates", h.Rows()[0].Notes())
}

func derivedStatsHTML(t *testing.T) string {
	t.Helper()
	h := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 178832, Games: 838665, When: importAt})
	return render(t, StatsPage(NewTraffic(metrics.Snapshot{}, gridNow), h, Coverage{Indexed: 178832, GamesIndexed: 838665}, Freshness{}))
}

func TestRecentUpdatesShowNewAssetsAndNewGames(t *testing.T) {
	html := derivedStatsHTML(t)
	recent := html[strings.Index(html, "Recent Updates"):strings.Index(html, `<details class="history-more">`)]
	assert.Contains(t, recent, `<th scope="col" class="num">New assets</th>`)
	assert.NotContains(t, recent, "Assets change")
	assert.Regexp(t, `>Games</th><th scope="col" class="num">New games</th>`, recent, "beside Games")

	rows := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 178832, Games: 838665, When: importAt}).Rows()
	assert.Equal(t, "+746,383", rows[0].GamesDeltaLabel())
	assert.Equal(t, "−105", rows[1].GamesDeltaLabel())
	assert.Equal(t, "", rows[2].GamesDeltaLabel(), "the oldest row has nothing before it")
	assert.Contains(t, recent, `<td class="num">+746,383</td>`)
	assert.Contains(t, recent, `<span class="visually-hidden">change not known</span>`)

	noGames := NewHistory([]models.CrawlRecord{
		{When: lastCrawl.AddDate(0, 0, -7), Indexed: 100},
		{When: lastCrawl, Indexed: 110, GamesIndexed: 5, GamesStatus: models.GamesStatusFresh},
	}).Rows()
	assert.Equal(t, "", noGames[0].GamesDeltaLabel(), "no games count before it, so the change is not known")
}

func TestListingsNoteIsTwoShortSentences(t *testing.T) {
	h := NewHistory(crawlsBeforeImport()).WithServed(Served{Indexed: 178832, Games: 838665, When: importAt})
	c := NewLinesChart("all", h.Points(), h.GamePoints())
	assert.Equal(t, "Assets grew from 170,000 on Dec 15, 2026, to 178,832. Games jumped to 838,665 on Dec 31, 2026.", c.Summary.String())
}

func TestDerivedRowShowsInBothTablesWithUnrecordedCells(t *testing.T) {
	html := derivedStatsHTML(t)
	assert.Contains(t, html, `<th scope="col" class="num">Assets change</th>`)
	assert.NotContains(t, html, `<th scope="col" class="num">Change</th>`)
	assert.Equal(t, 1, strings.Count(html, "Games added between updates"), "only the detail table has a Notes column")

	recent := html[strings.Index(html, "Recent Updates"):strings.Index(html, `<details class="history-more">`)]
	assert.Contains(t, recent, `<time datetime="2026-12-31T00:02:00Z" data-local-date>Dec 31, 2026</time>`)
	assert.Contains(t, recent, `<td class="num">838,665</td>`)

	detail := html[strings.Index(html, `<details class="history-more">`):]
	row := detail[strings.Index(detail, "Dec 31, 2026"):]
	row = row[:strings.Index(row, "</tr>")]
	assert.Equal(t, 9, strings.Count(row, `<span class="visually-hidden">not recorded</span>`), "every crawl-only cell is a dash")
	assert.Contains(t, row, "Games added between updates")
}

func TestStatsChartAndNumbersEndAtTheDerivedPoint(t *testing.T) {
	html := derivedStatsHTML(t)
	assert.Contains(t, html, `data-tip="Dec 31, 2026: 178,832 assets, 838,665 games"`)
	assert.Contains(t, html, ">838,665</text>")
	numbers := html[strings.Index(html, `aria-label="Listings at each update, scrolls sideways"`):]
	assert.Contains(t, numbers[:strings.Index(numbers, "</tbody>")], "838,665")
}
