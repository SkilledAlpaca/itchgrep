package models

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The details of a listing page (ADR 0020 reads them, ADR 0022 publishes them).
// Page text is untrusted, so every value is turned into a small known
// vocabulary before it is published: platforms, inputs, session lengths,
// accessibility options and languages are looked up in the lists below and
// anything else is dropped, and engine and license names are cleaned, capped and
// reduced to the most common ones by the publish.

// Facet is one choice of a vocabulary: the short word that is stored and used in
// the address, and the name shown.
type Facet struct{ Slug, Name string }

// The vocabularies. The order is fixed: a listing's choices are kept as bits
// numbered by position, so a list may only grow at its end. The languages are
// the exception that proves the rule: they are in order of slug, which a test
// checks, and a new language goes after the last one even if that breaks the
// order (the test is then changed with a note).
var (
	Platforms = []Facet{{"windows", "Windows"}, {"macos", "macOS"}, {"linux", "Linux"}, {"web", "Web"}, {"android", "Android"}, {"ios", "iOS"}}
	Sessions  = []Facet{{"seconds", "A few seconds"}, {"minutes", "A few minutes"}, {"half-hour", "About a half-hour"}, {"hour", "About an hour"}, {"hours", "A few hours"}, {"days", "Days or more"}}
	Inputs    = []Facet{{"keyboard", "Keyboard"}, {"mouse", "Mouse"}, {"gamepad", "Gamepad"}, {"touch", "Touchscreen"}, {"joystick", "Joystick"}}
	Access    = []Facet{
		{"subtitles", "Subtitles"}, {"remap", "Configurable controls"}, {"colorblind", "Color-blind friendly"}, {"onebutton", "One button"},
		{"screenreader", "Screen reader friendly"}, {"highcontrast", "High contrast"}, {"textless", "Textless"}, {"blind", "Blind friendly"}, {"tutorial", "Interactive tutorial"},
	}
	Languages = []Facet{
		{"ar", "Arabic"}, {"bg", "Bulgarian"}, {"ca", "Catalan"}, {"cs", "Czech"}, {"da", "Danish"}, {"de", "German"}, {"el", "Greek"}, {"en", "English"},
		{"eo", "Esperanto"}, {"es", "Spanish"}, {"et", "Estonian"}, {"fa", "Persian"}, {"fi", "Finnish"}, {"fil", "Filipino"}, {"fr", "French"}, {"he", "Hebrew"},
		{"hi", "Hindi"}, {"hr", "Croatian"}, {"hu", "Hungarian"}, {"id", "Indonesian"}, {"it", "Italian"}, {"ja", "Japanese"}, {"ko", "Korean"}, {"la", "Latin"},
		{"lt", "Lithuanian"}, {"lv", "Latvian"}, {"ms", "Malay"}, {"nl", "Dutch"}, {"no", "Norwegian"}, {"pl", "Polish"}, {"pt", "Portuguese"},
		{"pt-br", "Portuguese (Brazil)"}, {"ro", "Romanian"}, {"ru", "Russian"}, {"sk", "Slovak"}, {"sr", "Serbian"}, {"sv", "Swedish"}, {"th", "Thai"},
		{"tr", "Turkish"}, {"uk", "Ukrainian"}, {"vi", "Vietnamese"}, {"zh", "Chinese"}, {"zh-hans", "Chinese (Simplified)"}, {"zh-hant", "Chinese (Traditional)"},
	}
)

// FacetIndex is the position of slug in a vocabulary, or -1.
func FacetIndex(list []Facet, slug string) int {
	for i, f := range list {
		if f.Slug == slug {
			return i
		}
	}
	return -1
}

// Limits on what one listing keeps and on a cleaned name.
const (
	MaxEnginesPerListing  = 5
	MaxLicensesPerListing = 3
	MaxDetailName         = 60 // runes of an engine or license name, as long as the scan keeps
	MaxDetailSlug         = 40 // bytes of the address form of a name
	// MaxPublishedEngines and MaxPublishedLicenses are how many engine and
	// license names a publish keeps, the most common. MaxServedEngines and
	// MaxServedLicenses are how many the webserver's columns hold (one bit each)
	// and the filter lists offer.
	MaxPublishedEngines  = 64
	MaxPublishedLicenses = 32
	MaxServedEngines     = 32
	MaxServedLicenses    = 16
)

// The hidden gems rule (ADR 0022): a score of 4.5 or higher from 5 to 50 ratings.
// Scores are in tenths. These four numbers are the only place the rule is written;
// the sort, the note under the results, the tests and the docs read them here.
const (
	GemsMinScore   = 45
	GemsMinRatings = 5
	GemsMaxRatings = 50
	// GemsMinScored is how many listings need a score before the dataset offers
	// the Hidden gems sort at all.
	GemsMinScored = 100

	// GemsPriorWeight and GemsPriorScore weigh a score by its ratings: the order
	// is by (ratings x score + weight x prior) / (ratings + weight), so a 4.6 from
	// 50 ratings stands above a 4.6 from 5, and a 5.0 from 5 does not beat both.
	GemsPriorWeight = 10
	GemsPriorScore  = 40
)

