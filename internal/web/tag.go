package web

import (
	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"
	"net/http"
	"strings"

	"github.com/a-h/templ"
	"github.com/go-chi/chi/v5"
)

// HandleTag serves /tag/{slug}: the index page pre-filtered to one tag, so
// crawlers have a clean, indexable path per tag now that query-string URLs
// are disallowed (see robots.go). It renders exactly what HandleIndex would
// for ?tags={slug} - same masthead, same sidebar, same everything - because
// a tag page is that filter, just reached by a path a crawler is allowed to
// follow instead of a query string one is not.
//
// In-page filter links (the removable chips, the card tags) keep their normal
// /?tags=... form and are rel="nofollow". The one exception is the sidebar on
// an unfiltered page, whose tag links point here so a crawler has a clean path
// to follow instead of the query-string space.
func (h *handler) HandleTag(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	raw := chi.URLParam(r, "slug")
	// normalizeTag both validates (charset, length) and lowercases in one
	// pass, so an unknown-shaped slug and an unknown-cased one are told apart
	// the same way parseFilters already tells a bad ?tags= value from a good
	// one.
	slug := normalizeTag(raw)
	if slug == "" || !h.cache.HasTag(slug) {
		// Covers both a typo/probe (normalizeTag empties it or HasTag misses)
		// and a syntactically valid slug this dataset has simply never heard
		// of - neither is a page worth a 301 to.
		h.HandleNotFound(w, r)
		return
	}
	if raw != slug {
		// A real tag, just not in the one form worth indexing or bookmarking -
		// canonicalize rather than serve two URLs for the same page.
		target := "/tag/" + slug
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		h.cacheableRedirect(w, h.lastModified())
		if h.cache.Uncacheable() {
			w.Header().Set("Cache-Control", "no-store")
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
		return
	}

	// An explicit tag's page shows its listings whatever is asked, so the choice
	// only means something on the others (see Filters.Explicit); on those it is
	// dropped from the address, as it is from a search that requires one.
	if q := r.URL.Query(); q.Has(templates.ExplicitParam) && models.IsExplicitTag(slug) {
		q.Del(templates.ExplicitParam)
		target := "/tag/" + slug
		if len(q) > 0 {
			target += "?" + q.Encode()
		}
		if h.cache.Uncacheable() {
			w.Header().Set("Cache-Control", "no-store")
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	show := r.URL.Query().Get(templates.ExplicitParam) == templates.ExplicitShow && !models.IsExplicitTag(slug)
	filters := templates.Filters{Tags: []string{slug}, AllTags: r.URL.Query().Get(templates.MoreTagsParam) == "1", Explicit: show}
	page, ok := pageParam(r, h.cache.PageSize())
	if !ok {
		h.badPage(w, r, "/tag/"+slug)
		return
	}

	stamp, done := h.begin(w, r)
	if done {
		return
	}

	release, err := h.heavy.acquire(r.Context(), filters.AllTags)
	defer release()
	var results templates.Results
	if err == nil {
		results, err = h.find(r.Context(), filters, page, true)
	}
	var tagPage templ.Component
	var heavy []byte
	if err == nil {
		// Past the last page, "back to the first page" is this tag page, not the
		// equivalent /?tags= query-string form.
		results.FirstPageURL = "/tag/" + slug
		if show {
			results.FirstPageURL += "?" + templates.ExplicitParam + "=" + templates.ExplicitShow
		}
		results.TagPage = slug
		shell := h.tagShell(filters, slug)
		title := templates.TagPageTitle(slug, results)
		description := templates.TagPageDescription(slug, results)
		// Rated adult for the explicit tags' own pages and for a page that shows
		// explicit listings by choice; the preview image is the site's own either
		// way, and no listing cover is ever put in the page's head.
		adult := models.IsExplicitTag(slug) || show
		if indexableTag(results, r.URL.RawQuery) {
			shell.Meta = templates.Meta{
				Description: description,
				Canonical:   templates.BaseURL + "/tag/" + slug,
				JSONLD:      templates.TagJSONLD(slug, templates.TagName(slug), strings.TrimSuffix(title, " — itchgrep"), description),
				Adult:       adult,
			}
		} else {
			shell.Meta = templates.Meta{Description: description, Robots: templates.RobotsNoIndexFollow, Adult: adult}
		}
		tagPage = templates.LayoutHead(title, nil, shell, templates.Index(filters, results))
		if filters.AllTags {
			heavy, err = h.renderUnderSlot(r.Context(), tagPage)
		}
	}
	if err != nil {
		logFailure("Error rendering /tag/"+slug, err)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(failStatus(w, err))
		templates.LayoutHead(templates.PageTitle(filters, ""), nil, h.problemShell(h.tagShell(filters, slug)),
			h.indexProblem(filters, err)).Render(r.Context(), w)
		return
	}

	h.cacheableFor(w, stamp, page, results)
	if heavy != nil {
		writeHeavy(w, heavy)
		return
	}
	tagPage.Render(r.Context(), w)
}

// indexableTag reports whether a tag page is one to offer search engines: the
// plain /tag/{slug} address, with at least templates.MinIndexedListings
// listings in the loaded data. Below it the page still works but says
// noindex, follow, and a query string (a later page, the full tag list) is the
// same page seen another way, which the canonical address already covers.
// The count is the one the page itself states, so the sitemap, the All Tags
// page and this page agree on which tags count.
func indexableTag(results templates.Results, rawQuery string) bool {
	return rawQuery == "" && results.Total >= templates.MinIndexedListings
}

// tagShell is the search frame for /tag/{slug}. The page names its tag in a
// visible h1 of its own (templates.TagHead), so the shell adds no hidden one.
func (h *handler) tagShell(f templates.Filters, slug string) templates.Shell {
	s := h.searchShell(f)
	s.Heading = ""
	s.Tag = slug
	return s
}
