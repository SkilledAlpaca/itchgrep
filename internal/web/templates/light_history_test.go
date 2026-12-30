package templates

import (
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
)

func TestHistoryNotesNameALightUpdate(t *testing.T) {
	light := NewHistory([]models.CrawlRecord{{
		When: time.Now(), Indexed: 10, Catalog: 20, Mode: models.CrawlModeLight, Part: 2, Parts: 8,
		GamesStatus: models.GamesStatusFresh, GamesIndexed: 5,
	}}).Rows()[0]
	assert.Equal(t, "light update, part 3 of 8", light.Notes(), "a record counts its part from zero and the page from one")

	resumed := NewHistory([]models.CrawlRecord{{
		When: time.Now(), Indexed: 10, Mode: models.CrawlModeLight, Part: 0, Parts: 4, Resumed: true,
		GamesStatus: models.GamesStatusKept, GamesIndexed: 5,
	}}).Rows()[0]
	assert.Equal(t, "light update, part 1 of 4; resumed from checkpoint; previous games kept", resumed.Notes())

	unnumbered := NewHistory([]models.CrawlRecord{{When: time.Now(), Mode: models.CrawlModeLight}}).Rows()[0]
	assert.Equal(t, "light update", unnumbered.Notes(), "a record without its rotation is not given a made-up part")
}

func TestHistoryNotesOfOldAndFullRecordsAreAsBefore(t *testing.T) {
	old := NewHistory([]models.CrawlRecord{{When: time.Now(), Indexed: 10, Resumed: true, GamesStatus: models.GamesStatusKept, GamesIndexed: 1}}).Rows()[0]
	assert.Equal(t, "resumed from checkpoint; previous games kept", old.Notes())

	plain := NewHistory([]models.CrawlRecord{{When: time.Now(), Indexed: 10, GamesStatus: models.GamesStatusFresh, GamesIndexed: 1}}).Rows()[0]
	assert.Empty(t, plain.Notes())

	stray := NewHistory([]models.CrawlRecord{{When: time.Now(), Indexed: 10, Part: 3, Parts: 8}}).Rows()[0]
	assert.Empty(t, stray.Notes(), "a part number without the light mode says nothing")
}
