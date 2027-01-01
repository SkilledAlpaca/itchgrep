package models

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizePlatformsKeepsTheKnownOnesInOrder(t *testing.T) {
	assert.Equal(t, []string{"windows", "macos", "linux", "web"}, NormalizePlatforms("Web, Linux, macOS, Windows, Windows, Playstation 9"))
	assert.Equal(t, []string{"web"}, NormalizePlatforms("HTML5"))
	assert.Nil(t, NormalizePlatforms(""))
	assert.Nil(t, NormalizePlatforms("Amiga, Atari"))
}

func TestNormalizeSessionBucketsTheWordsItchUses(t *testing.T) {
	for raw, want := range map[string]string{
		"A few seconds":      "seconds",
		"A few minutes":      "minutes",
		"About half an hour": "half-hour",
		"About an hour":      "hour",
		"A few hours":        "hours",
		"Days or more":       "days",
		"  a few MINUTES ":   "minutes",
		"whenever":           "",
		"":                   "",
	} {
		assert.Equal(t, want, NormalizeSession(raw), raw)
	}
}

func TestNormalizeInputsFoldsTheGamepadsTogether(t *testing.T) {
	assert.Equal(t, []string{"keyboard", "mouse", "gamepad", "touch"}, NormalizeInputs("Touchscreen, Gamepad (Xbox 360), Gamepad (any), Mouse, Keyboard, Smell-o-vision"))
	assert.Nil(t, NormalizeInputs("Smell-o-vision"))
}

func TestNormalizeInputsMapsTheDevicesItchNamesByBrand(t *testing.T) {
	for raw, want := range map[string][]string{
		"Xbox controller":        {"gamepad"},
		"xbox CONTROLLER":        {"gamepad"},
		"Playstation controller": {"gamepad"},
		"PlayStation controller": {"gamepad"},
		"playstation controller": {"gamepad"},
		"Joy-Con":                {"gamepad"},
		"joy-con":                {"gamepad"},
		"Smartphone":             {"touch"},
		"smartphone":             {"touch"},
		"Stylus":                 {"touch"},
		"stylus":                 {"touch"},
		"Oculus Quest":           nil, // the vocabulary has no VR input
	} {
		assert.Equal(t, want, NormalizeInputs(raw), raw)
	}
	assert.Equal(t, []string{"keyboard", "gamepad", "touch"}, NormalizeInputs("Stylus, Xbox controller, Gamepad (any), Joy-Con, Playstation controller, Smartphone, Touchscreen, Keyboard, Oculus Quest"),
		"every spelling that maps to one input is that input once")
}

func TestNormalizeLanguagesMapsTheRegionsAndOldNames(t *testing.T) {
	for raw, want := range map[string][]string{
		"Latin America":           {"es"},
		"latin america":           {"es"},
		"Spanish (Latin America)": {"es"},
		"spanish (spain)":         {"es"},
		"Spanish (Mexico)":        nil,
		"Castilian":               {"es"},
		"castilian":               {"es"},
		"Valencian":               {"ca"},
		"valencian":               {"ca"},
		"Greek, Modern":           {"el"},
		"Greek Modern":            {"el"},
		"greek modern":            {"el"},
		"Latin":                   {"la"},
		"Klingon":                 nil,
		"Modern":                  nil,
		"Latin, America":          {"la"},
	} {
		assert.Equal(t, want, NormalizeLanguages(raw), raw)
	}
	assert.Equal(t, []string{"ca", "el", "es"}, NormalizeLanguages("Spanish; Castilian; Latin America, Valencian, Catalan, Greek Modern, Greek, Modern"),
		"duplicates after mapping collapse to one")
}

func TestNormalizeAccessibilityKeepsTheKnownOptions(t *testing.T) {
	got := NormalizeAccessibility("Subtitles, Color-blind friendly, Configurable controls, One button mode, Made up")
	assert.Equal(t, []string{"subtitles", "remap", "colorblind", "onebutton"}, got)
}

func TestNormalizeLanguagesUsesTheNamesItchShows(t *testing.T) {
	got := NormalizeLanguages("English, Portuguese (Brazil), japanese, Klingon")
	assert.Equal(t, []string{"en", "ja", "pt-br"}, got)
}

