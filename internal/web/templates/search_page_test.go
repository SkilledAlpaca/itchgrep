package templates

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/metrics"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/a-h/templ"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mixedResults() Results {
	r := sampleResults()
	r.HasGames = true
	r.Assets = append(r.Assets, models.Asset{GameId: "9", Title: "Dungeon Tale", Author: "cy", Link: "https://c.itch.io/d",
		Kind: models.KindGames, Genre: "Visual Novel", Tags: []string{"story"}})
	r.Total = 3
	return r
}

func TestCatalogTabsNeedGamesToBePresent(t *testing.T) {
	// The tabs depend on games actually being in the index.
	r := sampleResults()
	assert.NotContains(t, render(t, ResultsRegion(Filters{}, r)), `aria-label="Catalog"`)

	r = mixedResults()
	html := render(t, ResultsRegion(Filters{}, r))
	require.Contains(t, html, `aria-label="Catalog"`)
	for _, label := range []string{">All<", ">Assets<", ">Games<"} {
		assert.Contains(t, html, label)
	}
}

func TestCatalogTabAllIsAnExplicitSelectedChoice(t *testing.T) {
	r := mixedResults()
	html := render(t, ResultsRegion(Filters{}, r))
	assert.Regexp(t, regexp.MustCompile(`aria-current="true"[^>]*>All<|>All<`), html)
	assert.Regexp(t, `(?s)class="[^"]*is-active[^"]*"[^>]*aria-current="true"[^>]*>All<`, html, "All is selected when nothing is chosen")

	games := render(t, ResultsRegion(Filters{Kind: models.KindGames}, r))
	assert.Regexp(t, `(?s)is-active[^>]*aria-current="true"[^>]*>Games<`, games)
	assert.NotRegexp(t, `(?s)is-active[^>]*aria-current="true"[^>]*>All<`, games)
	assert.Contains(t, games, `href="/"`, "All links back to the unfiltered address")
}

func TestCountsNameTheRightNoun(t *testing.T) {
	r := mixedResults()
	assert.Equal(t, "3 results", resultSummary(Filters{}, r), "assets and games mixed")
	assert.Equal(t, "3 games", resultSummary(Filters{Kind: models.KindGames}, r))
	assert.Equal(t, "3 assets", resultSummary(Filters{Kind: models.KindAssets}, r))
	r.Total = 1
	assert.Equal(t, "1 result", resultSummary(Filters{}, r))
	pre := sampleResults()
	assert.Equal(t, "2 assets", resultSummary(Filters{}, pre), "no games in the index: assets")
}

func TestTheSearchedQueryIsNamedInTheHeadingNotInAChip(t *testing.T) {
	r := sampleResults()
	html := render(t, ResultsRegion(Filters{Query: "pixel art"}, r))
	assert.Regexp(t, `(?s)<h2 id="results"[^>]*>.*2 assets.*“pixel art”`, html)
	assert.NotContains(t, html, "is-query")
	assert.NotContains(t, html, "tags-active", "a query alone is not a removable filter")
}

func TestOneFilterRowOfTabsAndTwoSelects(t *testing.T) {
	r := mixedResults()
	r.HasRecency = true
	html := render(t, ResultsRegion(Filters{Query: "x"}, r))
	assert.Contains(t, html, `<select id="price-select" name="price"`)
	assert.Contains(t, html, `<select id="sort-select" name="sort"`)
	assert.Contains(t, html, `>Price<`)
	assert.Contains(t, html, `>Sort<`)
	assert.Contains(t, html, `class="btn alt sm no-app">Apply</button>`, "Apply is there for scripting off, and for a page whose script did not start")
	assert.Contains(t, html, `data-autosubmit`)
	assert.NotContains(t, html, `class="segment`)
	assert.Contains(t, html, "Recently added")

	games := render(t, ResultsRegion(Filters{Query: "x", Kind: models.KindGames}, r))
	assert.NotContains(t, games, "Recently added", "games carry no recency rank")
}

