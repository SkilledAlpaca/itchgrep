package templates

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFooterLogoLoadsLazily(t *testing.T) {
	html := render(t, Footer(Shell{}))
	assert.Contains(t, html, `width="150" height="150" alt="" loading="lazy" decoding="async"`,
		"the 7 KB logo is below the fold on phones, so it waits")
}
