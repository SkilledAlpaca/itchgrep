package templates

import (
	"context"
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

func render(t *testing.T, c templ.Component) string {
	t.Helper()
	var sb strings.Builder
	require.NoError(t, c.Render(context.Background(), &sb))
	return sb.String()
}

func sampleResults() Results {
	return Results{
		Assets: []models.Asset{
			{GameId: "1", Title: "Pixel Tileset", Author: "ana", Link: "https://a.itch.io/t",
				Tags: []string{"2d", "pixel-art"}},
			{GameId: "2", Title: "Sprite Pack", Author: "bo", Link: "https://b.itch.io/s",
				Tags: []string{"2d"}, Price: "$4.95"},
		},
		Total: 2,
		Tags:  []models.Tag{{Slug: "2d", Count: 1740}, {Slug: "pixel-art", Count: 903}},
		Page:  1,
	}
}

func TestAttributionSurvivesOnEveryPage(t *testing.T) {
	// The masthead, the footer and the about page are the places a visitor is
	// told who wrote this and where to get the code. GPL-3.0 makes the source
	// link an obligation rather than a courtesy, and it is exactly the sort of
	// thing a later redesign drops without noticing. The footer carries the
	// credit and the source link, and About repeats both.
	for name, html := range map[string]string{
		"footer": render(t, Footer(Shell{})),
		"about":  render(t, About(Freshness{}, Coverage{})),
	} {
		assert.Contains(t, html, AuthorURL, name+" must credit the original author")
		assert.NotContains(t, html, "buymeacoffee", name+" no longer solicits donations")
	}
	for name, html := range map[string]string{
		"footer": render(t, Footer(Shell{})),
		"about":  render(t, About(Freshness{}, Coverage{})),
	} {
		assert.Contains(t, html, SourceURL, name+" must link the source it runs")
	}
	assert.Contains(t, render(t, Footer(Shell{})), "Source (GPLv3)")
}

func TestEmptyHistoryRendersNoSection(t *testing.T) {
	// A deploy before this feature shipped, or one with no crawl since, has
	// nothing recorded - the section must not appear at all rather than
	// appear with nothing in it.
	html := render(t, StatsPage(NewTraffic(metrics.Snapshot{}, time.Now()), History{}, Coverage{}, Freshness{}))

	assert.NotContains(t, html, "Recent Updates")
	assert.NotContains(t, html, "history-table")
}

func TestHistorySectionRendersRowsNewestFirstWithDeltas(t *testing.T) {
	history := NewHistory([]models.CrawlRecord{
		{When: time.Date(2026, 8, 20, 0, 0, 0, 0, time.UTC), Indexed: 95699, Catalog: 108000,
			DurationSeconds: 3600, Pages: 4000, SlicesDone: 300, SlicesPlanned: 320},
		{When: time.Date(2026, 8, 29, 0, 0, 0, 0, time.UTC), Indexed: 96903, Catalog: 108697,
			DurationSeconds: 3600 + 12*60, Pages: 4200, SlicesDone: 314, SlicesPlanned: 320, Resumed: true},
	})
	html := render(t, StatsPage(NewTraffic(metrics.Snapshot{}, time.Now()), history, Coverage{}, Freshness{}))

	assert.Contains(t, html, "Recent Updates")
	assert.Contains(t, html, `<th scope="row"><time datetime="2026-08-29T00:00:00Z" data-local-date>Aug 29, 2026</time></th><td class="num">96,903</td><td class="num">+1,204</td>`,
		"the newest crawl's delta is against the previous one")
	assert.Contains(t, html, "first recorded crawl",
		"the oldest row has nothing to diff against")
	assert.Contains(t, html, "resumed from checkpoint")

	html = html[strings.Index(html, "Recent Updates"):]
	newest := strings.Index(html, "Aug 29, 2026")
	oldest := strings.Index(html, "Aug 20, 2026")
	require.True(t, newest >= 0 && oldest >= 0 && newest < oldest,
		"newest row must render before the oldest")
}

func TestHistoryShowsFiveRecentRowsAndFoldsTheRestIntoOneDisclosure(t *testing.T) {
	var records []models.CrawlRecord
	for i := 0; i < 9; i++ {
		records = append(records, models.CrawlRecord{When: time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC), Indexed: int64(100 + i)})
	}
	html := render(t, StatsPage(NewTraffic(metrics.Snapshot{}, time.Now()), NewHistory(records), Coverage{}, Freshness{}))

	assert.Equal(t, 1, strings.Count(html, `<details class="history-more">`), "one disclosure for the rest")
	visible := html[strings.Index(html, "Recent Updates"):strings.Index(html, `<details class="history-more">`)]
	assert.Equal(t, 5, strings.Count(visible, `<th scope="row">`), "five recent rows before the disclosure")
	assert.Contains(t, visible, "Jan 9, 2026")
	assert.NotContains(t, visible, "Jan 4, 2026")
	folded := html[strings.Index(html, `<details class="history-more">`):]
	assert.Equal(t, 9, strings.Count(folded, `<th scope="row">`), "every update stays reachable")
	assert.Equal(t, "+1", NewHistory(records).Recent(5)[4].DeltaLabel(), "the fifth row still diffs against the sixth")
}

