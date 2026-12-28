package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"itchgrep/internal/cache"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestABusyRefusalIsA503WithAShortRetryAfter(t *testing.T) {
	for _, err := range []error{cache.ErrBusy, fmt.Errorf("wrapped: %w", cache.ErrBusy), context.Canceled, context.DeadlineExceeded} {
		w := httptest.NewRecorder()
		assert.Equal(t, http.StatusServiceUnavailable, failStatus(w, err), "%v", err)
		assert.Equal(t, "2", w.Header().Get("Retry-After"), "%v", err)
	}
	w := httptest.NewRecorder()
	assert.Equal(t, http.StatusServiceUnavailable, failStatus(w, cache.ErrNotReady))
	assert.Equal(t, "30", w.Header().Get("Retry-After"), "the index still loading keeps its longer wait")
}

func TestABusyFragmentIsNotCachedAndSaysToTryAgain(t *testing.T) {
	w := httptest.NewRecorder()
	renderProblem(w, httptest.NewRequest(http.MethodGet, "/results?q=x", nil), cache.ErrBusy)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "2", w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), "Try again in a few seconds")
	assert.NotContains(t, w.Body.String(), "different terms", "nothing is wrong with the terms")
}

func TestASearchPageRefusedForCapacityRendersTheNoticeInsideThePage(t *testing.T) {
	c := deepCache(t, 50)
	c.SetSearchLimit(1, time.Millisecond)
	r, h := newTestRouter()
	h.cache = c
	release, err := c.AcquireSearchSlot(context.Background())
	require.NoError(t, err)
	defer release()

	w := get(t, r, "/results?q=pixel")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "2", w.Header().Get("Retry-After"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Contains(t, w.Body.String(), "busy")

	page := get(t, r, "/?q=pixel")
	require.Equal(t, http.StatusServiceUnavailable, page.Code)
	assert.Equal(t, "2", page.Header().Get("Retry-After"))
	assert.Contains(t, page.Body.String(), "Try again in a few seconds")
	assert.Contains(t, page.Body.String(), `name="q"`, "the search box is still there to retry from")

	assert.Equal(t, http.StatusOK, get(t, r, "/").Code, "the front page is answered in memory and takes no slot")
}

func TestARefusalNamesItsReasonAndKeepsTheAddressUnpushed(t *testing.T) {
	w := httptest.NewRecorder()
	failStatus(w, cache.ErrBusy)
	assert.Equal(t, "busy", w.Header().Get("X-Itchgrep-Reason"))
	w = httptest.NewRecorder()
	failStatus(w, cache.ErrNotReady)
	assert.Equal(t, "loading", w.Header().Get("X-Itchgrep-Reason"))

	c := deepCache(t, 50)
	c.SetSearchLimit(1, time.Millisecond)
	r, h := newTestRouter()
	h.cache = c
	release, err := c.AcquireSearchSlot(context.Background())
	require.NoError(t, err)
	defer release()

	res := get(t, r, "/results?q=pixel&sort=new")
	require.Equal(t, http.StatusServiceUnavailable, res.Code)
	assert.Equal(t, "busy", res.Header().Get("X-Itchgrep-Reason"))
	assert.Empty(t, res.Header().Get("HX-Push-Url"), "a refused search must not move the address")
	assert.NotContains(t, res.Body.String(), "search-filters", "the old filters stay in place")
}
