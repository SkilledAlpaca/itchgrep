package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"itchgrep/internal/cache"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderingAnUnseenTagListTakesASlot(t *testing.T) {
	c := loadedLikeCache(t)
	t.Cleanup(func() { _ = c.Close() })
	h := NewHandler(c, 0, nil)
	c.SetSearchLimit(1, 10*time.Millisecond)
	get := func() int {
		w := httptest.NewRecorder()
		h.HandleResultsTags(w, httptest.NewRequest(http.MethodGet, "/results/tags?price=free", nil))
		return w.Code
	}
	release, err := c.AcquireSearchSlot(context.Background())
	require.NoError(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, get(), "no slot, so it is refused and not queued without limit")
	release()
	assert.Equal(t, http.StatusOK, get())
	release, err = c.AcquireSearchSlot(context.Background())
	require.NoError(t, err)
	defer release()
	assert.Equal(t, http.StatusOK, get(), "a list already rendered needs none")
}

// The no-script "Show all tags" view renders the whole vocabulary into the page.
// That is as heavy as the tag list fragment, so it takes a slot, and the slot is
// back before the first byte is written.
func TestThePageThatListsEveryTagTakesASlotToRender(t *testing.T) {
	c := loadedLikeCache(t)
	t.Cleanup(func() { _ = c.Close() })
	h := NewHandler(c, 0, nil)
	c.SetSearchLimit(1, 10*time.Millisecond)
	routes := func() *chi.Mux {
		r := chi.NewRouter()
		r.Get("/", h.HandleIndex)
		r.Get("/results", h.HandleResults)
		r.Get("/tag/{slug}", h.HandleTag)
		return r
	}()
	for path, ordinary := range map[string]string{"/?alltags=1": "/", "/results?alltags=1": "/results", "/results?price=free&alltags=1": "/results?price=free", "/tag/2d?alltags=1": "/tag/2d"} {
		release, err := c.AcquireSearchSlot(context.Background())
		require.NoError(t, err)
		w := get(t, routes, path)
		assert.Equal(t, http.StatusServiceUnavailable, w.Code, "%s: no slot, so it is refused", path)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"), path)
		release()

		w = get(t, routes, path)
		assert.Equal(t, http.StatusOK, w.Code, path)
		assert.Contains(t, w.Body.String(), "pixel-art", "%s lists every tag", path)

		release, err = c.AcquireSearchSlot(context.Background())
		require.NoError(t, err)
		plain := get(t, routes, ordinary)
		assert.Equal(t, http.StatusOK, plain.Code, "%s: the ordinary page needs no slot", path)
		release()
	}
}

// Rendering gives the slot back before writing, so a client that never reads
// cannot keep one.
func TestTheSlotIsBackBeforeAnythingIsWrittenToTheClient(t *testing.T) {
	c := loadedLikeCache(t)
	t.Cleanup(func() { _ = c.Close() })
	h := NewHandler(c, 0, nil)
	c.SetSearchLimit(1, 10*time.Millisecond)
	w := &slotProbe{ResponseRecorder: httptest.NewRecorder(), c: c}
	h.HandleIndex(w, httptest.NewRequest(http.MethodGet, "/?alltags=1", nil))
	require.True(t, w.wrote, "the page was written")
	assert.True(t, w.freeOnFirstWrite, "a slot could be taken when the first byte was written")
}

type slotProbe struct {
	*httptest.ResponseRecorder
	c                *cache.Cache
	wrote            bool
	freeOnFirstWrite bool
}

func (s *slotProbe) Write(b []byte) (int, error) {
	if !s.wrote {
		s.wrote = true
		if release, err := s.c.AcquireSearchSlot(context.Background()); err == nil {
			s.freeOnFirstWrite = true
			release()
		}
	}
	return s.ResponseRecorder.Write(b)
}