func TestHistoryShowsGamesCountPendingFailedAndOlderRecords(t *testing.T) {
	history := NewHistory([]models.CrawlRecord{
		{When: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), Indexed: 100},
		{When: time.Date(2026, 8, 8, 0, 0, 0, 0, time.UTC), Indexed: 110, GamesStatus: models.GamesStatusFresh, GamesIndexed: 180000},
		{When: time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC), Indexed: 120, GamesStatus: models.GamesStatusPending, GamesIndexed: 5},
		{When: time.Date(2026, 8, 22, 0, 0, 0, 0, time.UTC), Indexed: 130, GamesStatus: models.GamesStatusFailed, GamesIndexed: 170000},
		{When: time.Date(2026, 8, 29, 0, 0, 0, 0, time.UTC), Indexed: 140, GamesStatus: models.GamesStatusOff},
	})
	html := render(t, StatsPage(NewTraffic(metrics.Snapshot{}, time.Now()), history, Coverage{}, Freshness{}))

	assert.Contains(t, html, `<th scope="col" class="num">Games</th>`, "the header is aligned like its numbers")
	assert.Contains(t, html, `<td class="num">180,000</td>`, "the number alone, right-aligned like the other number columns")
	assert.Contains(t, html, `<td class="num">5</td>`)
	assert.Contains(t, html, `<td class="num">170,000</td>`)
	assert.NotContains(t, html, `<td class="num">180,000 games`, "no unit or status beside the number")
	assert.Contains(t, html, `<span aria-hidden="true">–</span><span class="visually-hidden">games off</span>`)
	assert.Contains(t, html, `<span aria-hidden="true">–</span><span class="visually-hidden">not recorded</span>`,
		"a record from before games were indexed has no games figure and says so quietly")
	assert.Contains(t, html, "<td>games phase failed, previous games kept</td>", "the outcome moves to the detail table's notes")
	assert.Contains(t, html, "<td>games phase running</td>")
}

func TestHistoryDeltaUsesARealMinusSign(t *testing.T) {
	history := NewHistory([]models.CrawlRecord{
		{Indexed: 96903},
		{Indexed: 95699},
	})
	html := render(t, StatsPage(NewTraffic(metrics.Snapshot{}, time.Now()), history, Coverage{}, Freshness{}))

	assert.Contains(t, html, "−1,204", "a shrinking index must not read as a hyphenated range")
	assert.NotContains(t, html, "-1,204")
}

func TestAboutDoesNotSpeakAsTheOriginalAuthor(t *testing.T) {
	// This page used to read "I built itchgrep.com" and list the original
	// author's email and socials. On a fork run by somebody else that claims
	// their identity and routes support at someone who cannot answer for it.
	html := render(t, About(Freshness{}, Coverage{}))

	assert.NotContains(t, html, "I built")
	assert.NotContains(t, html, "mailto:", "contact details belonged to the original author")
	assert.Contains(t, html, "isn’t involved in it", "the split must be stated, not implied")
}

func TestFilterLinksInheritTheirTargetFromTheSearchPage(t *testing.T) {
	// htmx inherits hx-target and hx-swap, so they are written once on the
	// container rather than on each of the hundreds of links.
	html := render(t, Index(Filters{}, sampleResults()))
	assert.Contains(t, html, `class="search-page is-home" hx-indicator=".searchbar .spinner" hx-sync="this:replace" hx-target="#results-region" hx-swap="innerHTML"`)
	for _, link := range anchorsWith(html, "facet") {
		assert.NotContains(t, link, "hx-target")
		assert.NotContains(t, link, "hx-swap")
		assert.Contains(t, link, "hx-get=")
	}
}

func TestPriceBadgeDistinguishesFreeFromPaid(t *testing.T) {
	html := render(t, ResultsRegion(Filters{}, sampleResults()))
	assert.Contains(t, html, `class="asset-price is-free">Free`)
	assert.Contains(t, html, `class="asset-price">$4.95`)
}

func TestRelevanceIsOnlyOfferedWhenThereIsAQuery(t *testing.T) {
	// With nothing searched for, every document scores the same, so a "best
	// match" button would sort by nothing while claiming to rank.
	assert.NotContains(t, render(t, FilterSelects(Filters{}, Results{})), "Best match")
	assert.Contains(t, render(t, FilterSelects(Filters{Query: "x"}, Results{})), "Best match")
}

func TestTheLoadMoreTriggerOnlyAppearsWhenMoreExist(t *testing.T) {
	// Letting an empty response be the stop signal costs one wasted request at
	// the bottom of every list - a full index pass returning nothing.
	last := sampleResults()
	assert.NotContains(t, render(t, AssetPage(Filters{}, last)), "load-more")

	more := sampleResults()
	more.HasMore = true
	html := render(t, AssetPage(Filters{}, more))
	assert.Contains(t, html, "load-more")
	assert.Contains(t, html, `hx-get="/results?page=2"`)
}

