package templates

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const hostile = "</script><script>alert(1)</script><!-- \u2028 \u2029 & \" ' <b>"

func TestJSONLDCannotCloseItsScriptOrOpenAComment(t *testing.T) {
	out, err := JSONLD(map[string]any{"name": hostile, "nested": []any{hostile}})
	require.NoError(t, err)

	for _, bad := range []string{"</", "<!--", "<script", "\u2028", "\u2029", "<", ">"} {
		assert.NotContains(t, out, bad, "escaped: "+strings.ReplaceAll(bad, "\u2028", "U+2028"))
	}
	var back map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &back), "still valid JSON")
	assert.Equal(t, hostile, back["name"], "and it decodes to exactly what went in")
}

func TestJSONLDReportsAnEncodingErrorInsteadOfAHalfDocument(t *testing.T) {
	_, err := JSONLD(map[string]any{"bad": make(chan int)})
	assert.Error(t, err)
}

func TestStructuredDataBlockHasNoRawMarkupEvenForAHostileTagName(t *testing.T) {
	out := TagJSONLD("x", hostile, hostile, hostile)
	for _, bad := range []string{"</", "<!--", "\u2028", "\u2029"} {
		assert.NotContains(t, out, bad)
	}
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &doc))
	assert.Equal(t, hostile, doc["name"])
}

func TestHeadMarkupEscapesWhatReachesATitleOrDescription(t *testing.T) {
	shell := Shell{Meta: Meta{Description: hostile, Canonical: BaseURL + "/x", JSONLD: HomeJSONLD()}}
	html := render(t, LayoutHead(hostile, nil, shell, About(Freshness{}, Coverage{})))

	head := html[:strings.Index(html, "</head>")]
	assert.NotContains(t, head, "<script>alert(1)")
	assert.NotContains(t, head, "<b>")
	assert.Equal(t, 1, strings.Count(head, `type="application/ld+json"`))
	title := regexp.MustCompile(`(?s)<title>(.*?)</title>`).FindStringSubmatch(head)
	require.NotNil(t, title)
	assert.NotContains(t, title[1], "<")
	for _, m := range regexp.MustCompile(`<meta (?:name|property)="(?:description|og:title|og:description|twitter:title|twitter:description)" content="([^"]*)"`).FindAllStringSubmatch(head, -1) {
		assert.NotContains(t, m[1], "<", m[0])
		assert.NotContains(t, m[1], `"`, m[0])
	}
}

func TestEmptyMetaIsTheSiteWideDescriptionAndNothingElse(t *testing.T) {
	html := render(t, Layout("T", Shell{}, About(Freshness{}, Coverage{})))
	assert.Contains(t, html, `<meta name="description" content="`+defaultDescription+`">`)
	for _, absent := range []string{`name="robots"`, `rel="canonical"`, `og:`, `twitter:`, "ld+json"} {
		assert.NotContains(t, html, absent)
	}
}

func TestNoindexShellsCarryRobotsAndNoCard(t *testing.T) {
	html := render(t, Layout("T", Shell{Meta: NoIndexMeta()}, About(Freshness{}, Coverage{})))
	assert.Contains(t, html, `<meta name="robots" content="noindex">`)
	assert.NotContains(t, html, `rel="canonical"`)
	assert.NotContains(t, html, `og:image`)

	follow := render(t, Layout("T", Shell{Meta: Meta{Robots: RobotsNoIndexFollow}}, About(Freshness{}, Coverage{})))
	assert.Contains(t, follow, `<meta name="robots" content="noindex, follow">`)
}

func results(total, assets, games int64) Results {
	return Results{Total: total, HasGames: true, Catalogs: &CatalogCounts{Assets: assets, Games: games}}
}

