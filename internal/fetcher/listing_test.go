package fetcher

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pageOpts describes a listing page built in the markup itch.io serves: the
// metadata in the head, the info panel, the buy box and the donate button. The
// names, links and addresses in the tests are made up; the structure is a trimmed
// copy of real pages.
type pageOpts struct {
	id          string
	title       string
	author      string
	desc        string // empty leaves the description meta out, as itch.io does
	thumb       string // empty leaves the cover out
	robots      string
	ratings     int
	category    string // the Category row's link path, such as "books"; empty leaves the row out
	categoryTxt string
	authorRow   bool
	genreRow    string // links of the Genre row
	tagsRow     string // links of the Tags row
	contentRow  string
	buy         string // the buy box's inner markup; empty leaves the box out
	donate      bool
	userHTML    string // what a creator wrote, inside the description
	headExtra   string
	noPanel     bool
	noID        bool
}

func link(path, text string) string {
	return fmt.Sprintf(`<a href="https://itch.io%s">%s</a>`, path, text)
}

func listingPage(o pageOpts) string {
	if o.id == "" {
		o.id = "4000001"
	}
	if o.title == "" {
		o.title = "Moss Garden"
	}
	if o.author == "" {
		o.author = "mossmaker"
	}
	name, _ := json.Marshal(o.title)
	rating := ""
	if o.ratings > 0 {
		rating = fmt.Sprintf(`,"aggregateRating":{"@type":"AggregateRating","ratingValue":"4.5","ratingCount":%d}`, o.ratings)
	}
	var head strings.Builder
	head.WriteString(`<html><head><meta charset="UTF-8"/>`)
	if !o.noID {
		fmt.Fprintf(&head, `<meta content="games/%s" name="itch:path"/>`, o.id)
	}
	if o.desc != "" {
		fmt.Fprintf(&head, `<meta content="%s" name="description"/>`, strings.NewReplacer("&", "&amp;", `"`, "&quot;", "<", "&lt;").Replace(o.desc))
	}
	head.WriteString(`<meta property="og:image" content="https://img.itch.zone/aW1n/original/AbCdEf.png"/>`)
	if o.thumb != "" {
		fmt.Fprintf(&head, `<meta property="twitter:image" content="%s"/>`, o.thumb)
	}
	if o.robots != "" {
		fmt.Fprintf(&head, `<meta name="robots" content="%s"/>`, o.robots)
	}
	head.WriteString(`<script type="application/ld+json">{"@type":"BreadcrumbList","itemListElement":[],"@context":"http:\/\/schema.org"}</script>`)
	fmt.Fprintf(&head, `<script type="application/ld+json">{"@context":"http:\/\/schema.org\/","name":%s,"@type":"Product"%s}</script>`, name, rating)
	fmt.Fprintf(&head, `<title>%s by %s</title>%s</head>`, o.title, o.author, o.headExtra)

	var body strings.Builder
	body.WriteString(`<body class="view_game_page"><div class="header">`)
	if o.buy != "" {
		fmt.Fprintf(&body, `<div class="buy_row"><a class="button buy_btn">Buy Now</a><span class="buy_message">%s</span></div>`, o.buy)
	}
	if o.donate {
		body.WriteString(`<div class="donate"><a data-donate="false" class="button donate_btn" href="https://studio.itch.io/g/purchase">Download Now</a></div>`)
	}
	body.WriteString(`<div class="columns"><div class="left_col column"><div class="formatted_description user_formatted">`)
	body.WriteString(o.userHTML)
	body.WriteString(`</div>`)
	if !o.noPanel {
		body.WriteString(`<div class="info_panel_wrapper"><div class="game_info_panel_widget base_widget"><table><tbody>`)
		body.WriteString(`<tr><td>Status</td><td><a href="https://itch.io/games/released">Released</a></td></tr>`)
		if o.category != "" {
			fmt.Fprintf(&body, `<tr><td>Category</td><td>%s</td></tr>`, link("/"+o.category, o.categoryTxt))
		}
		if o.ratings > 0 {
			body.WriteString(`<tr><td>Rating</td><td><div class="aggregate_rating"><span class="star_value">4.5</span></div></td></tr>`)
		}
		if o.authorRow || o.author != "" {
			fmt.Fprintf(&body, `<tr><td>Author</td><td><a href="https://mossmaker.itch.io">%s</a></td></tr>`, o.author)
		}
		if o.genreRow != "" {
			fmt.Fprintf(&body, `<tr><td>Genre</td><td>%s</td></tr>`, o.genreRow)
		}
		if o.tagsRow != "" {
			fmt.Fprintf(&body, `<tr><td>Tags</td><td>%s</td></tr>`, o.tagsRow)
		}
		if o.contentRow != "" {
			fmt.Fprintf(&body, `<tr><td>Content</td><td>%s</td></tr>`, o.contentRow)
		}
		body.WriteString(`</tbody></table></div></div>`)
	}
	body.WriteString(`</div></div></body></html>`)
	return head.String() + body.String()
}