func TestEmptyResultsExplainWhichWayToWiden(t *testing.T) {
	// The fix differs: a search that found nothing wants a broader term,
	// whereas one narrowed by four tags wants a tag removed.
	empty := Results{Page: 1}

	searched := render(t, AssetPage(Filters{Query: "zzz"}, empty))
	assert.Contains(t, searched, "No assets match")
	assert.Contains(t, searched, "broader words")

	narrowed := render(t, AssetPage(Filters{}.WithTag("fonts").WithTag("music"), empty))
	assert.Contains(t, narrowed, "Every filter narrows the results")
	assert.Contains(t, narrowed, "Clear filters")
}

func TestPayWhatYouWantIsNotJustCalledFree(t *testing.T) {
	// An author asking for a voluntary payment is doing something different
	// from giving the asset away, and "Free" hides the difference entirely.
	r := sampleResults()
	r.Assets = []models.Asset{
		{GameId: "1", Title: "Tip Jar Tiles", PayWhatYouWant: true},
		{GameId: "2", Title: "Minimum Pack", Price: "$4.95", PayWhatYouWant: true},
		{GameId: "3", Title: "Plain Free", Price: ""},
	}
	html := render(t, AssetPage(Filters{}, r))

	assert.Contains(t, html, "Name your price")
	assert.Contains(t, html, "$4.95+", "a minimum price is a floor, not the price")
	assert.Contains(t, html, ">Free<")
}

func TestConvertedPricesAreMarkedApproximateAndSourced(t *testing.T) {
	// A converted figure is this site's arithmetic, not the seller's offer. It
	// has to be visibly derived, and the original has to stay reachable.
	r := sampleResults()
	r.Rates = money.Fallback()
	html := render(t, ResultsRegion(Filters{Currency: "EUR"}, r))

	assert.Contains(t, html, "≈", "a conversion must never read as the quoted price")
	assert.Contains(t, html, "listed $4.95", "the figure itch.io quoted stays in view")
	assert.Contains(t, html, RatesDate(money.Fallback().Date), "a rate without its date is a claim about today")
	assert.Contains(t, html, money.ECBSource, "and one without a source is unverifiable")
}

func TestPricesAreLeftAloneWithoutACurrencyChoice(t *testing.T) {
	r := sampleResults()
	r.Rates = money.Fallback()
	html := render(t, ResultsRegion(Filters{}, r))

	assert.Contains(t, html, ">$4.95<")
	assert.NotContains(t, html, "≈")
}

func TestRecencyIsOnlyOfferedWhenTheDataCarriesIt(t *testing.T) {
	// Same rule as relevance-without-a-query: an ordering the data cannot
	// support is worse than an ordering that is absent.
	assert.NotContains(t, render(t, FilterSelects(Filters{}, Results{})), "Recently added")
	assert.Contains(t, render(t, FilterSelects(Filters{}, Results{HasRecency: true})), "Recently added")
}

func TestCoverageIsStatedAsAPercentageOfItchsAssets(t *testing.T) {
	// "96,903 assets" with nothing to compare it against reads as the whole
	// catalog, and a search that then finds nothing looks like proof the asset
	// does not exist rather than that it was never indexed.
	age := NewFreshness(time.Now().Add(-time.Hour), time.Now(), 0)
	html := render(t, IndexNote(age, Coverage{Indexed: 96903, Catalog: 108808}))

	assert.Contains(t, html, "89% of itch.io’s assets indexed")
	assert.NotContains(t, html, "indexable")
	assert.NotContains(t, html, `title=`, "the figure is in the sentence, not behind a tooltip")
}

func TestCoverageIsSilentWhenItWasNeverMeasured(t *testing.T) {
	// An index published before crawls recorded their completeness has no
	// figure. Rendering 0% would report a total failure that did not happen.
	age := NewFreshness(time.Now().Add(-time.Hour), time.Now(), 0)
	html := render(t, IndexNote(age, Coverage{}))

	assert.Contains(t, html, "Updated")
	assert.NotContains(t, html, "assets indexed")
	assert.NotContains(t, html, "0%")
}

func TestCoverageNeverExceedsAHundredPercent(t *testing.T) {
	// The catalog total is read when a crawl starts and the indexed count when
	// it ends, so a catalog that shrinks in between can produce more than
	// 100%. That is the measurement, not a discovery.
	assert.Equal(t, 100, Coverage{Indexed: 110, Catalog: 100}.Percent())
}

func TestMoreResultsAreReachableWithoutScrolling(t *testing.T) {
	// A scroll trigger only fires for someone scrolling a viewport. As a bare
	// sentinel div this left keyboard and screen-reader users unable to reach anything
	// past the first page at all.
	more := sampleResults()
	more.HasMore = true
	html := render(t, AssetPage(Filters{}.WithTag("2d"), more))

	assert.Contains(t, html, "Load more results", "it must be operable, not just observable")
	assert.Contains(t, html, `hx-trigger="intersect, click"`, "htmx 1.9 never fires 'revealed, click' on scroll")
	assert.Contains(t, html, `hx-sync="closest .search-page:drop"`, "scroll paging must not cancel a filter request")
	assert.Contains(t, html, `href="/?page=2&amp;tags=2d"`, "and a real link with scripting off")
}

