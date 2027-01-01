package templates

import (
	"net/url"
	"strings"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGuideExamplesAreLinksThatRunTheSearch(t *testing.T) {
	body := render(t, GuidePage(GuideData{}))

	for _, ex := range GuideExamples() {
		u, err := url.Parse(ex.Href())
		require.NoError(t, err)
		assert.Equal(t, "/", u.Path)
		assert.Equal(t, ex.Query, u.Query().Get("q"), "the link carries exactly the text it shows")
		assert.Contains(t, body, `href="`+ex.Href()+`"`)

		var shown strings.Builder
		for _, p := range ex.Parts {
			shown.WriteString(p.Text)
		}
		assert.Equal(t, ex.Query, shown.String(), "the drawn text is the search")
	}
	assert.Equal(t, "/?q=knight+%23pixel+art+-%23horror", GuideExamples()[4].Href())
	assert.Contains(t, body, "Combines words and tags. You can use up to four of each kind of tag.")
}

func TestGuideExamplesHaveAnAccessibleNameAndNoButtons(t *testing.T) {
	body := render(t, GuidePage(GuideData{}))

	assert.Equal(t, len(GuideExamples()), strings.Count(body, `<span class="visually-hidden">Search for this</span>`))
	assert.NotContains(t, body, "data-help-q", "on the page an example is a link, not a button that needs a script")
	assert.Equal(t, 1, strings.Count(body, "<h1"))
	assert.NotRegexp(t, `\sstyle=`, body)
	assert.NotRegexp(t, `\son[a-z]+=`, body)
	assert.NotContains(t, body, "<script")
}

func TestGuideHasTheFourSectionsTheJumpLinksPointAt(t *testing.T) {
	body := render(t, GuidePage(GuideData{}))

	for _, id := range []string{"h-examples", "h-filters", "h-faq", "h-keys"} {
		assert.Contains(t, body, `href="#`+id+`"`)
		assert.Contains(t, body, `id="`+id+`"`)
		assert.Contains(t, body, `aria-labelledby="`+id+`"`)
	}
}

func TestGuideFilterListHoldsOnlyControlsThatExist(t *testing.T) {
	var terms []string
	for _, term := range GuideFilters(GuideData{}) {
		terms = append(terms, term.Term)
		assert.NotEmpty(t, term.Text)
	}
	assert.Equal(t, []string{"All, Assets, Games", "Price", "Currency", "Sort", "Tags", "Author", "Similar", "Explicit listings"}, terms)

	body := render(t, GuidePage(GuideData{}))
	for _, absent := range []string{"Hidden gems", "More filters", "Tools", "Books", "Game mods"} {
		assert.NotContains(t, body, absent, "data without the feature does not describe it")
	}
}

func TestGuideDescribesNewControlsOnlyWhereTheDataHasThem(t *testing.T) {
	choices := &DetailChoices{Platforms: []DetailOption{{Slug: "windows", Name: "Windows"}}, Engines: []DetailOption{{Slug: "godot", Name: "Godot"}}}
	data := GuideData{MoreKinds: []string{models.KindTools, models.KindMods}, HasGems: true, Details: choices}

	var terms []string
	for _, term := range GuideFilters(data) {
		terms = append(terms, term.Term)
	}
	assert.Equal(t, []string{"All, Assets, Games", "More", "Price", "Currency", "Sort", "Hidden gems", "Tags", "Author", "Similar", "Explicit listings", "More filters"}, terms)

	body := plain(render(t, GuidePage(data)))
	assert.Contains(t, body, "Opens the other categories: Tools and Game mods.")
	assert.NotContains(t, body, "Books", "a category the data has no listing in is not named")
	assert.Contains(t, body, "Hidden gems A choice in Sort. It shows only listings with "+models.GemsRule()+", best first.")
	assert.Contains(t, body, "Narrows the results by platform and engine.")
	assert.NotContains(t, body, "accessibility", "a group the data has no choice in is not named")

	onlyGems := plain(render(t, GuidePage(GuideData{HasGems: true})))
	assert.Contains(t, onlyGems, "Hidden gems")
	assert.NotContains(t, onlyGems, "More filters")
}

func TestGuideExplainsFollowAndCollections(t *testing.T) {
	body := plain(render(t, GuidePage(GuideData{})))

	assert.Contains(t, body, "What does Follow this search do?")
	assert.Contains(t, body, "The feed follows the same filters as the search")
	assert.Contains(t, body, "What are collections?")
	assert.Contains(t, body, "Select the folder button on a result")
	assert.Contains(t, body, "Share link makes a link")
}

func TestGuideAnswersAreTrueOfTheSite(t *testing.T) {
	body := plain(render(t, GuidePage(GuideData{})))

	assert.Contains(t, body, "The words you type are never logged")
	assert.NotContains(t, body, "rating", "data with no scores has no ratings to describe")
	assert.Contains(t, body, "Not for words. You can hide a tag with -#, such as -#horror.")
}