func parse(t *testing.T, html string) (Listing, ListingOutcome) {
	t.Helper()
	return ParseListing(strings.NewReader(html), "https://mossmaker.itch.io/moss-garden")
}

const goodThumb = "https://img.itch.zone/aW1nLzEyMw==/508x254%23b/AbCdEf.png"

func gameOpts() pageOpts {
	return pageOpts{
		desc:     "A quiet game about moss & stone",
		thumb:    goodThumb,
		genreRow: `<a href="https://itch.io/games/genre-puzzle">Puzzle</a>`,
		tagsRow:  `<a href="https://itch.io/games/tag-pixel-art">Pixel Art</a>, <a href="https://itch.io/games/tag-relaxing">Relaxing</a>, <a href="https://itch.io/games/tag-pixel-art">Pixel Art</a>`,
	}
}

func TestParseListingReadsAGameFromTheMetadataAndTheInfoPanel(t *testing.T) {
	o := gameOpts()
	o.ratings = 42
	o.contentRow = `<a href="https://itch.io/games/tag-no-ai">No generative AI was used</a>`
	l, outcome := parse(t, listingPage(o))

	assert.Equal(t, ListingOK, outcome)
	assert.Equal(t, "4000001", l.ID)
	assert.Equal(t, "Moss Garden", l.Title)
	assert.Equal(t, "mossmaker", l.Author)
	assert.Equal(t, "A quiet game about moss & stone", l.Description)
	assert.Equal(t, "games", l.Category, "a page without a Category row is a game")
	assert.Equal(t, "Puzzle", l.Genre)
	assert.Equal(t, []string{"no-ai", "pixel-art", "puzzle", "relaxing"}, l.Slugs)
	assert.Equal(t, goodThumb, l.Thumb)
	assert.Equal(t, 42, l.Ratings)
	assert.Empty(t, l.Price)
	assert.False(t, l.PayWhatYouWant)
}

func TestParseListingDecodesTheEscapedDescription(t *testing.T) {
	o := gameOpts()
	o.desc = `Moss & stone "quoted" <b>`
	l, _ := parse(t, listingPage(o))
	assert.Equal(t, `Moss & stone "quoted" <b>`, l.Description)
}

func TestParseListingCategories(t *testing.T) {
	cases := []struct {
		category, text, want string
		found                bool
	}{
		{"", "", "games", false},
		{"game-assets", "Assets", "game-assets", true},
		{"books", "Book", "books", true},
		{"physical-games", "Physical game", "physical-games", true},
		{"tools", "Tool", "tools", true},
		{"Bad Path/../x", "x", "other", false},
	}
	for _, tc := range cases {
		o := gameOpts()
		o.category, o.categoryTxt = tc.category, tc.text
		l, outcome := parse(t, listingPage(o))
		assert.Equal(t, ListingOK, outcome, tc.category)
		assert.Equal(t, tc.want, l.Category, tc.category)
		assert.Equal(t, tc.found, l.CategoryFound, "a default is not a category the page named: "+tc.category)
	}
}

