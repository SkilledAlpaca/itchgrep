package templates

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"itchgrep/pkg/models"
)

// poolSize is how many of the most used tags the front page offers app.js to
// draw its ten from.
const poolSize = 100

var poolSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// PoolEligible reports whether the tag block may show a random draw: the front
// page of a catalog with no search and no filter, and not the opened list.
// Anything narrower keeps the tags that suit its results, in order. The catalog
// tab is not a filter here: each tab has its own pool.
func PoolEligible(f Filters) bool {
	return f.Query == "" && len(f.Tags) == 0 && len(f.NotTags) == 0 && f.Price == "" &&
		!f.HasRange() && f.Author == "" && f.Like == "" && !f.AllTags
}

// PoolAttr is the pool as one attribute value, "slug:count" entries joined by
// "|", most used first, or "" when there is nothing to draw: the filters are not
// eligible, or the pool is no larger than the block's slots, in which case the
// block already shows every tag. A name follows the count only where it is not
// what app.js would make from the slug (capitalize the first letter, hyphens to
// spaces); the exceptions are acronyms and brand spellings.
//
// A draw can never offer a tag the visitor already shows or hides, because a
// page with either has no pool at all. A tag whose slug is not plain lowercase
// letters, digits and hyphens is left out, because the format has no way to
// quote it.
func PoolAttr(f Filters, tags []models.Tag) string {
	if !PoolEligible(f) {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, t := range tags {
		if n == poolSize {
			break
		}
		if !poolSlug.MatchString(t.Slug) {
			continue
		}
		if n > 0 {
			b.WriteByte('|')
		}
		b.WriteString(t.Slug)
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(t.Count, 10))
		if name := TagName(t.Slug); name != scriptName(t.Slug) {
			b.WriteByte(':')
			b.WriteString(name)
		}
		n++
	}
	if n <= popularTags {
		return ""
	}
	return b.String()
}

// PoolKey names the tab a pool belongs to, so app.js keeps one draw per tab.
func PoolKey(f Filters) string {
	key := f.Kind
	if key == "" {
		key = "all"
	}
	// The two modes draw from different tags, so each keeps its own draw.
	if f.Explicit {
		key += "+explicit"
	}
	return key
}

// scriptName is the name app.js builds from a slug when none is sent.
func scriptName(slug string) string {
	spaced := strings.ReplaceAll(slug, "-", " ")
	r, size := utf8.DecodeRuneInString(spaced)
	if size == 0 || r >= utf8.RuneSelf {
		return spaced
	}
	if r >= 'a' && r <= 'z' {
		r -= 'a' - 'A'
	}
	return string(r) + spaced[size:]
}
