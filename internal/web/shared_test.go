package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"itchgrep/internal/cache"
	"itchgrep/internal/metrics"
	"itchgrep/pkg/models"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sharedAssets() []models.Asset {
	return []models.Asset{
		{GameId: "1001", Title: "Tiny Swords", Author: "Pixel Frog", Link: "https://pf.itch.io/ts", Price: "$4.00", InvPopularity: 1},
		{GameId: "1002", Title: "Modern <b>Interiors</b>", Author: "LimeZu", Link: "https://lz.itch.io/mi", InvPopularity: 2},
		{GameId: "1003", Title: "Lewd Thing", Author: "x", Link: "https://x.itch.io/l", Tags: []string{"hentai"}, InvPopularity: 3},
		{GameId: "1004", Title: "Plain Game", Author: "y", Link: "https://y.itch.io/g", Kind: models.KindGames, InvPopularity: 4},
	}
}

func sharedRouter(t *testing.T) *chi.Mux {
	t.Helper()
	h := NewHandler(loadedCacheOf(t, sharedAssets()), 0, nil)
	r := chi.NewRouter()
	r.Get("/shared", h.HandleShared)
	r.Head("/shared", h.HandleShared)
	r.Post("/shared/listings", h.HandleSharedListings)
	r.Get("/sitemap.xml", h.HandleSitemap)
	return r
}

func postShared(r http.Handler, contentType, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/shared/listings", strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestSharedPageIsAShellThatIsNotIndexed(t *testing.T) {
	r := sharedRouter(t)
	w := get(t, r, "/shared")
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()

	assert.Contains(t, body, `<meta name="robots" content="noindex">`)
	assert.Equal(t, "noindex", w.Header().Get("X-Robots-Tag"))
	assert.Contains(t, body, "data-shared-page")
	assert.Contains(t, body, "<noscript>")
	assert.Contains(t, body, "Needs JavaScript")
	assert.NotContains(t, get(t, r, "/sitemap.xml").Body.String(), "/shared")
}

func TestSharedListingsReturnCardsInTheOrderAskedAndSayWhatIsGone(t *testing.T) {
	r := sharedRouter(t)
	w := postShared(r, "application/json", `{"ids":["1004","1001","424242","1002","737373"]}`, nil)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()

	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
	assert.Equal(t, "noindex", w.Header().Get("X-Robots-Tag"))
	assert.Contains(t, body, `data-found="3"`)
	assert.Contains(t, body, "2 listings are no longer available.")
	assert.Equal(t, 3, strings.Count(body, `<article class="asset">`))
	assert.Less(t, strings.Index(body, "Plain Game"), strings.Index(body, "Tiny Swords"))
	assert.Less(t, strings.Index(body, "Tiny Swords"), strings.Index(body, "Modern &lt;b&gt;Interiors&lt;/b&gt;"), "titles are escaped")
	assert.NotContains(t, body, "<b>Interiors")

	one := postShared(r, "application/json", `{"ids":["1001","5"]}`, nil)
	assert.Contains(t, one.Body.String(), "1 listing is no longer available.")
}

func TestSharedListingsShowTheKindAndScoreOfACategoryListing(t *testing.T) {
	assets := append(sharedAssets(),
		models.Asset{GameId: "2001", Title: "Map Maker", Author: "tt", Link: "https://tt.itch.io/mm", Kind: models.KindTools, Score: 47, Ratings: 12, InvPopularity: 5},
		models.Asset{GameId: "2002", Title: "Plain Book", Author: "bb", Link: "https://bb.itch.io/pb", Kind: models.KindBooks, InvPopularity: 6},
	)
	h := NewHandler(loadedCacheOf(t, assets), 0, nil)
	r := chi.NewRouter()
	r.Post("/shared/listings", h.HandleSharedListings)

	w := postShared(r, "application/json", `{"ids":["2001","2002","1001"]}`, nil)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()

	assert.Equal(t, 3, strings.Count(body, `<article class="asset">`))
	assert.Equal(t, 1, strings.Count(body, `<span class="asset-kind">Tool</span>`), "the kind is said in text")
	assert.Equal(t, 1, strings.Count(body, `<span class="asset-kind">Book</span>`))
	assert.NotContains(t, body, `asset-eyebrow visually-hidden`, "with no tab, the kind label is shown, not hidden")
	assert.Contains(t, body, `<span class="rating-score">4.7</span>`)
	assert.Contains(t, body, "(12 ratings)")
	assert.Equal(t, 1, strings.Count(body, `class="asset-rating"`), "only a listing with a score and a count has the line")
	assert.Equal(t, 3, strings.Count(body, "data-collect-toggle"), "each card keeps its folder button")
}