func TestParseListingTagsOutsideGamesKeepTheirSlug(t *testing.T) {
	o := gameOpts()
	o.category, o.categoryTxt = "books", "Book"
	o.tagsRow = `<a href="https://itch.io/books/tag-zine">Zine</a>, <a href="/books/tag-short">Short</a>`
	l, _ := parse(t, listingPage(o))
	assert.Equal(t, []string{"puzzle", "short", "zine"}, l.Slugs)
}

func TestParseListingWithoutACoverOrADescription(t *testing.T) {
	o := gameOpts()
	o.desc, o.thumb, o.genreRow, o.tagsRow = "", "", "", ""
	l, outcome := parse(t, listingPage(o))
	assert.Equal(t, ListingOK, outcome)
	assert.Empty(t, l.Thumb)
	assert.Empty(t, l.Description)
	assert.Empty(t, l.Slugs)
	assert.Empty(t, l.Genre)
}

func TestParseListingKeepsAGifCoverAsItIs(t *testing.T) {
	o := gameOpts()
	o.thumb = "https://img.itch.zone/aW1hZ2UvMQ==/original/AbCdEf.gif"
	l, _ := parse(t, listingPage(o))
	assert.Equal(t, o.thumb, l.Thumb)
}

func TestParseListingTakesOnlyCoversFromTheImageHost(t *testing.T) {
	for _, bad := range []string{
		"http://img.itch.zone/x/508x254/a.png",
		"https://evil.example/img.itch.zone/a.png",
		"https://img.itch.zone.evil.example/a.png",
		"https://user:pw@img.itch.zone/a.png",
		"https://img.itch.zone:8443/a.png",
		"https://itch.io/a.png",
		"//img.itch.zone/a.png",
		"javascript:alert(1)",
		"https://img.itch.zone/a b.png",
		"https://img.itch.zone/" + strings.Repeat("a", maxListingThumb),
	} {
		o := gameOpts()
		o.thumb = bad
		l, outcome := parse(t, listingPage(o))
		assert.Equal(t, ListingOK, outcome)
		assert.Empty(t, l.Thumb, bad)
	}
}

func TestParseListingStoresTheSubdomainWhenTheAuthorIsAnEmailAddress(t *testing.T) {
	o := gameOpts()
	o.author = "student@school.example"
	l, outcome := parse(t, listingPage(o))
	assert.Equal(t, ListingOK, outcome)
	assert.Equal(t, "mossmaker", l.Author)

	o.author = "Not an @ address"
	l, _ = parse(t, listingPage(o))
	assert.Equal(t, "Not an @ address", l.Author)
}

func TestParseListingPrices(t *testing.T) {
	sale := `<a href="https://itch.io/s/1/winter-sale" class="sale_link"><div class="sale_label">On Sale!</div></a><span class="dollars original_price">$15.00</span> <span class="dollars" itemprop="price">$7.50 USD</span> <span class="sub">or more</span>`
	cases := []struct {
		name, buy          string
		donate             bool
		wantPrice          string
		wantPayWhatYouWant bool
	}{
		{"free: no buy box", "", false, "", false},
		{"paid", `<span class="dollars" itemprop="price">$4.95 USD</span>`, false, "$4.95", false},
		{"a sale price, with the original beside it, says or more", sale, false, "$7.50", true},
		{"or more after a price is how itch.io's own data marks pay what you want", `<span class="dollars" itemprop="price">$3.72 USD</span> <span class="sub">or more</span>`, false, "$3.72", true},
		{"or more with the donate button too", `<span class="dollars" itemprop="price">$2.50 USD</span> <span class="sub">or more</span>`, true, "$2.50", true},
		{"name your own price", `<span class="sub">Name your own price</span>`, false, "", true},
		{"a donate button alone no longer counts", "", true, "", false},
		{"or more outside the buy box does not count", "", false, "", false},
		{"euros", `<span class="dollars" itemprop="price">€9.97 EUR</span>`, false, "€9.97", false},
		{"no symbol", `<span itemprop="price">9,97 EUR</span>`, false, "€9,97", false},
		{"another dollar", `<span itemprop="price">$12.00 CAD</span>`, false, "CA$12.00", false},
	}
	for _, tc := range cases {
		o := gameOpts()
		o.buy, o.donate = tc.buy, tc.donate
		l, outcome := parse(t, listingPage(o))
		require.Equal(t, ListingOK, outcome, tc.name)
		assert.Equal(t, tc.wantPrice, l.Price, tc.name)
		assert.Equal(t, tc.wantPayWhatYouWant, l.PayWhatYouWant, tc.name)
	}
}