func TestBoundedPriceFiltersNeedConvertedPrices(t *testing.T) {
	// An index built before PriceUSD existed has no document carrying it, so a
	// numeric range over it matches nothing. Rendering the buttons anyway gives
	// two controls that always return an empty page - which reads as "itch.io
	// has no assets under $5" rather than "this index cannot answer that".
	// Free and paid come straight off the listing, so they survive either way.
	without := render(t, FilterSelects(Filters{}, Results{HasPriceBands: false}))
	assert.NotContains(t, without, "Under $5")
	assert.NotContains(t, without, "Under $20")
	assert.Contains(t, without, "Free")
	assert.Contains(t, without, "Paid")

	with := render(t, FilterSelects(Filters{}, Results{HasPriceBands: true}))
	assert.Contains(t, with, "Under $5")
	assert.Contains(t, with, "Under $20")
}

func TestTheAuthorOnACardFiltersToThatAuthor(t *testing.T) {
	html := render(t, ResultsRegion(Filters{}, sampleResults()))
	assert.Contains(t, html, `href="/?author=ana"`)
}

func TestArrivalsPageRendersCardsNewestFirst(t *testing.T) {
	assets := []models.Asset{
		{GameId: "1", Title: "Freshly Arrived", Link: "https://a.itch.io/f", FirstSeen: time.Date(2026, 8, 27, 3, 0, 0, 0, time.UTC)},
	}
	html := render(t, ArrivalsPage(assets, money.Fallback(), NewExplicit{}, false))

	assert.Contains(t, html, "New Assets")
	assert.NotContains(t, html, "this week", "the list spans crawls, so it does not claim a week")
	assert.Contains(t, html, "Freshly Arrived")
	assert.Contains(t, html, "assets only, not games", "the page says what it lists")
	assert.NotContains(t, html, "latest crawl", "a games-only publish would make that sentence false")
	assert.NotContains(t, html, "data-relative")
}

func TestArrivalsPageExplainsAnEmptyIndex(t *testing.T) {
	// An index built before this feature shipped has nothing stamped yet. That
	// has to read as "wait for the next crawl", not as a page that looks
	// broken or forgot to render its results.
	html := render(t, ArrivalsPage(nil, money.Fallback(), NewExplicit{}, false))

	assert.Contains(t, html, "next weekly crawl")
	assert.NotContains(t, html, `id="asset-list"`)
}

func TestSaveButtonCarriesTheFieldsNeededToRebuildTheCard(t *testing.T) {
	// /saved never queries the server - app.js rebuilds each card from
	// whatever the button that saved it was carrying, so every field it
	// reads has to actually be on the markup.
	r := sampleResults()
	r.Assets = []models.Asset{
		{GameId: "42", Title: "Pixel Tileset", Author: "ana", Link: "https://a.itch.io/t",
			ThumbUrl: "https://img.itch.zone/t.png", Price: "$4.95"},
	}
	html := render(t, AssetPage(Filters{}, r))

	assert.Contains(t, html, "data-save-toggle")
	assert.Contains(t, html, `data-game-id="42"`)
	assert.Contains(t, html, `data-title="Pixel Tileset"`)
	assert.Contains(t, html, `data-author="ana"`)
	assert.Contains(t, html, `data-link="https://a.itch.io/t"`)
	assert.Contains(t, html, `data-thumb="https://img.itch.zone/t.png"`)
	assert.Contains(t, html, `data-price="$4.95"`)
	assert.Contains(t, html, `aria-pressed="false"`, "unsaved is the only state the server can render")
}

func TestSaveButtonUsesTheDisplayedPriceNotTheRawOne(t *testing.T) {
	// A pay-what-you-want or free asset does not carry a plain price string -
	// the badge already resolves that, so the button has to read the same
	// resolved label rather than the raw (possibly empty) Price field.
	r := sampleResults()
	r.Assets = []models.Asset{{GameId: "1", Title: "Tip Jar", PayWhatYouWant: true}}
	html := render(t, AssetPage(Filters{}, r))

	assert.Contains(t, html, `data-price="Name your price"`)
}

func TestSavedPageStatesItsPrivacyPosture(t *testing.T) {
	// The one thing this page must never leave implicit: nothing saved here
	// is sent to, or knowable by, the server.
	html := render(t, SavedPage())

	assert.Contains(t, html, "sends nothing to itchgrep")
	assert.Contains(t, html, "this browser")
}

func TestSavedPageDegradesHonestlyWithoutScripting(t *testing.T) {
	// This is the one page on the site that cannot work with scripting off -
	// a saved list kept off the server has nowhere else to come from - so it
	// has to say that rather than render a silently empty grid.
	html := render(t, SavedPage())

	assert.Contains(t, html, "<noscript>")
	assert.Contains(t, html, "needs JavaScript")
}