func TestNormalizeEnginesCleansAndMergesTheCommonSpellings(t *testing.T) {
	got := NormalizeEngines("Godot Engine, unity,  Ren'Py, RPG Maker MV, Bad\x00Name\u202e")
	assert.Equal(t, []string{"Godot", "Unity", "Ren'Py", "RPG Maker", "BadName"}, got)
	assert.Equal(t, "renpy", DetailSlug("Ren'Py"))
	assert.Equal(t, "rpg-maker", DetailSlug("RPG Maker"))
	long := strings.Repeat("x", 100)
	assert.True(t, sort.SliceIsSorted(Languages, func(i, j int) bool { return Languages[i].Slug < Languages[j].Slug }), "the languages are in order of slug")
	assert.Nil(t, NormalizeEngines(long))
	assert.Len(t, NormalizeEngines("a1, a2, a3, a4, a5, a6, a7, a8"), MaxEnginesPerListing)
}

func TestNormalizeLicensesUsesTheShortNames(t *testing.T) {
	assert.Equal(t, []string{"CC0"}, NormalizeLicenses("CC0 (Public Domain)"))
	assert.Equal(t, []string{"CC BY", "MIT"}, NormalizeLicenses("Creative Commons Attribution 4.0 International; MIT License"))
	assert.Equal(t, []string{"CC BY-NC-SA"}, NormalizeLicenses("CC-BY-NC-SA 4.0"))
	assert.Equal(t, []string{"Commercial use"}, NormalizeLicenses("commercial use"))
	assert.Nil(t, NormalizeLicenses(""))
}

// The license names the scan met on real pages, and the short name each gets. A
// name nothing here knows keeps its own text: it must never be given another
// license's name.
func TestLicenseNamesOfRealPages(t *testing.T) {
	for _, c := range [][2]string{
		{"MIT License", "MIT"},
		{"Creative Commons Attribution v4.0 International", "CC BY"},
		{"GNU General Public License v3.0 (GPL)", "GPL"},
		{"Creative Commons Zero v1.0 Universal", "CC0"},
		{"Creative Commons Attribution_NonCommercial v4.0 Internationa", "CC BY-NC"},
		{"Creative Commons Attribution_NonCommercial_ShareAlike v4.0 I", "CC BY-NC-SA"},
		{"Creative Commons Attribution_ShareAlike v4.0 International", "CC BY-SA"},
		{"Creative Commons Attribution_NonCommercial_NoDerivatives v4.", "CC BY-NC-ND"},
		{"Unlicense", "Public domain"},
		{"Apache License 2.0", "Apache"},
		{"GNU General Public License v2.0 (GPL)", "GPL"},
		{"GNU Lesser General Public License v3.0 (LGPL)", "LGPL"},
		{"Artistic License 2.0", "Artistic License 2.0"},
		{"Creative Commons Attribution_NoDerivatives v4.0 Internationa", "CC BY-ND"},
		{"Mozilla Public License 2.0 (MPL)", "MPL"},
		{"BSD 3-clause 'New' or 'Revised' License", "BSD"},
		{"BSD 2-clause 'Simplified' License", "BSD"},
		{"zlib License", "zlib License"},
		{"Eclipse Public License v1.0 (EPL)", "Eclipse Public License v1.0 (EPL)"},
		{"GNU Lesser General Public License v2.1 (LGPL)", "LGPL"},
		{"CC0 1.0 Universal", "CC0"},
		{"Creative Commons Zero", "CC0"},
		{"Creative Commons Something Else", "Creative Commons Something Else"},
		{"Creative Commons Attribution-NonCommercial 4.0", "CC BY-NC"},
	} {
		assert.Equal(t, []string{c[1]}, NormalizeLicenses(c[0]), c[0])
	}
}

func TestDetailSlugIsShortAndSafe(t *testing.T) {
	assert.Equal(t, "cc-by-sa", DetailSlug("CC BY-SA"))
	assert.Equal(t, "unreal-engine", DetailSlug("Unreal  Engine"))
	assert.Equal(t, "", DetailSlug("!!!"))
	assert.LessOrEqual(t, len(DetailSlug(strings.Repeat("ab ", 100))), MaxDetailSlug)
}

func TestScoreTenthsReadsTheRatingTheWayTheScanStoresIt(t *testing.T) {
	a := Asset{Score: 49, Ratings: 31}
	assert.Equal(t, "4.9", a.ScoreText())
	assert.True(t, a.Rated())
	assert.False(t, Asset{Score: 49}.Rated())
	assert.False(t, Asset{Ratings: 4}.Rated())
	assert.Equal(t, "5.0", Asset{Score: 50, Ratings: 1}.ScoreText())
}

func TestHiddenGemsRule(t *testing.T) {
	assert.True(t, IsGem(45, 5))
	assert.True(t, IsGem(50, 50))
	assert.False(t, IsGem(44, 10))
	assert.False(t, IsGem(48, 4))
	assert.False(t, IsGem(48, 51))
	assert.False(t, IsGem(0, 0))
	assert.Greater(t, GemWeight(46, 50), GemWeight(46, 5), "more ratings at the same score weigh more")
	assert.Greater(t, GemWeight(50, 20), GemWeight(46, 20))
}

