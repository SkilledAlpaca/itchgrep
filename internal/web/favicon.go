package web

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"

	"itchgrep/internal/web/static"
	"itchgrep/internal/web/templates"
)

// faviconSVG is the simplified icon, served at /favicon.svg, which every page
// links (search engines fetch an icon by address and cannot use a data: URI),
// and at /favicon.ico, which anything rendered without our <head> asks for:
// Cloudflare challenge pages, bots, feed readers. A public cache lets
// Cloudflare's edge answer those (.ico is a default-cached extension) instead of
// the origin rendering its 404 page.
const faviconSVG = templates.FaviconSVG

// iconMaxAge is how long an icon may be reused without asking: a month. The
// address is fixed, so the validator (an ETag of the bytes) is what lets a
// changed icon through once that month is up, with a 304 in between.
const iconMaxAge = "public, max-age=2592000"

var faviconETag = etagOf([]byte(faviconSVG))

func etagOf(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:])[:16] + `"`
}

// HandleFavicon serves faviconSVG at /favicon.svg and /favicon.ico. Registered
// for both GET and HEAD in cmd/webserver/main.go; net/http strips the body of a
// HEAD response itself.
func HandleFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", iconMaxAge)
	w.Header().Set("ETag", faviconETag)
	if etagMatches(r, faviconETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write([]byte(faviconSVG))
}

// etagMatches reports whether the request already holds the version etag names.
func etagMatches(r *http.Request, etag string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	have := r.Header.Get("If-None-Match")
	return have == etag || have == "W/"+etag
}

// HandleAppleTouchIcon serves the 180 px icon iOS asks for at a fixed path when
// a page is added to the home screen, and that pages link as a PNG icon. It is
// the full logo on the dark brown square, rendered once and embedded with the
// other static files; without a route here every such request reached the 404
// page.
func HandleAppleTouchIcon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", iconMaxAge)
	w.Header().Set("ETag", `"`+static.Hash("apple-touch-icon.png")+`"`)
	http.ServeFileFS(w, r, static.FS, "apple-touch-icon.png")
}