func TestFilterGroupsAreLabeled(t *testing.T) {
	r := mixedResults()
	html := render(t, ResultsRegion(Filters{}, r))
	for _, label := range []string{"Catalog", "Price", "Sort", "Tags", "Currency"} {
		assert.Contains(t, html, label)
	}
}

func TestNoResultsKeepsOnlyTheHeadingAndAnEmptyState(t *testing.T) {
	r := Results{Page: 1}
	html := render(t, ResultsRegion(Filters{Query: "zzqx"}, r))
	assert.Contains(t, html, `<h2 id="results"`)
	assert.Contains(t, html, "Check the spelling")
	assert.Contains(t, html, "Browse assets")
	assert.Contains(t, html, "See new arrivals")
	assert.NotContains(t, html, "index-note", "the index line lives in the disclaimer panel, not in the results")
	for _, gone := range []string{"facets", "filter-form", "currency", "catalog-tabs", "No tags to narrow by"} {
		assert.NotContains(t, html, gone)
	}
	assert.Equal(t, 1, strings.Count(html, "<h2"))
}

func TestLoadMoreCountsFromThePageSizeNotFromTheRecordsThatCameBack(t *testing.T) {
	r := sampleResults()
	r.Total = 100
	r.HasMore = true
	r.PageSize = 36
	assert.Contains(t, render(t, AssetPage(Filters{}, r)), "Showing 36 of 100", "two records came back, 34 were left out as damaged")
}

func TestNoResultsWithFiltersKeepsTheAndExplanation(t *testing.T) {
	html := render(t, ResultsRegion(Filters{Query: "x", Tags: []string{"a", "b"}}, Results{Page: 1}))
	assert.Contains(t, html, "Every filter narrows the results")
	assert.Contains(t, html, "Clear filters")
}

func TestLoadMoreShowsProgressAndTheEndMarkerIsRenderedOnce(t *testing.T) {
	r := sampleResults()
	r.Total = 5
	r.HasMore = true
	html := render(t, AssetPage(Filters{}, r))
	assert.Contains(t, html, "Showing 2 of 5")
	assert.NotContains(t, html, "End of results")

	r.HasMore = false
	r.Page = 3
	last := render(t, AssetPage(Filters{}, r))
	assert.Equal(t, 1, strings.Count(last, "End of results"))
	assert.Contains(t, last, "End of results · 5 assets")
}

func TestTheStatusSentenceUsesAbsoluteDatesAndPlainCoverage(t *testing.T) {
	updated := time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)
	age := freshAt(updated, 7*24*time.Hour)
	cov := NewCoverage(models.Stats{Indexed: 83, Catalog: 100, GamesIndexed: 180000})
	html := render(t, IndexNote(age, cov))
	assert.Contains(t, html, "83% of itch.io’s assets indexed")
	assert.Contains(t, html, cov.GamesLabel())
	assert.NotContains(t, html, "Nov 12, 2026", "the date of the last update is in the header")
	assert.NotContains(t, html, "Updated")
	assert.Contains(t, html, "Nov 19, 2026")
	assert.Contains(t, html, "83% of itch.io’s assets indexed, plus "+cov.GamesLabel()+". Next update about")
	assert.NotContains(t, html, "indexable")
	assert.NotContains(t, html, "ago")
	assert.NotContains(t, html, `title=`, "nothing is carried by a tooltip alone")

	assert.NotContains(t, render(t, IndexNote(age, NewCoverage(models.Stats{Indexed: 83, Catalog: 100}))), "games")
	assert.Empty(t, strings.TrimSpace(render(t, IndexNote(Freshness{}, cov))))
}

func freshAt(updated time.Time, every time.Duration) Freshness {
	return NewFreshness(updated, updated.Add(2*time.Hour), every)
}

func TestTheSearchButtonKeepsItsSizeWhileSearching(t *testing.T) {
	html := render(t, SearchBar(Filters{}))
	assert.Regexp(t, `(?s)<button type="submit" class="btn search-go"><span class="btn-label">Search</span><span class="spinner"`, html)
	assert.Contains(t, html, `data-search-clear`)
	idx := render(t, Index(Filters{}, sampleResults()))
	assert.Contains(t, idx, `hx-indicator=".searchbar .spinner"`)
}