func TestTagTextNamesWhatTheTagHolds(t *testing.T) {
	for _, c := range []struct {
		name                          string
		r                             Results
		title, description, lede      string
		descriptionHas, descriptionNo []string
	}{
		{
			name:        "assets and games",
			r:           results(36, 30, 6),
			title:       "Pixel art Game Assets and Games on itch.io — itchgrep",
			description: "36 listings tagged Pixel art on itch.io: 30 game assets and 6 games, most popular first. Search them by title, author, and description.",
			lede:        "36 listings tagged Pixel art: 30 game assets and 6 games, most popular first.",
		},
		{
			name:        "assets only",
			r:           results(30, 30, 0),
			title:       "Pixel art Game Assets on itch.io — itchgrep",
			description: "30 game assets tagged Pixel art on itch.io, most popular first. Search them by title, author, and description.",
			lede:        "30 game assets tagged Pixel art, most popular first.",
		},
		{
			name:        "games only",
			r:           results(1200, 0, 1200),
			title:       "Pixel art Games on itch.io — itchgrep",
			description: "1,200 games tagged Pixel art on itch.io, most popular first. Search them by title, author, and description.",
			lede:        "1,200 games tagged Pixel art, most popular first.",
		},
		{
			name:        "one game",
			r:           results(1, 0, 1),
			title:       "Pixel art Games on itch.io — itchgrep",
			description: "1 game tagged Pixel art on itch.io, most popular first. Search them by title, author, and description.",
			lede:        "1 game tagged Pixel art, most popular first.",
		},
		{
			name:        "no breakdown",
			r:           Results{Total: 25, HasGames: true},
			title:       "Pixel art Game Assets and Games on itch.io — itchgrep",
			description: "25 listings tagged Pixel art on itch.io, most popular first. Search them by title, author, and description.",
			lede:        "25 listings tagged Pixel art, most popular first.",
		},
		{
			name:        "nothing",
			r:           results(0, 0, 0),
			title:       "Pixel art Game Assets and Games on itch.io — itchgrep",
			description: "No listings tagged Pixel art are in the itchgrep index right now.",
			lede:        "No listings tagged Pixel art are in the index right now.",
		},
	} {
		assert.Equal(t, c.title, TagPageTitle("pixel-art", c.r), c.name)
		assert.Equal(t, c.description, TagPageDescription("pixel-art", c.r), c.name)
		assert.Equal(t, c.lede, TagPageLede("pixel-art", c.r), c.name)
	}
}

func TestTagTextUsesTheReadableNameOfAcronymsAndSymbols(t *testing.T) {
	assert.Equal(t, "2D Game Assets and Games on itch.io — itchgrep", TagPageTitle("2d", results(40, 20, 20)))
	assert.Equal(t, "Dungeons & Dragons Game Assets and Games on itch.io — itchgrep", TagPageTitle("dungeons-and-dragons", results(40, 20, 20)))
}

func TestPageTextHasNoStraightQuotationMarks(t *testing.T) {
	for _, s := range []string{HomeTitle, HomeDescription, NewDescription, AboutDescription, PrivacyDescription, StatsDescription, SavedDescription, TagsDescription(), defaultDescription,
		TagPageDescription("shoot-em-up", results(30, 30, 0)), TagPageLede("shoot-em-up", results(30, 30, 0)), tagIndexLede(5), imageAlt} {
		assert.False(t, strings.ContainsAny(s, `"'`), s)
	}
}

func TestMetaDescriptionsStayInsideWhatASearchResultShows(t *testing.T) {
	for _, s := range []string{HomeDescription, NewDescription, AboutDescription, PrivacyDescription, StatsDescription, TagsDescription(),
		TagPageDescription("pixel-art", results(1200, 1000, 200))} {
		assert.LessOrEqual(t, len([]rune(s)), 160, s)
		assert.GreaterOrEqual(t, len([]rune(s)), 60, s)
	}
}

