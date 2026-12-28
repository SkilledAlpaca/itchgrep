package models

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// MaxRangeAmount caps what a price range will hold, in whatever currency it is
// written in. No listing costs a million of anything; the cap keeps a typo, or
// something hostile, from becoming an arithmetic problem.
const MaxRangeAmount = 1_000_000.0

// maxAmountText bounds how much of a parameter is even looked at.
const maxAmountText = 24

// plainAmount is the only shape of number a range accepts: digits with an
// optional decimal part, either side of the point possibly empty ("5", "5.5",
// ".5", "5."). No sign, no exponent, no separators, no words: "NaN", "Inf",
// "1e3" and "-5" are all rejected, not interpreted.
var plainAmount = regexp.MustCompile(`^(?:[0-9]+\.?[0-9]*|\.[0-9]+)$`)

// CanonicalAmount reads one end of a price range. It trims the text, accepts
// only a plain non-negative decimal, clamps it to MaxRangeAmount, rounds it to
// cents, and writes it the one way ("5.00" and "05" are both "5"), so equal
// ranges are one URL and one cache entry. Anything else is not an amount.
func CanonicalAmount(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxAmountText || !plainAmount.MatchString(s) {
		return "", false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return "", false
	}
	if v > MaxRangeAmount {
		v = MaxRangeAmount
	}
	v = math.Round(v*100) / 100
	return strconv.FormatFloat(v, 'f', -1, 64), true
}

// CanonicalRange reads both ends of a price range and returns them in their
// one canonical form. An end that is not an amount is ignored, the ends are
// swapped when Min is above Max, and a Min of zero is dropped because it
// constrains nothing (free items match whenever Min is empty or zero). Both
// empty means no range.
func CanonicalRange(min, max string) (string, string) {
	lo, loOK := CanonicalAmount(min)
	hi, hiOK := CanonicalAmount(max)
	if !loOK {
		lo = ""
	}
	if !hiOK {
		hi = ""
	}
	if lo != "" && hi != "" {
		a, _ := strconv.ParseFloat(lo, 64)
		b, _ := strconv.ParseFloat(hi, 64)
		if a > b {
			lo, hi = hi, lo
		}
	}
	if lo == "0" {
		lo = ""
	}
	return lo, hi
}
