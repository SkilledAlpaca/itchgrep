package web

import (
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"itchgrep/internal/cache"
	"itchgrep/internal/storage"
	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testVocab() *vocabulary {
	return newVocabulary([]string{"pixel-art", "low-poly", "poly", "2d", "3d", "horror", "no-ai", "sci-fi", "rpg", "c", "ゲーム", "pixel", "art"})
}

func tokens(p hashParse) []string {
	var out []string
	for _, t := range p.Tokens {
		s := t.slug
		if t.unknown != "" {
			s = "?" + t.unknown
		}
		if t.hide {
			s = "-" + s
		}
		out = append(out, s)
	}
	return out
}

func TestHashParserCases(t *testing.T) {
	v := testVocab()
	cases := []struct {
		name, in, text string
		want           []string
		found          bool
	}{
		{"no hash is untouched", "  knight   king ", "  knight   king ", nil, false},
		{"one tag", "#horror", "", []string{"horror"}, true},
		{"tag and text", "knight #horror castle", "knight castle", []string{"horror"}, true},
		{"text after a tag is a tag name while it matches", "#low poly knight", "knight", []string{"low-poly"}, true},
		{"readable name", "#Pixel Art", "", []string{"pixel-art"}, true},
		{"hyphenated as typed", "#pixel-art", "", []string{"pixel-art"}, true},
		{"longest name wins over a shorter one", "#pixel art tiles", "tiles", []string{"pixel-art"}, true},
		{"a shorter name when the longer is not one", "#pixel tiles", "tiles", []string{"pixel"}, true},
		{"adjacent tags", "#horror #2d #3d", "", []string{"horror", "2d", "3d"}, true},
		{"adjacent multi-word tags", "#low poly #pixel art", "", []string{"low-poly", "pixel-art"}, true},
		{"hide", "-#horror", "", []string{"-horror"}, true},
		{"show and hide", "#2d -#3d dungeon", "dungeon", []string{"2d", "-3d"}, true},
		{"acronym name", "#no ai", "", []string{"no-ai"}, true},
		{"unknown tag keeps the words after it", "#nonsense knight", "knight", []string{"?nonsense"}, true},
		{"unknown hidden tag", "-#nonsense", "", []string{"-?nonsense"}, true},
		{"bare hash is dropped", "knight # castle", "knight castle", nil, true},
		{"bare hide is dropped", "knight -# castle", "knight castle", nil, true},
		{"hash alone", "#", "", nil, true},
		{"a hash inside a word is text", "C# game", "C# game", nil, false},
		{"a hash inside a word after a tag", "#horror C#", "C#", []string{"horror"}, true},
		{"double hash is text", "##horror", "##horror", nil, false},
		{"hash after a name is text", "#horror#2d", "#horror#2d", nil, false},
		{"quoted phrase is text", `"#horror castle" knight`, `"#horror castle" knight`, nil, false},
		{"quoted c sharp", `"c# #unity"`, `"c# #unity"`, nil, false},
		{"tag then a phrase", `#horror "low poly"`, `"low poly"`, []string{"horror"}, true},
		{"phrase breaks a tag name", `#low "poly"`, `"poly"`, []string{"?low"}, true},
		{"an unclosed quote is ordinary text", `#horror "castle`, `"castle`, []string{"horror"}, true},
		{"duplicates are kept for the filters to ignore", "#horror #horror", "", []string{"horror", "horror"}, true},
		{"dash alone is text", "- foo -bar", "- foo -bar", nil, false},
		{"Unicode tag", "#ゲーム 勇者", "勇者", []string{"ゲーム"}, true},
		{"Unicode text with a hash word", "勇者 #", "勇者", nil, true},
		{"uppercase", "#HORROR", "", []string{"horror"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := parseHashTags(c.in, v)
			assert.Equal(t, c.text, p.Text, "text")
			assert.Equal(t, c.want, tokens(p), "tokens")
			assert.Equal(t, c.found, p.Found, "found")
		})
	}
}

func TestHashParserBoundsLongNamesAndInput(t *testing.T) {
	v := testVocab()
	long := "#" + strings.Repeat("a", 5000)
	p := parseHashTags(long, v)
	require.Len(t, p.Tokens, 1)
	assert.LessOrEqual(t, len([]rune(p.Tokens[0].unknown)), maxNoteName+1)

	many := strings.Repeat("#horror ", 20000)
	p = parseHashTags(many, v)
	assert.Len(t, p.Tokens, 20000)
	assert.Empty(t, p.Text)

	words := "#" + strings.Repeat("word ", 5000)
	p = parseHashTags(words, v)
	assert.Equal(t, []string{"?word"}, tokens(p))
	assert.Equal(t, strings.TrimSpace(strings.Repeat("word ", 4999)), p.Text)
}

func TestHashParserIsAFixedPoint(t *testing.T) {
	v := testVocab()
	pieces := []string{"#", "-#", "#horror", "-#2d", "#low", "poly", "pixel", "art", "#pixel", "c#", "##", `"`, `"low`, `poly"`, "knight", "#ゲーム", "-", "#nonsense", " ", "#no", "ai", "#a#b"}
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 5000; i++ {
		var parts []string
		for n := rng.Intn(9); n >= 0; n-- {
			parts = append(parts, pieces[rng.Intn(len(pieces))])
		}
		in := strings.Join(parts, " ")
		once := parseHashTags(in, v)
		twice := parseHashTags(once.Text, v)
		assert.Empty(t, twice.Tokens, "no token survives in %q -> %q", in, once.Text)
		assert.Equal(t, once.Text, twice.Text, "fixed point for %q", in)
	}
}

func TestApplyHashTagsFoldsTokensIntoFilters(t *testing.T) {
	v := testVocab()
	f := templates.Filters{Query: "knight #horror -#3d #low poly", Price: "free"}
	got, notes, found := applyHashTags(f, v)
	require.True(t, found)
	assert.Empty(t, notes.Lines)
	assert.Equal(t, "knight", got.Query)
	assert.Equal(t, []string{"horror", "low-poly"}, got.Tags)
	assert.Equal(t, []string{"3d"}, got.NotTags)
	assert.Equal(t, "free", got.Price, "other filters are carried")
}

func TestApplyHashTagsTagsAlreadyInTheURLAreNoOps(t *testing.T) {
	v := testVocab()
	f := templates.Filters{Query: "#horror"}.WithTag("horror")
	got, notes, _ := applyHashTags(f, v)
	assert.Equal(t, []string{"horror"}, got.Tags)
	assert.Empty(t, notes.Lines)
	assert.Empty(t, got.Query)
}

func TestApplyHashTagsShownAndHiddenFollowsTheLastInstruction(t *testing.T) {
	v := testVocab()
	got, _, _ := applyHashTags(templates.Filters{Query: "#horror -#horror"}, v)
	assert.Empty(t, got.Tags)
	assert.Equal(t, []string{"horror"}, got.NotTags)

	got, _, _ = applyHashTags(templates.Filters{Query: "-#horror #horror"}, v)
	assert.Equal(t, []string{"horror"}, got.Tags)
	assert.Empty(t, got.NotTags)
}

func TestApplyHashTagsNamesUnknownTagsOnceAndTheLimitsThatWereHit(t *testing.T) {
	v := testVocab()
	got, notes, _ := applyHashTags(templates.Filters{Query: "#nope #nope #2d #3d #horror #rpg #sci-fi"}, v)
	assert.Equal(t, []string{"2d", "3d", "horror", "rpg"}, got.Tags)
	require.Len(t, notes.Lines, 2)
	assert.Equal(t, "No tag is called “#nope”.", notes.Lines[0])
	assert.Equal(t, "You can combine up to four tags.", notes.Lines[1])

	_, notes, _ = applyHashTags(templates.Filters{Query: "-#2d -#3d -#horror -#rpg -#sci-fi"}, v)
	require.Len(t, notes.Lines, 1)
	assert.Equal(t, "You can hide up to four tags.", notes.Lines[0])
}

func TestApplyHashTagsDropsRelevanceSortWhenNoTextIsLeft(t *testing.T) {
	got, _, _ := applyHashTags(templates.Filters{Query: "#horror", Sort: "relevance"}, testVocab())
	assert.Empty(t, got.Sort)
	assert.Empty(t, got.Query)
}

func TestApplyHashTagsLeavesPlainSearchesAlone(t *testing.T) {
	f := templates.Filters{Query: "C# tutorial"}
	got, notes, found := applyHashTags(f, testVocab())
	assert.False(t, found)
	assert.Equal(t, f, got)
	assert.Empty(t, notes.Lines)
}

func hashRouter(t *testing.T) *chi.Mux {
	t.Helper()
	h := NewHandler(loadedLikeCache(t), 0, nil)
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/results", h.HandleResults)
	r.Get("/results/tags", h.HandleResultsTags)
	return r
}

func TestHashSearchRedirectsToTheCanonicalAddressOnThisSite(t *testing.T) {
	r := hashRouter(t)
	w := get(t, r, "/?q=pixel+%232d+-%23music&price=free")
	require.Equal(t, http.StatusFound, w.Code)
	loc := w.Header().Get("Location")
	assert.Equal(t, "/?not=music&price=free&q=pixel&tags=2d", loc)
	u, err := url.Parse(loc)
	require.NoError(t, err)
	assert.Empty(t, u.Host, "the redirect never leaves this site")
	assert.True(t, strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//"))

	again := get(t, r, loc)
	assert.Equal(t, http.StatusOK, again.Code, "the canonical address does not redirect again")
}

func TestHashSearchWithOnlyATagLandsOnTheTagFilter(t *testing.T) {
	r := hashRouter(t)
	w := get(t, r, "/?q=%23pixel+art")
	require.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "/?tags=pixel-art", w.Header().Get("Location"))
	assert.Equal(t, "/", get(t, r, "/?q=%23").Header().Get("Location"), "a bare hash is dropped")
}

func TestHashSearchPlainTextAndTrickyTextDoNotRedirect(t *testing.T) {
	r := hashRouter(t)
	for _, target := range []string{"/?q=c%23", "/?q=c%23+game", "/?q=%22%232d+pixel%22", "/?q=%23%232d"} {
		w := get(t, r, target)
		assert.Equal(t, http.StatusOK, w.Code, target)
	}
}

func TestHashSearchWithAnUnknownTagRendersInPlaceWithTheMessage(t *testing.T) {
	r := hashRouter(t)
	w := get(t, r, "/?q=pixel+%23nonsense")
	require.Equal(t, http.StatusOK, w.Code, "a redirect would swallow the message")
	body := w.Body.String()
	assert.Contains(t, body, "No tag is called “#nonsense”.")
	assert.Contains(t, body, `value="pixel #nonsense"`, "what was typed stays in the box")
}

func TestHashSearchOverTheLimitRendersInPlaceWithTheMessage(t *testing.T) {
	r := hashRouter(t)
	w := get(t, r, "/?tags=2d,pixel-art,icons,music&q=%232d+%23x")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "No tag is called")
}