func TestSavedPageShellHasAnEmptyGridAndACardTemplate(t *testing.T) {
	// Every card comes from localStorage via app.js; the server has nothing
	// of its own to put in the grid, only the empty container and the
	// <template> app.js clones from - so the grid it renders has to start
	// with exactly one child, the (initially hidden) empty-state notice.
	html := render(t, SavedPage())

	assert.Contains(t, html, `id="asset-list" class="asset-grid" data-saved-grid`)
	assert.Contains(t, html, `id="saved-card-template"`)
	assert.Contains(t, html, `id="saved-empty" class="notice" tabindex="-1" hidden`)

	gridStart := strings.Index(html, `id="asset-list"`)
	templateStart := strings.Index(html, "<template")
	require.True(t, gridStart >= 0 && templateStart > gridStart,
		"the grid must be empty of cards; the template lives outside it")
}

func TestAssetLinkAndThumbAreSanitizedAgainstAScriptScheme(t *testing.T) {
	// asset.Link and asset.ThumbUrl are scraped verbatim from itch.io's own
	// markup, not constructed by this site - exactly the untrusted input that
	// must go through templ.URL's sanitization rather than templ.SafeURL's
	// bare type assertion. A javascript: href or src must never survive
	// unchanged into the rendered page.
	//
	// The data-link and data-thumb attributes are a different matter: app.js
	// reads those to rebuild a saved card without ever navigating the browser
	// to them, so the raw value legitimately survives there - only the two
	// navigable attributes are asserted on here.
	r := sampleResults()
	r.Assets = []models.Asset{
		{GameId: "1", Title: "Hostile Listing",
			Link:     `javascript:alert(1)`,
			ThumbUrl: `javascript:alert(2)`},
	}
	html := render(t, AssetPage(Filters{}, r))

	assert.NotContains(t, html, `href="javascript:`)
	assert.NotContains(t, html, `src="javascript:`)
	assert.Contains(t, html, `href="about:invalid`, "templ.URL's sanitization sentinel replaces the unsafe href scheme")
	assert.Contains(t, html, `src="about:invalid`, "templ.URL's sanitization sentinel replaces the unsafe src scheme")
}

func TestEveryCardOffersASimilarLink(t *testing.T) {
	// "Similar" has to be reachable from any card, in the same visual family
	// as the tag chips it sits beside.
	html := render(t, AssetPage(Filters{}, sampleResults()))

	assert.Contains(t, html, `class="asset-similar"`)
	assert.Contains(t, html, `href="/?kind=assets&amp;like=1"`)
	assert.Contains(t, html, `href="/?kind=assets&amp;like=2"`)
}

func TestSimilarLinkStartsANewListAndKeepsOnlyPriceAndCurrency(t *testing.T) {
	// A similar list is a new list. Keeping the tag or the words made it a
	// search inside the old one, and "similar to AutoPoke" for "autopoke" found
	// only listings that say so. The price is the one thing a visitor keeps.
	f := Filters{Query: "tiles", Price: models.PricingFree, Currency: "EUR", Sort: models.SortTitle}.WithTag("2d").WithNotTag("3d")
	html := render(t, AssetPage(f, sampleResults()))

	assert.Contains(t, html, `href="/?cur=EUR&amp;kind=assets&amp;like=1&amp;price=free"`)
	assert.NotContains(t, html, `class="asset-similar" href="/?cur=EUR&amp;kind=assets&amp;like=1&amp;price=free&amp;`)
}

func TestSimilarLinkOpensAGamesOwnCatalog(t *testing.T) {
	r := sampleResults()
	r.Assets[1].Kind = models.KindGames
	html := render(t, AssetPage(Filters{}, r))

	assert.Contains(t, html, `href="/?kind=assets&amp;like=1"`)
	assert.Contains(t, html, `href="/?kind=games&amp;like=2"`)
}

func TestLikeChipIsSilentWhenTheIdMatchedNothing(t *testing.T) {
	// An unknown or stale ?like= id has no title to name. The empty-result
	// page already explains the miss; a chip reading "similar to  x" would
	// only confuse it further.
	f := Filters{Like: "999"}
	html := render(t, ResultsRegion(f, sampleResults()))

	assert.NotContains(t, html, "similar to")
}

func TestChangingCurrencyKeepsEveryOtherFilter(t *testing.T) {
	// The currency picker is a form, so anything it does not carry as a hidden
	// field is discarded the moment somebody uses it.
	f := Filters{Query: "tiles", Price: models.PricingFree}.WithTag("2d").WithNotTag("3d")
	f.Author = "ana"
	html := render(t, CurrencyControl(f, money.Fallback()))

	assert.Contains(t, html, `name="q" value="tiles"`)
	assert.Contains(t, html, `name="tags" value="2d"`)
	assert.Contains(t, html, `name="not" value="3d"`)
	assert.Contains(t, html, `name="author" value="ana"`)
	assert.Contains(t, html, `name="price" value="free"`)
}

func TestArrivalsCardsAreNotLiveHtmxLinks(t *testing.T) {
	// /new has no #results-region, so a card link left under htmx dies with
	// htmx:targetError and navigates nowhere. The wrapper must disable htmx for
	// every card, and the links must still carry a real href to fall back on.
	html := render(t, ArrivalsPage(sampleResults().Assets, money.Fallback(), NewExplicit{}, false))

	assert.Contains(t, html, `<div id="asset-list" hx-disable>`)
	assert.Contains(t, html, `href="/?author=ana"`)
	assert.NotContains(t, html[:strings.Index(html, `id="asset-list"`)], "hx-get",
		"nothing before the wrapper may be an htmx link")
}

