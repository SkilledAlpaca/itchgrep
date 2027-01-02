package web

import (
	"context"
	"fmt"
	"itchgrep/internal/logging"
	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"
	"net/http"
	"time"
)

// sitemapMaxAge matches robots.txt's: the set of pages only changes when a
// route does or the data is republished, both rarer than a crawl.
const sitemapMaxAge = 86400

// indexableTags is the tags that get a page worth indexing: every tag at or
// above templates.MinIndexedListings in the loaded data, in slug order. It is the
// one list behind the sitemap and the All Tags page, so the two cannot disagree
// about which tags count. A slug that /tag/{slug} would not accept is left out,
// because both pages link to it and a link never leads to a 404.
func (h *handler) indexableTags() []models.TagListing {
	listed := h.cache.TagListings(templates.MinIndexedListings)
	out := listed[:0]
	for _, t := range listed {
		if normalizeTag(t.Slug) == t.Slug {
			out = append(out, t)
		}
	}
	return out
}

// dataTime is when the loaded data was published, never later than the clock: a
// date in the future in a sitemap is read as an error.
func (h *handler) dataTime() time.Time {
	t := h.cache.DataUpdatedTime()
	if now := time.Now(); t.After(now) {
		return now
	}
	return t
}

// HandleSitemap serves /sitemap.xml, built per request from the cache's tag
// counts rather than the live index - no bleve query involved,
// so it needs no ErrNotReady path (it is still rate-limited, like every route but the probes): a
// cache that has not loaded yet just has an empty tag list to add to the
// fixed pages.
func (h *handler) HandleSitemap(w http.ResponseWriter, r *http.Request) {
	// The time is read first, and what it says decides how the body may be kept:
	// a sitemap built before any data is loaded is empty, and must not be put in
	// the body cache or told to browsers and crawlers as good for a day, which a
	// load landing between the build and a later read of the time would do.
	stamp := h.lastModified()
	if stamp.IsZero() {
		body, err := templates.NewSitemap(h.indexableTags(), stamp).Render()
		if err != nil {
			h.sitemapFailed(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(body)
		return
	}

	// Data is loaded, so this only notices a newer publish, never waits for one.
	stamp = h.validator()
	policy := func() {
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", sitemapMaxAge))
		stampDataTime(w, stamp)
	}
	if documentModified(w, r, stamp, policy) {
		return
	}

	body, err := h.bodies.get(r.Context(), h.bodyGeneration(), "sitemap", func(context.Context) ([]byte, error) {
		return templates.NewSitemap(h.indexableTags(), h.dataTime()).Render()
	})
	if err != nil {
		h.sitemapFailed(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	policy()
	w.Write(body)
}

// sitemapFailed answers for a sitemap that could not be built. xml.Marshal on
// this struct only fails on a value it cannot encode, which nothing here
// supplies - but the response has already promised XML, so a failure here must
// not fall through to writing one anyway.
func (h *handler) sitemapFailed(w http.ResponseWriter, err error) {
	logging.Error("Error encoding /sitemap.xml: %s", err)
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "Sitemap temporarily unavailable", http.StatusInternalServerError)
}
