package models

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGenreSlugIsItchsOwnForEveryGenre(t *testing.T) {
	want := map[string]string{
		"Action":              "action",
		"Adventure":           "adventure",
		"Card Game":           "card-game",
		"Educational":         "educational",
		"Fighting":            "fighting",
		"Interactive Fiction": "interactive-fiction",
		"Platformer":          "platformer",
		"Puzzle":              "puzzle",
		"Racing":              "racing",
		"Rhythm":              "rhythm",
		"Role Playing":        "rpg",
		"Shooter":             "shooter",
		"Simulation":          "simulation",
		"Sports":              "sports",
		"Strategy":            "strategy",
		"Survival":            "survival",
		"Visual Novel":        "visual-novel",
	}
	for label, slug := range want {
		got, ok := GenreSlug(label)
		assert.True(t, ok, label)
		assert.Equal(t, slug, got, label)
	}
	assert.Len(t, want, 17)
}

func TestGenreSlugIgnoresCaseAndSpacing(t *testing.T) {
	got, ok := GenreSlug("  visual   NOVEL ")
	assert.True(t, ok)
	assert.Equal(t, "visual-novel", got)
}

func TestAnUnknownGenreAddsNoTag(t *testing.T) {
	for _, label := range []string{"", "Other", "Visual Novel / Dating Sim / Horror", "Brand New Genre"} {
		_, ok := GenreSlug(label)
		assert.False(t, ok, label)
		a := Asset{Kind: KindGames, Genre: label, Tags: []string{"2d"}}
		assert.Equal(t, []string{"2d"}, a.WithGenreTag().Tags, label)
	}
}

func TestWithGenreTagAddsTheTagOnceAndKeepsTagsSorted(t *testing.T) {
	a := Asset{Kind: KindGames, Genre: "Puzzle", Tags: []string{"2d", "horror"}}
	once := a.WithGenreTag()
	assert.Equal(t, []string{"2d", "horror", "puzzle"}, once.Tags)
	assert.True(t, slices.IsSorted(once.Tags))
	assert.Equal(t, []string{"2d", "horror"}, a.Tags, "the receiver's own list is not written through")
	assert.Equal(t, once, once.WithGenreTag(), "applying it again changes nothing")
}

func TestWithGenreTagDoesNotDuplicateATagAlreadyThere(t *testing.T) {
	a := Asset{Kind: KindGames, Genre: "Role Playing", Tags: []string{"2d", "rpg"}}
	assert.Equal(t, []string{"2d", "rpg"}, a.WithGenreTag().Tags)
}

func TestAGameWithNoTagsGetsItsGenreAsItsOnlyTag(t *testing.T) {
	a := Asset{Kind: KindGames, Genre: "Racing"}
	assert.Equal(t, []string{"racing"}, a.WithGenreTag().Tags)
}

func TestAssetsAreNotTagged(t *testing.T) {
	a := Asset{Kind: KindAssets, Genre: "Action", Tags: []string{"2d"}}
	assert.Equal(t, []string{"2d"}, a.WithGenreTag().Tags)
	b := Asset{Genre: "Action"}
	assert.Empty(t, b.WithGenreTag().Tags, "an entry with no kind is an asset")
}

func TestAddGenreTagsIsInPlaceAndIdempotent(t *testing.T) {
	list := []Asset{{Kind: KindGames, Genre: "Puzzle", Tags: []string{"2d"}}, {Tags: []string{"fonts"}}}
	AddGenreTags(list)
	AddGenreTags(list)
	assert.Equal(t, []string{"2d", "puzzle"}, list[0].Tags)
	assert.Equal(t, []string{"fonts"}, list[1].Tags)
}

func TestIndexedAssetCarriesTheGenreTag(t *testing.T) {
	ix := NewIndexedAsset(Asset{Kind: KindGames, Genre: "Shooter", Tags: []string{"3d"}}, 0)
	assert.Equal(t, []string{"3d", "shooter"}, ix.Tags)
	assert.Equal(t, ix.Tags, ix.TagSlugs)
}
