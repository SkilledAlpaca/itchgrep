package web

import (
	"net/http"
	"strings"

	"itchgrep/internal/web/templates"
)

// EarlyHints adds Link headers to the full HTML pages that answer 200: a
// preload for each stylesheet and, on the pages that show covers, a preconnect
// to the image host. Cloudflare turns a Link header on a cached page into a 103
// Early Hints response, so the browser starts on the stylesheets and the image
// connection while the edge is still sending the HTML.
//
// It decides by path, because the header has to be out before the body and the
// handlers do not say what they will render. A fragment (/results), the feed,
// an error, a redirect, and a 304 get none.
func EarlyHints() func(http.Handler) http.Handler {
	links := make([]string, 0, 8)
	for _, u := range templates.StylesheetURLs() {
		links = append(links, "<"+u+">; rel=preload; as=style")
	}
	styles := strings.Join(links, ", ")
	withCovers := "<" + templates.ImageHost + ">; rel=preconnect, " + styles
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Header.Get("HX-Request") == "" {
				if page, covers := hintedPage(r.URL.Path); page {
					value := styles
					if covers {
						value = withCovers
					}
					w = &hintWriter{ResponseWriter: w, link: value}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// hintedPage reports whether a path is a full HTML page, and whether that page
// shows covers.
func hintedPage(path string) (page, covers bool) {
	switch path {
	case "/", "/new":
		return true, true
	case "/about", "/privacy", "/stats", "/tags", "/trends", "/help", "/saved", "/shared":
		return true, false
	}
	if strings.HasPrefix(path, "/tag/") {
		return true, true
	}
	return false, false
}

// hintWriter adds the Link header as the status goes out, and only for a 200
// with an HTML body.
type hintWriter struct {
	http.ResponseWriter
	link string
	done bool
}

func (w *hintWriter) WriteHeader(code int) {
	w.hint(code)
	w.ResponseWriter.WriteHeader(code)
}

func (w *hintWriter) Write(p []byte) (int, error) {
	w.hint(http.StatusOK)
	return w.ResponseWriter.Write(p)
}

func (w *hintWriter) Flush() {
	w.hint(http.StatusOK)
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *hintWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *hintWriter) hint(code int) {
	if w.done || code < http.StatusOK {
		return
	}
	w.done = true
	if code == http.StatusOK && strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		w.Header().Set("Link", w.link)
	}
}
