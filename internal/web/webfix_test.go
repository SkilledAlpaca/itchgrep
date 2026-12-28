package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itchgrep/internal/web/static"
)

func staticText(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(static.FS, name)
	require.NoError(t, err)
	return string(b)
}

func TestHtmxGivesUpOnAHungRequestAfterTwentySeconds(t *testing.T) {
	r, _ := newTestRouter()
	body := get(t, r, "/").Body.String()
	assert.Contains(t, body, `name="htmx-config" content='{"includeIndicatorStyles":false,"timeout":20000}'`)
}

func TestAppJsEndsByMarkingItselfStartedAndWidthJsFallsBack(t *testing.T) {
	app := strings.TrimRight(staticText(t, "app.js"), "\n")
	assert.True(t, strings.HasSuffix(app, "document.documentElement.classList.add('js-ready');"), "the marker is the last statement, so an error earlier leaves it off")
	assert.Equal(t, 1, strings.Count(app, "js-ready"+"')"), "set once")

	width := staticText(t, "width.js")
	assert.Contains(t, width, "addEventListener('load'")
	assert.Contains(t, width, "classList.add('js-late')")
}

func TestStylesheetTiesScriptOnlyControlsToTheStartedScript(t *testing.T) {
	css := staticText(t, "app.css")
	for _, rule := range []string{
		"html.js:not(.js-ready) .js-only {\n  visibility: hidden;",
		"html.js-late .js-only {\n  display: none;",
		"html.js:not(.js-late) .no-app {\n  display: none;",
		"@media print {",
	} {
		assert.Contains(t, css, rule)
	}
	reduce := regexp.MustCompile(`(?s)@media \(prefers-reduced-motion: reduce\) \{\s*\.results-region,\s*\.results-region\[aria-busy="true"\]`)
	assert.Regexp(t, reduce, css, "the results region has no transition left under reduced motion")
}

func TestFailedRequestsAreReportedAndRepeatable(t *testing.T) {
	app := staticText(t, "app.js")
	for _, want := range []string{"htmx:responseError", "htmx:sendError", "htmx:timeout", "data-req-error", "Wait a moment", "Try again", "htmx:beforeHistoryUpdate", "update.type = 'replace'"} {
		assert.Contains(t, app, want)
	}
	assert.NotContains(t, app, "htmx:sendAbort", "a request replaced by a newer one is not a failure")
}