// anchorsWith returns every opening <a ...> tag in html that contains marker.
func anchorsWith(html, marker string) []string {
	var out []string
	for _, a := range regexp.MustCompile(`<a [^>]*>`).FindAllString(html, -1) {
		if strings.Contains(a, marker) {
			out = append(out, a)
		}
	}
	return out
}

func TestEveryFilterLinkIsNofollow(t *testing.T) {
	// The destinations differ only by query string; a crawler that follows them
	// walks every combination of tag and exclusion. hx-get marks a filter link
	// (load more is checked separately).
	r := sampleResults()
	r.HasMore = true
	f := Filters{Query: "x", Price: models.PricingFree}.WithTag("2d").WithNotTag("3d")
	html := render(t, ResultsRegion(f, r))

	links := anchorsWith(html, "hx-get=")
	require.NotEmpty(t, links)
	for _, a := range links {
		assert.Contains(t, a, `rel="nofollow"`, a)
	}
	assert.Contains(t, anchorsWith(html, "load-more")[0], `rel="nofollow"`)
}

func TestSimilarLinksNameTheirAsset(t *testing.T) {
	// 36 links all called "Similar" are indistinguishable out of context.
	html := render(t, AssetPage(Filters{}, sampleResults()))

	assert.Contains(t, html, `Similar<span class="visually-hidden"> to Pixel Tileset</span>`)
	assert.Contains(t, html, `Similar<span class="visually-hidden"> to Sprite Pack</span>`)
}

func TestCardThumbnailsAreDecorative(t *testing.T) {
	r := sampleResults()
	r.Assets[0].ThumbUrl = "https://img.itch.zone/a.png"
	html := render(t, AssetPage(Filters{}, r))

	assert.Contains(t, html, `alt=""`)
	assert.NotContains(t, html, "Thumbnail for")
}

func TestNewTabLinksSayTheyOpenANewTab(t *testing.T) {
	assert.Contains(t, render(t, AssetPage(Filters{}, sampleResults())), "(opens in new tab)")
	assert.Contains(t, render(t, Footer(Shell{})), "(opens in new tab)")
	assert.Contains(t, render(t, About(Freshness{}, Coverage{})), "(opens in new tab)")
}

func TestSearchBoxAndCurrencyFormCarryDifferentFields(t *testing.T) {
	f := Filters{Query: "q", Like: "7", Sort: models.SortTitle, Currency: "EUR", Author: "ana"}.WithTag("2d")

	bar := render(t, SearchBar(f))
	assert.Contains(t, bar, `name="tags" value="2d"`)
	assert.Contains(t, bar, `name="author" value="ana"`)
	assert.Contains(t, bar, `name="cur" value="EUR"`)
	assert.NotContains(t, bar, `name="like"`, "a typed search is a new intent, not a refinement of similar-to")
	assert.Contains(t, bar, `name="sort" value="title"`, "a chosen ordering outlives a new search")
	assert.Equal(t, 1, strings.Count(bar, `name="q"`), "the box owns q")

	cur := render(t, CurrencyControl(f, money.Fallback()))
	assert.Contains(t, cur, `name="q" value="q"`)
	assert.Contains(t, cur, `name="like" value="7"`)
	assert.Contains(t, cur, `name="sort" value="title"`)
	assert.NotContains(t, cur, `<input type="hidden" name="cur"`, "the select owns cur")
}

func TestAPageBeyondTheEndOffersAWayBackToPageOne(t *testing.T) {
	html := render(t, AssetPage(Filters{Query: "x"}, Results{Page: 4}))

	assert.Contains(t, html, "No more results")
	assert.Contains(t, html, `href="/?q=x"`, "page one is the implicit page")
	assert.NotContains(t, html, "No assets match", "the search itself did match")
}

func TestEmptySearchSuggestsABroaderTermNotTheSidebar(t *testing.T) {
	html := render(t, AssetPage(Filters{Query: "zzqq"}, Results{Page: 1}))

	assert.Contains(t, html, "Check the spelling.")
	assert.Contains(t, html, "Use fewer or broader words.")
	assert.Contains(t, html, "Browse assets")
	assert.NotContains(t, html, "sidebar")
	assert.NotContains(t, html, "Clear filters", "it would keep the query that matched nothing")
}

func TestResultStatusAnnouncesReachedCaps(t *testing.T) {
	r := sampleResults()
	tags := Filters{}.WithTag("a").WithTag("b").WithTag("c").WithTag("d")
	assert.Contains(t, resultStatus(tags, r), "Tag limit reached.")
	assert.NotContains(t, resultStatus(tags, r), "Hide limit reached.")

	not := Filters{}
	for _, s := range []string{"a", "b", "c", "d"} {
		not = not.WithNotTag(s)
	}
	require.True(t, not.AtNotTagLimit())
	assert.Contains(t, resultStatus(not, r), "Hide limit reached.")
	assert.NotContains(t, resultStatus(Filters{}.WithTag("a"), r), "limit reached")
}

