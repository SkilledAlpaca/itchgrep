package web

import (
	"net/http"

	"github.com/go-chi/chi/v5/middleware"
)

// compressLevel is gzip level 5: within a few percent of level 6's size at
// lower CPU (see docs/architecture.md for the measurements).
const compressLevel = 5

// compressTypes are the content types worth compressing: the text formats the
// site serves. Images and fonts are left out because they are already
// compressed, and an unlisted type is never compressed.
var compressTypes = []string{
	"text/html",
	"text/css",
	"text/plain",
	"text/javascript",
	"application/javascript",
	"application/json",
	"application/xml",
	"application/atom+xml",
	"application/opensearchdescription+xml",
	"image/svg+xml",
}

// Compress gzips responses for clients that accept it, using chi's
// middleware. It is mounted just inside RequestLogger, so the access log's
// bytes are what was sent.
//
// A request with a Range header is passed through untouched: the embedded
// static files are served with http.ServeContent, which answers a range with
// 206 and a Content-Range counted in the uncompressed bytes, and compressing
// that partial body would make it wrong. HEAD is passed through because it has
// no body to compress, and a Content-Encoding on it would describe nothing.
//
// chi's middleware decides on the Content-Type alone, so a 304 or 204 that kept
// the type its 200 carries would get a Content-Encoding with no body, and a
// Flush before the first write would send the headers without it ahead of a
// gzipped body. headerFirst closes both.
func Compress() func(http.Handler) http.Handler {
	compress := middleware.Compress(compressLevel, compressTypes...)
	return func(next http.Handler) http.Handler {
		compressed := compress(headerFirst(next))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead || r.Header.Get("Range") != "" {
				next.ServeHTTP(w, r)
				return
			}
			compressed.ServeHTTP(w, r)
		})
	}
}

func headerFirst(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&headerFirstWriter{ResponseWriter: w}, r)
	})
}

type headerFirstWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *headerFirstWriter) WriteHeader(code int) {
	if !w.wrote && (code == http.StatusNotModified || code == http.StatusNoContent) {
		w.Header().Del("Content-Type")
	}
	if code >= http.StatusOK {
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *headerFirstWriter) Write(p []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(p)
}

func (w *headerFirstWriter) Flush() {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *headerFirstWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
