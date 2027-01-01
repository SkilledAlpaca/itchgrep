package web

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func listing(slug string, assets, games int64) models.TagListing {
	return models.TagListing{Slug: slug, Assets: assets, Games: games, Total: assets + games}
}

func suggested(idx *suggestIndex, query, kind string) []string {
	var out []string
	for _, s := range idx.suggest(suggestWords(query), kind, nil, MaxSuggestions) {
		out = append(out, s.Slug)
	}
	return out
}

func testSuggestIndex() *suggestIndex {
	return newSuggestIndex([]models.TagListing{
		listing("tileset", 7000, 0), listing("tilemap", 2000, 0), listing("farming", 3000, 100),
		listing("farm", 100, 2000), listing("top-down", 20000, 20000), listing("pixel-art", 30000, 100000),
		listing("nsfw", 500, 500), listing("hentai", 400, 4000), listing("Bad_Slug", 50, 50),
		listing("2d", 120000, 120000), listing("low-poly", 9000, 100),
	})
}

func TestSuggestionsAreTheTagsClosestToTheWords(t *testing.T) {
	idx := testSuggestIndex()

	assert.Equal(t, []string{"tileset"}, suggested(idx, "tilset", ""), "one letter missing")
	assert.Equal(t, "tileset", suggested(idx, "tileset", "")[0], "the same word first")
	assert.Equal(t, []string{"farm"}, suggested(idx, "farmm", ""), "a typo at the end finds the shorter tag")
	assert.Equal(t, []string{"farming", "farm"}, suggested(idx, "farmin", ""), "the longer name it starts, then the shorter it extends")
	assert.Equal(t, []string{"low-poly"}, suggested(idx, "low poly", ""), "the readable name, spaces and all")
	assert.Equal(t, []string{"low-poly"}, suggested(idx, "lowpoly", ""))
	assert.Equal(t, []string{"pixel-art"}, suggested(idx, `"pixel art"`, ""), "quotation marks are not part of the word")
	assert.Empty(t, suggested(idx, "zzzzzz", ""))
}

func TestSuggestionsNeverIncludeAnExplicitTag(t *testing.T) {
	idx := testSuggestIndex()

	assert.Empty(t, suggested(idx, "nsfw", ""))
	assert.Empty(t, suggested(idx, "hentai", ""))
	assert.Empty(t, suggested(idx, "hentay", ""), "not even by a typo")
	for _, tag := range idx.tags {
		assert.False(t, models.IsExplicitTag(tag.slug), tag.slug)
		assert.Equal(t, tag.slug, normalizeTag(tag.slug), "only slugs with a page")
	}
}

func TestSuggestionsCountInTheTabsCatalog(t *testing.T) {
	idx := testSuggestIndex()

	got := idx.suggest(suggestWords("farm"), models.KindGames, nil, 4)
	require.NotEmpty(t, got)
	assert.Equal(t, "farm", got[0].Slug)
	assert.Equal(t, int64(2000), got[0].Count)

	assets := idx.suggest(suggestWords("farm"), models.KindAssets, nil, 4)
	assert.Equal(t, int64(100), assets[0].Count)
	assert.Equal(t, int64(100+2000), idx.suggest(suggestWords("farm"), "", nil, 4)[0].Count)

	only := newSuggestIndex([]models.TagListing{listing("gamesonly", 0, 50)})
	assert.Empty(t, only.suggest(suggestWords("gamesonly"), models.KindAssets, nil, 4), "a tag with nothing in this tab leads to an empty page")
}

func TestSuggestionsLeaveOutTagsAlreadyApplied(t *testing.T) {
	idx := testSuggestIndex()
	skip := func(s string) bool { return s == "tileset" }

	got := idx.suggest(suggestWords("tilset"), "", skip, 4)
	assert.Empty(t, got)
}

func TestSuggestionsAreBounded(t *testing.T) {
	assert.Empty(t, suggestWords("a an of"), "short words match half the vocabulary")
	words := suggestWords(strings.Repeat("alpha bravo charlie delta echo foxtrot golf hotel ", 40))
	assert.Len(t, words, maxSuggestWords)
	assert.Len(t, suggestWords(strings.Repeat("x", 500)), 1)
	assert.Len(t, []rune(suggestWords(strings.Repeat("x", 500))[0]), maxSuggestWordLen)
	assert.Equal(t, []string{"tileset"}, suggestWords("tileset Tileset TILESET"), "each word once")

	big := make([]models.TagListing, 0, 5000)
	for i := 0; i < 5000; i++ {
		big = append(big, listing(fmt.Sprintf("tag-%d-x", i), 100, 100))
	}
	idx := newSuggestIndex(big)
	got := idx.suggest(suggestWords("tag-1-x tag-2-x tag-3-x"), "", nil, MaxSuggestions)
	assert.LessOrEqual(t, len(got), MaxSuggestions)
}

func TestEditDistanceStopsAtTheLimit(t *testing.T) {
	assert.Equal(t, 0, editDistance("tile", "tile", 2))
	assert.Equal(t, 1, editDistance("tilset", "tileset", 1))
	assert.Equal(t, 1, editDistance("pxiel", "pixel", 1), "two letters swapped is one edit")
	assert.Equal(t, 1, editDistance("pixell", "pixel", 2))
	assert.Equal(t, -1, editDistance("tilemap", "tileset", 1))
	assert.Equal(t, -1, editDistance("abc", "abcdefgh", 2), "the lengths alone rule it out")
	assert.Equal(t, 0, editDistance("", "", 1))
}

func TestClosenessOrdersSameThenPrefixThenTypo(t *testing.T) {
	same, prefix, within := closeness("tile", "tile"), closeness("tile", "tileset"), closeness("tilset", "tileset")
	assert.Less(t, same, prefix)
	assert.Less(t, prefix, within)
	assert.Equal(t, -1, closeness("abc", "abd"), "three letters take no edits")
	assert.Equal(t, -1, closeness("dog", "horse"))
}

func TestAnEmptySearchPageOffersTagsAndTheGuide(t *testing.T) {
	r, _ := seoRouter(t)
	w := get(t, r, "/?q=pix")
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()

	assert.Contains(t, body, "No listings match")
	assert.Contains(t, body, `<a class="tag-pick" href="/tag/pixel-art">`, "Pixel art starts with the word typed")
	assert.Contains(t, body, "Read the full search guide")
	assert.Contains(t, body, `href="/help"`)

	frag := get(t, r, "/")
	assert.NotContains(t, frag.Body.String(), "Try a tag", "a page with results offers none")
}

func TestSuggestionsAreRebuiltAfterAPublishOnly(t *testing.T) {
	_, h := seoRouter(t)
	first := h.suggestIndexFor()
	assert.Same(t, first, h.suggestIndexFor(), "one index while the data is the same")
	assert.NotEmpty(t, h.tagSuggestions(templates.Filters{Query: "pix"}))
	assert.Empty(t, h.tagSuggestions(templates.Filters{}), "no words, no suggestions")
}
