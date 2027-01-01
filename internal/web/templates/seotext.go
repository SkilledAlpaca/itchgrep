package templates

import "strconv"

// The descriptions of the fixed pages, each its own: a search result shows
// this line under the title, and two pages with the same one read as copies.
const (
	HomeTitle       = "itchgrep — Search itch.io Games and Game Assets"
	HomeDescription = "Search itch.io games and game assets by title, author, description, and tag. itchgrep is a free, independent index of itch.io listings."

	NewDescription     = "The newest game assets itchgrep has found on itch.io, most recent first, each linking to its itch.io page."
	AboutDescription   = "What itchgrep is, how its search works, what part of itch.io it indexes, and how it treats your privacy and accessibility."
	PrivacyDescription = "How itchgrep handles your data: what the server logs, what stays in your browser, and which services see a request."
	StatsDescription   = "How much of itch.io itchgrep has indexed, when the index was last updated, and how many searches the site has served."
	SavedDescription   = "Your saved itch.io listings and collections, kept in this browser. Saving them sends nothing to itchgrep."
)

// TagsTitle and TagsDescription are the All Tags page's.
const TagsTitle = "All itch.io Tags, A to Z — itchgrep"

// The page titles that name what the page holds. The visible headings do not
// change.
const (
	NewTitle   = "New itch.io Game Assets — itchgrep"
	StatsTitle = "itch.io Index Stats — itchgrep"
)

func TagsDescription() string {
	return "Every tag with at least " + strconv.Itoa(MinIndexedListings) + " listings in the itchgrep index, from A to Z, with the number of itch.io games and game assets under each."
}

// tagKinds is what a tag page can say about what it lists. A dataset with no
// games lists assets only. split is false when games exist but the count has
// no catalog breakdown, and then only the total is stated.
type tagKinds struct {
	total  int64
	assets int64
	games  int64
	split  bool
	// others is how many listings are in the more categories (tools, books, and
	// so on). With any, "game assets and games" would no longer be the whole
	// of the page, so the wording says listings.
	others int64
}

func kindsOf(r Results) tagKinds {
	k := tagKinds{total: r.Total}
	switch {
	case r.Catalogs != nil:
		k.assets, k.games, k.split = r.Catalogs.Assets, r.Catalogs.Games, true
		k.others = r.Catalogs.All() - k.assets - k.games
	case !r.HasGames:
		k.assets, k.split = r.Total, true
	}
	return k
}

// noun is what the tag's listings are called: "game assets" when there are
// only assets, "games" when there are only games, and "listings" for a mix or
// for a count that does not say.
func (k tagKinds) noun() string {
	switch {
	case !k.split || k.others > 0 || (k.assets > 0 && k.games > 0):
		return plural(k.total, "listing", "listings")
	case k.games == 0:
		return plural(k.total, "game asset", "game assets")
	}
	return plural(k.total, "game", "games")
}

func (k tagKinds) mixed() bool { return k.split && k.others == 0 && k.assets > 0 && k.games > 0 }

func plural(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return humanizeCount(n) + " " + many
}

// breakdown is the split of a mixed tag: "30 game assets and 6 games".
func (k tagKinds) breakdown() string {
	return plural(k.assets, "game asset", "game assets") + " and " + plural(k.games, "game", "games")
}

// TagPageTitle is the document title of an indexable tag page. It names what
// the tag holds, so a tag of assets alone is not titled as if it had games.
func TagPageTitle(slug string, r Results) string {
	k := kindsOf(r)
	name := TagName(slug)
	switch {
	case k.others > 0:
		return name + " Listings on itch.io — itchgrep"
	case k.total == 0 || k.mixed() || !k.split:
		return name + " Game Assets and Games on itch.io — itchgrep"
	case k.games == 0:
		return name + " Game Assets on itch.io — itchgrep"
	}
	return name + " Games on itch.io — itchgrep"
}

// TagPageDescription is the meta description of a tag page, with the number of
// listings the page lists.
func TagPageDescription(slug string, r Results) string {
	k := kindsOf(r)
	name := TagName(slug)
	if allExplicitHidden(r) {
		return "Every listing tagged " + name + " in the itchgrep index is explicit and hidden by default."
	}
	if k.total == 0 {
		return "No listings tagged " + name + " are in the itchgrep index right now."
	}
	tail := ", most popular first. Search them by title, author, and description."
	if k.mixed() {
		return k.noun() + " tagged " + name + " on itch.io: " + k.breakdown() + tail
	}
	return k.noun() + " tagged " + name + " on itch.io" + tail
}

// TagPageLede is the sentence under a tag page's heading: the same facts as the
// description, shorter.
func TagPageLede(slug string, r Results) string {
	k := kindsOf(r)
	name := TagName(slug)
	if allExplicitHidden(r) {
		return "Every listing tagged " + name + " is explicit and hidden."
	}
	if k.total == 0 {
		return "No listings tagged " + name + " are in the index right now."
	}
	if k.mixed() {
		return k.noun() + " tagged " + name + ": " + k.breakdown() + ", most popular first."
	}
	return k.noun() + " tagged " + name + ", most popular first."
}
