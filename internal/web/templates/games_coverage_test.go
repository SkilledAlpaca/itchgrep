package templates

import (
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCoverageStatesAssetCoverageAsAPercentageAndGamesAsACount(t *testing.T) {
	c := NewCoverage(models.Stats{Indexed: 96903, Catalog: 108808, GamesIndexed: 180000, GamesCatalog: 1_900_000})

	assert.Equal(t, 89, c.Percent(), "the percentage is the assets alone")
	assert.Equal(t, "89% of catalog indexable", c.Label())
	assert.True(t, c.HasGames())
	assert.Equal(t, "180,000 games", c.GamesLabel(),
		"games are a plain count, never a percentage and never a claim about which games")
	assert.NotContains(t, c.GamesLabel(), "popular")
	assert.NotContains(t, c.GamesLabel(), "%")
}

func TestCoverageFromBeforeGamesReportsAssetsAndNoGames(t *testing.T) {
	c := NewCoverage(models.Stats{Indexed: 96903, Catalog: 108585})

	assert.True(t, c.Known())
	assert.Equal(t, 89, c.Percent())
	assert.False(t, c.HasGames())
	assert.Empty(t, c.GamesLabel())
}

func TestGamesDoNotMoveTheAssetPercentage(t *testing.T) {
	without := NewCoverage(models.Stats{Indexed: 100, Catalog: 200})
	with := NewCoverage(models.Stats{Indexed: 100, Catalog: 200, GamesIndexed: 180000, GamesCatalog: 1_900_000})

	assert.Equal(t, without.Percent(), with.Percent())
	assert.Equal(t, without.Detail(), with.Detail())
}

func TestHistoryRowReportsGamesAsACountWithItsStatus(t *testing.T) {
	h := NewHistory([]models.CrawlRecord{{
		When: time.Date(2026, 8, 29, 0, 0, 0, 0, time.UTC), Indexed: 96903, Catalog: 108808,
		GamesIndexed: 180000, GamesCatalog: 1_900_000, GamesStatus: models.GamesStatusFresh,
	}})
	row := h.Rows()[0]

	assert.Equal(t, "89.1% of 108,808", row.CoverageLabel(), "coverage is still the assets alone")
	assert.Equal(t, "180,000", row.GamesCount())
	assert.Empty(t, row.GamesOutcome())
}

func TestHistoryRowFromBeforeGamesHasNoGamesCount(t *testing.T) {
	row := NewHistory([]models.CrawlRecord{{When: time.Now(), Indexed: 10, Catalog: 20}}).Rows()[0]
	assert.Empty(t, row.GamesCount())
	assert.Empty(t, row.GamesOutcome())
	assert.Equal(t, "not recorded", row.GamesMissing())
}

func TestHistoryRowNamesAPhaseThatDidNotReplaceTheGames(t *testing.T) {
	for status, want := range map[string]string{
		models.GamesStatusKept:    "previous games kept",
		models.GamesStatusFailed:  "games phase failed, previous games kept",
		models.GamesStatusPending: "games phase running",
		models.GamesStatusFresh:   "",
	} {
		row := NewHistory([]models.CrawlRecord{{When: time.Now(), Indexed: 10, Catalog: 20, GamesIndexed: 180000, GamesStatus: status, Resumed: status == models.GamesStatusKept}}).Rows()[0]
		assert.Equal(t, "180,000", row.GamesCount(), status)
		assert.Equal(t, want, row.GamesOutcome(), status)
	}
	off := NewHistory([]models.CrawlRecord{{When: time.Now(), Indexed: 10, Catalog: 20, GamesStatus: models.GamesStatusOff}}).Rows()[0]
	assert.Empty(t, off.GamesCount())
	assert.Equal(t, "games off", off.GamesOutcome())
	assert.Equal(t, "games off", off.GamesMissing())
	kept := NewHistory([]models.CrawlRecord{{When: time.Now(), Resumed: true, GamesIndexed: 1, GamesStatus: models.GamesStatusKept}}).Rows()[0]
	assert.Equal(t, "resumed from checkpoint; previous games kept", kept.Notes())
}

func TestAFirstLaunchRecordIsNeverShownOrPlottedAsZeroGames(t *testing.T) {
	when := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, status := range []string{models.GamesStatusPending, models.GamesStatusFailed, models.GamesStatusKept, models.GamesStatusFresh} {
		h := NewHistory([]models.CrawlRecord{{When: when, Indexed: 100, Catalog: 200, GamesIndexed: 0, GamesStatus: status}})
		row := h.Rows()[0]

		assert.Empty(t, row.GamesCount(), status+": a dash, not 0")
		assert.NotEmpty(t, row.GamesMissing(), status)
		assert.NotEqual(t, "not recorded", row.GamesMissing(), status)
		assert.Empty(t, h.GamePoints(), status+": not a point at zero")
		assert.Len(t, chartShows(h), 1, status+": no Games line to choose while there are none")
	}
}

func TestNoGamesIsNotDescribedAsPreviousGamesKept(t *testing.T) {
	for status, want := range map[string]string{
		models.GamesStatusKept:   "games phase found too few, none published",
		models.GamesStatusFailed: "games phase failed, none published",
	} {
		row := NewHistory([]models.CrawlRecord{{When: time.Now(), Indexed: 10, GamesStatus: status}}).Rows()[0]
		assert.Equal(t, want, row.GamesOutcome(), status)
		assert.NotContains(t, row.Notes(), "previous games kept", status)
	}
	pending := NewHistory([]models.CrawlRecord{{When: time.Now(), Indexed: 10, GamesStatus: models.GamesStatusPending}}).Rows()[0]
	assert.Equal(t, "games phase running", pending.GamesMissing())
}

func TestTheGamesLineStartsAtTheFirstUpdateThatPublishedGames(t *testing.T) {
	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }
	h := NewHistory([]models.CrawlRecord{
		{When: d(1), Indexed: 100, GamesStatus: models.GamesStatusPending},
		{When: d(8), Indexed: 110, GamesStatus: models.GamesStatusKept},
		{When: d(15), Indexed: 120, GamesIndexed: 9000, GamesStatus: models.GamesStatusFresh},
		{When: d(22), Indexed: 130, GamesIndexed: 9000, GamesStatus: models.GamesStatusKept},
	})

	pts := h.GamePoints()
	require.Len(t, pts, 2)
	assert.Equal(t, d(15), pts[0].When)
	assert.EqualValues(t, 9000, pts[0].Indexed)
	assert.Equal(t, "previous games kept", h.Rows()[0].GamesOutcome(), "with games to keep, the old wording stands")
	assert.Equal(t, "9,000", h.Rows()[0].GamesCount())
}
