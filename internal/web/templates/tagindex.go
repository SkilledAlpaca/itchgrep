package templates

import (
	"strings"

	"itchgrep/pkg/models"
)

// TagGroup is one section of the All Tags page: the tags that start with one
// letter, or the digits, or a symbol.
type TagGroup struct {
	// ID is the section's anchor, which the letter jumps link to.
	ID    string
	Label string
	Tags  []models.TagListing
}

// Labels of the two groups that are not a letter. The digits come first, as in
// any index, and a slug that starts with anything else ends up last. Slugs are
// lowercase letters, digits, and hyphens, so a hyphen is the only way in.
const (
	digitsLabel = "0–9"
	otherLabel  = "Other"
)

// groupKey names the group of a slug by its first character.
func groupKey(slug string) (id, label string) {
	if slug == "" {
		return "tags-other", otherLabel
	}
	switch c := slug[0]; {
	case c >= 'a' && c <= 'z':
		return "tags-" + slug[:1], strings.ToUpper(slug[:1])
	case c >= '0' && c <= '9':
		return "tags-0-9", digitsLabel
	}
	return "tags-other", otherLabel
}

// GroupTags splits tags, which are in slug order, into the sections of the All
// Tags page: the digits, A to Z, and the rest. A section with no tag is not
// there, so the letter jumps never lead to an empty heading.
func GroupTags(tags []models.TagListing) []TagGroup {
	by := map[string]*TagGroup{}
	for _, t := range tags {
		id, label := groupKey(t.Slug)
		g, ok := by[id]
		if !ok {
			g = &TagGroup{ID: id, Label: label}
			by[id] = g
		}
		g.Tags = append(g.Tags, t)
	}
	order := []string{"tags-0-9"}
	for c := 'a'; c <= 'z'; c++ {
		order = append(order, "tags-"+string(c))
	}
	order = append(order, "tags-other")
	var out []TagGroup
	for _, id := range order {
		if g, ok := by[id]; ok {
			out = append(out, *g)
		}
	}
	return out
}

// tagIndexLede is the sentence under the All Tags heading.
func tagIndexLede(total int) string {
	switch total {
	case 0:
		return "No tag has " + humanizeCount(MinIndexedListings) + " listings in the index yet."
	case 1:
		return "1 tag has at least " + humanizeCount(MinIndexedListings) + " listings. Choose it to see its games and game assets, most popular first."
	}
	return humanizeCount(total) + " tags have at least " + humanizeCount(MinIndexedListings) + " listings. Choose one to see its games and game assets, most popular first."
}