func TestSharedListingsHideExplicitUntilAsked(t *testing.T) {
	r := sharedRouter(t)
	w := postShared(r, "application/json", `{"ids":["1001","1003"]}`, nil)
	body := w.Body.String()
	assert.NotContains(t, body, "Lewd Thing")
	assert.Contains(t, body, "1 explicit listing hidden")
	assert.Contains(t, body, "data-shared-explicit")
	assert.Contains(t, body, `data-found="1"`)

	shown := postShared(r, "application/json", `{"ids":["1001","1003"],"explicit":true}`, nil).Body.String()
	assert.Contains(t, shown, "Lewd Thing")
	assert.Contains(t, shown, "Including 1 explicit listing")
	assert.Contains(t, shown, "Hide")
}

func TestSharedListingsAcceptsAForm(t *testing.T) {
	r := sharedRouter(t)
	w := postShared(r, "application/x-www-form-urlencoded", "ids=1001,1002", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Tiny Swords")
}

func TestSharedListingsRefuseWhatTheyShouldNot(t *testing.T) {
	r := sharedRouter(t)
	many := make([]string, 201)
	for i := range many {
		many[i] = "1001"
	}
	cases := []struct {
		name        string
		contentType string
		body        string
		headers     map[string]string
		want        int
	}{
		{"201 ids", "application/json", `{"ids":["` + strings.Join(many, `","`) + `"]}`, nil, http.StatusBadRequest},
		{"no ids", "application/json", `{"ids":[]}`, nil, http.StatusBadRequest},
		{"not digits", "application/json", `{"ids":["12a"]}`, nil, http.StatusBadRequest},
		{"markup", "application/json", `{"ids":["<script>"]}`, nil, http.StatusBadRequest},
		{"too long an id", "application/json", `{"ids":["1234567890123456"]}`, nil, http.StatusBadRequest},
		{"numbers are not ids", "application/json", `{"ids":[1001]}`, nil, http.StatusBadRequest},
		{"broken json", "application/json", `{"ids":`, nil, http.StatusBadRequest},
		{"huge body", "application/json", `{"ids":["1001"],"pad":"` + strings.Repeat("x", 20000) + `"}`, nil, http.StatusRequestEntityTooLarge},
		{"other type", "text/plain", `1001`, nil, http.StatusUnsupportedMediaType},
		{"no type", "", `1001`, nil, http.StatusUnsupportedMediaType},
		{"other origin", "application/json", `{"ids":["1001"]}`, map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"cross-site fetch", "application/json", `{"ids":["1001"]}`, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same site is not same origin", "application/json", `{"ids":["1001"]}`, map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"same origin", "application/json", `{"ids":["1001"]}`, map[string]string{"Origin": "http://example.com", "Sec-Fetch-Site": "same-origin"}, http.StatusOK},
	}
	for _, c := range cases {
		w := postShared(r, c.contentType, c.body, c.headers)
		assert.Equal(t, c.want, w.Code, c.name)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"), c.name)
	}

	assert.Equal(t, http.StatusMethodNotAllowed, get(t, r, "/shared/listings").Code, "ids never travel in an address")
}

func TestSharedListingsAnswer200ForTwoHundredIDsAndDropDuplicates(t *testing.T) {
	r := sharedRouter(t)
	ids := make([]string, 200)
	for i := range ids {
		ids[i] = "1001"
	}
	w := postShared(r, "application/json", `{"ids":["`+strings.Join(ids, `","`)+`"]}`, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 1, strings.Count(w.Body.String(), `<article class="asset">`))
}

func TestSharedListingsBeforeTheFirstLoadAreUnavailableAndUncached(t *testing.T) {
	h := NewHandler(cache.NewCache(36), 0, nil)
	r := chi.NewRouter()
	r.Post("/shared/listings", h.HandleSharedListings)
	w := postShared(r, "application/json", `{"ids":["1001"]}`, nil)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
}

func TestNoIDEverReachesTheLogOrTheMetrics(t *testing.T) {
	lines := captureEvents(t)
	m := metrics.New()
	h := NewHandler(loadedCacheOf(t, sharedAssets()), 0, m)
	r := chi.NewRouter()
	r.Use(RequestLogger(false, nil, m))
	r.Post("/shared/listings", h.HandleSharedListings)

	req := httptest.NewRequest(http.MethodPost, "/shared/listings", strings.NewReader(`{"ids":["1001","1002","987654321"]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	bad := httptest.NewRequest(http.MethodPost, "/shared/listings", strings.NewReader(`{"ids":["1001","12x"]}`))
	bad.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(httptest.NewRecorder(), bad)

	require.NotEmpty(t, *lines)
	for _, line := range *lines {
		for _, id := range []string{"1001", "1002", "987654321", "12x"} {
			assert.NotContains(t, line, id)
		}
		assert.Contains(t, line, `"query":false`)
	}
	snap, err := json.Marshal(m.Snapshot())
	require.NoError(t, err)
	for _, id := range []string{"1001", "987654321"} {
		assert.NotContains(t, string(snap), id)
	}
}