func TestOneHeaderWithTheWordmarkNavAndToggle(t *testing.T) {
	html := render(t, Header(Shell{Current: PageNew}))
	assert.Equal(t, 1, strings.Count(html, `class="site-head`))
	assert.Contains(t, html, `id="theme-toggle"`)
	assert.NotContains(t, html, "Search itch.io by text", "the header carries no tagline")
	assert.Contains(t, html, `<a href="/new" aria-current="page">New</a>`)
	for _, gone := range []string{"originally created", "strip-brand", "masthead"} {
		assert.NotContains(t, html, gone)
	}
}

func TestPricesAreWrittenOneWay(t *testing.T) {
	rates := money.Fallback()
	rates.PerEUR["IDR"] = 18500
	asset := func(price string, pwyw bool) models.Asset { return models.Asset{Price: price, PayWhatYouWant: pwyw} }

	assert.Equal(t, "Free", priceLabel(Filters{}, asset("", false), rates))
	assert.Equal(t, "Name your price", priceLabel(Filters{}, asset("", true), rates))
	assert.Equal(t, "Name your price", priceLabel(Filters{}, asset("$0", true), rates), "a zero minimum is not “$0+”")
	assert.Equal(t, "$4.95", priceLabel(Filters{}, asset("$4.95", false), rates))
	assert.Equal(t, "€9.99", priceLabel(Filters{}, asset("9.99€", false), rates))
	assert.Equal(t, "€10+", priceLabel(Filters{}, asset("10€ ", true), rates))
	assert.Equal(t, "¥500", priceLabel(Filters{}, asset("¥500", false), rates))
	assert.Equal(t, "mystery", priceLabel(Filters{}, asset("mystery", false), rates), "an unreadable price is shown as written")

	long := regexp.MustCompile(`\d{4,}\.\d`)
	conv := priceLabel(Filters{Currency: "IDR"}, asset("$2.99", true), rates)
	assert.True(t, strings.HasPrefix(conv, "≈ IDR "), conv)
	assert.True(t, strings.HasSuffix(conv, "+"), conv)
	assert.NotRegexp(t, long, conv)
	assert.Equal(t, "listed $2.99+", listedLabel(Filters{Currency: "IDR"}, asset("$2.99", true), rates))
	assert.Empty(t, listedLabel(Filters{}, asset("$2.99", false), rates))
}

func TestTagPageNamesItsTag(t *testing.T) {
	r := sampleResults()
	r.TagPage = "pixel-art"
	f := Filters{Tags: []string{"pixel-art"}}
	html := render(t, Index(f, r))
	assert.Equal(t, 1, strings.Count(html, "<h1"), "one h1 on the tag page")
	assert.Regexp(t, `(?s)<h1[^>]*>Pixel art</h1>`, html)
	assert.Contains(t, html, "Related Tags")
}

func TestHomeHasNoHeroAndOpensWithAPopularHeading(t *testing.T) {
	html := render(t, Index(Filters{}, sampleResults()))
	for _, gone := range []string{"hero", "Find It by What It", "hero-example", "Filters<", "facets"} {
		assert.NotContains(t, html, gone)
	}
	assert.Contains(t, html, `class="search-page is-home"`)
	assert.Regexp(t, `(?s)<h2 id="results"[^>]*>\s*Popular\s*</h2>`, html)
	assert.Contains(t, html, `placeholder="Search, or type # for tags"`)
	assert.Contains(t, html, `aria-describedby="search-hint"`)
	assert.Contains(t, html, `id="search-hint"`)

	other := render(t, Index(Filters{Query: "x"}, sampleResults()))
	assert.NotContains(t, other, "is-home")
}