func TestHashSearchSameAnswerOnTheHtmxPath(t *testing.T) {
	r := hashRouter(t)
	page := get(t, r, "/?q=pixel+%232d")
	require.Equal(t, http.StatusFound, page.Code)
	canon := get(t, r, page.Header().Get("Location")).Body.String()

	frag := get(t, r, "/results?q=pixel+%232d&page=1")
	require.Equal(t, http.StatusOK, frag.Code)
	assert.Equal(t, "/?q=pixel&tags=2d", frag.Header().Get("HX-Push-Url"), "the pushed address is the clean one")
	assert.Contains(t, frag.Body.String(), `data-query="pixel"`, "the box is told what text is left")

	cards := func(b string) []string { return cardIDs(b) }
	assert.Equal(t, cards(canon), cards(frag.Body.String()))
}

func TestHashSearchHtmxPathCarriesTheMessages(t *testing.T) {
	r := hashRouter(t)
	frag := get(t, r, "/results?q=%23nonsense&page=1")
	require.Equal(t, http.StatusOK, frag.Code)
	assert.Contains(t, frag.Body.String(), "No tag is called “#nonsense”.")
	assert.Contains(t, frag.Body.String(), `id="result-status"`)
}

func TestTagListEndpointServesTheWholeVocabulary(t *testing.T) {
	r := hashRouter(t)
	w := get(t, r, "/results/tags")
	require.Equal(t, http.StatusOK, w.Code)
	for _, slug := range []string{"2d", "pixel-art", "icons", "music"} {
		assert.Contains(t, w.Body.String(), `data-slug="`+slug+`"`)
	}
	assert.Equal(t, "public, max-age=300, s-maxage=3600", w.Header().Get("Cache-Control"))
}

