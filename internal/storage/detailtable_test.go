package storage

import (
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itchgrep/pkg/models"
)

func detailed(score, ratings int, engine string) models.Asset {
	return models.Asset{Score: score, Ratings: ratings, Engines: []string{engine}, Platforms: []string{"windows", "linux"}, Session: "hour", Languages: []string{"en"}}
}

func TestDetailTableGivesBackWhatWasAdded(t *testing.T) {
	tab := NewDetailTable()
	d := detailed(47, 12, "Godot")
	tab.Add(100, 0, &d)
	tab.Add(7, 0, &models.Asset{Score: 30, Ratings: 3})
	tab.Finish()
	assert.Equal(t, 2, tab.Len())

	var a models.Asset
	a.Title = "kept"
	a.Score = 11
	a.Access = []string{"subtitles"}
	require.True(t, tab.Apply(100, &a))
	assert.Equal(t, "kept", a.Title)
	assert.Equal(t, 47, a.Score)
	assert.Equal(t, []string{"Godot"}, a.Engines)
	assert.Nil(t, a.Access, "a newer read replaces the whole set")
	assert.False(t, tab.Apply(101, &a))
}

func TestDetailTableTakesTheNewestRead(t *testing.T) {
	tab := NewDetailTable()
	old, mid, newest := detailed(30, 5, "Old"), detailed(40, 6, "Mid"), detailed(50, 7, "New")
	tab.Add(5, 0, &old)
	tab.Add(5, 200, &newest)
	tab.Add(5, 100, &mid)
	tab.Finish()
	var a models.Asset
	require.True(t, tab.Apply(5, &a))
	assert.Equal(t, 50, a.Score)
	assert.Equal(t, 1, tab.Len())
}

func TestDetailTableEqualTimesTakeTheLastAdded(t *testing.T) {
	tab := NewDetailTable()
	first, second := detailed(30, 5, "A"), detailed(31, 5, "B")
	tab.Add(5, 10, &first)
	tab.Add(5, 10, &second)
	tab.Finish()
	var a models.Asset
	require.True(t, tab.Apply(5, &a))
	assert.Equal(t, 31, a.Score)
}

func TestDetailTableIgnoresAListingWithNoDetails(t *testing.T) {
	tab := NewDetailTable()
	tab.Add(5, 0, &models.Asset{Title: "x"})
	tab.Finish()
	assert.Equal(t, 0, tab.Len())
	var nilTable *DetailTable
	var a models.Asset
	assert.False(t, nilTable.Apply(5, &a), "a nil table applies nothing")
}

func TestDetailTableBytesAreSmall(t *testing.T) {
	tab := NewDetailTable()
	for i := uint64(1); i <= 20000; i++ {
		d := detailed(45, 20, "Godot")
		tab.Add(i, 0, &d)
	}
	tab.Finish()
	assert.Less(t, tab.Bytes(), int64(20000*100), "about sixty bytes a listing")
}

func TestDetailTableKeepsEveryDetailAndLeavesOutWhatNoVocabularyHas(t *testing.T) {
	tab := NewDetailTable()
	full := models.Asset{
		Score: 47, Ratings: 12, Dated: 19000, Session: "hours", Platforms: []string{"windows", "web"}, Engines: []string{"Godot", "Unity"},
		Licenses: []string{"MIT"}, Inputs: []string{"keyboard", "gamepad"}, Languages: []string{"en", "pt-br"}, Access: []string{"subtitles", "tutorial"},
	}
	tab.Add(42, 7, &full)
	odd := models.Asset{Score: 30, Ratings: 2, Platforms: []string{"windows", "amiga"}, Session: "forever"}
	tab.Add(43, 7, &odd)
	tab.Finish()
	var got models.Asset
	require.True(t, tab.Apply(42, &got))
	assert.Equal(t, full, got)
	got = models.Asset{}
	require.True(t, tab.Apply(43, &got))
	assert.Equal(t, models.Asset{Score: 30, Ratings: 2, Platforms: []string{"windows"}}, got)
}

func TestDetailTableMergesAsEntriesArriveWithoutKeepingTheReplacedOnes(t *testing.T) {
	tab := NewDetailTable()
	const n = 5000
	for i := uint64(1); i <= n; i++ {
		d := detailed(30, 5, "Old")
		tab.Add(i, 0, &d)
	}
	sizeAfterFirst := tab.arenaBytes()
	for i := uint64(1); i <= n; i++ {
		d := detailed(50, 9, "New")
		tab.Add(i, 10, &d)
		stale := detailed(10, 1, "Stale")
		tab.Add(i, 5, &stale)
	}
	tab.Finish()
	assert.Equal(t, n, tab.Len())
	assert.Equal(t, sizeAfterFirst, tab.arenaBytes(), "a newer entry that fits is written over the old one, and an older read adds none")
	var a models.Asset
	require.True(t, tab.Apply(4999, &a))
	assert.Equal(t, 50, a.Score)
	assert.Equal(t, []string{"New"}, a.Engines)
	var seen []uint64
	tab.Each(func(id uint64, d *models.Asset) { seen = append(seen, id) })
	require.Len(t, seen, n)
	assert.True(t, sort.SliceIsSorted(seen, func(i, j int) bool { return seen[i] < seen[j] }))
}

