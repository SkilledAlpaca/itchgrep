package templates

// TagSuggestion is a tag offered on a search that found nothing: its slug, and
// how many listings it has in the view the visitor is in (the tab's catalog).
type TagSuggestion struct {
	Slug  string
	Count int64
}

// emptyNoun is what the empty state's heading calls the listings: the tab's own
// word, and "listings" on All, where results mix assets and games.
func emptyNoun(f Filters, r Results) string {
	if many := pluralNoun(f, r); many != "results" {
		return many
	}
	return "listings"
}

// narrowedBeyondTab reports whether something other than the tab and the words
// is narrowing the search, which is when removing a filter can help.
func narrowedBeyondTab(f Filters) bool {
	return len(f.Tags) > 0 || len(f.NotTags) > 0 || f.Price != "" || f.HasRange() || f.Author != ""
}