func TestSavedEmptyNoticeIsFocusableAndNamesTheSaveButton(t *testing.T) {
	html := render(t, SavedPage())
	assert.Contains(t, html, `tabindex="-1"`)
	assert.Contains(t, html, "Select ☆ on any result to keep it here.")
}

func TestAboutLinksToTheAccessibilityStatementInANewTab(t *testing.T) {
	html := render(t, About(Freshness{}, Coverage{}))
	assert.Contains(t, html, "aims to conform to WCAG 2.2 Level AA.")
	assert.NotContains(t, html, "conforms to")
	link := anchorsWith(html, `href="https://github.com/SkilledAlpaca/itchgrep/blob/main/ACCESSIBILITY.md"`)
	require.Len(t, link, 1)
	assert.Contains(t, link[0], `target="_blank"`)
	assert.Contains(t, html, `accessibility statement<span class="visually-hidden"> (opens in new tab)</span>`)
}

func TestStatsHeadlineFiguresAndTheirOrder(t *testing.T) {
	today := dayOf(now)
	snap := snapWith(models.DayBucket{EpochDay: today, Searches: 85_300_000})
	cov := Coverage{Indexed: 175834, Catalog: 197000, GamesIndexed: 92387}
	html := render(t, StatsPage(NewTraffic(snap, now), History{}, cov, Freshness{}))

	figs := html[strings.Index(html, `<dl class="stats-figures figs-4">`):]
	figs = figs[:strings.Index(figs, "</dl>")]
	var at []int
	for _, want := range []string{"175,834", "92,387", "89%", "85.3M"} {
		i := strings.Index(figs, want)
		require.GreaterOrEqual(t, i, 0, want)
		at = append(at, i)
	}
	assert.IsIncreasing(t, at)
	assert.Contains(t, figs, "of itch.io’s assets indexed")
	assert.Contains(t, figs, "searches since ")
	assert.NotContains(t, figs, "bots", "the note on bots is under the chart")
}

func TestStatsLeavesOutFiguresItDoesNotKnow(t *testing.T) {
	html := render(t, StatsPage(NewTraffic(metrics.Snapshot{}, now), History{}, Coverage{Indexed: 10}, Freshness{}))
	assert.Contains(t, html, "figs-2")
	assert.NotContains(t, html, "games</dt>")
	assert.NotContains(t, html, "indexed</dt>")
}

func TestStatsHasNoRouteInternalsAndNoHeatmap(t *testing.T) {
	html := render(t, StatsPage(NewTraffic(metrics.Snapshot{Total: 5}, now), History{}, Coverage{}, Freshness{}))
	for _, gone := range []string{"Results fragment", "Static assets", "Requests since", "Server running", "activity-", "stats-card", "Includes automated"} {
		assert.NotContains(t, html, gone)
	}
}

func chartPage(t *testing.T) string {
	t.Helper()
	today := dayOf(gridNow)
	snap := snapWith(
		models.DayBucket{EpochDay: today - 20, Searches: 300},
		models.DayBucket{EpochDay: today - 1, Searches: 5_730_497},
		models.DayBucket{EpochDay: today, Searches: 12},
	)
	var recs []models.CrawlRecord
	for i := 0; i < 8; i++ {
		recs = append(recs, models.CrawlRecord{When: time.Date(2026, 10, 3+7*i-7, 0, 0, 0, 0, time.UTC), Indexed: int64(120000 + 6000*i), Catalog: 200000})
	}
	f := NewFreshness(time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC), 7*24*time.Hour)
	return render(t, StatsPage(NewTraffic(snap, gridNow), NewHistory(recs), Coverage{Indexed: 162000, Catalog: 200000, GamesIndexed: 9}, f))
}

func TestStatsChartsAreSVGWithNoInlineStyleAndNameThemselves(t *testing.T) {
	html := chartPage(t)
	assert.Equal(t, 2, strings.Count(html, `<svg class="chart-svg"`))
	assert.Equal(t, 2, strings.Count(html, `role="img"`))
	assert.Contains(t, html, `aria-label="Line chart of the listings in the index at each update"`)
	assert.Contains(t, html, `aria-label="Column chart of searches per day"`)
	assert.Contains(t, html, `aria-describedby="chart-assets-sum-all"`)
	assert.NotContains(t, html, "<style")
	assert.NotRegexp(t, `\sstyle=`, html, "the CSP forbids style attributes")
	assert.NotContains(t, html, "viewBox", "no viewBox, so text and marks keep their pixel size")
	assert.Equal(t, 21, strings.Count(html, `<svg class="slot"`), "one slot per day since counting began")
	assert.Equal(t, 8, strings.Count(html, `<circle class="dot"`))
	assert.Equal(t, 7, strings.Count(html, `<line class="series"`))
}