// IsGem reports whether a score (tenths) and a count of ratings make a hidden gem.
func IsGem(score, ratings int) bool {
	return score >= GemsMinScore && ratings >= GemsMinRatings && ratings <= GemsMaxRatings
}

// GemWeight is the key hidden gems are ordered by, larger first, in hundredths of
// a point.
func GemWeight(score, ratings int) int {
	return (ratings*score + GemsPriorWeight*GemsPriorScore) * 100 / (ratings + GemsPriorWeight)
}

// GemsNote is the line under the results of the Hidden gems sort, written from
// the constants.
func GemsNote() string {
	return "Hidden gems: " + GemsRule() + ". Listings with no ratings aren’t included."
}

// GemsRule is what makes a hidden gem, in words and from the constants: "a score
// of 4.5 or higher with 5 to 50 ratings".
func GemsRule() string {
	return fmt.Sprintf("a score of %.1f or higher with %d to %d ratings", float64(GemsMinScore)/10, GemsMinRatings, GemsMaxRatings)
}

// Rated reports whether the listing has a score to show: the score and the
// count of ratings are both known. A score with no count is not shown, because
// "4.9" from nobody is not a rating.
func (a Asset) Rated() bool { return a.Score > 0 && a.Ratings > 0 }

// ScoreText is the score as a decimal, "4.9".
func (a Asset) ScoreText() string { return fmt.Sprintf("%d.%d", a.Score/10, a.Score%10) }

// SortDated is the search option that returns only the listings with a known
// Dated, newest first, ties in the order of the listings. It is for the code
// that builds feeds and has no visible sort or page; the site's address does not
// accept it.
const SortDated = "dated"

// MaxDatedDay is the last day number a listing's Dated can hold (it is stored in
// sixteen bits, which reach into the year 2149).
const MaxDatedDay = 65535

// DatedDay is the day, counted from 1970-01-01 UTC, a Unix time falls on, or 0
// when the time is not a date that can be published: unknown (zero or negative)
// or after now.
func DatedDay(unix int64, now time.Time) int {
	if unix <= 0 || unix > now.Unix() {
		return 0
	}
	day := unix / 86400
	if day <= 0 || day > MaxDatedDay {
		return 0
	}
	return int(day)
}

// ListingDay is the one date published for a listing: the page's Published date,
// else its Released date, else the day a browse read found it. A date that is
// unknown or in the future is passed over, so the result is never later than
// now, and it is 0 when none is known. found is when the listing was first found
// (CatalogRecord.Found, or Sighted once that is cleared).
func ListingDay(published, released, found int64, now time.Time) int {
	for _, t := range [3]int64{published, released, found} {
		if d := DatedDay(t, now); d != 0 {
			return d
		}
	}
	return 0
}

// HasDetails reports whether any detail of the page is published for the listing.
func (a Asset) HasDetails() bool {
	return a.Dated != 0 || a.Score != 0 || a.Ratings != 0 || a.Session != "" || len(a.Platforms) > 0 || len(a.Engines) > 0 ||
		len(a.Licenses) > 0 || len(a.Inputs) > 0 || len(a.Languages) > 0 || len(a.Access) > 0
}

// CopyDetails replaces every detail of a with the details of from. A newer read
// replaces an older one whole: a field the newer read left empty is empty after.
func (a *Asset) CopyDetails(from Asset) {
	a.Score, a.Ratings, a.Session, a.Dated = from.Score, from.Ratings, from.Session, from.Dated
	a.Platforms, a.Engines, a.Licenses = from.Platforms, from.Engines, from.Licenses
	a.Inputs, a.Languages, a.Access = from.Inputs, from.Languages, from.Access
}

// DetailFilter is the filters of the More filters panel, each one the address
// word of a choice. An empty field is no filter.
type DetailFilter struct {
	Platform, Engine, License, Session, Input, Language, Access string
}

// IsZero reports whether no detail filter is set.
func (d DetailFilter) IsZero() bool { return d == DetailFilter{} }

// Count is how many detail filters are set.
func (d DetailFilter) Count() int {
	n := 0
	for _, v := range []string{d.Platform, d.Engine, d.License, d.Session, d.Input, d.Language, d.Access} {
		if v != "" {
			n++
		}
	}
	return n
}

func splitList(raw string, seps string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool { return strings.ContainsRune(seps, r) })
}

