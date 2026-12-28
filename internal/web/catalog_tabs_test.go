package web

import (
	"regexp"
	"testing"

	"itchgrep/internal/cache"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadedAssetsOnlyCache(t *testing.T) *cache.Cache {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	assets := []models.Asset{
		{GameId: "a1", Title: "Fresh Tileset", Author: "ana", Link: "https://ana.itch.io/a", InvPopularity: 1},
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

func TestCatalogTabsAppearOnlyWhenTheIndexHoldsGames(t *testing.T) {
	withGames := chi.NewRouter()
	withGames.Get("/", NewHandler(loadedMixedCache(t), 0, nil).HandleIndex)
	body := get(t, withGames, "/").Body.String()
	assert.Contains(t, body, `aria-label="Catalog"`)
	assert.Contains(t, body, "results", "a mixed index counts results")

	assetsOnly := chi.NewRouter()
	assetsOnly.Get("/", NewHandler(loadedAssetsOnlyCache(t), 0, nil).HandleIndex)
	body = get(t, assetsOnly, "/").Body.String()
	assert.NotContains(t, body, `aria-label="Catalog"`, "the field exists but there are no games to browse")
	assert.Contains(t, body, "assets")
}

// tabLabel is what a tab's link says, in the order a reader meets it.
func tabLabel(body, name string) string {
	re := regexp.MustCompile(`(?s)<a class="cat-tab[^"]*"[^>]*>` + name + `<span class="visually-hidden">([^<]*)</span>\s*<span class="cat-count"[^>]*>([^<]*)</span>`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return name + "|" + m[2] + "|" + m[1]
}

func TestCatalogTabsCarryTheirCounts(t *testing.T) {
	r := chi.NewRouter()
	r.Get("/", NewHandler(loadedMixedCache(t), 0, nil).HandleIndex)

	body := get(t, r, "/").Body.String()
	assert.Equal(t, "All|3|, 3 results", tabLabel(body, "All"))
	assert.Equal(t, "Assets|1|, 1 result", tabLabel(body, "Assets"))
	assert.Equal(t, "Games|2|, 2 results", tabLabel(body, "Games"))

	body = get(t, r, "/?q=game").Body.String()
	assert.Equal(t, "All|2|, 2 results", tabLabel(body, "All"))
	assert.Equal(t, "Assets|0|, 0 results", tabLabel(body, "Assets"), "an empty tab stays a link with a zero")
	assert.Equal(t, "Games|2|, 2 results", tabLabel(body, "Games"))
	assert.Contains(t, body, `<a class="cat-tab" href="/?kind=assets&amp;q=game"`)

	body = get(t, r, "/?kind=games&q=game").Body.String()
	assert.Equal(t, "Games|2|, 2 results", tabLabel(body, "Games"))
	assert.Contains(t, body, "2 games")
}

func TestLoadMoreAndAssetsOnlyPagesCarryNoTabCounts(t *testing.T) {
	r := chi.NewRouter()
	h := NewHandler(loadedMixedCache(t), 0, nil)
	r.Get("/results", h.HandleResults)
	body := get(t, r, "/results?page=2").Body.String()
	assert.NotContains(t, body, "cat-count")
	assert.NotContains(t, body, "cat-tab")

	assetsOnly := chi.NewRouter()
	assetsOnly.Get("/", NewHandler(loadedAssetsOnlyCache(t), 0, nil).HandleIndex)
	assert.NotContains(t, get(t, assetsOnly, "/").Body.String(), "cat-count")
}
