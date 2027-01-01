package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"itchgrep/internal/cache"
	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"
)

// The limits of a shared collection. They are the same ones the collections
// code in the browser keeps (collections.js), and a request over any of them is
// refused rather than trimmed, so a longer list is never half answered.
const (
	maxSharedIDs    = 200
	maxSharedIDLen  = 15
	maxSharedBody   = 8 << 10
	sharedMediaJSON = "application/json"
	sharedMediaForm = "application/x-www-form-urlencoded"
)

// HandleShared serves /shared: the page a share link opens. The list is in the
// part of the link after the #, which the browser does not send, so the page is
// the same shell for every request and holds nothing about any collection.
// app.js reads the link, checks it, and asks HandleSharedListings for the cards.
func (h *handler) HandleShared(w http.ResponseWriter, r *http.Request) {
	setHTML(w)
	w.Header().Set("X-Robots-Tag", "noindex")
	stamp, done := h.begin(w, r)
	if done {
		return
	}
	h.cacheable(w, stamp)
	shell := h.shell(templates.PageShared)
	shell.Meta.Description = templates.SharedDescription
	templates.Layout("Shared Collection — itchgrep", shell, templates.SharedPage()).Render(r.Context(), w)
}

// HandleSharedListings answers POST /shared/listings: the cards for a list of
// listing ids.
//
// The ids are in the body, never in the address, so they are in no access log
// line and no metric: the logger records the path and whether a query existed,
// and nothing here writes an id anywhere. The handler keeps no copy of them and
// the answer is never cached.
func (h *handler) HandleSharedListings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	if !sameOrigin(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	ids, explicit, status := readSharedIDs(w, r)
	if status != 0 {
		http.Error(w, http.StatusText(status), status)
		return
	}

	found, err := h.cache.ListingsByID(ids, !explicit)
	if err != nil {
		if errors.Is(err, cache.ErrNotReady) || isBusy(err) {
			status := failStatus(w, err)
			http.Error(w, "Listings temporarily unavailable", status)
			return
		}
		logFailure("Error reading shared listings", err)
		http.Error(w, "Listings temporarily unavailable", http.StatusInternalServerError)
		return
	}
	setHTML(w)
	templates.SharedListings(templates.Shared{
		Assets:         found.Assets,
		Rates:          found.Dataset.Rates,
		Missing:        found.Missing,
		ExplicitHidden: found.ExplicitHidden,
		ExplicitShown:  explicit,
		ExplicitCount:  explicitIn(found.Assets),
	}).Render(r.Context(), w)
}

func explicitIn(assets []models.Asset) int {
	n := 0
	for _, a := range assets {
		if a.Explicit() {
			n++
		}
	}
	return n
}

// sameOrigin reports whether a request came from a page of this site. A browser
// sends Origin with every POST and Sec-Fetch-Site with every request it makes,
// and a page of another site cannot change either, so a request that carries one
// and fails it is refused. A client that sends neither is not a browser acting
// for a page, and the ids it asks about are its own.
func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

// readSharedIDs reads and checks the body. A non-zero status is the refusal.
func readSharedIDs(w http.ResponseWriter, r *http.Request) (ids []string, explicit bool, status int) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSharedBody)
	var raw []string
	media := strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0])
	switch strings.ToLower(media) {
	case sharedMediaJSON:
		var body struct {
			IDs      []string `json:"ids"`
			Explicit bool     `json:"explicit"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, false, bodyStatus(err)
		}
		raw, explicit = body.IDs, body.Explicit
	case sharedMediaForm:
		if err := r.ParseForm(); err != nil {
			return nil, false, bodyStatus(err)
		}
		for _, v := range r.PostForm["ids"] {
			raw = append(raw, strings.Split(v, ",")...)
		}
		explicit = r.PostForm.Get("explicit") == "1"
	default:
		return nil, false, http.StatusUnsupportedMediaType
	}
	if len(raw) == 0 || len(raw) > maxSharedIDs {
		return nil, false, http.StatusBadRequest
	}
	seen := make(map[string]bool, len(raw))
	for _, id := range raw {
		if !validSharedID(id) {
			return nil, false, http.StatusBadRequest
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, explicit, 0
}

func bodyStatus(err error) int {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

// validSharedID is an itch.io id: digits only, and not longer than any real one.
func validSharedID(id string) bool {
	if id == "" || len(id) > maxSharedIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}
