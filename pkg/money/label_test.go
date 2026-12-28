package money

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLabelPutsTheSymbolBeforeTheCode(t *testing.T) {
	assert.Equal(t, "€ EUR", Label("EUR"))
	assert.Equal(t, "$ USD", Label("USD"))
	assert.Equal(t, "kr SEK", Label("SEK"))
	assert.Equal(t, "CHF", Label("CHF"), "its symbol is its code")
	assert.Equal(t, "XYZ", Label("XYZ"), "an unknown currency is still listed")
}
