package web

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"itchgrep/internal/cache"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/blevesearch/bleve/v2"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadedDetailsCache holds assets, games, and tools. Every fourth listing is
// rated, enough for the Hidden gems sort, and the details are on the rated ones.
func loadedDetailsCache(t *testing.T, withDetails bool) *cache.Cache {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	var assets []models.Asset
	for i := 0; i < 480; i++ {
		a := models.Asset{
			GameId: fmt.Sprintf("a%03d", i), Title: fmt.Sprintf("Pack %03d", i), Author: "ana",
			Link: fmt.Sprintf("https://ana.itch.io/p%d", i), InvPopularity: int64(i + 1),
		}
		switch i % 6 {
		case 1:
			a.Kind = models.KindGames
		case 2:
			a.Kind = "tools"
		}
		if withDetails && i%4 == 0 {
			a.Score, a.Ratings = 49, 12
			if i%8 == 0 {
				a.Score, a.Ratings = 30, 400
			}
			a.Platforms = []string{"windows", "linux"}
			a.Engines = []string{"Godot"}
			a.Licenses = []string{"CC0"}
			a.Session = "hour"
			a.Inputs = []string{"gamepad"}
			a.Languages = []string{"en", "es"}
			a.Access = []string{"subtitles"}
		}
		assets = append(assets, a)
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

func detailsRouter(t *testing.T, withDetails bool) *chi.Mux {
	h := NewHandler(loadedDetailsCache(t, withDetails), 0, nil)
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/results", h.HandleResults)
	return r
}

func TestParseDetailsKeepsOnlyShortValidWords(t *testing.T) {
	q := url.Values{
		"platform": {"windows"}, "engine": {"godot"}, "license": {"cc-by"}, "session": {"hour"},
		"input": {"gamepad"}, "lang": {"es"}, "access": {"subtitles"},
	}
	d := parseDetails(q)
	assert.Equal(t, models.DetailFilter{Platform: "windows", Engine: "godot", License: "cc-by", Session: "hour", Input: "gamepad", Language: "es", Access: "subtitles"}, d)

	bad := url.Values{
		"platform": {"beos"}, "engine": {"Godot Engine"}, "license": {strings.Repeat("a", 200)},
		"session": {"forever"}, "input": {"<script>"}, "lang": {"xx"}, "access": {"x"},
	}
	assert.True(t, parseDetails(bad).IsZero())
}

func TestKindParamTakesTheMoreCategories(t *testing.T) {
	for _, k := range models.MoreKinds {
		f := parseFilterValues(url.Values{"kind": {k}}, money.Rates{})
		assert.Equal(t, k, f.Kind)
	}
	assert.Equal(t, "", parseFilterValues(url.Values{"kind": {"misc"}}, money.Rates{}).Kind)
}

func TestSortParamTakesGems(t *testing.T) {
	assert.Equal(t, models.SortGems, parseFilterValues(url.Values{"sort": {"gems"}}, money.Rates{}).Sort)
}

var scoreLine = regexp.MustCompile(`class="asset-rating"`)

func TestCardsShowAScoreOnlyWhereItIsKnown(t *testing.T) {
	r := detailsRouter(t, true)
	body := get(t, r, "/").Body.String()
	assert.Contains(t, body, `<span class="rating-n">(12 ratings)</span>`)
	assert.Contains(t, body, `<span class="rating-score">4.9</span>`)
	assert.Contains(t, body, `<span class="visually-hidden">Rated </span>`)
	n := len(scoreLine.FindAllString(body, -1))
	assert.Greater(t, n, 0)
	assert.Less(t, n, strings.Count(body, `class="asset"`), "unrated listings have no score line")
}

func TestDatasetWithoutDetailsLooksAsItDid(t *testing.T) {
	r := detailsRouter(t, false)
	body := get(t, r, "/").Body.String()
	for _, absent := range []string{"asset-rating", "more-filters", "Hidden gems", "gems-note"} {
		assert.NotContains(t, body, absent)
	}
	assert.Contains(t, body, `kind=tools`, "the tabs still know the categories")
}

func TestMoreTabsAppearOnlyWithCategories(t *testing.T) {
	body := get(t, detailsRouter(t, true), "/").Body.String()
	assert.Contains(t, body, "data-more-tabs")
	assert.Contains(t, body, `kind=tools`)
	assert.NotContains(t, body, `kind=books`, "a category with no listings has no tab")
	assert.NotContains(t, body, `class="catalog-tabs has-counts is-open"`)

	body = get(t, detailsRouter(t, true), "/?kind=tools").Body.String()
	assert.Contains(t, body, "is-open")
	assert.Contains(t, body, `aria-expanded="true"`)
	assert.Contains(t, body, "<title>Tools")
}

func TestHiddenGemsSortAndNote(t *testing.T) {
	r := detailsRouter(t, true)
	body := get(t, r, "/").Body.String()
	assert.Contains(t, body, `value="gems"`)
	assert.NotContains(t, body, "gems-note")

	body = get(t, r, "/?sort=gems").Body.String()
	assert.Contains(t, body, "gems-note")
	assert.Contains(t, body, models.GemsNote())
	assert.NotContains(t, body, "(400 ratings)", "a listing with 400 ratings is not a hidden gem")
}

func TestMoreFiltersPanelFiltersAndKeepsItsChoices(t *testing.T) {
	r := detailsRouter(t, true)
	body := get(t, r, "/").Body.String()
	assert.Contains(t, body, `id="more-filters"`)
	assert.Contains(t, body, `aria-label="More filters"`)
	assert.Contains(t, body, `<option value="godot">Godot</option>`)
	assert.Contains(t, body, `Not every listing has these details yet.`)

	body = get(t, r, "/?platform=windows&session=hour").Body.String()
	assert.Contains(t, body, `<option value="windows" selected>`)
	assert.Contains(t, body, `class="more-filters-count"`)
	assert.Contains(t, body, "Clear these filters")

	none := get(t, r, "/?engine=unity")
	assert.Equal(t, 302, none.Code, "an engine no listing has is dropped, not shown as an empty page")
	assert.Equal(t, "/", none.Header().Get("Location"))
}

func TestDetailParamsSurviveOtherForms(t *testing.T) {
	r := detailsRouter(t, true)
	body := get(t, r, "/?engine=godot").Body.String()
	assert.Contains(t, body, `name="engine" value="godot"`)
}

func TestDetailChoicesKeepOneAddressAndSurviveIntoPaging(t *testing.T) {
	r := detailsRouter(t, true)
	rec := get(t, r, "/?platform=windows&engine=godot")
	assert.Equal(t, 302, rec.Code, "the same choices in another order are one page, at one address")
	assert.Equal(t, "/?engine=godot&platform=windows", rec.Header().Get("Location"))

	body := get(t, r, "/?engine=godot&platform=windows").Body.String()
	assert.Contains(t, body, `engine=godot&amp;page=2&amp;platform=windows`, "the next page keeps the choices")
	assert.Contains(t, body, `covers=all&amp;engine=godot&amp;platform=windows`, "so does the feed address")

	page2 := get(t, r, "/results?engine=godot&page=2&platform=windows").Body.String()
	assert.Contains(t, page2, `engine=godot&amp;page=3&amp;platform=windows`)
}

func TestUnknownDetailWordIsDroppedFromTheAddress(t *testing.T) {
	r := detailsRouter(t, true)
	rec := get(t, r, "/?platform=beos")
	assert.Equal(t, 302, rec.Code)
	assert.Equal(t, "/", rec.Header().Get("Location"))
}