func TestListingPricesReadBackAsThePagesOwnAmountAndCurrency(t *testing.T) {
	for _, tc := range []struct {
		page, currency string
		minor          int64
	}{
		{"$7.50 USD", "USD", 750},
		{"€9.97 EUR", "EUR", 997},
		{"9,97 EUR", "EUR", 997},
		{"£4.00 GBP", "GBP", 400},
		{"$12.00 CAD", "CAD", 1200},
		{"A$3.00 AUD", "AUD", 300},
		{"¥500 JPY", "JPY", 500},
		{"R$ 20,00 BRL", "BRL", 2000},
		{"$ 1.00 NZD", "NZD", 100},
	} {
		got := normalizeListingPrice(tc.page)
		m, ok := money.Parse(got)
		require.True(t, ok, "%q became %q", tc.page, got)
		assert.Equal(t, tc.currency, m.Currency, "%q became %q", tc.page, got)
		assert.Equal(t, tc.minor, m.Minor, "%q became %q", tc.page, got)
	}
}

func TestAPriceNobodyCanReadIsKeptSoItIsNotTakenForFree(t *testing.T) {
	got := normalizeListingPrice("Pay with 5 beans")
	assert.NotEmpty(t, got)
	_, ok := money.Parse(got)
	assert.False(t, ok)
	assert.Equal(t, "", normalizeListingPrice("   "))
}

func TestParseListingOutcomesOtherThanOK(t *testing.T) {
	restricted := gameOpts()
	restricted.noPanel = true
	_, outcome := parse(t, listingPage(restricted))
	assert.Equal(t, ListingRestricted, outcome, "a content warning page has an id and no info panel")

	noindex := gameOpts()
	noindex.robots = "noindex, nofollow"
	_, outcome = parse(t, listingPage(noindex))
	assert.Equal(t, ListingNoIndex, outcome)

	noID := gameOpts()
	noID.noID = true
	_, outcome = parse(t, listingPage(noID))
	assert.Equal(t, ListingNoPanel, outcome, "no id: a challenge page or changed markup")

	for name, html := range map[string]string{
		"challenge": "<html><head><title>Just a moment...</title></head><body><h1>Checking</h1></body></html>",
		"empty":     "",
		"json":      `{"error":"nope"}`,
	} {
		_, outcome := parse(t, html)
		assert.Equal(t, ListingNoPanel, outcome, name)
	}

	for _, id := range []string{"games/abc", "games/", "tools/12", "games/1234567890123", "games/12 34"} {
		html := strings.Replace(listingPage(gameOpts()), "games/4000001", id, 1)
		_, outcome := parse(t, html)
		assert.Equal(t, ListingNoPanel, outcome, id)
	}
}

func TestParseListingFallsBackToTheTitleTagWhenThereIsNoProductRecord(t *testing.T) {
	html := strings.Replace(listingPage(gameOpts()), `"@type":"Product"`, `"@type":"Thing"`, 1)
	l, outcome := parse(t, html)
	assert.Equal(t, ListingOK, outcome)
	assert.Equal(t, "Moss Garden", l.Title, "the title tag without its author suffix")

	html = strings.Replace(html, "<title>Moss Garden by mossmaker</title>", "", 1)
	_, outcome = parse(t, html)
	assert.Equal(t, ListingNoPanel, outcome, "no title at all is changed markup")
}

