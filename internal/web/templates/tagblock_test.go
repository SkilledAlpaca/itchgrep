package templates

import (
	"strconv"
	"strings"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func manyTags(n int) []models.Tag {
	tags := make([]models.Tag, 0, n)
	for i := 0; i < n; i++ {
		tags = append(tags, models.Tag{Slug: "tag-" + strconv.Itoa(i), Count: int64(1000 - i)})
	}
	return tags
}

func TestTagBlockShowsTenTagsWithHashNameAndCount(t *testing.T) {
	r := sampleResults()
	r.Tags = manyTags(25)
	html := render(t, ResultsRegion(Filters{}, r))

	assert.Equal(t, popularTags, strings.Count(html, `<li class="tag-row"`))
	assert.Contains(t, html, `<li class="tag-row" data-slug="tag-9"`)
	assert.NotContains(t, html, `data-slug="tag-10"`, "the rest is one request away")
	assert.Contains(t, html, `<span class="tag-hash" aria-hidden="true">#</span><span class="tag-text">Tag 0</span>`)
	assert.Contains(t, html, `title="1,000 listings"`)
	assert.Contains(t, html, `>1K<`, "counts are rounded for the eye")
	assert.Contains(t, html, `data-tags-url="/results/tags"`)
	assert.Contains(t, html, `<h2 id="tags-heading" class="tags-title">Tags</h2>`)
}

func TestTagBlockHeadLinksToTagPagesOnTheBareFrontPageOnly(t *testing.T) {
	html := render(t, ResultsRegion(Filters{}, sampleResults()))
	picks := anchorsWith(html, `class="tag-pick"`)
	require.Len(t, picks, 2)
	assert.Contains(t, picks[0], `href="/tag/2d"`)
	assert.NotContains(t, picks[0], "nofollow", "the clean tag page is for crawlers to follow")
	assert.Contains(t, picks[0], `hx-get="/results?page=1&amp;tags=2d"`)
	assert.NotContains(t, picks[0], "hx-target", "inherited from .search-page")

	applied := render(t, ResultsRegion(Filters{Price: models.PricingFree}, sampleResults()))
	assert.NotContains(t, applied, `href="/tag/`, "a tag page would silently drop the price filter")
	assert.Contains(t, applied, `href="/?price=free&amp;tags=2d"`)
}

func TestTagBlockWithoutScriptingOffersAnOrdinaryShowAllLink(t *testing.T) {
	r := sampleResults()
	r.Tags = manyTags(25)
	html := render(t, ResultsRegion(Filters{}.WithTag("2d"), r))
	assert.Contains(t, html, `class="tags-more no-app" href="/?alltags=1&amp;tags=2d" rel="nofollow"`)
	assert.Contains(t, html, `data-tags-toggle`)
	assert.Contains(t, html, `aria-expanded="false"`)

	r.FirstPageURL = "/tag/2d"
	tagPage := render(t, ResultsRegion(Filters{}.WithTag("2d"), r))
	assert.Contains(t, tagPage, `href="/tag/2d?alltags=1"`)
}

func TestTagBlockWithAllTagsListsTheWholeVocabularyAndOffersFewer(t *testing.T) {
	r := sampleResults()
	r.Tags = manyTags(25)
	r.AllTags = manyTags(300)
	f := Filters{AllTags: true}
	html := render(t, ResultsRegion(f, r))

	assert.Equal(t, popularTags+300, strings.Count(html, `<li class="tag-row`))
	assert.Contains(t, html, "Show fewer tags")
	assert.Contains(t, html, `aria-expanded="true"`)
	assert.Contains(t, html, `class="tags is-open"`)
	assert.Contains(t, html, `aria-label="Hide Tag 299"`, "every listed tag can be hidden")
}

func TestTagRowsCarryPickAndHideControls(t *testing.T) {
	html := render(t, TagRows(Filters{}, []models.Tag{{Slug: "pixel-art", Count: 903}}))
	assert.Contains(t, html, `data-slug="pixel-art" data-n="903"`)
	assert.Contains(t, html, `href="/?tags=pixel-art"`)
	assert.Contains(t, html, `href="/?not=pixel-art"`)
	assert.Contains(t, html, `aria-label="Hide Pixel art"`)
	assert.Contains(t, html, ">Pixel art<")
}

func TestTagRowsShowStateAndTheWayBack(t *testing.T) {
	f := Filters{}.WithTag("2d").WithNotTag("pixel-art")
	html := render(t, TagRows(f, []models.Tag{{Slug: "2d", Count: 5}, {Slug: "pixel-art", Count: 3}}))

	assert.Contains(t, html, `class="tag-row is-shown"`)
	assert.Contains(t, html, `class="tag-row is-hidden"`)
	assert.Contains(t, html, `aria-current="true"`)
	assert.Contains(t, html, `(showing, select to stop)`)
	assert.Contains(t, html, `(hidden, select to show instead)`)
	assert.Contains(t, html, `aria-label="Stop hiding Pixel art"`)
	assert.Contains(t, html, `>Undo<`)
}

func TestTagRowsAtTheTagLimitAreTextAndHideStillWorks(t *testing.T) {
	f := Filters{}.WithTag("a").WithTag("b").WithTag("c").WithTag("d")
	require.True(t, f.AtTagLimit())
	html := render(t, TagRows(f, []models.Tag{{Slug: "x", Count: 1}}))
	assert.Contains(t, html, `<button type="button" class="tag-pick is-capped" data-limit-text="You can combine up to four tags." aria-disabled="true">`)
	assert.NotEmpty(t, anchorsWith(html, `class="tag-hide"`), "hiding is a separate budget")
}

func TestTagRowsAtTheHideLimitOfferAHideButtonThatExplains(t *testing.T) {
	f := Filters{}.WithNotTag("a").WithNotTag("b").WithNotTag("c").WithNotTag("d")
	require.True(t, f.AtNotTagLimit())
	html := render(t, TagRows(f, []models.Tag{{Slug: "x", Count: 1}}))
	assert.Empty(t, anchorsWith(html, `class="tag-hide"`), "no link: it would lead to the page it is on")
	assert.Contains(t, html, `<button type="button" class="tag-hide is-capped" data-limit-text="You can hide up to four tags." aria-disabled="true" aria-label="Hide X">`)
	assert.NotEmpty(t, anchorsWith(html, `class="tag-pick"`), "tags can still be shown")
}

func TestTagBlockSaysWhyALimitedControlWentQuiet(t *testing.T) {
	f := Filters{}.WithTag("a").WithTag("b").WithTag("c").WithTag("d")
	html := render(t, ResultsRegion(f, sampleResults()))
	assert.Contains(t, html, "Tag limit reached")
	assert.Contains(t, resultStatus(f, sampleResults()), "Tag limit reached.")
}

func TestActiveLineNamesWhatIsShownAndHiddenAndRemovesEachOne(t *testing.T) {
	f := Filters{Query: "tileset", Price: models.PricingFree}.WithTag("2d").WithNotTag("pixel-art")
	html := render(t, ActiveFilters(f, ""))

	assert.Contains(t, html, "Showing:")
	assert.Contains(t, html, "Hiding:")
	assert.Contains(t, html, `href="/?not=pixel-art&amp;price=free&amp;q=tileset"`, "removing 2d keeps the rest")
	assert.Contains(t, html, `<span class="active-x" aria-hidden="true">×</span>`, "the glyph is decoration")
	assert.Contains(t, html, "(remove filter)")
	assert.Contains(t, html, "Clear all")

	assert.NotContains(t, render(t, ActiveFilters(Filters{Query: "x", Price: models.PricingFree}, "")), "tags-active", "controls are not repeated")
	assert.NotContains(t, render(t, ActiveFilters(Filters{}.WithTag("2d"), "")), "Clear all", "one filter needs no clear-all")
}

func TestActiveLineNamesTheLikeSourceAndIsSilentForAnUnknownId(t *testing.T) {
	f := Filters{Like: "1"}
	assert.Contains(t, render(t, ActiveFilters(f, "Pixel Tileset")), "Similar to:")
	assert.Contains(t, render(t, ActiveFilters(f, "Pixel Tileset")), "Pixel Tileset")
	assert.NotContains(t, render(t, ActiveFilters(f, "")), "Similar to")
}

func TestTagBlockShowsNotesAndTheStatusRepeatsThem(t *testing.T) {
	r := sampleResults()
	r.Notes = []string{"No tag is called “#nope”."}
	html := render(t, ResultsRegion(Filters{}, r))
	assert.Contains(t, html, `<span class="tags-note">No tag is called “#nope”.</span>`)
	assert.Contains(t, resultStatus(Filters{}, r), "No tag is called “#nope”.")
}

func TestTagCountsAreShownOnEveryTab(t *testing.T) {
	r := sampleResults()
	for _, kind := range []string{"", models.KindAssets, models.KindGames} {
		html := render(t, ResultsRegion(Filters{Kind: kind}, r))
		assert.Contains(t, html, "tag-count", "tab %q", kind)
		assert.NotContains(t, html, "data-counts")
	}
}

func TestTagPageCallsItsListRelatedTags(t *testing.T) {
	r := sampleResults()
	r.TagPage = "2d"
	html := render(t, ResultsRegion(Filters{}.WithTag("2d"), r))
	assert.Contains(t, html, `class="tags-title">Related Tags</h2>`)
}

func TestTagBlockStaysOutOfTheWayOfAnEmptySearch(t *testing.T) {
	html := render(t, ResultsRegion(Filters{Query: "zzqx"}, Results{Page: 1}))
	assert.Contains(t, html, `data-tags-url=`, "the finder still has somewhere to ask")
	assert.NotContains(t, html, "tags-title")
	assert.NotContains(t, html, "Show all tags")
}

func TestTagLabelsAreReadable(t *testing.T) {
	cases := map[string]string{
		"pixel-art": "Pixel art",
		"2d":        "2D",
		"no-ai":     "No AI",
		"rpg":       "RPG",
	}
	for slug, want := range cases {
		assert.Equal(t, want, TagName(slug), slug)
	}
	assert.Equal(t, "Zzz unlisted tag", TagName("zzz-unlisted-tag"))
	assert.Empty(t, TagName(""))
}

func TestShortCountRoundsForTheEye(t *testing.T) {
	cases := map[int64]string{0: "0", 7: "7", 850: "850", 999: "999", 1000: "1K", 1234: "1K", 32400: "32K", 999499: "999K", 1300000: "1.3M"}
	for n, want := range cases {
		assert.Equal(t, want, shortCount(n), strconv.FormatInt(n, 10))
	}
}

func TestTagKeyKeepsLettersAndDigitsOnly(t *testing.T) {
	assert.Equal(t, "c", TagKey("C#"))
	assert.Equal(t, "pixelart", TagKey("Pixel-art"))
	assert.Equal(t, "2d", TagKey(" 2 D "))
	assert.Equal(t, "ゲーム", TagKey("ゲーム!"))
	assert.Empty(t, TagKey("#-"))
}

func TestTagBlockCarriesThePoolForTheBrowserToDrawFrom(t *testing.T) {
	r := sampleResults()
	r.Tags = manyTags(150)
	html := render(t, ResultsRegion(Filters{}, r))

	assert.Equal(t, popularTags, strings.Count(html, `<li class="tag-row"`), "the server still renders the ten most used")
	assert.Contains(t, html, `data-pool-key="all"`)
	assert.Contains(t, html, `data-pool="tag-0:1000|tag-1:999|`)
	assert.Equal(t, poolSize, strings.Count(attrValue(t, html, "data-pool"), ":"), "one entry per tag, none past the hundred")

	games := render(t, ResultsRegion(Filters{Kind: models.KindGames}, r))
	assert.Contains(t, games, `data-pool-key="games"`)

	assert.Equal(t, html, render(t, ResultsRegion(Filters{}, r)), "the same results are the same bytes: nothing random on the server")
}

func TestTagBlockHasNoPoolOnceNarrowedOrWhenTenAreAllThereIs(t *testing.T) {
	r := sampleResults()
	r.Tags = manyTags(150)
	for name, f := range map[string]Filters{
		"search": {Query: "pixel"}, "tag": {Tags: []string{"tag-3"}}, "price": {Price: models.PricingFree}, "open": {AllTags: true},
	} {
		assert.NotContains(t, render(t, ResultsRegion(f, r)), "data-pool", name)
	}
	r.Tags = manyTags(popularTags)
	assert.NotContains(t, render(t, ResultsRegion(Filters{}, r)), "data-pool")
}

func attrValue(t *testing.T, html, name string) string {
	t.Helper()
	i := strings.Index(html, name+`="`)
	require.GreaterOrEqual(t, i, 0, name)
	rest := html[i+len(name)+2:]
	return rest[:strings.Index(rest, `"`)]
}

func tabResults(kind string, n int) (Filters, Results) {
	r := sampleResults()
	r.HasGames = true
	r.HasKind = true
	r.Total = 92_387
	r.Tags = manyTags(n)
	return Filters{Kind: kind}, r
}

func TestTheGamesTabBlockHasTheShapeOfTheOtherTabs(t *testing.T) {
	shape := func(kind string) []string {
		f, r := tabResults(kind, 150)
		html := render(t, ResultsRegion(f, r))
		return []string{
			strconv.Itoa(strings.Count(html, `<li class="tag-row"`)),
			strconv.Itoa(strings.Count(html, "Show all tags")),
			strconv.Itoa(strings.Count(html, `id="currency-select"`)),
			strconv.Itoa(strings.Count(html, `class="tags-head"`)),
			strconv.Itoa(strings.Count(html, "data-pool=")),
			strconv.Itoa(strings.Count(html, `class="results-heading visually-hidden"`)),
		}
	}
	all := shape("")
	assert.Equal(t, []string{"10", "2", "1", "1", "1", "1"}, all)
	assert.Equal(t, all, shape(models.KindAssets))
	assert.Equal(t, all, shape(models.KindGames))
}

func TestTheGamesTabShowsOurCountBesideATag(t *testing.T) {
	f, r := tabResults(models.KindGames, 150)
	r.Tags[0].Slug = "puzzle"
	r.Tags[0].Count = 12_400
	html := render(t, ResultsRegion(f, r))
	assert.Contains(t, html, "12K")
	assert.Contains(t, html, `title="12,400 listings"`)
	assert.Equal(t, 10, strings.Count(html, `<li class="tag-row"`))
	assert.Equal(t, 10, strings.Count(html, `class="tag-count"`))
	rows := render(t, TagRows(f, r.Tags[:3]))
	assert.Contains(t, rows, `data-n="12400"`)
	assert.Equal(t, 3, strings.Count(rows, "tag-count"))
}

func TestTheResultsLineTakesNoRoomOnAnyTabFront(t *testing.T) {
	for _, kind := range []string{"", models.KindAssets, models.KindGames} {
		f, r := tabResults(kind, 20)
		assert.Contains(t, render(t, ResultsHeading(f, r)), `class="results-heading visually-hidden"`, "tab %q", kind)
	}
	f, r := tabResults(models.KindGames, 20)
	f.Price = models.PricingFree
	assert.NotContains(t, render(t, ResultsHeading(f, r)), "visually-hidden", "narrowed, the line is shown whatever the tab")
	f.Kind = ""
	assert.NotContains(t, render(t, ResultsHeading(f, r)), "visually-hidden")
}

func TestTabOnlyIsBareWithTheCatalogAllowed(t *testing.T) {
	assert.True(t, Filters{}.TabOnly())
	assert.True(t, Filters{Kind: models.KindGames}.TabOnly())
	assert.False(t, Filters{Kind: models.KindGames, Currency: "EUR"}.TabOnly())
	assert.False(t, Filters{Kind: models.KindGames, Query: "a"}.TabOnly())
	assert.False(t, Filters{Kind: models.KindAssets}.WithTag("2d").TabOnly())
}
