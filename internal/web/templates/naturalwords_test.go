package templates

import (
	"regexp"
	"strings"
	"testing"

	"itchgrep/internal/web/static"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTagNamesKeepTheirCapitals(t *testing.T) {
	for slug, want := range map[string]string{
		"25d": "2.5D", "3ds": "3DS", "moba": "MOBA", "souls-like": "Soulslike", "3d-platformer": "3D platformer",
		"nes": "NES", "gba": "GBA", "rpg": "RPG", "fps": "FPS", "vr": "VR", "ai": "AI", "ui": "UI",
		"nsfw": "NSFW", "lgbtqia": "LGBTQIA", "psx": "PSX", "hd": "HD", "1-bit": "1-bit",
		"tactical-rpg": "Tactical RPG", "pixel-art": "Pixel art", "ludum-dare-54": "Ludum Dare 54", "rpg-maker-mz-plugin": "RPG Maker MZ plugin", "nes-rom": "NES ROM",
	} {
		assert.Equal(t, want, TagName(slug), slug)
	}
}

func TestPhrasesUseNamesAndNaturalWords(t *testing.T) {
	r := sampleResults()
	by := Filters{}.WithAuthor("Tallbeard Studios")
	assert.Equal(t, "2 assets by Tallbeard Studios", resultStatus(by, r))
	without := Filters{}.WithNotTag("asset-pack")
	assert.Equal(t, "2 assets without Asset pack", resultStatus(without, r))
	all := Filters{Query: "knight"}.WithTag("pixel-art").WithNotTag("3d").WithNotTag("music").WithAuthor("LimeZu")
	assert.Equal(t, "2 assets for knight, Pixel art by LimeZu without 3D and Music", resultStatus(all, r))
	assert.Equal(t, "Games — itchgrep", PageTitle(Filters{Kind: models.KindGames}, ""))
	assert.Equal(t, "Assets — itchgrep", PageTitle(Filters{Kind: models.KindAssets}, ""))
}

func TestTagPageHeadingUsesTheDisplayName(t *testing.T) {
	r := sampleResults()
	r.TagPage = "3d-platformer"
	html := render(t, TagHead(r))
	assert.Contains(t, html, ">3D platformer</h1>")
	assert.Contains(t, html, "tagged 3D platformer,")
}

func TestOpenTagListIsOneColumnWhenNarrowAndNamesWrap(t *testing.T) {
	css, err := static.FS.ReadFile("app.css")
	require.NoError(t, err)
	assert.Regexp(t, `(?s)@container tags \(max-width: 27rem\) \{\s*\.tags\.is-open \.tag-grid \{\s*grid-template-columns: minmax\(0, 1fr\)`, string(css))
	tagName := regexp.MustCompile(`(?s)\n\.tag-name \{.*?\n\}`).FindString(string(css))
	require.NotEmpty(t, tagName)
	assert.NotContains(t, tagName, "nowrap")
	assert.NotContains(t, tagName, "ellipsis")
}

func TestNoScriptAllTagsDoesNotListThePopularTagsTwice(t *testing.T) {
	r := sampleResults()
	r.AllTags = r.Tags
	html := render(t, TagBlock(Filters{AllTags: true}, r))
	assert.Regexp(t, `<ul class="tag-grid" data-list="popular"[^>]* hidden`, html)
	assert.NotRegexp(t, `<ul class="tag-grid" data-list="popular"[^>]* hidden`, render(t, TagBlock(Filters{}, r)))
}

func TestInfiniteScrollIsTheLastControlInTheRowAndHasItsTip(t *testing.T) {
	r := mixedResults()
	html := render(t, FilterRow(Filters{}, r))
	assert.Greater(t, strings.Index(html, `data-autoload`), strings.Index(html, `sort-form`), "the Tab order is unchanged")
	assert.Contains(t, html, `class="autoload-tip"`)
}

func TestTheNotFoundTumbleweedPlaysOnceInsideFiveSeconds(t *testing.T) {
	css, err := static.FS.ReadFile("app.css")
	require.NoError(t, err)
	for _, m := range regexp.MustCompile(`animation:\s*(itch-[a-z]+)[^;]*;`).FindAllStringSubmatch(string(css), -1) {
		assert.NotContains(t, m[0], "infinite", m[1])
		assert.Regexp(t, `\s1\s`, m[0], m[1]+" plays once")
	}
	assert.Contains(t, string(css), "--itch-roll: 4.2s")
	assert.Contains(t, string(css), "--fl-go: 0.3s")
}