func TestParseListingCapsAndCleansEveryField(t *testing.T) {
	o := gameOpts()
	o.title = strings.Repeat("T", 500)
	o.author = strings.Repeat("A", 500)
	o.desc = strings.Repeat("d", 5000)
	o.ratings = 3
	l, outcome := parse(t, listingPage(o))
	assert.Equal(t, ListingOK, outcome)
	assert.Len(t, []rune(l.Title), maxListingTitle)
	assert.Len(t, []rune(l.Author), maxListingAuthor)
	assert.Len(t, []rune(l.Description), maxListingDescription)

	o = gameOpts()
	o.title = "Line\none\ttwo\x00three\u202e  four"
	l, _ = parse(t, listingPage(o))
	assert.NotContains(t, l.Title, "\n")
	assert.NotContains(t, l.Title, "\x00")
	assert.NotContains(t, l.Title, "  ")

	o = gameOpts()
	o.title = strings.Repeat("é", 400)
	l, _ = parse(t, listingPage(o))
	assert.Len(t, []rune(l.Title), maxListingTitle, "capped by characters, not bytes")
}

func TestParseListingCapsRatingsAndTags(t *testing.T) {
	html := strings.Replace(listingPage(gameOpts()), `"@type":"Product"`, `"@type":"Product","aggregateRating":{"ratingCount":"99999999999"}`, 1)
	l, _ := parse(t, html)
	assert.Zero(t, l.Ratings)

	html = strings.Replace(listingPage(gameOpts()), `"@type":"Product"`, `"@type":"Product","aggregateRating":{"ratingCount":"17"}`, 1)
	l, _ = parse(t, html)
	assert.Equal(t, 17, l.Ratings, "a count written as a string is read")

	var many strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&many, `<a href="/games/tag-t%c%c%c">t</a>`, 'a'+i%26, 'a'+i/26%26, 'a'+i/676)
	}
	o := gameOpts()
	o.tagsRow = many.String()
	l, outcome := parse(t, listingPage(o))
	assert.Equal(t, ListingOK, outcome)
	assert.LessOrEqual(t, len(l.Slugs), maxPageSlugs)
}

func TestParseListingIgnoresWhatACreatorWrote(t *testing.T) {
	hostile := `<div class="game_info_panel_widget"><table><tr><td>Category</td><td><a href="/tools">Tool</a></td></tr>
<tr><td>Tags</td><td><a href="/games/tag-planted">x</a></td></tr><tr><td>Author</td><td>Planted Author</td></tr></table></div>
<span class="buy_message"><span itemprop="price">$99.00 USD</span> <span class="sub">Name your own price</span></span>
<div class="donate"><a class="donate_btn" href="/x">Donate</a></div>
<meta content="games/666" name="itch:path"/><meta name="robots" content="noindex"/>
<meta property="twitter:image" content="https://img.itch.zone/planted.png"/><meta name="description" content="planted description"/>
<script type="application/ld+json">{"@type":"Product","name":"Planted Title","aggregateRating":{"ratingCount":999}}</script>`
	o := gameOpts()
	o.userHTML = hostile
	l, outcome := parse(t, listingPage(o))
	require.Equal(t, ListingOK, outcome)
	assert.Equal(t, "4000001", l.ID)
	assert.Equal(t, "Moss Garden", l.Title)
	assert.Equal(t, "mossmaker", l.Author)
	assert.Equal(t, "games", l.Category)
	assert.Equal(t, []string{"pixel-art", "puzzle", "relaxing"}, l.Slugs)
	assert.Equal(t, goodThumb, l.Thumb)
	assert.Equal(t, "A quiet game about moss & stone", l.Description)
	assert.Empty(t, l.Price)
	assert.False(t, l.PayWhatYouWant)
	assert.Zero(t, l.Ratings)

	for _, wrapper := range []string{"post_body", "user_content", "game_description", "game_comments_widget", "community_topic_post", "blockquote"} {
		o := gameOpts()
		o.noPanel = true
		page := listingPage(o)
		page = strings.Replace(page, `</div></div></body>`, `<div class="`+wrapper+`">`+hostile+`</div></div></div></body>`, 1)
		if wrapper == "blockquote" {
			page = strings.Replace(page, `<div class="blockquote">`, `<blockquote>`, 1)
		}
		_, outcome := parse(t, page)
		assert.Equal(t, ListingRestricted, outcome, "a panel inside %s is not itch.io's", wrapper)
	}
}