func loadedManyTagsCache(t *testing.T) *cache.Cache {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	assets := []models.Asset{
		{GameId: "1", Title: "Pixel Tileset", Author: "ana", Link: "https://ana.itch.io/t",
			Tags: []string{"aa", "bb", "cc", "dd", "ee", "ff"}, InvPopularity: 1},
		{GameId: "2", Title: "Pixel Icons", Author: "bo", Link: "https://bo.itch.io/i",
			Tags: []string{"gg", "hh", "ii", "jj", "kk"}, InvPopularity: 2},
	}
	require.NoError(t, storage.PutAssets(assets))
	index, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	for _, a := range assets {
		require.NoError(t, index.Index(a.GameId, models.NewIndexedAsset(a, 0)))
	}
	require.NoError(t, index.Close())
	c := cache.NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	return c
}

func TestAFifthTagIsAnsweredWithAMessageNotDroppedSilently(t *testing.T) {
	h := NewHandler(loadedManyTagsCache(t), 0, nil)
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/results", h.HandleResults)

	cases := []struct{ name, query, note, other string }{
		{"show", "tags=aa,bb,cc,dd&q=%23ee+tileset", "You can combine up to four tags.", "You can hide up to four tags."},
		{"hide", "not=gg,hh,ii,jj&q=-%23kk+pixel", "You can hide up to four tags.", "You can combine up to four tags."},
	}
	for _, c := range cases {
		page := get(t, r, "/?"+c.query)
		require.Equal(t, http.StatusOK, page.Code, c.name+": rendered in place, so the message is seen")
		body := page.Body.String()
		assert.Equal(t, 1, strings.Count(body, `<span class="tags-note">`+c.note+`</span>`), c.name)
		assert.NotContains(t, body, `<span class="tags-note">`+c.other, c.name)
		assert.Regexp(t, `value="(-?#[a-z]+) [a-z]+"`, body, c.name+": what was typed stays in the box")
		assert.Contains(t, body, `<title>`+map[string]string{"show": "tileset", "hide": "pixel"}[c.name], c.name+": the rest of the search is kept, without the tag word")
		assert.NotContains(t, body, `class="tags-note">No tag`, c.name+": the dropped tag is not treated as an unknown word")

		frag := get(t, r, "/results?page=1&"+c.query)
		require.Equal(t, http.StatusOK, frag.Code, c.name)
		assert.Equal(t, 1, strings.Count(frag.Body.String(), `<span class="tags-note">`+c.note+`</span>`), c.name+": same on the htmx path")
		assert.Contains(t, frag.Body.String(), c.note, c.name+": and in the status line that is announced")
	}

	ok := get(t, r, "/?tags=aa,bb,cc&q=%23dd+tileset")
	assert.Equal(t, http.StatusFound, ok.Code, "within the limit the search goes through")

	both := get(t, r, "/?tags=aa,bb,cc,dd&not=gg,hh,ii,jj&q=%23ee+-%23kk")
	assert.Contains(t, both.Body.String(), "You can combine up to four tags.")
	assert.Contains(t, both.Body.String(), "You can hide up to four tags.")

	twice := get(t, r, "/?tags=aa,bb,cc,dd&q=%23ee+%23ff")
	assert.Equal(t, 1, strings.Count(twice.Body.String(), `<span class="tags-note">You can combine`), "one message per kind, not per tag")
}

