package models

import "slices"

// ExplicitTags are the tag slugs that mark a listing as explicit: the ones that
// say so outright. Identity and genre tags are never on the list, so a visual
// novel or a dating sim is not hidden for what it is about, only for being
// labeled adult. This is the one place the list lives; the search layer, the
// tag pages, and the page markup all ask it.
var ExplicitTags = []string{"adult", "nsfw", "porn", "hentai", "sex", "erotic", "futa", "futanari"}

// IsExplicitTag reports whether slug is one of ExplicitTags.
func IsExplicitTag(slug string) bool { return slices.Contains(ExplicitTags, slug) }

// HasExplicitTag reports whether any of the slugs is explicit.
func HasExplicitTag(slugs []string) bool {
	for _, s := range slugs {
		if IsExplicitTag(s) {
			return true
		}
	}
	return false
}

// Explicit reports whether the listing carries an explicit tag.
func (a Asset) Explicit() bool { return HasExplicitTag(a.Tags) }
