package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/cache"
	"itchgrep/internal/storage"
	"itchgrep/internal/web/templates"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func resetWeeks(t *testing.T) {
	t.Helper()
	require.NoError(t, os.RemoveAll(filepath.Join(storage.Dir(), storage.TagCountsDirName)))
}

func putWeekAt(t *testing.T, at time.Time, assets, games map[string]int64, assetListings, gameListings int64) {
	t.Helper()
	y, w := at.ISOWeek()
	require.NoError(t, storage.PutTagCountsWeek(storage.TagCountsWeek{
		Version: storage.TagCountsVersion, Week: fmt.Sprintf("%04d-W%02d", y, w), Time: at,
		Assets: storage.TagCountSet{Listings: assetListings, Tags: assets},
		Games:  storage.TagCountSet{Listings: gameListings, Tags: games},
	}))
}

func trendsRouter(t *testing.T) (*chi.Mux, *handler) {
	t.Helper()
	r, h := seoRouter(t)
	resetWeeks(t)
	return r, h
}

var reTimeTag = regexp.MustCompile(`</?time[^>]*>`)

func trendsText(body string) string {
	body = reTimeTag.ReplaceAllString(body, "")
	return strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, " ")), " ")
}

func TestTrendsWithNoCountsStillListsTheMostUsedTags(t *testing.T) {
	r, _ := trendsRouter(t)
	w := get(t, r, "/trends")
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()

	assert.Contains(t, body, `<h1 class="page-title">Tag Trends</h1>`)
	assert.Contains(t, trendsText(body), "Trends have not started yet")
	assert.Contains(t, body, `href="/tag/pixel-art"`, "the live tags are linked")
	assert.Contains(t, trendsText(body), "Listings with each tag in the current index.")
	assert.Equal(t, "https://itchgrep.com/trends", first(reCanonical, body))
	assert.Empty(t, first(reRobots, body), "indexable")
	assert.Equal(t, "itch.io Tag Trends: Rising, Most Used, and New — itchgrep", first(reTitle, body))
	assert.NotEmpty(t, first(reDescription, body))
	assert.Contains(t, body, "application/ld+json")
	assert.Equal(t, "public, max-age=300, s-maxage=3600", w.Header().Get("Cache-Control"))
	assert.NotRegexp(t, `\sstyle=`, body)
}

func TestTrendsAfterOneWeekSaysWhenTheRestStarts(t *testing.T) {
	r, _ := trendsRouter(t)
	putWeekAt(t, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 500, "2d": 50}, map[string]int64{"puzzle": 9}, 1000, 20)

	body := get(t, r, "/trends").Body.String()
	text := trendsText(body)
	assert.Contains(t, text, "itchgrep saved its first tag counts on Dec 28, 2026. Rising and new tags start after the next weekly update, about Jan 4, 2027.")
	assert.NotContains(t, text, "Not enough data yet.")
	assert.NotContains(t, text, "Rising Tags")
	assert.Contains(t, text, "Listings with each tag at the Dec 28, 2026 update.")
	assert.Contains(t, body, `href="/tag/pixel-art"`)
}

func TestTrendsCompareTheTwoNewestWeeksAndNothingOlder(t *testing.T) {
	r, _ := trendsRouter(t)
	putWeekAt(t, time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC), map[string]int64{"ancient-tag": 9000, "pixel-art": 1}, nil, 100, 0)
	putWeekAt(t, time.Date(2026, 12, 14, 3, 0, 0, 0, time.UTC), map[string]int64{"ancient-tag": 9000, "pixel-art": 100, "2d": 200}, nil, 1000, 0)
	putWeekAt(t, time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 100, "2d": 200}, nil, 1000, 0)
	putWeekAt(t, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 150, "2d": 210, "at-limit": 60}, nil, 1100, 0)

	body := get(t, r, "/trends").Body.String()
	text := trendsText(body)
	assert.NotContains(t, body, "Ancient tag", "only the newest two weeks are read")
	assert.Contains(t, text, "Counts from the update on Dec 28, 2026, compared with Dec 21, 2026. Updated weekly.")
	assert.Contains(t, text, "Pixel art +50%")
	assert.Contains(t, text, "At limit", "reached 50 since the earlier week")
	assert.NotContains(t, text, "Not enough data yet")
}