func TestSitemapStopsAtFiftyThousandAddresses(t *testing.T) {
	tags := make([]models.TagListing, 0, MaxSitemapURLs+10)
	for i := 0; i < MaxSitemapURLs+10; i++ {
		tags = append(tags, models.TagListing{Slug: fmt.Sprintf("t%06d", i), Total: int64(100 + i%7)})
	}
	doc := NewSitemap(tags, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	assert.Len(t, doc.URLs, MaxSitemapURLs, "at the protocol limit")
	body, err := doc.Render()
	require.NoError(t, err)
	var back struct {
		URLs []struct{ Loc string } `xml:"url"`
	}
	require.NoError(t, xml.Unmarshal(body, &back))
	assert.Len(t, back.URLs, MaxSitemapURLs)

	seen := map[string]bool{}
	for _, u := range doc.URLs {
		assert.False(t, seen[u.Loc], "no address twice: "+u.Loc)
		seen[u.Loc] = true
	}
	for i, u := range doc.URLs[len(sitemapPages):] {
		if i > 0 {
			assert.Less(t, strings.TrimPrefix(doc.URLs[len(sitemapPages)+i-1].Loc, BaseURL+"/tag/"), strings.TrimPrefix(u.Loc, BaseURL+"/tag/"), "slug order is kept after the cut")
		}
	}
}

func TestSitemapUnderTheLimitKeepsEveryTag(t *testing.T) {
	doc := NewSitemap([]models.TagListing{{Slug: "a", Total: 20}, {Slug: "b", Total: 99}}, time.Time{})
	assert.Len(t, doc.URLs, len(sitemapPages)+2)
	for _, u := range doc.URLs {
		assert.Empty(t, u.LastMod, "no data time, no date")
	}
}

func TestGroupTagsPutsDigitsFirstThenLettersThenTheRest(t *testing.T) {
	tags := []models.TagListing{{Slug: "-odd"}, {Slug: "2d"}, {Slug: "3d"}, {Slug: "action"}, {Slug: "adventure"}, {Slug: "zombie"}, {Slug: "1-bit"}}
	got := GroupTags(tags)
	var labels []string
	for _, g := range got {
		labels = append(labels, g.Label)
	}
	assert.Equal(t, []string{"0–9", "A", "Z", "Other"}, labels)
	assert.Len(t, got[0].Tags, 3)
	assert.Len(t, got[1].Tags, 2)
	assert.Equal(t, "tags-0-9", got[0].ID)
	assert.Equal(t, "tags-other", got[3].ID)
	assert.Empty(t, GroupTags(nil))
}

func TestAllTagsPageIsPlainLinksWithJumps(t *testing.T) {
	tags := []models.TagListing{{Slug: "2d", Total: 1500}, {Slug: "action", Total: 30}}
	html := render(t, TagIndex(GroupTags(tags), len(tags)))

	assert.Contains(t, html, `<nav class="tagindex-jumps" aria-label="Jump to a letter">`)
	assert.Contains(t, html, `<a href="#tags-0-9">0–9</a>`)
	assert.Contains(t, html, `<a class="tag-pick" href="/tag/2d">`)
	assert.Contains(t, html, `title="1,500 listings"`)
	assert.Contains(t, html, `>2K<span`, "the short count is rounded")
	assert.NotContains(t, html, "hx-")
	assert.NotContains(t, html, "<script")
}

func TestRelatedTagsOnATagPageLinkToTheirOwnPageButKeepTheInPageSwap(t *testing.T) {
	f := Filters{Tags: []string{"pixel-art"}}
	r := sampleResults()
	r.TagPage = "pixel-art"
	html := render(t, TagBlock(f, r))

	row := regexp.MustCompile(`<a class="tag-pick" href="(/tag/[^"]+)" hx-get="([^"]+)"`).FindAllStringSubmatch(html, -1)
	require.NotEmpty(t, row, "related tags are plain links to their own pages")
	for _, m := range row {
		slug := strings.TrimPrefix(m[1], "/tag/")
		assert.Contains(t, m[2], "pixel-art", "the swap still narrows the current tag: "+m[2])
		assert.Contains(t, m[2], slug, "and adds the related one: "+m[2])
		assert.Contains(t, m[2], "tags=", m[2])
		assert.True(t, strings.HasPrefix(m[2], "/results?"), "in place, through the results fragment")
	}
	assert.NotRegexp(t, `<a class="tag-pick" href="/\?tags=`, html, "no related tag is a query-string link any more")
	assert.NotRegexp(t, `href="/tag/[^"]*" rel="nofollow"`, html, "and a tag page link is followable")
}

func TestRelatedTagHrefsDoNotChangeOffATagPage(t *testing.T) {
	f := Filters{Tags: []string{"pixel-art"}}
	r := sampleResults()
	html := render(t, TagBlock(f, r))
	assert.Regexp(t, `<a class="tag-pick" href="/\?tags=`, html, "a narrowed search keeps its query-string links")
	assert.NotRegexp(t, `<a class="tag-pick" href="/tag/`, html)

	bare := render(t, TagBlock(Filters{}, sampleResults()))
	assert.Regexp(t, `<a class="tag-pick" href="/tag/`, bare, "the front page still points at tag pages")
}

func TestFooterLinksToAllTags(t *testing.T) {
	assert.Contains(t, render(t, Footer(Shell{})), `<a href="/tags">All Tags</a>`)
	assert.Contains(t, render(t, Footer(Shell{Current: PageTags})), `<a href="/tags" aria-current="page">All Tags</a>`)
}

func TestTagBlockLinksToTheAllTagsPage(t *testing.T) {
	html := render(t, TagBlock(Filters{}, sampleResults()))
	assert.Contains(t, html, `<a class="tags-more" href="/tags">All Tags</a>`)
	assert.NotContains(t, html, "Tags A to Z", "it clashed with the A to Z sort button")

	onTagPage := sampleResults()
	onTagPage.TagPage = "pixel-art"
	assert.NotContains(t, render(t, TagBlock(Filters{}, onTagPage)), `href="/tags"`, "the breadcrumb already links /tags")
}