func TestParseListingSurvivesTruncatedAndHostileHTML(t *testing.T) {
	full := listingPage(gameOpts())
	for cut := 0; cut < len(full); cut += 11 {
		assert.NotPanics(t, func() { parse(t, full[:cut]) })
	}
	assert.NotPanics(t, func() {
		parse(t, strings.Repeat(`<div class=game_info_panel_widget><table><tr><td>Tags<td><a href="/games/tag-x">`, 5000))
	})
	assert.NotPanics(t, func() { parse(t, "\x00\xff<<<>>>&#xFFFFFFF;") })
	assert.NotPanics(t, func() {
		parse(t, `<script type="application/ld+json">{"@type":["Product"],"name":123,"aggregateRating":[]}</script>`)
	})
	assert.NotPanics(t, func() {
		parse(t, `<head><meta content="games/12" name="itch:path"/><script type="application/ld+json">[[[[</script></head>`)
	})
}

func TestParseListingReadsAnArrayTypeAndStopsAtTheBodySizeLimit(t *testing.T) {
	html := strings.Replace(listingPage(gameOpts()), `"@type":"Product"`, `"@type":["Thing","Product"]`, 1)
	l, outcome := parse(t, html)
	assert.Equal(t, ListingOK, outcome)
	assert.Equal(t, "Moss Garden", l.Title)

	padded := listingPage(gameOpts())
	padded = strings.Replace(padded, `<body`, "<!--"+strings.Repeat("x", maxGamePageBytes)+"--><body", 1)
	_, outcome = parse(t, padded)
	assert.Equal(t, ListingFailed, outcome, "the body is cut at the limit, so the info panel never arrives; that is a read that failed, not a restricted page")
}

func TestParseListingTakesTheGenreFromTheFirstValidLinkOfTheRow(t *testing.T) {
	o := gameOpts()
	o.genreRow = link("/games/tag-educational", "Educational") + ", " + link("/games/genre-puzzle", "Puzzle")
	l, outcome := parse(t, listingPage(o))
	require.Equal(t, ListingOK, outcome)
	assert.Equal(t, "Educational", l.Genre, "a Genre row link may be a tag link")
	assert.Contains(t, l.Slugs, "educational")
	assert.Contains(t, l.Slugs, "puzzle")

	o.genreRow = `<a href="https://evil.example/games/genre-x">Bad</a> ` + link("/games/genre-puzzle", "Puzzle")
	l, _ = parse(t, listingPage(o))
	assert.Equal(t, "Puzzle", l.Genre, "a link off itch.io is skipped")
}

func TestParseListingReplacesAnAuthorWithAnEmailAnywhereInTheName(t *testing.T) {
	for _, author := range []string{"kid@school.net, Bob", "Kid kid@school.net", "x@y.zz"} {
		o := gameOpts()
		o.author = author
		l, outcome := parse(t, listingPage(o))
		require.Equal(t, ListingOK, outcome)
		assert.Equal(t, "mossmaker", l.Author, author)
	}
	assert.Equal(t, "Bob", SafeAuthor("Bob", "https://bob.itch.io/g"))
	assert.Equal(t, "bob", SafeAuthor("a@b.cc", "https://bob.itch.io/g"))
}

