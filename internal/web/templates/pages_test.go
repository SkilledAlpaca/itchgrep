package templates

import (
	"strings"
	"testing"
	"time"

	"itchgrep/internal/metrics"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
)

func TestPageTitlesNameTheSiteInLowercase(t *testing.T) {
	assert.Equal(t, "itchgrep — Search itch.io Games and Game Assets", PageTitle(Filters{}, ""))
	assert.Equal(t, "pixel art — itchgrep", PageTitle(Filters{Query: "pixel art"}, ""))
	assert.NotContains(t, NewOpenSearch().ShortName, "ITCH")
	assert.Equal(t, "itchgrep — New Assets", feedTitle(Filters{}, "", nil))
}

func TestAboutIsShortAndCurrent(t *testing.T) {
	html := render(t, About(Freshness{}, Coverage{}))

	for _, stale := range []string{"7,200", "sidebar", "every game and asset", "most popular games", "conforms to", "Disclaimer"} {
		assert.NotContains(t, html, stale)
	}
	assert.Contains(t, html, "Games are still being added")
	assert.Contains(t, html, "games and game assets")
	assert.Less(t, len(strings.Fields(stripTags(html))), 420, "About stays a short page")

	for _, kept := range []string{AuthorURL, UpstreamURL, SourceURL, "winterveil.itch.io", "Claude Code", "GNU GPL v3", "isn’t involved in it"} {
		assert.Contains(t, html, kept)
	}
	credit := html[strings.Index(html, ">Credit</h2>"):]
	assert.Less(t, strings.Index(html, "Privacy"), strings.Index(html, ">Credit</h2>"), "the credit is the last section, not the lead")
	assert.Contains(t, credit, "winterveil")
}

func TestAboutCarriesThePrivacyNote(t *testing.T) {
	html := render(t, About(Freshness{}, Coverage{}))
	privacy := html[strings.Index(html, `id="privacy"`):strings.Index(html, "Accessibility")]
	assert.Contains(t, privacy, "never logged")
	assert.Contains(t, privacy, `href="/privacy"`)

	policy := render(t, Privacy())
	assert.Contains(t, policy, "are stored in your browser")
	assert.Contains(t, policy, "sends nothing to itchgrep")
	assert.Contains(t, policy, "Cloudflare")
	assert.Contains(t, policy, "hosts the cover images")
}

func TestAccessibilityIsNotOverclaimedAnywhere(t *testing.T) {
	for name, html := range map[string]string{
		"about":  render(t, About(Freshness{}, Coverage{})),
		"footer": render(t, Footer(Shell{})),
	} {
		assert.NotRegexp(t, `(?i)\bconforms\b`, html, name)
	}
}

func TestSavedPageHasTheUndoBarInALiveRegion(t *testing.T) {
	html := render(t, SavedPage())
	assert.Contains(t, html, `<div class="undo-live" role="status"><div id="saved-undo" class="undo" hidden>`,
		"the live region exists before it has content, so the removal is announced")
	assert.Contains(t, html, `<button type="button" class="btn sm undo-button" data-undo>Undo</button>`)
	assert.Less(t, strings.Index(html, `id="saved-undo"`), strings.Index(html, `data-saved-grid`),
		"Undo comes before the list in the tab order")
	assert.Contains(t, html, "are kept in this browser")
	assert.Contains(t, html, `data-role="saved"`)
	assert.Contains(t, html, `data-role="price-note">when saved<`)
}

func TestErrorPagesPointBackToSearch(t *testing.T) {
	assert.Contains(t, render(t, Error404()), `href="/"`)
	assert.Contains(t, render(t, BadPage("/?q=a")), `href="/?q=a"`)
	assert.Contains(t, render(t, TooManyRequests()), `href="/"`)
}

func TestNewPageNamesAssetsOnlyAndNeverACrawlTime(t *testing.T) {
	html := render(t, ArrivalsPage([]models.Asset{{GameId: "1", Title: "A", FirstSeen: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}}, sampleResults().Rates, NewExplicit{}, false))
	assert.Contains(t, html, "lists assets only, not games")
	assert.NotContains(t, html, "latest crawl")
	assert.NotContains(t, html, "ago")
}

func TestStatsPageHasOneDisclosureForHistoryAndNoRouteInternals(t *testing.T) {
	var recs []models.CrawlRecord
	for i := 0; i < 8; i++ {
		recs = append(recs, models.CrawlRecord{When: time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC), Indexed: int64(10 + i)})
	}
	html := render(t, StatsPage(NewTraffic(metrics.Snapshot{}, now), NewHistory(recs), Coverage{}, Freshness{}))
	assert.Equal(t, 1, strings.Count(html, `<details class="history-more">`))
	assert.NotContains(t, html, "Results fragment")
}

func stripTags(html string) string {
	var b strings.Builder
	in := false
	for _, r := range html {
		switch {
		case r == '<':
			in = true
			b.WriteRune(' ')
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}
