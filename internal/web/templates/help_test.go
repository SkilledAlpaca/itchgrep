package templates

import (
	"html"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearchBarOffersHelpAsALinkAndAButton(t *testing.T) {
	body := render(t, SearchBar(Filters{}))

	assert.Contains(t, body, `<a class="search-help no-app" href="/about#about-search" aria-label="How to search"`, "without scripting the ? is a link to the Search section of About")
	assert.Contains(t, body, `<button type="button" class="search-help js-only" data-help-open aria-haspopup="dialog" aria-label="How to search" title="How to search (Shift + /)">`)
	assert.Contains(t, body, `data-hint="Search, or type # for tags"`)
	assert.Contains(t, body, `placeholder="Search, or type # for tags"`)
	assert.Contains(t, body, `aria-label="Search games and assets, or type # to find a tag"`, "the box keeps its one accessible name")
	assert.Less(t, strings.Index(body, `class="search-clear"`), strings.Index(body, `class="search-help no-app"`), "the clear button comes first, the ? at the end")

	assert.NotRegexp(t, `\sstyle=`, body)
	assert.NotRegexp(t, `\son[a-z]+=`, body)
	assert.NotContains(t, body, "<script")
}

func TestHelpPopupHoldsTheFiveExamplesAndTheOffSwitch(t *testing.T) {
	body := render(t, SearchHelp())

	assert.Contains(t, body, `<dialog id="search-help" class="help" aria-labelledby="help-title" data-help>`)
	assert.Contains(t, body, `<h2 id="help-title">How to Search</h2>`)
	assert.Contains(t, body, "Choose an example to try it.")
	assert.Contains(t, body, `data-help-close aria-label="Close"`)
	assert.Contains(t, body, `<input type="checkbox" data-help-shortcut checked> Use both keyboard shortcuts`)
	assert.Contains(t, body, `<li><kbd>Shift</kbd> + <kbd>/</kbd> opens this popup.</li>`)
	assert.Contains(t, body, `<li><kbd data-mod-key>Ctrl</kbd> + <kbd>F</kbd> goes to the search box. Press again to find on the page.</li>`)
	assert.Contains(t, body, `<a href="/help">Read the full guide</a>`, "the popup is the short guide; the long one is a page")

	queries := regexp.MustCompile(`data-help-q="([^"]*)"`).FindAllStringSubmatch(body, -1)
	var got []string
	for _, m := range queries {
		got = append(got, html.UnescapeString(m[1]))
	}
	assert.Equal(t, []string{"knight", `"dark fantasy"`, "#pixel art", "-#horror", "knight #pixel art -#horror"}, got)

	assert.Contains(t, body, "Combines them. You can use up to four of each kind of tag.", "the limit comes from MaxTags and MaxNotTags")
	for _, say := range []string{
		"Matches titles, authors, descriptions, and tags. Small typos are fine.",
		"Finds that exact phrase.",
		"Shows only listings with that tag. Pick from the list as you type.",
		"Hides listings with that tag.",
	} {
		assert.Contains(t, body, say)
	}
	assert.NotRegexp(t, `\sstyle=`, body)
	assert.NotRegexp(t, `\son[a-z]+=`, body)
}

func TestHelpLimitSentenceFollowsTheConstants(t *testing.T) {
	assert.Equal(t, "You can use up to four of each kind of tag.", helpLimitSentence())
}

func TestHelpShortcutKeyMatchesAppJS(t *testing.T) {
	src, err := os.ReadFile("../static/app.js")
	require.NoError(t, err)
	assert.Contains(t, string(src), "var HELP_KEY = '"+HelpShortcutKey+"';")
}

func TestTypingHintExamplesAreTheApprovedFive(t *testing.T) {
	src, err := os.ReadFile("../static/app.js")
	require.NoError(t, err)
	assert.Contains(t, string(src), `var HINT_EXAMPLES = ['tileset 16x16', '#pixel art', 'knight -#horror', '"dark fantasy"', '#low poly'];`)
}

func TestFindShortcutIsWiredInAppJS(t *testing.T) {
	src, err := os.ReadFile("../static/app.js")
	require.NoError(t, err)
	js := string(src)
	assert.Contains(t, js, "function isFindKey(e)")
	assert.Contains(t, js, "'Control+F'")
	assert.Contains(t, js, "'Meta+F'")

	body := render(t, SearchBar(Filters{}))
	assert.NotContains(t, body, "aria-keyshortcuts", "without scripting there is no shortcut to announce; app.js sets it")
}
