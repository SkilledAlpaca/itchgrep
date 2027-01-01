package templates

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEmptyHeadingFitsTheTab(t *testing.T) {
	both := Results{Page: 1, HasGames: true}

	assert.Contains(t, render(t, NoResults(Filters{Query: "zzz"}, both)), "No listings match “zzz”.", "All mixes assets and games")
	assert.Contains(t, render(t, NoResults(Filters{Query: "zzz", Kind: "assets"}, both)), "No assets match “zzz”.")
	assert.Contains(t, render(t, NoResults(Filters{Query: "zzz", Kind: "games"}, both)), "No games match “zzz”.")
	assert.Contains(t, render(t, NoResults(Filters{Price: "free"}, both)), "No listings match these filters.")
	assert.Contains(t, render(t, NoResults(Filters{Query: "zzz"}, Results{Page: 1})), "No assets match “zzz”.", "an index with no games is assets")
}

func TestEmptySearchOffersTheTipsAndTheGuide(t *testing.T) {
	body := render(t, NoResults(Filters{Query: "tilset farmm"}, Results{Page: 1}))
	text := plain(body)

	assert.Contains(t, text, "Here are some ways to find more.")
	assert.Contains(t, text, "Check the spelling. Small typos are fine, but not every one.")
	assert.Contains(t, text, "Use fewer or broader words. Every word has to match.")
	assert.Contains(t, body, `<a class="help-more" href="/help">Read the full search guide</a>`)
	assert.Contains(t, body, "Browse assets")
	assert.Contains(t, body, "See new arrivals")
	assert.NotContains(t, text, "Try a tag", "nothing close to offer")
	assert.NotContains(t, text, "Remove a filter")
	assert.NotRegexp(t, `\sstyle=`, body)
}

func TestEmptySearchOffersTagsCloseToTheWords(t *testing.T) {
	r := Results{Page: 1, TagSuggestions: []TagSuggestion{{"tileset", 7200}, {"top-down", 40000}, {"farming", 3100}}}
	body := render(t, NoResults(Filters{Query: "tilset"}, r))

	assert.Contains(t, plain(body), "Try a tag. These tags are close to your words:")
	assert.Contains(t, body, `<a class="tag-pick" href="/tag/tileset">`)
	assert.Contains(t, body, `<a class="tag-pick" href="/tag/top-down">`)
	assert.Contains(t, body, `<span class="tag-text">Top-down</span>`)
	assert.Contains(t, body, `<span class="tag-count" title="7,200 listings">7K`)
	assert.Equal(t, 1, strings.Count(body, "<h2"), "the tips add no headings")
}

func TestEmptySearchWithFiltersSaysWhichOnesNarrow(t *testing.T) {
	body := render(t, NoResults(Filters{Query: "x", Price: "free"}, Results{Page: 1}))
	text := plain(body)

	assert.Contains(t, text, "Remove a filter. Every filter narrows the results. Try removing one.")
	assert.Contains(t, body, "Clear filters")
	assert.Contains(t, text, "Check the spelling.")

	tabOnly := plain(render(t, NoResults(Filters{Query: "x", Kind: "games"}, Results{Page: 1, HasGames: true})))
	assert.NotContains(t, tabOnly, "Remove a filter", "a tab is not a filter to remove")
	assert.Contains(t, tabOnly, "Check the spelling.")
}

func TestEmptyFiltersWithoutWordsHaveNoSpellingTip(t *testing.T) {
	text := plain(render(t, NoResults(Filters{}.WithTag("fonts").WithTag("music"), Results{Page: 1})))

	assert.NotContains(t, text, "Check the spelling")
	assert.Contains(t, text, "Every filter narrows the results")
}

func TestExplicitOnlyMatchesKeepTheirOwnExplanationAndSkipTheTips(t *testing.T) {
	r := Results{Page: 1, ExplicitHidden: true, ExplicitMatches: 3}
	body := render(t, NoResults(Filters{Query: "zzz"}, r))

	assert.Contains(t, body, "3 explicit listings match and are hidden.")
	assert.Contains(t, body, "Show explicit listings")
	assert.NotContains(t, body, "Check the spelling")
	assert.NotContains(t, body, "Read the full search guide")
}

func TestSimilarListKeepsItsOwnNotice(t *testing.T) {
	body := render(t, NoResults(Filters{Like: "5"}, Results{Page: 1, LikeTitle: "Knight"}))
	assert.NotContains(t, body, "Read the full search guide")
}

func TestAnEmptyBareSearchSaysThereIsNothingYet(t *testing.T) {
	body := render(t, NoResults(Filters{}, Results{Page: 1}))
	assert.Contains(t, body, "There is nothing to show yet.")
	assert.NotContains(t, body, "Here are some ways")
}
