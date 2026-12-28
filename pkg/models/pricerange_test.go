package models

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCanonicalAmount(t *testing.T) {
	ok := map[string]string{
		"5": "5", "5.00": "5", "05": "5", " 5 ": "5", "5.5": "5.5", "5.50": "5.5", ".5": "0.5", "5.": "5",
		"0": "0", "0.00": "0", "19.999": "20", "0.004": "0", "0.005": "0.01", "1000000": "1000000",
		"99999999": "1000000", "12.345": "12.35",
	}
	for in, want := range ok {
		got, valid := CanonicalAmount(in)
		assert.True(t, valid, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{"", " ", "-5", "+5", "5e3", "1E3", "NaN", "nan", "Inf", "-Inf", "Infinity", "0x10", "5,5", "1 000", "abc", "5abc", ".", "..5", "5..5", "１２", strings.Repeat("9", 400), "١٢٣"} {
		_, valid := CanonicalAmount(in)
		assert.False(t, valid, "%q must not be an amount", in)
	}
}

func TestCanonicalRange(t *testing.T) {
	cases := []struct{ min, max, wantMin, wantMax string }{
		{"", "", "", ""},
		{"5", "20", "5", "20"},
		{"20", "5", "5", "20"},
		{"5.00", "20.0", "5", "20"},
		{"5", "", "5", ""},
		{"", "20", "", "20"},
		{"0", "", "", ""},
		{"0", "20", "", "20"},
		{"", "0", "", "0"},
		{"abc", "20", "", "20"},
		{"-1", "-2", "", ""},
		{"5", "5", "5", "5"},
		{"7", "NaN", "7", ""},
		{"1e9", "", "", ""},
	}
	for _, c := range cases {
		gotMin, gotMax := CanonicalRange(c.min, c.max)
		assert.Equal(t, c.wantMin, gotMin, "min of %q..%q", c.min, c.max)
		assert.Equal(t, c.wantMax, gotMax, "max of %q..%q", c.min, c.max)
	}
}
