package money

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPrettyWritesOnePriceShapeForEveryCurrency(t *testing.T) {
	cases := []struct {
		m    Money
		want string
	}{
		{Money{Minor: 999, Currency: "USD"}, "$9.99"},
		{Money{Minor: 998, Currency: "EUR"}, "€9.98"},
		{Money{Minor: 1000, Currency: "EUR"}, "€10"},
		{Money{Minor: 129900, Currency: "USD"}, "$1,299"},
		{Money{Minor: 129950, Currency: "USD"}, "$1,299.50"},
		{Money{Minor: 500, Currency: "JPY"}, "¥500"},
		{Money{Minor: 2188493, Currency: "IDR"}, "IDR 2,188,493"},
		{Money{Minor: 2000, Currency: "PLN"}, "PLN 20"},
		{Money{Minor: 1550, Currency: "CHF"}, "CHF 15.50"},
		{Money{Minor: 1200, Currency: "CAD"}, "CA$12"},
		{Money{Minor: 0, Currency: "USD"}, "$0"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, c.m.Pretty(), "%+v", c.m)
	}
}

func TestPrettyNeverPrintsAnUngroupedLongNumberWithDecimals(t *testing.T) {
	long := regexp.MustCompile(`\d{4,}\.\d`)
	r := Fallback()
	usd, _ := Parse("$2.99")
	for _, code := range r.Currencies() {
		got, ok := r.Convert(usd, code)
		if !ok {
			continue
		}
		assert.NotRegexp(t, long, got.Pretty(), code)
	}
}

func TestIndonesianRupiahHasNoMinorUnit(t *testing.T) {
	rates := Rates{PerEUR: map[string]float64{"EUR": 1, "USD": 1.1, "IDR": 18500}}
	got, ok := rates.Convert(Money{Minor: 299, Currency: "USD"}, "IDR")
	assert.True(t, ok)
	assert.NotContains(t, got.Pretty(), ".")
}
