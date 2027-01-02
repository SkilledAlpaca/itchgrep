package templates

import (
	"strings"
	"testing"

	"itchgrep/internal/web/static"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEveryCardHasAFolderButtonBesideTheStar(t *testing.T) {
	r := sampleResults()
	r.Assets = []models.Asset{{GameId: "77", Title: "Tiny <Swords>", Author: "a", Link: "https://a.itch.io/t"}}
	html := render(t, AssetPage(Filters{}, r))

	tools := html[strings.Index(html, `<div class="asset-tools">`):]
	tools = tools[:strings.Index(tools, "</div>")]
	assert.Contains(t, tools, `data-collect-toggle`)
	assert.Contains(t, tools, `aria-haspopup="true"`)
	assert.Contains(t, tools, `aria-expanded="false"`)
	assert.Contains(t, tools, `aria-label="Add Tiny &lt;Swords&gt; to a collection"`)
	assert.Contains(t, tools, `class="asset-collect js-only"`)
	assert.Less(t, strings.Index(tools, "data-collect-toggle"), strings.Index(tools, "data-save-toggle"), "folder first, star last")
	assert.Contains(t, tools, `aria-label="Save Tiny &lt;Swords&gt;"`, "the star keeps its name")
}

func TestSavedPageTextIsExactlyTrue(t *testing.T) {
	html := render(t, SavedPage())

	assert.Contains(t, html, "Your saved listings and collections are kept in this browser.")
	assert.Contains(t, html, "sends nothing to itchgrep")
	assert.NotContains(t, html, "Nothing is sent to itchgrep, logged, or synced", "a share link sends ids when someone opens it")
	assert.Contains(t, html, "A share link holds the name and listing ids after the #")
	assert.Contains(t, html, "their browser sends those ids to itchgrep")
	assert.Contains(t, html, "itchgrep doesn’t log or keep them")
	assert.Contains(t, html, "There are no accounts and no tracking.")
	assert.Contains(t, html, "needs JavaScript", "without a script the page says so")
}

func TestSavedPrivacyNoteWaitsForACollection(t *testing.T) {
	html := render(t, SavedPage())
	assert.Contains(t, html, `<div class="coll-privacy" data-coll-privacy hidden>`, "no share link exists before a collection does")

	js, err := static.FS.ReadFile("collections.js")
	require.NoError(t, err)
	assert.Contains(t, string(js), "privacy.hidden = current.list.length === 0;")
}

func TestSavedPageHasPlacesForCollections(t *testing.T) {
	html := render(t, SavedPage())

	for _, want := range []string{
		`data-coll-tabs`, `data-coll-head`, `data-coll-share-panel`, `data-coll-new`, `data-coll-notice`,
		`data-coll-undo`, `data-coll-rename-form`, `data-coll-live`,
	} {
		assert.Contains(t, html, want)
	}
	template := html[strings.Index(html, "<template"):]
	assert.Contains(t, template, `data-collect-toggle`, "a card drawn from storage has the folder button too")
}

func TestPrivacyPageSaysWhatACollectionLinkDoes(t *testing.T) {
	html := render(t, Privacy())

	assert.Contains(t, html, "Your saved listings, collections, and display choices")
	assert.Contains(t, html, "Saving a listing or making a collection sends nothing to itchgrep.")
	assert.Contains(t, html, "after the #, which your browser doesn’t send")
	assert.Contains(t, html, "their browser sends those ids to itchgrep")
	assert.Contains(t, html, "itchgrep doesn’t log or keep")
	assert.NotContains(t, html, "never sent to itchgrep", "the old sentence left out what opening a link does")
	assert.Equal(t, "2026-12-30", PrivacyUpdatedISO)
}

func TestSharedPageNeverPutsTheNameOrIDsInTheMarkup(t *testing.T) {
	html := render(t, SharedPage())

	assert.Contains(t, html, "data-shared-page")
	assert.Contains(t, html, "Needs JavaScript")
	assert.Contains(t, html, "The list is in the link after the #, which your browser doesn’t send. itchgrep doesn’t log or keep the ids.")
	require.NotContains(t, html, "<script")
}
