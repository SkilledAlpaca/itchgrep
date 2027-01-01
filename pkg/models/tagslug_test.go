package models

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeTagSlug(t *testing.T) {
	cases := map[string]string{
		"pixel-art":             "pixel-art",
		"  Pixel-Art ":          "pixel-art",
		"2d":                    "2d",
		"":                      "",
		"   ":                   "",
		"pixel art":             "",
		"pixel_art":             "",
		"café":                  "",
		"a/b":                   "",
		strings.Repeat("a", 64): strings.Repeat("a", 64),
		strings.Repeat("a", 65): "",
		"<script>":              "",
		"-":                     "-",
		"ludum-dare-52":         "ludum-dare-52",
		"UPPER":                 "upper",
	}
	for in, want := range cases {
		assert.Equal(t, want, NormalizeTagSlug(in), "%q", in)
	}
}
