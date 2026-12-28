package web

import (
	"net/http/httptest"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
)

func TestSearchTabIsOneOfTheKnownCatalogs(t *testing.T) {
	cases := map[string]string{
		"/?q=a":                    "",
		"/?q=a&kind=games":         models.KindGames,
		"/results?q=a&kind=assets": models.KindAssets,
		"/?q=a&kind=GAMES":         "",
		"/?q=a&kind=<script>":      "",
		"/?q=a&kind=games&kind=x":  models.KindGames,
	}
	for target, want := range cases {
		assert.Equal(t, want, searchTab(httptest.NewRequest("GET", target, nil)), target)
	}
}
