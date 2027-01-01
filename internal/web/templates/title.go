package templates

import (
	"strings"

	"itchgrep/pkg/models"
)

// displayTitle is the title shown for a listing. A title that is empty or only
// spaces reads "Untitled", so a card never has an empty heading or a "Save "
// label; the stored title and the search index are not touched.
func displayTitle(title string) string {
	if strings.TrimSpace(title) == "" {
		return "Untitled"
	}
	return title
}

// PageTitle is the document title for a set of filters. It is the single
// source for the title of the full page, for the <title> in the fragment a
// filter swap returns (see ResultsFragment), and, through filterSummary, for
// the live region's announcement - so the three cannot drift apart.
//
// likeTitle is the title of the ?like= source asset, which only the search
// layer can supply; pass "" when it is not known. With nothing narrowing the
// list and no catalog chosen, the title is the front page's.
func PageTitle(f Filters, likeTitle string) string {
	if summary := filterSummary(f, likeTitle); summary != "" {
		return summary + " — itchgrep"
	}
	switch f.Kind {
	case models.KindGames:
		return "Games — itchgrep"
	case models.KindAssets:
		return "Assets — itchgrep"
	}
	if models.IsMoreKind(f.Kind) {
		return models.KindLabel(f.Kind) + " — itchgrep"
	}
	return HomeTitle
}

// likeLabel names a similarity source: "Similar to AutoPoke". An id that
// matched nothing still changes the page, so it still belongs in the title (see
// feedTitle for the same fallback).
func likeLabel(f Filters, likeTitle string) string {
	if likeTitle != "" {
		return "Similar to " + displayTitle(likeTitle)
	}
	return "Similar to game " + f.Like
}

// likeName is the source of a similarity list as the heading names it.
func likeName(f Filters, likeTitle string) string {
	if likeTitle != "" {
		return displayTitle(likeTitle)
	}
	return "game " + f.Like
}

// filterParts splits what narrows a result set into the groups a sentence
// needs: what the results are for (the query, the tags shown, a price), the
// similarity source they follow, who made them, and what they leave out. Tags
// go by their display names, as the tag list shows them.
func filterParts(f Filters, likeTitle string) (about []string, like string, by string, without string) {
	if f.Query != "" {
		about = append(about, f.Query)
	}
	for _, tag := range f.Tags {
		about = append(about, TagName(tag))
	}
	if f.Like != "" {
		like = likeLabel(f, likeTitle)
	}
	if f.HasRange() {
		about = append(about, f.RangeLabel())
	}
	if f.Price != "" {
		about = append(about, priceFilterLabel(f.Price))
	}
	if f.Author != "" {
		by = f.Author
	}
	if len(f.NotTags) > 0 {
		names := make([]string, len(f.NotTags))
		for i, tag := range f.NotTags {
			names[i] = TagName(tag)
		}
		without = joinAnd(names)
	}
	return about, like, by, without
}

// joinAnd is a list in a sentence: "A", "A and B", "A, B, and C".
func joinAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " and " + items[1]
	}
	return strings.Join(items[:len(items)-1], ", ") + ", and " + items[len(items)-1]
}

// filterSummary names everything that narrows a result set, as a title reads
// it: "knight, Pixel art, Free, by LimeZu, without 3D". Empty when nothing
// narrows it.
func filterSummary(f Filters, likeTitle string) string {
	parts, like, by, without := filterParts(f, likeTitle)
	if like != "" {
		parts = append([]string{like}, parts...)
	}
	if by != "" {
		parts = append(parts, "by "+by)
	}
	if without != "" {
		parts = append(parts, "without "+without)
	}
	return strings.Join(parts, ", ")
}

// filterSentence is the same facts after a count, as a phrase: "similar to
// AutoPoke for knight and Pixel art by LimeZu without 3D", so the count reads
// "12 assets by LimeZu" and never "12 assets for by LimeZu". Empty when nothing
// narrows it.
func filterSentence(f Filters, likeTitle string) string {
	parts, like, by, without := filterParts(f, likeTitle)
	var out []string
	if like != "" {
		out = append(out, strings.ToLower(like[:1])+like[1:])
	}
	if len(parts) > 0 {
		out = append(out, "for "+strings.Join(parts, ", "))
	}
	if by != "" {
		out = append(out, "by "+by)
	}
	if without != "" {
		out = append(out, "without "+without)
	}
	return strings.Join(out, " ")
}