func TestTheMoreKindsAreOneListWithOneShortURLValueEach(t *testing.T) {
	assert.Equal(t, []string{"tools", "books", "comics", "soundtracks", "physical", "mods"}, MoreKinds)
	for _, k := range MoreKinds {
		assert.True(t, ValidKind(k))
		assert.True(t, IsMoreKind(k))
		assert.NotEmpty(t, KindLabel(k))
	}
	assert.True(t, ValidKind(KindAssets) && ValidKind(KindGames))
	assert.False(t, ValidKind("misc"))
	assert.False(t, ValidKind(""))
	assert.Equal(t, "Physical games", KindLabel(KindPhysical))
	assert.Equal(t, "Game mods", KindLabel(KindMods))
	assert.Equal(t, 0, KindIndex(KindAssets))
	assert.Equal(t, 1, KindIndex(KindGames))
	assert.Equal(t, 2, KindIndex(KindTools))
	assert.Equal(t, 7, KindIndex(KindMods))
	assert.Equal(t, -1, KindIndex("misc"))
}

func TestCategorySlugsOfItchMapToKinds(t *testing.T) {
	for slug, want := range map[string]string{
		"tools": KindTools, "books": KindBooks, "comics": KindComics, "soundtracks": KindSoundtracks,
		"physical-games": KindPhysical, "game-mods": KindMods,
	} {
		got, ok := KindOfCategory(slug)
		assert.True(t, ok, slug)
		assert.Equal(t, want, got)
		assert.Equal(t, slug, CategoryOfKind(want))
	}
	_, ok := KindOfCategory("misc")
	assert.False(t, ok)
	_, ok = KindOfCategory("games")
	assert.False(t, ok, "games and assets have their own paths")
}

func TestAssetKindHelpers(t *testing.T) {
	assert.True(t, Asset{}.IsAsset())
	assert.True(t, Asset{Kind: KindAssets}.IsAsset())
	assert.False(t, Asset{Kind: KindGames}.IsAsset())
	assert.False(t, Asset{Kind: KindTools}.IsAsset())
	assert.True(t, Asset{Kind: KindTools}.IsMore())
	assert.False(t, Asset{Kind: KindGames}.IsMore())
	assert.True(t, Asset{Kind: KindBooks, InvPopularity: UnrankedPopularity + 5}.Scanned())
	assert.True(t, Asset{Kind: KindGames, InvPopularity: UnrankedPopularity}.Scanned())
	assert.False(t, Asset{Kind: KindGames, InvPopularity: 5}.Scanned())
	assert.False(t, Asset{InvPopularity: UnrankedPopularity}.Scanned(), "an asset is never a scanned listing")
}

func TestDetailsOfAnAssetAreOmittedWhenEmptyAndRoundTrip(t *testing.T) {
	raw, err := json.Marshal(Asset{GameId: "1", Title: "t"})
	require.NoError(t, err)
	for _, key := range []string{"Score", "Ratings", "Platforms", "Engines", "Licenses", "Session", "Inputs", "Languages", "Access"} {
		assert.NotContains(t, string(raw), key)
	}
	full := Asset{GameId: "2", Score: 47, Ratings: 12, Platforms: []string{"windows"}, Engines: []string{"Godot"}, Licenses: []string{"MIT"}, Session: "hour", Inputs: []string{"keyboard"}, Languages: []string{"en"}, Access: []string{"subtitles"}}
	raw, err = json.Marshal(full)
	require.NoError(t, err)
	var back Asset
	require.NoError(t, json.Unmarshal(raw, &back))
	assert.Equal(t, full, back)
	assert.True(t, full.HasDetails())
	assert.False(t, Asset{GameId: "1"}.HasDetails())
}

func TestCopyDetailsMovesOnlyTheDetails(t *testing.T) {
	from := Asset{GameId: "9", Title: "new", Score: 40, Ratings: 8, Engines: []string{"Unity"}}
	to := Asset{GameId: "1", Title: "old", Score: 10, Ratings: 2, Session: "days"}
	to.CopyDetails(from)
	assert.Equal(t, "old", to.Title)
	assert.Equal(t, "1", to.GameId)
	assert.Equal(t, 40, to.Score)
	assert.Equal(t, []string{"Unity"}, to.Engines)
	assert.Empty(t, to.Session, "a newer read replaces the whole set")
}
