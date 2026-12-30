package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandleFavicon(t *testing.T) {
	rec := httptest.NewRecorder()
	HandleFavicon(rec, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/svg+xml" {
		t.Errorf("Content-Type = %q, want image/svg+xml", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != iconMaxAge {
		t.Errorf("Cache-Control = %q, want %q", got, iconMaxAge)
	}
	if rec.Header().Get("ETag") == "" {
		t.Error("no ETag: a long cache time needs a validator")
	}
	if !strings.HasPrefix(rec.Body.String(), "<svg ") {
		t.Errorf("body does not start with <svg: %q", rec.Body.String())
	}
}