func TestParseListingNoIndexFromAnyRobotsTagOrTheHeader(t *testing.T) {
	for _, extra := range []string{
		`<meta name="googlebot" content="noindex"/>`,
		`<meta name="itchgrep" content="noindex"/>`,
		`<meta name="robots" content="none"/>`,
		`<meta name="robots" content="index"/><meta name="googlebot" content="nofollow, noindex"/>`,
		`<meta name="ROBOTS" content="NOINDEX"/>`,
	} {
		o := gameOpts()
		o.headExtra = extra
		_, outcome := parse(t, listingPage(o))
		assert.Equal(t, ListingNoIndex, outcome, extra)
	}
	o := gameOpts()
	o.headExtra = `<meta name="robots" content="index, follow"/>`
	_, outcome := parse(t, listingPage(o))
	assert.Equal(t, ListingOK, outcome)

	for _, header := range []string{"noindex", "none", "googlebot: noindex", "nofollow, NoIndex"} {
		_, outcome := ParseListingWithHeader(strings.NewReader(listingPage(gameOpts())), "https://mossmaker.itch.io/moss-garden", header)
		assert.Equal(t, ListingNoIndex, outcome, header)
	}
	_, outcome = ParseListingWithHeader(strings.NewReader(listingPage(gameOpts())), "https://mossmaker.itch.io/moss-garden", "nofollow")
	assert.Equal(t, ListingOK, outcome)
}

func TestRobotsDirectivesAreComparedWhole(t *testing.T) {
	for _, v := range []string{"noindex", "none", "googlebot: noindex", "otherbot:noindex, nofollow", "max-image-preview:none, noindex", "noindex nofollow", "unavailable_after: 25 Jun 2030 15:00:00 PST, none",
		"noindex; nofollow", "noindex max-snippet:-1", "max-snippet:-1 noindex", "NoIndex;max-image-preview:none", "none:x", "x:none",
		"unavailable_after: Thursday, 25-Jun-2030 15:00:00 PST, noindex", "unavailable_after: 25 Jun 2030 15:00:00 PST; noindex", "max-snippet: -1, noindex"} {
		assert.True(t, robotsForbidsIndex(v), v)
	}
	for _, v := range []string{"max-image-preview:none", "max-snippet: none", "max-video-preview:none, index", "noindexing", "nonexistent", "index, follow", "", "googlebot: nofollow",
		"unavailable_after: 25 Jun 2030 15:00:00 PST", "unavailable_after: Thursday, 25-Jun-2030 15:00:00 PST", "nofollow; max-image-preview:none max-snippet:-1", "max-image-preview: none"} {
		assert.False(t, robotsForbidsIndex(v), v)
	}
	o := gameOpts()
	o.headExtra = `<meta name="robots" content="max-image-preview:none"/>`
	_, outcome := parse(t, listingPage(o))
	assert.Equal(t, ListingOK, outcome, "a preview limit is not a ban on indexing")
}

func TestFetchListingReadsTheRobotsHeader(t *testing.T) {
	listingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("X-Robots-Tag", "nofollow")
		w.Header().Add("X-Robots-Tag", "noindex")
		w.Write([]byte(listingPage(gameOpts())))
	})
	_, outcome := FetchListing(context.Background(), "https://mossmaker.itch.io/moss-garden")
	assert.Equal(t, ListingNoIndex, outcome)
}

func TestSubdomainOf(t *testing.T) {
	assert.Equal(t, "mossmaker", subdomainOf("https://MossMaker.itch.io/moss-garden"))
	assert.Equal(t, "", subdomainOf("https://itch.io/x"))
	assert.Equal(t, "", subdomainOf("https://a.b.itch.io/x"))
	assert.Equal(t, "", subdomainOf("https://example.com/x"))
	assert.Equal(t, "", subdomainOf("::"))
}

