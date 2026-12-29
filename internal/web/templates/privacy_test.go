package templates

import (
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The policy states what the code does, so a change that makes a sentence
// untrue has to fail something here.
func TestPrivacyPolicyMatchesTheSite(t *testing.T) {
	html := render(t, Privacy())
	for _, want := range []string{
		"no accounts, no ads, and no cookies of its own",
		"The words you search for are never logged, but the tags and filters you choose can be.",
		"a shortened IP address",
		"Searching needs JavaScript, because Cloudflare checks search pages for bots, but tag pages work without it.",
		"it sets a cookie to remember that you passed",
		`Last updated <time datetime="` + PrivacyUpdatedISO + `">` + PrivacyUpdated + "</time>",
		`Questions? Email <a href="mailto:` + ContactEmail + `">`,
	} {
		assert.Contains(t, html, want)
	}

	iso, err := time.Parse("2006-01-02", PrivacyUpdatedISO)
	require.NoError(t, err)
	assert.Equal(t, PrivacyUpdated, iso.Format("January 2, 2006"), "both dates are the same day")

	conf, err := os.ReadFile("../../../scripts/itchgrep-logrotate.conf")
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^\s+daily$`, string(conf))
	assert.Regexp(t, `(?m)^\s+rotate 30$`, string(conf), "the policy says about a month")

	csp, err := os.ReadFile("../secheaders.go")
	require.NoError(t, err)
	hosts := map[string]bool{}
	for _, h := range regexp.MustCompile(`https://[a-z.]+`).FindAllString(string(csp), -1) {
		hosts[h] = true
	}
	assert.Equal(t, map[string]bool{
		"https://img.itch.zone":                 true,
		"https://static.cloudflareinsights.com": true,
		"https://cloudflareinsights.com":        true,
	}, hosts, "another company's host needs a sentence in the policy")
}
