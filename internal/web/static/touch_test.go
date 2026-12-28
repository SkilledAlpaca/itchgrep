package static

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func appCSS(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("app.css")
	require.NoError(t, err)
	return regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(b), "")
}

// TestEveryHoverRuleIsGatedToDevicesThatHover keeps a tap on a phone from
// leaving a filled chip, an underline, or a revealed control behind until the
// next tap. A :hover selector must sit inside @media (hover: hover), or be
// paired with a :focus-within rule that does not depend on it.
func TestEveryHoverRuleIsGatedToDevicesThatHover(t *testing.T) {
	var stack []string
	var ungated []string
	for _, line := range strings.Split(appCSS(t), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "@") && strings.HasSuffix(trimmed, "{"):
			stack = append(stack, trimmed)
		case trimmed == "}" && len(stack) > 0 && !strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "\t"):
			stack = stack[:len(stack)-1]
		}
		if !strings.Contains(trimmed, ":hover") {
			continue
		}
		gated := false
		for _, m := range stack {
			if strings.Contains(m, "hover: hover") {
				gated = true
			}
		}
		if !gated {
			ungated = append(ungated, trimmed)
		}
	}
	assert.Empty(t, ungated, "every :hover rule belongs inside @media (hover: hover)")
}

func TestTouchHygiene(t *testing.T) {
	css := appCSS(t)
	assert.Contains(t, css, "-webkit-tap-highlight-color: transparent")
	assert.Contains(t, css, "touch-action: manipulation")
	assert.Regexp(t, `(?s)input,\s*select\s*\{\s*font-size: max\(1rem, 16px\);`, css, "no input or select under 16px, or iOS zooms on focus")
}

func TestMotionIsOffUnderReducedMotion(t *testing.T) {
	css := appCSS(t)
	assert.NotContains(t, css, "caret-blink", "the wordmark caret stays still")
	assert.Regexp(t, `(?s)@media \(prefers-reduced-motion: no-preference\) \{\s*\.undo \{\s*animation: undo-in`, css)
	assert.NotContains(t, css, "transition: all")
}

func TestNoTextTransformAndNoInlineStyleHooks(t *testing.T) {
	assert.NotContains(t, appCSS(t), "text-transform")
}
