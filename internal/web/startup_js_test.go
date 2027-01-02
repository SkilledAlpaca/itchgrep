package web

import (
	"testing"

	"itchgrep/internal/web/static"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Start-up costs on a slow phone are measured in milliseconds, so the script
// is held to a few rules that keep the first paint cheap. The tests read the
// source because CI has no JavaScript runtime.

func TestAppJSSchedulesTheTopButtonAtStartUp(t *testing.T) {
	js, err := static.FS.ReadFile("app.js")
	require.NoError(t, err)
	assert.Contains(t, string(js), "window.addEventListener('pageshow', scheduleTop);")
	assert.Contains(t, string(js), "document.addEventListener('DOMContentLoaded', scheduleTop);")
	assert.NotContains(t, string(js), "addEventListener('pageshow', updateTop)")
	assert.NotContains(t, string(js), "addEventListener('DOMContentLoaded', updateTop)")
}

func TestAppJSBuildsNoLocaleFormatter(t *testing.T) {
	js, err := static.FS.ReadFile("app.js")
	require.NoError(t, err)
	assert.NotContains(t, string(js), "toLocaleString", "an Intl formatter costs 44 to 57 ms to build on a slow phone; use withCommas")
	assert.Contains(t, string(js), `replace(/(\d)(?=(\d{3})+$)/g, '$1,')`)
}
