package templates

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestResultStatusNeverDoublesAPeriod(t *testing.T) {
	r := sampleResults()
	r.AnyWordFallback = true
	r.Notes = []string{"No tag is called \u201c#a\u201d.", "No tag is called \u201c#b\u201d."}
	f := Filters{}.WithTag("a").WithTag("b").WithTag("c").WithTag("d")
	status := resultStatus(f, r)
	assert.NotContains(t, status, "..")
	assert.Contains(t, status, "Tag limit reached. No tag is called")
	assert.Contains(t, status, "match any word. Tag limit reached.")

	assert.Equal(t, "3 results. More.", addSentence("3 results", "More."))
	assert.Equal(t, "3 results. More.", addSentence("3 results.", "More."))
}

func TestScriptOnlyControlsCarryTheScriptOnlyClass(t *testing.T) {
	card := render(t, AssetCard(Filters{}, sampleResults().Assets[0], sampleResults().Rates))
	assert.Contains(t, card, `class="asset-save js-only"`, "without scripting the save star would do nothing")

	saved := render(t, SavedPage())
	assert.Contains(t, saved, `class="asset-save js-only"`)

	header := render(t, Header(Shell{}))
	assert.Contains(t, header, `class="width-toggle js-only"`)
}

func TestFallbacksAreHiddenByTheStartedScriptNotByTheJsClass(t *testing.T) {
	r := sampleResults()
	r.HasRecency = true
	r.HasPriceBands = true
	html := render(t, ResultsRegion(Filters{Query: "x"}, r))
	assert.Equal(t, 3, strings.Count(html, `class="btn alt sm no-app">Apply</button>`), "price, sort and currency each keep a visible Apply for a page whose script did not start")
	assert.NotContains(t, html, "<noscript>", "a noscript button is hidden whenever scripting is on, even when app.js never ran")
}

func TestDatesThatAppJsRewritesAreMarked(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	f := NewFreshness(time.Date(2026, 12, 28, 3, 36, 37, 0, time.UTC), now, 7*24*time.Hour)
	header := render(t, Header(Shell{Age: f}))
	assert.Contains(t, header, `<time datetime="2026-12-28T03:36:37Z" data-local-date>Dec 28, 2026</time>`)
	note := render(t, Disclaimer(Shell{Age: f}))
	assert.Equal(t, 2, strings.Count(note, "data-local-date"), "Updated and Next update")
}

func TestDisclaimerIsInsideALandmarkWithoutAnExtraRole(t *testing.T) {
	html := render(t, Disclaimer(Shell{}))
	assert.True(t, strings.HasPrefix(strings.TrimSpace(html), `<aside class="note" aria-label="About this index">`), html)
	assert.True(t, strings.HasSuffix(strings.TrimSpace(html), `</aside>`))
	assert.NotContains(t, html, `role=`, "an aside is already the landmark; a role would replace it")
}