// The How to search popup explains five examples in words. This holds each
// explanation to what the parser does with that example.
func TestHelpExamplesDoWhatTheyClaim(t *testing.T) {
	v := testVocab()

	plain := parseHashTags("knight", v)
	assert.False(t, plain.Found)
	assert.Equal(t, "knight", plain.Text)

	phrase := parseHashTags(`"dark fantasy"`, v)
	assert.False(t, phrase.Found, "a phrase in quotation marks is text, not a tag")
	assert.Equal(t, `"dark fantasy"`, phrase.Text)

	show := parseHashTags("#pixel art", v)
	assert.Equal(t, []string{"pixel-art"}, tokens(show), "the words after # are read as one tag name")
	assert.Empty(t, strings.TrimSpace(show.Text))

	hide := parseHashTags("-#horror", v)
	assert.Equal(t, []string{"-horror"}, tokens(hide))

	both := parseHashTags("knight #pixel art -#horror", v)
	assert.Equal(t, []string{"pixel-art", "-horror"}, tokens(both))
	assert.Equal(t, "knight", strings.TrimSpace(both.Text))

	for _, hint := range []string{"knight -#horror", "#low poly", "tileset 16x16", `"dark fantasy"`} {
		p := parseHashTags(hint, v)
		for _, tok := range p.Tokens {
			assert.Empty(t, tok.unknown, hint)
		}
	}
}
