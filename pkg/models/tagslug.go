package models

import "strings"

// MaxTagSlugLen bounds one tag slug. itch.io's longest is well under this.
const MaxTagSlugLen = 64

// NormalizeTagSlug reduces a tag to the slug the site's tag pages accept, or to
// "" if it is not one. itch.io slugs are lowercase alphanumerics and hyphens;
// anything else is a typo or an injection attempt, and matches no tag page.
// The web layer's /tag/{slug} handler and the weekly tag counts both use it, so
// a tag that is counted always has a page.
func NormalizeTagSlug(tag string) string {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if tag == "" || len(tag) > MaxTagSlugLen {
		return ""
	}
	for _, c := range tag {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
		default:
			return ""
		}
	}
	return tag
}