func TestCatalogDetailsAreNormalizedFromTheRecord(t *testing.T) {
	v := NewDetailVocab()
	recs := []CatalogRecord{
		{ID: "1", Details: 1, Score: 48, Ratings: 20, Platforms: "Windows,Linux,Amiga", Engine: "Godot Engine,Unity", License: "CC0 (Public Domain)", Session: "About an hour", Languages: "English,Klingon", Inputs: "Keyboard,Gamepad (any)", Accessibility: "Subtitles"},
		{ID: "2", Details: 1, Score: 40, Ratings: 3, Engine: "Unity"},
		{ID: "3", Ratings: 9, Engine: "Unity"},
	}
	for _, r := range recs {
		v.Count(r)
	}
	v.Freeze()
	a, ok := v.Read(recs[0])
	require.True(t, ok)
	assert.Equal(t, 48, a.Score)
	assert.Equal(t, 20, a.Ratings)
	assert.Equal(t, []string{"windows", "linux"}, a.Platforms)
	assert.Equal(t, []string{"Godot", "Unity"}, a.Engines)
	assert.Equal(t, []string{"CC0"}, a.Licenses)
	assert.Equal(t, "hour", a.Session)
	assert.Equal(t, []string{"en"}, a.Languages)
	assert.Equal(t, []string{"keyboard", "gamepad"}, a.Inputs)
	assert.Equal(t, []string{"subtitles"}, a.Access)

	_, ok = v.Read(recs[2])
	assert.False(t, ok, "a page read before the details were saved has none to publish")
}

// The record holds the page's raw text, so a rule that maps more of it is applied
// to records already read, and a publish replaces what an earlier one kept.
func TestMappedInputsAndLanguagesReachThePublishFromRecordsAlreadyRead(t *testing.T) {
	v := NewDetailVocab()
	rec := CatalogRecord{ID: "7", Details: 1, At: 2000, Inputs: "Xbox controller, Stylus, Oculus Quest", Languages: "Latin America, Castilian, Valencian, Greek Modern"}
	v.Count(rec)
	v.Freeze()
	a, ok := v.Read(rec)
	require.True(t, ok)
	assert.Equal(t, []string{"gamepad", "touch"}, a.Inputs)
	assert.Equal(t, []string{"ca", "el", "es"}, a.Languages)

	tab := NewDetailTable()
	tab.Add(7, 0, &models.Asset{Score: 40, Ratings: 5, Platforms: []string{"linux"}})
	tab.Add(7, rec.At, &a)
	tab.Finish()
	var got models.Asset
	require.True(t, tab.Apply(7, &got))
	assert.Equal(t, []string{"gamepad", "touch"}, got.Inputs)
	assert.Equal(t, []string{"ca", "el", "es"}, got.Languages)
}

func TestScoreWithoutRatingsIsDropped(t *testing.T) {
	v := NewDetailVocab()
	v.Freeze()
	a, ok := v.Read(CatalogRecord{ID: "1", Details: 1, Score: 49, Platforms: "Linux"})
	require.True(t, ok)
	assert.Zero(t, a.Score, "a score with no count of ratings is not a rating")
	assert.Equal(t, []string{"linux"}, a.Platforms)
	a, ok = v.Read(CatalogRecord{ID: "1", Details: 1, Score: 61, Ratings: 4})
	require.True(t, ok)
	assert.Zero(t, a.Score, "a score outside 1 to 50 is dropped")
	assert.Equal(t, 4, a.Ratings)
	_, ok = v.Read(CatalogRecord{ID: "1", Details: 1, Score: 61})
	assert.False(t, ok, "nothing is left")
}

func TestVocabKeepsTheMostCommonNamesWithACap(t *testing.T) {
	v := NewDetailVocab()
	for i := 0; i < models.MaxPublishedEngines+20; i++ {
		name := "Engine" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		for n := 0; n < 200-i; n++ {
			v.Count(CatalogRecord{Details: 1, Engine: name})
		}
	}
	v.Count(CatalogRecord{Details: 1, Engine: "Rare"})
	v.Freeze()
	assert.Len(t, v.Engines(), models.MaxPublishedEngines)
	assert.Contains(t, v.Engines(), "Engineaa")
	assert.NotContains(t, v.Engines(), "Rare")
	a, ok := v.Read(CatalogRecord{Details: 1, Ratings: 1, Engine: "Rare, Engineaa"})
	require.True(t, ok)
	assert.Equal(t, []string{"Engineaa"}, a.Engines)
}
