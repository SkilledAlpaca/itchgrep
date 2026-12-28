package web

import (
	"net/http"

	"itchgrep/internal/web/static"
	"itchgrep/internal/web/templates"
)

// faviconSVG is the icon layout.templ inlines as a data: URI. Our own pages
// never request /favicon.ico, but anything rendered without our <head> does:
// Cloudflare challenge pages, bots, feed readers. A day-long public cache
// lets Cloudflare's edge answer those (.ico is a default-cached extension)
// instead of the origin rendering its 404 page.
const faviconSVG = templates.FaviconSVG

// HandleFavicon serves faviconSVG. Registered for both GET and HEAD in
// cmd/webserver/main.go; net/http strips the body of a HEAD response itself.
func HandleFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write([]byte(faviconSVG))
}

// HandleAppleTouchIcon serves the 180 px icon iOS asks for at a fixed path when
// a page is added to the home screen. It is the same drawing as the favicon,
// rendered once and embedded with the other static files; without a route here
// every such request reached the 404 page.
func HandleAppleTouchIcon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFileFS(w, r, static.FS, "apple-touch-icon.png")
}