func TestTrendsNeverListExplicitTagsAndOnlyLinkTagsThatHaveAPage(t *testing.T) {
	r, _ := trendsRouter(t)
	putWeekAt(t, time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC), map[string]int64{"nsfw": 100, "pixel-art": 100, "vanished": 100}, nil, 1000, 0)
	putWeekAt(t, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC), map[string]int64{"nsfw": 900, "hentai": 500, "pixel-art": 150, "vanished": 160}, nil, 1000, 0)

	body := get(t, r, "/trends").Body.String()
	assert.NotRegexp(t, `(?i)nsfw|hentai`, body)
	assert.Contains(t, body, `href="/tag/pixel-art"`)
	assert.NotContains(t, body, `href="/tag/vanished"`, "no listing carries it now, so it has no page")
	assert.Contains(t, body, "Vanished")
}

func TestTrendsHideGrowthWhenTheTotalMoved(t *testing.T) {
	r, _ := trendsRouter(t)
	putWeekAt(t, time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 100}, map[string]int64{"puzzle": 100}, 1000, 1000)
	putWeekAt(t, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 200}, map[string]int64{"puzzle": 200}, 1000, 2000)

	text := trendsText(get(t, r, "/trends").Body.String())
	assert.Contains(t, text, "The number of games changed by 100% since Dec 21, 2026, from 1,000 to 2,000.")
	assert.Contains(t, text, "rising tags are hidden for games")
	assert.NotContains(t, text, "assets changed by")
	assert.Contains(t, text, "Pixel art +100%")
}

func TestTrendsSurviveADamagedFile(t *testing.T) {
	r, _ := trendsRouter(t)
	putWeekAt(t, time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 100}, nil, 1000, 0)
	dir := filepath.Join(storage.Dir(), storage.TagCountsDirName)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "2026-W53.json.gz"), []byte("not gzip"), 0o644))

	w := get(t, r, "/trends")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, trendsText(w.Body.String()), "Trends need two weekly counts", "the damaged week is skipped, the good one stands alone")
	matches, _ := filepath.Glob(filepath.Join(dir, "2026-W53.json.gz.corrupt-*"))
	assert.Len(t, matches, 1)
}

func TestTrendsFilesAreReadOncePerPublishNotPerRequest(t *testing.T) {
	r, h := trendsRouter(t)
	putWeekAt(t, time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 100}, nil, 1000, 0)
	putWeekAt(t, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 150}, nil, 1000, 0)
	first := get(t, r, "/trends").Body.String()
	require.Contains(t, trendsText(first), "Pixel art +50%")

	resetWeeks(t)
	for i := 0; i < 5; i++ {
		assert.Equal(t, first, get(t, r, "/trends").Body.String(), "served from the lists kept, with the files gone")
	}

	h.trendsMu.Lock()
	h.trendsChecked = time.Now().Add(-2 * trendsRecheck)
	h.trendsMu.Unlock()
	assert.NotEqual(t, first, get(t, r, "/trends").Body.String(), "after the recheck time a changed folder is noticed")
}

func TestTrendsNoticeAWeekRecordedAfterThePublish(t *testing.T) {
	r, h := trendsRouter(t)
	putWeekAt(t, time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 100}, nil, 1000, 0)
	require.Contains(t, trendsText(get(t, r, "/trends").Body.String()), "Trends need two weekly counts")

	putWeekAt(t, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 150}, nil, 1000, 0)
	h.trendsMu.Lock()
	h.trendsChecked = time.Now().Add(-2 * trendsRecheck)
	h.trendsMu.Unlock()
	assert.Contains(t, trendsText(get(t, r, "/trends").Body.String()), "Pixel art +50%")
}

func TestTrendsViewKeepsOnlyTheRowsThePageDraws(t *testing.T) {
	r, h := trendsRouter(t)
	older, newer := map[string]int64{}, map[string]int64{}
	for i := 0; i < 3000; i++ {
		s := fmt.Sprintf("tag-%04d", i)
		older[s], newer[s] = 200, int64(200+i%50)
	}
	putWeekAt(t, time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC), older, nil, 100000, 0)
	putWeekAt(t, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC), newer, nil, 100000, 0)
	require.Equal(t, http.StatusOK, get(t, r, "/trends").Code)

	view := h.trendsView
	require.NotNil(t, view)
	for _, k := range [][]int{{len(view.Assets.Used), len(view.Assets.Rising), len(view.Assets.New)}} {
		for _, n := range k {
			assert.LessOrEqual(t, n, 10)
		}
	}
}