// facetSet looks every word of raw up with find and returns the slugs of the
// vocabulary that matched, in the vocabulary's order and once each; nil for none.
func facetSet(list []Facet, raw string, find func(word string) string) []string {
	var got uint64
	for _, w := range splitList(raw, ",;") {
		if slug := find(strings.ToLower(strings.TrimSpace(w))); slug != "" {
			got |= 1 << uint(FacetIndex(list, slug))
		}
	}
	var out []string
	for i, f := range list {
		if got&(1<<uint(i)) != 0 {
			out = append(out, f.Slug)
		}
	}
	return out
}

// NormalizePlatforms keeps the platforms the vocabulary knows.
func NormalizePlatforms(raw string) []string {
	return facetSet(Platforms, raw, func(w string) string {
		switch w {
		case "windows":
			return "windows"
		case "macos", "mac os", "osx", "os x", "mac":
			return "macos"
		case "linux":
			return "linux"
		case "web", "html5", "browser":
			return "web"
		case "android":
			return "android"
		case "ios":
			return "ios"
		}
		return ""
	})
}

// NormalizeSession buckets the average session text itch.io writes into one of
// the Sessions, or "" for anything else.
func NormalizeSession(raw string) string {
	w := strings.ToLower(strings.Join(strings.Fields(raw), " "))
	switch {
	case strings.Contains(w, "second"):
		return "seconds"
	case strings.Contains(w, "minute"):
		return "minutes"
	case strings.Contains(w, "half") && strings.Contains(w, "hour"):
		return "half-hour"
	case strings.Contains(w, "about an hour") || w == "an hour" || w == "one hour":
		return "hour"
	case strings.Contains(w, "hour"):
		return "hours"
	case strings.Contains(w, "day"):
		return "days"
	}
	return ""
}

// NormalizeInputs keeps the input devices the vocabulary knows; every kind of
// gamepad is one, and so are the controllers named by brand. A smartphone and a
// stylus are the touchscreen. VR headsets have no input of their own and are
// dropped.
func NormalizeInputs(raw string) []string {
	return facetSet(Inputs, raw, func(w string) string {
		switch {
		case w == "keyboard":
			return "keyboard"
		case w == "mouse":
			return "mouse"
		case strings.HasPrefix(w, "gamepad"):
			return "gamepad"
		case w == "xbox controller", w == "playstation controller", w == "joy-con", w == "joy con", w == "joycon":
			return "gamepad"
		case w == "touchscreen" || w == "touch screen", w == "smartphone", w == "stylus":
			return "touch"
		case w == "joystick":
			return "joystick"
		}
		return ""
	})
}

// NormalizeAccessibility keeps the accessibility options the vocabulary knows.
func NormalizeAccessibility(raw string) []string {
	return facetSet(Access, raw, func(w string) string {
		switch {
		case strings.HasPrefix(w, "subtitle"):
			return "subtitles"
		case strings.HasPrefix(w, "configurable controls"):
			return "remap"
		case strings.HasPrefix(w, "color-blind"), strings.HasPrefix(w, "colour-blind"), strings.HasPrefix(w, "colorblind"):
			return "colorblind"
		case strings.HasPrefix(w, "one button"):
			return "onebutton"
		case strings.HasPrefix(w, "screen reader"):
			return "screenreader"
		case strings.HasPrefix(w, "high contrast"), strings.HasPrefix(w, "high-contrast"):
			return "highcontrast"
		case strings.HasPrefix(w, "textless"):
			return "textless"
		case strings.HasPrefix(w, "blind"):
			return "blind"
		case strings.HasPrefix(w, "interactive tutorial"):
			return "tutorial"
		}
		return ""
	})
}

var languageNames = func() map[string]string {
	m := make(map[string]string, len(Languages)+8)
	for _, l := range Languages {
		m[strings.ToLower(l.Name)] = l.Slug
	}
	for alias, slug := range map[string]string{
		"brazilian portuguese": "pt-br", "simplified chinese": "zh-hans", "traditional chinese": "zh-hant",
		"tagalog": "fil", "norwegian bokmål": "no", "norwegian bokmal": "no", "portuguese (portugal)": "pt",
		"latin america": "es", "spanish (latin america)": "es", "spanish (spain)": "es", "castilian": "es", "valencian": "ca", "greek modern": "el",
	} {
		m[alias] = slug
	}
	return m
}()

// NormalizeLanguages keeps the languages the vocabulary knows.
func NormalizeLanguages(raw string) []string {
	return facetSet(Languages, raw, func(w string) string { return languageNames[w] })
}

