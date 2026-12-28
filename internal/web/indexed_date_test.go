package web

import (
	"net/http"
	"regexp"
	"testing"
	"time"

	"itchgrep/internal/cache"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	reIndexed = regexp.MustCompile(`<p class="indexed"><button type="button" class="indexed-date">Last index <time datetime="([^"]+)" data-local-date>([A-Z][a-z]{2} \d{1,2}, \d{4})</time><span class="visually-hidden">, exact time ([^<]+ UTC)</span><span class="indexed-tip" aria-hidden="true">([^<]+ UTC)</span></button></p>`)
	reBrand   = regexp.MustCompile(`(?s)<a class="brand" href="/">.*?</a>`)
)

func TestEveryPageSaysWhenTheIndexWasPublished(t *testing.T) {
	r := shellRouter(t)
	for _, p := range shellPages() {
		w := get(t, r, p.path)
		body := w.Body.String()
		m := reIndexed.FindStringSubmatch(body)
		require.NotNil(t, m, p.name)
		when, err := time.Parse(time.RFC3339, m[1])
		require.NoError(t, err, p.name)
		assert.Equal(t, when.UTC().Format("Jan 2, 2006"), m[2], p.name+": the one date form")
		assert.Equal(t, when.UTC().Format("Jan 2, 2006, 3:04 PM")+" UTC", m[3], p.name+": the exact time")
		assert.Equal(t, m[3], m[4], p.name+": the tip shows what a screen reader hears")
		assert.Len(t, reIndexed.FindAllString(body, -1), 1, p.name)

		brand := reBrand.FindString(body)
		require.NotEmpty(t, brand, p.name)
		assert.NotContains(t, brand, "Last index", p.name+": the date is not part of the link name")
		assert.Contains(t, brand, `<span class="visually-hidden">, home</span>`, p.name)
	}
}

func TestNoDataMeansNoDateLine(t *testing.T) {
	h := NewHandler(cache.NewCache(36), 0, nil)
	r := chi.NewRouter()
	r.Get("/", h.HandleIndex)
	r.Get("/about", h.HandleAbout)
	r.NotFound(h.HandleNotFound)
	for _, target := range []string{"/", "/about", "/nope"} {
		body := get(t, r, target).Body.String()
		assert.NotContains(t, body, "Last index", target)
		assert.NotContains(t, body, `class="indexed"`, target)
		assert.Contains(t, body, `<div class="brand-wrap">`, target+": the box is still there to hold the height")
		assert.Contains(t, body, `<span class="visually-hidden">, home</span>`, target)
	}
}

func TestTheDateOnACachedPageCannotOutliveAPublishByLong(t *testing.T) {
	r := shellRouter(t)
	cached := map[string]bool{"/": true, "/?q=pixel": true, "/tag/pixel-art": true, "/new": true, "/saved": true, "/about": true}
	for target := range cached {
		w := get(t, r, target)
		require.Equal(t, http.StatusOK, w.Code, target)
		lm, err := http.ParseTime(w.Header().Get("Last-Modified"))
		require.NoError(t, err, target+": a cached page names the data it was rendered from")
		date := reIndexed.FindStringSubmatch(w.Body.String())
		require.NotNil(t, date, target)
		shown, _ := time.Parse(time.RFC3339, date[1])
		assert.False(t, lm.Before(shown.Truncate(time.Second)), target+": Last-Modified is never earlier than the date shown, so a publish moves it")
		assert.Equal(t, "public, max-age=300, s-maxage=3600", w.Header().Get("Cache-Control"), target)

		stale := getWith(t, r, target, map[string]string{"If-Modified-Since": lm.Add(-time.Second).UTC().Format(http.TimeFormat)})
		assert.Equal(t, http.StatusOK, stale.Code, target+": a copy from before the publish is replaced, not confirmed")
		assert.Contains(t, stale.Body.String(), `class="indexed"`, target)
	}
	assert.LessOrEqual(t, edgeMaxAge+fragmentMaxAge, 3900, "the longest an old date can be served after a publish, in seconds")

	stats := get(t, r, "/stats")
	assert.Equal(t, "public, max-age=60", stats.Header().Get("Cache-Control"))
	assert.Equal(t, "no-store", get(t, r, "/nope").Header().Get("Cache-Control"), "the 404 is read fresh every time")
}
