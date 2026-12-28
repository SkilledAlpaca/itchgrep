package models

import (
	"slices"
	"strings"
)

// genreSlugs maps itch.io's genre label on a game to the slug of the genre's
// own facet, which is also the tag a visitor filters by. Every slug is in
// itch.io's games tag vocabulary (tags.json carries each with its own total).
// The one that is not the label spelled with hyphens is "Role Playing", which
// itch.io files under rpg. The keys are the labels folded by genreKey.
//
// A label not in the list gets no tag: a tag nobody can find on itch.io would
// be a /tag page that 404s and a name in nobody's vocabulary. Such a game keeps
// its label, which still shows on its page.
var genreSlugs = map[string]string{
	"action":              "action",
	"adventure":           "adventure",
	"card game":           "card-game",
	"educational":         "educational",
	"fighting":            "fighting",
	"interactive fiction": "interactive-fiction",
	"platformer":          "platformer",
	"puzzle":              "puzzle",
	"racing":              "racing",
	"rhythm":              "rhythm",
	"role playing":        "rpg",
	"shooter":             "shooter",
	"simulation":          "simulation",
	"sports":              "sports",
	"strategy":            "strategy",
	"survival":            "survival",
	"visual novel":        "visual-novel",
}

func genreKey(label string) string {
	return strings.ToLower(strings.Join(strings.Fields(label), " "))
}

// GenreSlug is the tag slug for a genre label, and false when the label is not
// one of itch.io's genres this site knows (or is empty).
func GenreSlug(label string) (string, bool) {
	slug, ok := genreSlugs[genreKey(label)]
	return slug, ok
}

// WithGenreTag returns the asset with its genre added to its tags. A game's
// tags otherwise come only from the tag pages the crawl happened to read, which
// leaves most games with one; the genre is on every game's own listing cell, so
// it is the one classification nearly every game has.
//
// It is applied wherever the asset list is written, read or indexed, so data
// crawled before the genre was a tag gets it on the next rebuild without a new
// crawl. That is safe because it is idempotent: a tag already there is not added
// again, and the list stays sorted. The receiver's own list is never written
// through. Assets have no genre and come back unchanged.
func (a Asset) WithGenreTag() Asset {
	if a.KindOrAsset() != KindGames {
		return a
	}
	slug, ok := GenreSlug(a.Genre)
	if !ok || slices.Contains(a.Tags, slug) {
		return a
	}
	tags := make([]string, len(a.Tags), len(a.Tags)+1)
	copy(tags, a.Tags)
	tags = append(tags, slug)
	slices.Sort(tags)
	a.Tags = tags
	return a
}

// AddGenreTags is WithGenreTag over a list, in place.
func AddGenreTags(assets []Asset) {
	for i := range assets {
		assets[i] = assets[i].WithGenreTag()
	}
}