func TestStatsChartsExplainThemselves(t *testing.T) {
	html := chartPage(t)
	assert.Contains(t, html, "The scale starts at 120K.")
	assert.Contains(t, html, "Dates are UTC")
	assert.Equal(t, 2, strings.Count(html, "<summary>Show the numbers</summary>"))
	assert.Contains(t, html, "<summary>Show every update</summary>")
	assert.Contains(t, html, `data-tip="Oct 30, 2026: 5,730,497 searches"`)
	assert.Contains(t, html, `data-tip="Oct 12, 2026: 0 searches"`, "a day with no record is a zero, and reachable")
	assert.Contains(t, html, `<th scope="row">Oct 31, 2026</th><td class="num">12</td>`)
	assert.Equal(t, 2, strings.Count(html, "data-chart"))
	assert.Contains(t, html, `class="chart-y" aria-hidden="true"`)
	assert.Contains(t, html, "6M")
}

func TestStatsShowsTheUpdateDatesUnderTheTitle(t *testing.T) {
	html := chartPage(t)
	assert.Less(t, strings.Index(html, "Stats</h1>"), strings.Index(html, "Updated <time"))
	assert.Contains(t, html, "Dec 27, 2026")
	assert.Contains(t, html, "Next update about")
}

func TestStatsWithNoDataSaysSoInsteadOfDrawingCharts(t *testing.T) {
	html := render(t, StatsPage(NewTraffic(metrics.Snapshot{}, now), History{}, Coverage{}, Freshness{}))
	assert.NotContains(t, html, "<svg")
	assert.Contains(t, html, "No updates are recorded yet")
	assert.Contains(t, html, "No searches are recorded yet")
	assert.NotContains(t, html, "Recent Updates")
}

func TestStatsWithOneUpdateAndAllZeroDays(t *testing.T) {
	snap := snapWith(models.DayBucket{EpochDay: dayOf(gridNow), Searches: 0})
	html := render(t, StatsPage(NewTraffic(snap, gridNow), NewHistory([]models.CrawlRecord{{When: time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC), Indexed: 5000}}), Coverage{}, Freshness{}))
	assert.Contains(t, html, `One update so far: 5,000 assets on <time datetime="2026-10-03T00:00:00Z" data-local-date>Oct 3, 2026</time>.`)
	assert.Contains(t, html, "No searches were recorded on any of these days.")
	assert.NotContains(t, html, "not at zero")
	assert.Equal(t, 1, strings.Count(html, `<circle class="dot"`))
}

func TestAboutRowsAndLiveValues(t *testing.T) {
	f := NewFreshness(time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC), 7*24*time.Hour)
	html := strings.ReplaceAll(render(t, About(f, Coverage{Indexed: 89, Catalog: 100})), "&#39;", "'")
	var at []int
	for _, h := range []string{">Search</h2>", ">What’s Included</h2>", ">Popular and New</h2>", ">Privacy</h2>", ">Accessibility</h2>", ">Credit</h2>"} {
		i := strings.Index(html, h)
		require.GreaterOrEqual(t, i, 0, h)
		at = append(at, i)
	}
	assert.IsIncreasing(t, at)
	assert.Equal(t, 6, strings.Count(html, `class="about-row"`))
	assert.Contains(t, html, "currently 89% of itch.io’s assets.")
	assert.Contains(t, html, "The index updates about once a week.")
	assert.Contains(t, html, "You can combine up to "+numberWord(MaxTags)+" of each.")
	assert.Contains(t, html, "the words you type are never logged")
	assert.Contains(t, html, `<a href="/privacy">privacy policy</a>`)
	assert.NotContains(t, html, "Your searches are never logged")
	for _, kept := range []string{AuthorURL, UpstreamURL, SourceURL, AccessibilityURL, "winterveil.itch.io", "Claude Code", "GNU GPL v3"} {
		assert.Contains(t, html, kept)
	}
}

func TestAboutWithoutCoverageOrScheduleMakesNoClaimAboutThem(t *testing.T) {
	html := render(t, About(Freshness{}, Coverage{}))
	assert.Contains(t, html, "Assets are collected as completely as possible.</p>")
	assert.NotContains(t, html, "currently")
	assert.Contains(t, html, "The index is updated from time to time.")
	manual := NewFreshness(now, now, 0)
	assert.Contains(t, render(t, About(manual, Coverage{})), "updated by hand, not on a schedule")
}

func TestFreshnessCadence(t *testing.T) {
	at := func(d time.Duration) string { return NewFreshness(now, now, d).Cadence() }
	assert.Equal(t, "about once a week", at(168*time.Hour))
	assert.Equal(t, "about once a day", at(24*time.Hour))
	assert.Equal(t, "about every six hours", at(6*time.Hour))
	assert.Equal(t, "about every 14 days", at(14*24*time.Hour))
	assert.Equal(t, "", at(0))
}

func TestRatesDateReadsLikeTheOtherDates(t *testing.T) {
	assert.Equal(t, "Dec 24, 2026", RatesDate("2026-12-24"))
	assert.Equal(t, "Aug 9, 2026", RatesDate("2026-08-09"))
	assert.Equal(t, "last week", RatesDate(" last week "), "text that is not a date is shown as it is")
	assert.Equal(t, "", RatesDate(""))
}

func TestActiveTagsAndListRowsWriteTheHashTheSameWay(t *testing.T) {
	html := render(t, ActiveFilters(Filters{}.WithTag("pixel-art"), ""))
	assert.Contains(t, html, `>#</span>`+"Pixel art")
	assert.NotContains(t, html, "# Pixel")
}