func listingServer(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	testGameClient(t, srv)
}

func TestFetchListingReadsAPageThroughTheGamePageClient(t *testing.T) {
	var ua, host atomic.Value
	listingServer(t, func(w http.ResponseWriter, r *http.Request) {
		ua.Store(r.UserAgent())
		host.Store(r.Host)
		w.Write([]byte(listingPage(gameOpts())))
	})
	l, outcome := FetchListing(context.Background(), "https://mossmaker.itch.io/moss-garden")
	assert.Equal(t, ListingOK, outcome)
	assert.Equal(t, "Moss Garden", l.Title)
	assert.Equal(t, UserAgent, ua.Load())
	assert.Equal(t, "mossmaker.itch.io", host.Load())
}

func TestFetchListingOutcomes(t *testing.T) {
	cases := map[int]ListingOutcome{404: ListingGone, 410: ListingGone, 403: ListingRefused, 500: ListingUnavailable, 502: ListingUnavailable, 418: ListingFailed}
	for status, want := range cases {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
		testGameClient(t, srv)
		_, outcome := FetchListing(context.Background(), "https://s.itch.io/g")
		assert.Equal(t, want, outcome, "status %d", status)
		srv.Close()
	}

	listingServer(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>Just a moment</html>")) })
	_, outcome := FetchListing(context.Background(), "https://s.itch.io/g")
	assert.Equal(t, ListingNoPanel, outcome)

	for _, bad := range []string{"https://evil.example/g", "http://s.itch.io/g", "https://itch.io/g", "https://s.itch.io/embed/1", ""} {
		_, outcome := FetchListing(context.Background(), bad)
		assert.Equal(t, ListingRejected, outcome, bad)
	}
}

func TestFetchListingGivesUpOn429AndRecoversAfterOne503(t *testing.T) {
	var hits atomic.Int64
	listingServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	_, outcome := FetchListing(context.Background(), "https://s.itch.io/g")
	assert.Equal(t, ListingRefused, outcome)
	assert.EqualValues(t, gamePageAttempts, hits.Load())

	hits.Store(0)
	listingServer(t, func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(listingPage(gameOpts())))
	})
	_, outcome = FetchListing(context.Background(), "https://s.itch.io/g")
	assert.Equal(t, ListingOK, outcome)
}

func TestFetchListingFollowsItchRedirectsOnlyAndAbortsWithItsContext(t *testing.T) {
	var offSite atomic.Int64
	listingServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "https://other.itch.io/new", http.StatusMovedPermanently)
		case "/off":
			offSite.Add(1)
			http.Redirect(w, r, "https://evil.example/x", http.StatusFound)
		case "/ip":
			http.Redirect(w, r, "https://10.0.0.1/x", http.StatusFound)
		case "/robots":
			http.Redirect(w, r, "https://s.itch.io/embed/5", http.StatusFound)
		case "/hang":
			<-r.Context().Done()
		default:
			w.Write([]byte(listingPage(gameOpts())))
		}
	})
	_, outcome := FetchListing(context.Background(), "https://s.itch.io/moved")
	assert.Equal(t, ListingOK, outcome)
	for _, p := range []string{"/off", "/ip", "/robots"} {
		_, outcome := FetchListing(context.Background(), "https://s.itch.io"+p)
		assert.Equal(t, ListingRejected, outcome, p)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, outcome = FetchListing(ctx, "https://s.itch.io/hang")
	assert.Equal(t, ListingAborted, outcome)
}

func TestListingOutcomeNamesAreTheStoredOnes(t *testing.T) {
	assert.Equal(t, "ok", ListingOK.String())
	assert.Equal(t, "gone", ListingGone.String())
	assert.Equal(t, "restricted", ListingRestricted.String())
	assert.Equal(t, "noindex", ListingNoIndex.String())
	assert.Equal(t, "nopanel", ListingNoPanel.String())
	assert.Equal(t, "unknown", ListingOutcome(99).String())
}
