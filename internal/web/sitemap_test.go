package web

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/cache"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sitemapXML is an independent decode target - it mirrors the public shape
// of a sitemap without depending on the templates package's own encoding
// types, the same reasoning atomFeedXML uses for the feed in handlers_test.go.
type sitemapXML struct {
	XMLName xml.Name `xml:"urlset"`
	URLs    []struct {
		Loc     string `xml:"loc"`
		LastMod string `xml:"lastmod"`
	} `xml:"url"`
}

func TestSitemapListsFixedPagesAndTags(t *testing.T) {
	r, _ := seoRouter(t)

	w := get(t, r, "/sitemap.xml")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/xml; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Equal(t, "public, max-age=86400", w.Header().Get("Cache-Control"))

	var doc sitemapXML
	require.NoError(t, xml.Unmarshal(w.Body.Bytes(), &doc), "the rendered body must be parseable XML")

	var locs []string
	for _, u := range doc.URLs {
		locs = append(locs, u.Loc)
	}
	assert.Contains(t, locs, "https://itchgrep.com/")
	assert.Contains(t, locs, "https://itchgrep.com/about")
	assert.Contains(t, locs, "https://itchgrep.com/stats")
	assert.Contains(t, locs, "https://itchgrep.com/privacy")
	assert.Contains(t, locs, "https://itchgrep.com/new")
	assert.Contains(t, locs, "https://itchgrep.com/tags")
	assert.Contains(t, locs, "https://itchgrep.com/trends")
	assert.Contains(t, locs, "https://itchgrep.com/help")
	assert.Contains(t, locs, "https://itchgrep.com/tag/pixel-art")
	assert.Contains(t, locs, "https://itchgrep.com/tag/only-games")
	assert.Contains(t, locs, "https://itchgrep.com/tag/2d")
	assert.NotContains(t, locs, "https://itchgrep.com/results", "robots.txt disallows query strings; the sitemap must not advertise a path it tells crawlers to skip")
	assert.NotContains(t, locs, "https://itchgrep.com/saved", "saved says noindex")
}

func TestSitemapHoldsExactlyTheTagsAtOrAboveTheLimit(t *testing.T) {
	r, _ := seoRouter(t)
	w := get(t, r, "/sitemap.xml")
	require.Equal(t, http.StatusOK, w.Code)

	var doc sitemapXML
	require.NoError(t, xml.Unmarshal(w.Body.Bytes(), &doc))
	locs := map[string]bool{}
	for _, u := range doc.URLs {
		locs[u.Loc] = true
	}
	assert.True(t, locs["https://itchgrep.com/tag/at-limit"], "exactly 20 is in")
	assert.False(t, locs["https://itchgrep.com/tag/under-limit"], "19 is out")
	assert.False(t, locs["https://itchgrep.com/tag/thin"])
	assert.False(t, locs["https://itchgrep.com/tag/Bad_Slug"], "a slug the tag page would 404 on is never listed")
	assert.False(t, locs["https://itchgrep.com/tag/bad_slug"])

	var tags int
	for loc := range locs {
		if strings.HasPrefix(loc, "https://itchgrep.com/tag/") {
			tags++
		}
	}
	assert.Equal(t, 4, tags, "pixel-art, at-limit, only-games, 2d, and no other")
}

func TestSitemapDatesOnlyThePagesThatComeFromTheData(t *testing.T) {
	r, h := seoRouter(t)
	w := get(t, r, "/sitemap.xml")
	require.Equal(t, http.StatusOK, w.Code)

	var doc sitemapXML
	require.NoError(t, xml.Unmarshal(w.Body.Bytes(), &doc))
	want := h.cache.DataUpdatedTime().UTC().Format(time.RFC3339)
	for _, u := range doc.URLs {
		switch u.Loc {
		case "https://itchgrep.com/about", "https://itchgrep.com/privacy", "https://itchgrep.com/stats", "https://itchgrep.com/help":
			assert.Empty(t, u.LastMod, u.Loc+" is fixed text and carries no date")
		default:
			assert.Equal(t, want, u.LastMod, u.Loc+" is dated with the last data update")
		}
	}
	_, err := time.Parse(time.RFC3339, want)
	assert.NoError(t, err)
}

func TestEverySitemapAddressAnswers200AndIsIndexable(t *testing.T) {
	r, _ := seoRouter(t)
	var doc sitemapXML
	require.NoError(t, xml.Unmarshal(get(t, r, "/sitemap.xml").Body.Bytes(), &doc))
	require.Greater(t, len(doc.URLs), 6)
	for _, u := range doc.URLs {
		path := strings.TrimPrefix(u.Loc, "https://itchgrep.com")
		w := get(t, r, path)
		require.Equal(t, http.StatusOK, w.Code, path)
		body := w.Body.String()
		assert.NotContains(t, body, `name="robots"`, path+" is in the sitemap, so it must not say noindex")
		assert.Contains(t, body, `<link rel="canonical" href="`+u.Loc+`">`, path)
	}
}

func TestSitemapIsAvailableBeforeTheCacheLoads(t *testing.T) {
	// Unlike a query page this runs no bleve search - a cold cache just has
	// an empty tag list to add to the fixed pages - so this renders 200, not
	// 503, even before the first crawl has published anything.
	r, _ := newTestRouter()
	w := get(t, r, "/sitemap.xml")

	assert.Equal(t, http.StatusOK, w.Code)
	var doc sitemapXML
	require.NoError(t, xml.Unmarshal(w.Body.Bytes(), &doc))
	var locs []string
	for _, u := range doc.URLs {
		locs = append(locs, u.Loc)
	}
	assert.Contains(t, locs, "https://itchgrep.com/about", "the fixed pages exist regardless of the cache")
}

func TestAnEmptySitemapBuiltBeforeTheLoadIsNeverKeptOrCalledGoodForADay(t *testing.T) {
	loaded := loadedLikeCache(t)
	require.NoError(t, loaded.Close())
	require.NoError(t, storage.PutTags([]models.Tag{{Slug: "pixel-art"}}))
	c := cache.NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	h := NewHandler(c, 0, nil)

	w := httptest.NewRecorder()
	h.HandleSitemap(w, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	entries, _ := h.bodies.size()
	assert.Zero(t, entries, "an empty sitemap is not remembered for the dataset that loads next")

	require.NoError(t, c.RefreshDataCache())
	w = httptest.NewRecorder()
	h.HandleSitemap(w, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	assert.Contains(t, w.Header().Get("Cache-Control"), "public")
	assert.Contains(t, w.Body.String(), "<lastmod>", "a loaded dataset dates the pages that come from it")
}