func TestFooterHasTheLockupLinksAndCredit(t *testing.T) {
	html := render(t, Footer(Shell{}))
	assert.Contains(t, html, "Fleece<span class=\"forge\">Forge</span>")
	assert.Contains(t, html, "Small studio. Big imagination.")
	assert.Contains(t, html, "Originally created by")
	assert.Contains(t, html, "forked and hosted by")
	assert.Contains(t, html, AuthorURL)
	assert.Contains(t, html, FleeceForgeURL)
	assert.NotContains(t, html, "Powered by")
	for _, label := range []string{">Stats<", ">Privacy<", "Accessibility", "Source (GPLv3)"} {
		assert.Contains(t, html, label)
	}
	assert.Contains(t, render(t, Footer(Shell{Current: PageStats})), `href="/stats" aria-current="page"`)
	assert.Contains(t, render(t, Footer(Shell{Current: PagePrivacy})), `href="/privacy" aria-current="page"`)
}

func TestDisclaimerSaysWhatItchgrepIsAndIsNot(t *testing.T) {
	html := render(t, Disclaimer(Shell{}))
	assert.Contains(t, html, `class="note"`)
	assert.Contains(t, html, "itchgrep is an independent search index, not affiliated with itch.io. Creators host, price, and manage their listings on itch.io; itchgrep does not sell or review them. A listing removed from itch.io can still appear here until the next update.")
	assert.Contains(t, html, `aria-hidden="true"`, "the icon is decoration")
	assert.NotContains(t, html, "<script")
}

func TestGameCardSaysGameAndShowsItsGenreInText(t *testing.T) {
	game := models.Asset{GameId: "9", Title: "Dungeon Tale", Kind: models.KindGames, Genre: "Visual Novel",
		Link: "https://c.itch.io/d", Tags: []string{"story"}}
	mixed := render(t, AssetCard(Filters{}, game, money.Fallback()))
	assert.Regexp(t, `(?s)class="asset-eyebrow"><span class="asset-kind">Game<`, mixed)
	assert.Contains(t, mixed, `class="asset-genre">Visual Novel<`)

	gamesOnly := render(t, AssetCard(Filters{Kind: models.KindGames}, game, money.Fallback()))
	assert.Contains(t, gamesOnly, "asset-eyebrow visually-hidden", "on the Games tab the label stays for assistive technology only")

	asset := render(t, AssetCard(Filters{}, models.Asset{GameId: "1", Title: "Tiles", Link: "https://c.itch.io/d"}, money.Fallback()))
	assert.NotContains(t, asset, "asset-kind")
}

func TestCardsHaveACoverTheNameAnAuthorAndPriceLineAndNothingElse(t *testing.T) {
	a := models.Asset{GameId: "1", Title: "Tiles", Author: "ana", Link: "https://a.itch.io/t", Price: "$3",
		Description: "A long description", Tags: []string{"a", "b", "c", "d", "e"}}
	html := render(t, AssetCard(Filters{}, a, money.Fallback()))
	assert.Contains(t, html, `class="asset-cover"`, "the cover box exists without a thumbnail")
	assert.Contains(t, html, "No preview")
	assert.Contains(t, html, `class="asset-line"`)
	assert.Contains(t, html, "data-price=\"$3\"")
	assert.Contains(t, html, ">Similar<")
	for _, gone := range []string{`class="tag"`, "asset-tags", "asset-description", "A long description", "asset-foot"} {
		assert.NotContains(t, html, gone, "the card carries no tags or description")
	}
}

func TestLongNamesStayInsideTheActiveLine(t *testing.T) {
	html := render(t, ActiveFilters(Filters{Tags: []string{strings.Repeat("x", 64)}, Author: strings.Repeat("A", 80)}, ""))
	assert.Contains(t, html, `class="active-name"`)
}

func shellWithIndex(current Page) Shell {
	updated := time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)
	return Shell{
		Current:  current,
		Age:      freshAt(updated, 7*24*time.Hour),
		Coverage: NewCoverage(models.Stats{Indexed: 83, Catalog: 100, GamesIndexed: 180000}),
	}
}

