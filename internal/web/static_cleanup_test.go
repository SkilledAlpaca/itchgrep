package web

import (
	"strings"
	"testing"

	"itchgrep/internal/web/static"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintRulesNameClassesThePagesUse(t *testing.T) {
	css, err := static.FS.ReadFile("app.css")
	require.NoError(t, err)
	_, printRules, ok := strings.Cut(string(css), "@media print {")
	require.True(t, ok)
	assert.NotContains(t, string(css), ".arrivals-group", "no template emits it; the /new groups are .arrivals")
	assert.NotContains(t, string(css), ".active-filters", "no template emits it")
	assert.Contains(t, printRules, "\n  .arrivals,\n", "a /new group keeps together on paper")
}

func TestScriptsKeepNoDeadHelpers(t *testing.T) {
	js, err := static.FS.ReadFile("collections.js")
	require.NoError(t, err)
	assert.NotContains(t, string(js), "savedCount")
	app, err := static.FS.ReadFile("app.js")
	require.NoError(t, err)
	assert.NotContains(t, string(app), "'data-mode'", "nothing reads it")
}
