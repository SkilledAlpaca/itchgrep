package web

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The scripts have no test runner of their own, so these check that the fixes
// are still in the source. The behavior was checked in a headless browser.

func TestRefusedStorageIsNotReportedAsFull(t *testing.T) {
	coll := staticText(t, "collections.js")
	assert.NotContains(t, coll, "TEXT.full }", "a failed read-back names its cause")
	assert.NotContains(t, coll, "fail(TEXT.full)")
	assert.Contains(t, coll, "saveFailureText()")
	assert.Contains(t, coll, "window.itchgrepSaveFailed")

	app := staticText(t, "app.js")
	assert.Contains(t, app, "if (!isGameSaved(id)) {\n\t\t\tmarkSaveButton(btn, false);", "a star that kept nothing stays off")
}

func TestNamesKeepJoinersBetweenCharacters(t *testing.T) {
	coll := staticText(t, "collections.js")
	controls := coll[strings.Index(coll, "var CONTROLS"):]
	controls = controls[:strings.Index(controls, "\n")]
	assert.NotContains(t, controls, `\u200b-\u200f`, "the joiner is not swept up with the other controls")
	assert.Contains(t, controls, `\u200e\u200f`)
	assert.Contains(t, coll, "cleanName(name) !== name", "the share link check is the same cleaning")
}

func TestPanelsCloseOnEscapeAndOutsideClick(t *testing.T) {
	app := staticText(t, "app.js")
	for _, want := range []string{"function closeOpenPanels", "htmx:afterSettle", "e.key !== 'Escape'", "tog.focus()"} {
		assert.Contains(t, app, want)
	}
	coll := staticText(t, "collections.js")
	assert.Contains(t, coll, "function closeSharePanel(returnFocus)")
	assert.Contains(t, coll, "closeForm($(forms.rename), false)")
}

func TestStylesheetLayoutFixes(t *testing.T) {
	css := staticText(t, "app.css")
	assert.Contains(t, css, "html.js .catalog-tabs:not(.is-open) .cat-extra:not(.is-active)", "a closed More menu still shows the active category")
	assert.Contains(t, css, "(hover: hover) and (pointer: fine) and (min-width: 41em)", "the Similar pill floats over the cover only where there is room")
	assert.Contains(t, css, ".history-table tbody th a {", "table links are 24px targets")
	assert.Contains(t, css, ".collect-menu .cm-name {", "collection names wrap in the menu")
}
