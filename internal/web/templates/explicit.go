package templates

// The words of the explicit filter, in one place so the results line, the empty
// state, the live status, and the tests say the same thing.

// explicitListings is a count of listings as the results line states it.
func explicitListings(n int64) string {
	return plural(n, "explicit listing", "explicit listings")
}

// explicitLine is the text beside the results count, or "" when there is nothing
// to say: no match is explicit.
func explicitLine(f Filters, r Results) string {
	if r.ExplicitMatches == 0 {
		return ""
	}
	switch {
	case r.ExplicitForced:
		if f.RequiresExplicit() {
			return "Explicit tag, so nothing is hidden"
		}
		return "Explicit listing, so nothing is hidden"
	case r.ExplicitHidden:
		return explicitListings(r.ExplicitMatches) + " hidden"
	case f.Explicit:
		return "Including " + explicitListings(r.ExplicitMatches)
	}
	return ""
}

// explicitSwitch is the link at the end of the line: Show while they are hidden,
// Hide while they are shown by choice, and none when nothing is hidden for the
// visitor to choose.
func explicitSwitch(f Filters, r Results) (label string, next Filters) {
	if r.ExplicitMatches == 0 || r.ExplicitForced {
		return "", f
	}
	switch {
	case r.ExplicitHidden:
		return "Show", f.WithExplicit(true)
	case f.Explicit:
		return "Hide", f.WithExplicit(false)
	}
	return "", f
}

// explicitAllHidden is the sentence on an empty page whose every match is
// explicit.
func explicitAllHidden(n int64) string {
	if n == 1 {
		return "1 explicit listing matches and is hidden."
	}
	return humanizeCount(n) + " explicit listings match and are hidden."
}

// browseHref and newHref are the front page and /new with the explicit choice
// the visitor made.
func browseHref(f Filters) string {
	if f.Explicit {
		return "/?" + ExplicitParam + "=" + ExplicitShow
	}
	return "/"
}

func newHref(f Filters) string {
	if f.Explicit {
		return NewPathExplicit
	}
	return NewPath
}

// explicitAllHiddenFor is explicitAllHidden for a results page: when the hidden
// listings match only some of the words, it says so.
func explicitAllHiddenFor(r Results) string {
	if !r.AnyWordFallback {
		return explicitAllHidden(r.ExplicitMatches)
	}
	if r.ExplicitMatches == 1 {
		return "1 explicit listing matches some of the words and is hidden."
	}
	return humanizeCount(r.ExplicitMatches) + " explicit listings match some of the words and are hidden."
}

// allExplicitHidden reports whether the page is empty only because explicit
// listings are hidden.
func allExplicitHidden(r Results) bool {
	return r.Total == 0 && r.ExplicitHidden && r.ExplicitMatches > 0
}

// explicitLikeNarrowing finishes the heading of an empty similarity list whose
// matches are all hidden: nothing when the list is as it came, the narrowing
// when it was narrowed (as likeNarrowing does).
func explicitLikeNarrowing(f Filters) string {
	if f.LikeNarrowed() {
		return " match" + likeNarrowing(f)
	}
	return ""
}

// explicitSentence is the line's words for the live region and the title text,
// with a full stop, or "".
func explicitSentence(f Filters, r Results) string {
	if line := explicitLine(f, r); line != "" {
		return line + "."
	}
	return ""
}

// NewExplicit is the explicit filter as /new states it: how many of its
// listings are explicit, and whether they are hidden or shown by choice. /new has
// no filters, so its link goes to /new itself.
type NewExplicit struct {
	Matches int64
	Hidden  bool
	Show    bool
}

// NewPath is /new, and the address that shows its explicit listings.
const (
	NewPath         = "/new"
	NewPathExplicit = "/new?" + ExplicitParam + "=" + ExplicitShow
)

// Line is the text beside the heading's sentence, or "".
func (n NewExplicit) Line() string {
	switch {
	case n.Matches == 0:
		return ""
	case n.Hidden:
		return explicitListings(n.Matches) + " hidden"
	case n.Show:
		return "Including " + explicitListings(n.Matches)
	}
	return ""
}

// Link is the label and address of the link that changes it, or "".
func (n NewExplicit) Link() (label, href string) {
	switch {
	case n.Matches == 0:
		return "", ""
	case n.Hidden:
		return "Show", NewPathExplicit
	case n.Show:
		return "Hide", NewPath
	}
	return "", ""
}

// AllHidden reports whether the page is empty only because explicit listings are
// hidden.
func (n NewExplicit) AllHidden(assets int) bool { return assets == 0 && n.Hidden && n.Matches > 0 }
