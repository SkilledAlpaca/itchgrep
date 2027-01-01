package web

import (
	"fmt"
	"net/http"
	"sync"
	"time"

	"itchgrep/internal/cache"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/internal/web/templates"
)

// /trends is rendered from the two newest weekly tag counts.
//
// Reading them is the one expensive thing about the page, so it is done once
// per publish and never per request: trendsFor keeps the lists the page draws
// (ten rows each of rising, most used, and new tags, per kind, a few kilobytes)
// and drops the counts they came from. Only the newest two week files are
// opened (storage.GetRecentTagCounts), not the two years the folder can hold.
//
// A publish records its week after the listings are written, so the data time
// can move before the new week exists. The view is therefore also rebuilt when
// the newest week file changes, which costs one directory read at most once a
// minute. A request in between serves the lists it has.
const (
	// trendsRecheck is the least time between two looks at the newest week file.
	trendsRecheck = time.Minute

	// trendsWeeksRead is how many weeks the page compares.
	trendsWeeksRead = 2

	// trendsUnreadable is the stamp of a view built after a read failed, which no
	// directory ever has, so the next recheck tries again.
	trendsUnreadable = "!unreadable"
)

// trendsState is the handler's cached view of the trends page.
type trendsState struct {
	trendsMu      sync.Mutex
	trendsView    *templates.Trends
	trendsData    time.Time
	trendsStamp   string
	trendsChecked time.Time
}

// trendsFor is the page's lists for the loaded data and the newest weeks.
func (h *handler) trendsFor() templates.Trends {
	data := h.cache.DataUpdatedTime()
	now := time.Now()

	h.trendsMu.Lock()
	defer h.trendsMu.Unlock()
	if h.trendsView != nil && h.trendsData.Equal(data) {
		if now.Sub(h.trendsChecked) < trendsRecheck {
			return *h.trendsView
		}
		h.trendsChecked = now
		if storage.TagCountsStamp() == h.trendsStamp {
			return *h.trendsView
		}
	}
	stamp := storage.TagCountsStamp()
	view := h.buildTrends()
	if view.Unavailable {
		stamp = trendsUnreadable
	}
	h.trendsView, h.trendsData, h.trendsStamp, h.trendsChecked = &view, data, stamp, now
	return view
}

// buildTrends reads the newest weeks and shapes the page's lists.
func (h *handler) buildTrends() templates.Trends {
	stored, err := storage.GetRecentTagCounts(trendsWeeksRead)
	if err != nil {
		logging.Error("Reading the weekly tag counts for /trends failed: %v", err)
	}
	weeks := make([]templates.TrendWeek, 0, len(stored))
	for _, w := range stored {
		weeks = append(weeks, templates.TrendWeek{
			Date:   weekDate(w),
			Assets: templates.TrendSet{Listings: w.Assets.Listings, Tags: w.Assets.Tags},
			Games:  templates.TrendSet{Listings: w.Games.Listings, Tags: w.Games.Tags},
		})
	}
	var live templates.TrendWeek
	if len(weeks) == 0 {
		live = h.liveTrendWeek()
	}
	t := templates.NewTrends(weeks, live, h.cache.HasTag)
	t.Unavailable = err != nil
	if f := h.freshness(); f.DueKnown() && f.Due.After(time.Now()) {
		t.NextUpdate = f.Due
	}
	return t
}

// liveTrendWeek is the tags of the loaded data as one unstored week, for the
// most used lists of a site whose counts are not saved yet. Its games include
// the ones only the catalog scan found, which a stored week counts apart.
func (h *handler) liveTrendWeek() templates.TrendWeek {
	var assets, games = map[string]int64{}, map[string]int64{}
	for _, l := range h.cache.TagListings(1) {
		if l.Assets > 0 {
			assets[l.Slug] = l.Assets
		}
		if l.Games > 0 {
			games[l.Slug] = l.Games
		}
	}
	return templates.TrendWeek{Assets: templates.TrendSet{Tags: assets}, Games: templates.TrendSet{Tags: games}}
}

// weekDate is when a stored week's counts were taken. A file that lost its time
// falls back to the Monday of its ISO week.
func weekDate(w storage.TagCountsWeek) time.Time {
	if !w.Time.IsZero() {
		return w.Time
	}
	var year, week int
	if _, err := fmt.Sscanf(w.Week, "%d-W%d", &year, &week); err != nil {
		return time.Time{}
	}
	jan4 := time.Date(year, time.January, 4, 0, 0, 0, 0, time.UTC)
	monday := jan4.AddDate(0, 0, -int((jan4.Weekday()+6)%7))
	return monday.AddDate(0, 0, 7*(week-1))
}

// HandleTrends serves /trends: the tags that grew the most, the tags on the most
// listings, and the new tags, from the weekly counts. Cacheable like the other
// pages of the data; its validator is also never older than the newest week it
// shows, so a week recorded after the data was published reaches readers.
func (h *handler) HandleTrends(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	stamp := h.validator()
	if stamp.IsZero() {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(failStatus(w, cache.ErrNotReady))
		shell := h.shell(templates.PageTrends)
		shell.Heading = "Tag Trends"
		templates.Layout(templates.TrendsTitle, shell, templates.NotReady()).Render(r.Context(), w)
		return
	}
	trends := h.trendsFor()
	stamp = trendsValidator(stamp, trends.Latest, time.Now())
	if h.notModified(w, r, stamp) {
		return
	}
	h.cacheable(w, stamp)
	shell := h.indexable(templates.PageTrends, "/trends", templates.TrendsDescription)
	shell.Meta.JSONLD = templates.BreadcrumbJSONLD("/trends", "Tag Trends")
	templates.Layout(templates.TrendsTitle, shell, templates.TrendsPage(trends)).Render(r.Context(), w)
}

// trendsValidator is the page's Last-Modified: the data's, or the newest week's
// when that is later, so a week recorded after a publish still reaches readers
// who hold the page. A week dated in the future is not believed, and nothing
// loaded stays zero, which keeps the page uncacheable.
func trendsValidator(data, newestWeek, now time.Time) time.Time {
	if data.IsZero() {
		return data
	}
	if week := newestWeek.Truncate(time.Second); week.After(data) && !week.After(now) {
		return week
	}
	return data
}

// HandleHelp serves /help: the search guide. Text only, so it is cacheable the
// way About is.
func (h *handler) HandleHelp(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	stamp, done := h.begin(w, r)
	if done {
		return
	}
	h.cacheable(w, stamp)
	shell := h.shell(templates.PageHelp)
	shell.Meta = templates.PageMetaWithTrail(templates.GuidePath, templates.GuideDescription, "How to Search")
	data := h.cache.Dataset()
	guide := templates.GuideData{MoreKinds: data.MoreKinds, HasGems: data.HasGems(), Details: detailChoices(data.Details)}
	templates.Layout(templates.GuideTitle, shell, templates.GuidePage(guide)).Render(r.Context(), w)
}
