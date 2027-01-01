package templates

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
)

func TestAListingWithNoTitleReadsUntitled(t *testing.T) {
	for _, title := range []string{"", " ", "  \t "} {
		a := models.Asset{GameId: "1", Title: title, Author: "ana", Link: "https://ana.itch.io/x", Price: "$5.00"}
		html := render(t, AssetCard(Filters{}, a, money.Fallback()))
		assert.Contains(t, html, `<h3 class="asset-title">Untitled</h3>`, "%q", title)
		assert.Contains(t, html, `aria-label="Save Untitled"`, "%q", title)
		assert.Contains(t, html, `Similar<span class="visually-hidden"> to Untitled</span>`, "%q", title)
		assert.NotContains(t, html, `aria-label="Save "`)
		assert.Contains(t, html, `data-title="`+title+`"`, "the stored title is not rewritten")
	}
	named := render(t, AssetCard(Filters{}, models.Asset{GameId: "1", Title: "Tiles", Link: "https://a.itch.io/x"}, money.Fallback()))
	assert.Contains(t, named, `<h3 class="asset-title">Tiles</h3>`)
}

func TestAFeedEntryWithNoTitleReadsUntitled(t *testing.T) {
	feed := NewFeed(Filters{}, []models.Asset{{GameId: "1", Title: "  ", Link: "https://a.itch.io/x", FirstSeen: time.Unix(1700000000, 0)}}, money.Fallback(), time.Unix(1700000000, 0), "", nil)
	assert.Equal(t, "Untitled", feed.Entries[0].Title)
	assert.Equal(t, "itchgrep — similar to Untitled", feedTitle(Filters{Like: "1"}, " ", nil))
}

func TestSavedPageHeadingsDescendOneLevelAtATime(t *testing.T) {
	html := render(t, SavedPage())
	assert.Regexp(t, `(?s)<h1 class="page-title">Saved</h1>.*<h2 class="visually-hidden">Saved Items</h2>.*<h3 class="asset-title"`, html)
}

func TestACardPriceKeepsTheApproximationSignWithTheFigure(t *testing.T) {
	assert.Equal(t, "≈\u00a0€91,743,119.26", cardPrice("≈ €91,743,119.26"))
	assert.Equal(t, "$5.00", cardPrice("$5.00"))
}