func TestEveryPageCarriesTheIndexLineOnceAboveTheDisclaimerText(t *testing.T) {
	for name, page := range map[string]templ.Component{
		"home":    ResultsRegion(Filters{}, sampleResults()),
		"results": ResultsRegion(Filters{Query: "x"}, sampleResults()),
		"empty":   ResultsRegion(Filters{Query: "zzqx"}, Results{Page: 1}),
		"saved":   SavedPage(),
		"new":     ArrivalsPage(nil, sampleResults().Rates, NewExplicit{}, false),
	} {
		current := PageSearch
		switch name {
		case "saved":
			current = PageSaved
		case "new":
			current = PageNew
		}
		html := render(t, Layout("T", shellWithIndex(current), page))
		assert.Equal(t, 1, strings.Count(html, `class="index-note`), name+": the line appears once")
		assert.Contains(t, html, "83% of itch.io’s assets indexed, plus 180,000 games", name)
		note := html[strings.Index(html, `class="note"`):]
		assert.Less(t, strings.Index(note, "index-note"), strings.Index(note, "itchgrep is an independent search index"), name+": above the disclaimer text")
	}
}

func TestStatsTrendsAboutAndTheNotFoundPageLeaveOutTheIndexLine(t *testing.T) {
	about := shellWithIndex(PageAbout)
	trends := shellWithIndex(PageTrends)
	notFound := shellWithIndex("")
	notFound.NotFound = true
	for name, html := range map[string]string{
		"about":     render(t, Layout("T", about, About(about.Age, about.Coverage))),
		"trends":    render(t, Layout("T", trends, Error404())),
		"not found": render(t, Layout("T", notFound, Error404())),
	} {
		panel := html[strings.Index(html, `class="note"`):]
		assert.NotContains(t, panel, "index-note", name)
		assert.Contains(t, panel, "itchgrep is an independent search index", name)
	}
}

func TestStatsKeepsItsDatesUnderTheTitleAndNotInThePanel(t *testing.T) {
	sh := shellWithIndex(PageStats)
	html := render(t, Layout("T", sh, StatsPage(NewTraffic(metrics.Snapshot{}, now), History{}, Coverage{}, sh.Age)))
	assert.Equal(t, 1, strings.Count(html, `class="index-note`))
	assert.Less(t, strings.Index(html, `class="index-note`), strings.Index(html, `class="note"`), "the dates are under the title, not in the panel")
	assert.NotContains(t, html[strings.Index(html, `class="note"`):], "index-note")
}

func TestPanelStandsAloneWithoutData(t *testing.T) {
	for name, sh := range map[string]Shell{"not found": {NotFound: true}, "loading": {Current: PageAbout}} {
		html := render(t, Layout("T", sh, Error404()))
		assert.NotContains(t, html, "index-note", name)
		assert.Contains(t, html, "itchgrep is an independent search index", name)
	}
}

func TestPanelKeepsTheTimeElementsAndTheStaleHook(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	old := NewFreshness(now.Add(-30*24*time.Hour), now, 7*24*time.Hour)
	html := render(t, Disclaimer(Shell{Age: old, Coverage: Coverage{}}))
	assert.NotContains(t, html, "Nov 20, 2026", "the last update's date is in the header, not repeated here")
	assert.Contains(t, html, `<time datetime="2026-11-27T12:00:00Z" data-local-date>Nov 27, 2026</time>`)
	assert.Contains(t, html, `data-stale-at=`)
	assert.Contains(t, html, "is-stale")
	assert.Contains(t, html, "The crawl may have stopped.")
}

func TestACappedListSaysWhyItStopsInsteadOfOfferingMore(t *testing.T) {
	r := sampleResults()
	r.Total = 112345
	r.ShownCap = 10000
	r.Page = 278
	html := render(t, AssetPage(Filters{Query: "pixel"}, r))
	assert.NotContains(t, html, "load-more", "no further page exists past the cap")
	assert.NotContains(t, html, "End of results")
	assert.Equal(t, 1, strings.Count(html, "Only the first 10,000 results are shown; adding a word or a tag narrows the search."))

	r.HasMore = true
	r.Page = 3
	html = render(t, AssetPage(Filters{Query: "pixel"}, r))
	assert.Contains(t, html, "load-more")
	assert.NotContains(t, html, "Only the first")

	r = sampleResults()
	r.Total = 9000
	r.ShownCap = 0
	assert.Contains(t, render(t, AssetPage(Filters{}, r)), "End of results", "a list under the cap ends as before")
}
