package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"itchgrep/internal/cache"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/require"
)

// The search text is parsed against the vocabulary before begin has loaded the
// dataset the response is stamped with.
func TestAHashTagIsReadFromTheDatasetTheResponseIsStampedWith(t *testing.T) {
	loaded := loadedLikeCache(t) // publishes into DATA_DIR
	publishAt(t, loaded, []models.Asset{{GameId: "1", Title: "A", Tags: []string{"pixel-art"}, InvPopularity: 1}}, time.Now().Add(-time.Hour))
	require.NoError(t, loaded.Close())

	c := cache.NewCache(36) // cold: the first request loads it
	t.Cleanup(func() { _ = c.Close() })
	h := NewHandler(c, 0, nil)
	req := httptest.NewRequest(http.MethodGet, "/results?q=%23pixel-art", nil)
	w := httptest.NewRecorder()
	h.HandleResults(w, req)
	require.NotContains(t, w.Body.String(), "No tag is called")
}