// cleanName makes one engine or license name fit to publish: control and format
// characters out, white space single, at most MaxDetailName runes. "" for a name
// that is empty, is not text or is too long to be a name.
func cleanName(s string) string {
	if !utf8.ValidString(s) {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > MaxDetailName {
		return ""
	}
	return s
}

// engineName maps the common spellings of an engine to one name.
func engineName(name string) string {
	l := strings.ToLower(name)
	for _, c := range []struct{ prefix, name string }{
		{"rpg maker", "RPG Maker"}, {"rpgmaker", "RPG Maker"}, {"unity", "Unity"}, {"unreal", "Unreal Engine"},
		{"gamemaker", "GameMaker"}, {"game maker", "GameMaker"}, {"godot", "Godot"}, {"construct", "Construct"},
		{"ren'py", "Ren'Py"}, {"renpy", "Ren'Py"}, {"twine", "Twine"}, {"pico-8", "PICO-8"}, {"pico8", "PICO-8"},
		{"love2d", "LÖVE"}, {"löve", "LÖVE"}, {"defold", "Defold"}, {"phaser", "Phaser"}, {"bitsy", "Bitsy"},
		{"tic-80", "TIC-80"}, {"blender", "Blender"}, {"aseprite", "Aseprite"}, {"pygame", "Pygame"},
	} {
		if rest, ok := strings.CutPrefix(l, c.prefix); ok && (rest == "" || strings.ContainsRune(" -.0123456789", rune(rest[0]))) {
			return c.name
		}
	}
	return name
}

// NormalizeEngines is the Made with row as a list of cleaned names, the common
// spellings merged, in the order given, at most MaxEnginesPerListing.
func NormalizeEngines(raw string) []string {
	var out []string
	for _, w := range splitList(raw, ",;") {
		name := cleanName(w)
		if name == "" {
			continue
		}
		name = engineName(name)
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
		if len(out) == MaxEnginesPerListing {
			break
		}
	}
	return out
}

// licenseName maps a license text to its short name.
func licenseName(name string) string {
	l := strings.ToLower(name)
	flat := " " + strings.NewReplacer("-", " ", "_", " ", "(", " ", ")", " ").Replace(l) + " "
	flat = strings.Join(strings.Fields(flat), " ")
	flat = " " + flat + " "
	switch {
	case strings.Contains(flat, " cc0 ") || strings.Contains(flat, "creative commons zero") || strings.Contains(flat, " cc zero "):
		return "CC0"
	case (strings.Contains(flat, "creative commons") || strings.Contains(flat, " cc ")) &&
		(strings.Contains(flat, "attribution") || strings.Contains(flat, " by ")):
		// A Creative Commons license that does not say attribution (or "by") is
		// none this code knows, so it is not named CC BY and falls through.
		out := "CC BY"
		for _, p := range []struct {
			words []string
			add   string
		}{
			{[]string{" nc ", "noncommercial", "non commercial"}, "-NC"},
			{[]string{" sa ", "sharealike", "share alike"}, "-SA"},
			{[]string{" nd ", "noderivs", "noderivatives", "no derivatives"}, "-ND"},
		} {
			for _, w := range p.words {
				if strings.Contains(flat, w) {
					out += p.add
					break
				}
			}
		}
		return out
	case strings.Contains(flat, "public domain") || strings.Contains(flat, " unlicense "):
		return "Public domain"
	case strings.Contains(flat, " mit "):
		return "MIT"
	case strings.Contains(flat, " lgpl "):
		return "LGPL"
	case strings.Contains(flat, " agpl "):
		return "AGPL"
	case strings.Contains(flat, " gpl "):
		return "GPL"
	case strings.Contains(flat, " apache "):
		return "Apache"
	case strings.Contains(flat, " bsd "):
		return "BSD"
	case strings.Contains(flat, " mpl ") || strings.Contains(flat, "mozilla public"):
		return "MPL"
	case strings.Contains(flat, "commercial use") && !strings.Contains(flat, " non ") && !strings.Contains(flat, "noncommercial"):
		return "Commercial use"
	}
	return name
}

// NormalizeLicenses is the license rows as a list of short names, in the order
// given, at most MaxLicensesPerListing. The two rows arrive joined with "; ".
func NormalizeLicenses(raw string) []string {
	var out []string
	for _, w := range splitList(raw, ";,") {
		name := cleanName(w)
		if name == "" {
			continue
		}
		name = licenseName(name)
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
		if len(out) == MaxLicensesPerListing {
			break
		}
	}
	return out
}

// DetailSlug is the address form of an engine or license name: lower case
// letters and digits, one hyphen between words, at most MaxDetailSlug bytes, ""
// for a name with none. An apostrophe is dropped, not turned into a hyphen, so
// "Ren'Py" is "renpy".
func DetailSlug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r == '\'' || r == '’':
		case r < 128 && (r >= 'a' && r <= 'z' || r >= '0' && r <= '9'):
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
	}
	s := b.String()
	if len(s) > MaxDetailSlug {
		s = strings.TrimRight(s[:MaxDetailSlug], "-")
	}
	return s
}