func TestTrendsValidatorIsNeverOlderThanTheNewestWeek(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	data := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)

	assert.Equal(t, now.Add(-time.Hour), trendsValidator(data, now.Add(-time.Hour), now), "a week recorded after the data was published moves the validator")
	assert.Equal(t, data, trendsValidator(data, data.Add(-time.Hour), now), "an older week leaves it")
	assert.Equal(t, data, trendsValidator(data, time.Time{}, now), "no week leaves it")
	assert.Equal(t, data, trendsValidator(data, now.Add(time.Hour), now), "a week dated in the future is not believed")
	assert.True(t, trendsValidator(time.Time{}, now, now).IsZero(), "nothing loaded stays unloaded")
}

func TestTrendsAnswers304ToAnUnchangedPage(t *testing.T) {
	r, _ := trendsRouter(t)
	putWeekAt(t, time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 100}, nil, 1000, 0)
	putWeekAt(t, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC), map[string]int64{"pixel-art": 150}, nil, 1000, 0)
	w := get(t, r, "/trends")
	require.Equal(t, http.StatusOK, w.Code)
	lm, err := http.ParseTime(w.Header().Get("Last-Modified"))
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/trends", nil)
	req.Header.Set("If-Modified-Since", lm.Format(http.TimeFormat))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotModified, w.Code)
}

func TestTrendsBeforeAnythingHasLoadedIsNotReady(t *testing.T) {
	h := NewHandler(cache.NewCache(36), 0, nil)
	r := chi.NewRouter()
	r.Get("/trends", h.HandleTrends)
	w := get(t, r, "/trends")

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}

func TestTrendsIsLinkedFromTheFooterAndAllTags(t *testing.T) {
	r, _ := trendsRouter(t)
	assert.Contains(t, get(t, r, "/about").Body.String(), `<a href="/trends">Trends</a>`)
	assert.Contains(t, get(t, r, "/tags").Body.String(), `<a href="/trends">See which tags are rising</a>`)
	assert.Contains(t, get(t, r, "/trends").Body.String(), `<a href="/trends" aria-current="page">Trends</a>`)
}

func TestWeekDateFallsBackToTheMondayOfTheWeek(t *testing.T) {
	got := weekDate(storage.TagCountsWeek{Week: "2026-W53"})
	assert.Equal(t, time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC), got)
	assert.True(t, weekDate(storage.TagCountsWeek{Week: "junk"}).IsZero())
}

func TestHelpPageIsServedCacheableAndIndexable(t *testing.T) {
	r, _ := seoRouter(t)
	w := get(t, r, "/help")
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()

	assert.Equal(t, "How to Search itch.io Games and Assets — itchgrep", first(reTitle, body))
	assert.Equal(t, "https://itchgrep.com/help", first(reCanonical, body))
	assert.Equal(t, "public, max-age=300, s-maxage=3600", w.Header().Get("Cache-Control"))
	assert.Contains(t, body, `<h1 class="page-title">How to Search</h1>`)
}

func TestGuideExamplesDoWhatTheyClaim(t *testing.T) {
	r, _ := seoRouter(t)
	v := newVocabulary([]string{"pixel-art", "horror"})
	for _, ex := range templates.GuideExamples() {
		w := get(t, r, ex.Href())
		if w.Code == http.StatusFound {
			w = get(t, r, w.Header().Get("Location"))
		}
		assert.Equal(t, http.StatusOK, w.Code, ex.Href())

		for _, tok := range parseHashTags(ex.Query, v).Tokens {
			assert.Empty(t, tok.unknown, ex.Query)
		}
	}

	tag := parseHashTags("#pixel art", v)
	assert.Equal(t, []string{"pixel-art"}, tokens(tag), "tags can have more than one word")
	both := parseHashTags("knight #pixel art -#horror", v)
	assert.Equal(t, []string{"pixel-art", "-horror"}, tokens(both))
	assert.Equal(t, "knight", strings.TrimSpace(both.Text))
}
