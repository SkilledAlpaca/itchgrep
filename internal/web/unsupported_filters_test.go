package web

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
)

func plainRouter(t *testing.T) *chi.Mux {
	r := chi.NewRouter()
	r.Get("/", NewHandler(loadedAssetsOnlyCache(t), 0, nil).HandleIndex)
	return r
}

func TestChoicesTheDataLacksAreDroppedByRedirect(t *testing.T) {
	plain := plainRouter(t)
	for target, want := range map[string]string{
		"/?kind=tools":                    "/",
		"/?kind=games":                    "/",
		"/?platform=linux":                "/",
		"/?sort=gems":                     "/",
		"/?license=ww":                    "/",
		"/?kind=tools&q=tile":             "/?q=tile",
		"/?lang=en&platform=linux&q=tile": "/?q=tile",
	} {
		w := get(t, plain, target)
		assert.Equal(t, http.StatusFound, w.Code, target)
		assert.Equal(t, want, w.Header().Get("Location"), target)
	}
	assert.Equal(t, http.StatusOK, get(t, plain, "/?kind=assets").Code, "assets is always a catalog")
}

func TestChoicesTheDataHasKeepWorking(t *testing.T) {
	rich := detailsRouter(t, true)
	for _, target := range []string{"/?kind=tools", "/?kind=games", "/?platform=linux", "/?license=cc0", "/?sort=gems", "/?engine=godot&lang=es"} {
		w := get(t, rich, target)
		assert.Equal(t, http.StatusOK, w.Code, target)
	}
	w := get(t, rich, "/?license=ww&platform=linux")
	assert.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "/?platform=linux", w.Header().Get("Location"), "only the unknown license goes")
}
