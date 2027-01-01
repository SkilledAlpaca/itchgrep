// Package templates is the rendering layer: the templ-generated markup
// (*_templ.go, built from the .templ sources) plus the plain-Go view models
// this package hand-writes for it - Filters (this file), Coverage,
// Freshness, History, Traffic, and the Atom/sitemap/OpenSearch XML
// documents. Handlers in internal/web build one of these from a request and
// the loaded cache.Results, and the templates render it; nothing in this
// package reads a request or the cache directly.
package templates

import (
	"fmt"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// Filters is the state of the search controls: what was typed, which tags are
// applied, whether free or paid was chosen, and how results are ordered.
//
// It lives in the templates package rather than beside the query layer because
// almost everything it does is build links. Every control on the page is a URL
// - a tag chip is "the current state plus this tag", the free toggle is "the
// current state with price=free" - so the type that renders those has to be the
// one that owns the canonical encoding.
//
// Values are treated as immutable: the With* methods return a copy, so a
// template can build a dozen variant links off one Filters without any of them
// disturbing the others.
type Filters struct {
	Query string
	Tags  []string
	// NotTags are tags an asset must not carry. Kept separate from Tags rather
	// than encoded as "-tag" inside it, so that neither list can ever contain a
	// value the other is also asserting.
	NotTags []string
	Author  string
	Price   string

	// Min and Max are the ends of a price range, canonical decimal text
	// (models.CanonicalRange) in Currency, or US dollars when none is chosen.
	// Either may be empty. A range replaces Price: the two are never set
	// together, so no address carries both.
	Min, Max string
	Sort     string
	// Like, when set, is the GameId of an asset the results should resemble:
	// the search layer answers with that asset's list of similar listings,
	// most similar first, and never the asset itself. It sits alongside the
	// other filters rather than off to one side, so a "similar to X" page is
	// exactly as shareable, cacheable and combinable with a tag or price filter
	// as any other search.
	Like string
	// Kind, when set, is the catalog to search: models.KindAssets or
	// models.KindGames. "" is the unsplit browse, which the search layer reads
	// as both catalogs. Like price, it is an enumerated parameter: an unknown
	// value is dropped at parse time, never carried through a link.
	Kind string
	// Details are the More filters choices (details.go): platform, engine,
	// license, session length, input, language, accessibility.
	Details models.DetailFilter
	// Currency, when set, is the currency prices are converted into for
	// display. It changes nothing about which assets match - only how their
	// prices are written - but it belongs in the URL all the same, so that a
	// converted page is shareable and cacheable like any other.
	Currency string

	// Explicit asks for explicit listings to be shown (?explicit=show). Without
	// it they are hidden, which is the default and so is not in any address. It
	// is not a narrowing filter: it changes which listings count, not which of
	// them a visitor has chosen to look at, so it is left out of Narrowed and Any,
	// and kept by Cleared, LikeOnly, WithLike, and ChipsCleared.
	Explicit bool

	// AllTags asks the full page to list every sidebar tag instead of the head
	// (the no-script "More tags" link). Display only: it changes no result, so it
	// is not part of Values, ShareURL or FragmentURL - only PageURL, the form a
	// full page is requested in, writes it, so that the canonical redirect
	// accepts the address instead of stripping it.
	AllTags bool

	// Typed is the text as the visitor wrote it, set only when a "#" search
	// could not be fully honored (an unknown tag, a limit) and the page is
	// shown in place with a message. The search box keeps it so the visitor can
	// fix the word; the results are for Query, which has the tags taken out.
	// Display only, written to no address.
	Typed string
}

// MaxTags and MaxNotTags bound how many tags one request may require and how
// many it may exclude. Each becomes a conjunct in the search, and past a handful
// the result set is empty anyway. They are also the size of the crawlable
// filter space: every extra tag multiplies the distinct URLs a bot can generate
// by following sidebar links, so the cap is deliberately low. Exclusions are
// capped separately because the WAF already challenges three or more not=
// values; four leaves a person who passes the challenge a little room.
const (
	MaxTags    = 4
	MaxNotTags = 4
)

// ShowLimitNote and HideLimitNote are what a visitor is told when a tag does
// not fit: typed as #tag or -#tag, or chosen in the block. The numbers are
// spelled out, and follow MaxTags and MaxNotTags.
func ShowLimitNote() string { return "You can combine up to " + numberWord(MaxTags) + " tags." }

func HideLimitNote() string { return "You can hide up to " + numberWord(MaxNotTags) + " tags." }

func numberWord(n int) string {
	words := []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine"}
	if n >= 0 && n < len(words) {
		return words[n]
	}
	return strconv.Itoa(n)
}

// AtTagLimit reports whether another required tag would be refused. A control
// that would lead there must not be rendered as a link, because WithTag returns
// the filters unchanged and the link would point at the page it is on.
func (f Filters) AtTagLimit() bool { return len(f.Tags) >= MaxTags }

// AtNotTagLimit is AtTagLimit for exclusions.
func (f Filters) AtNotTagLimit() bool { return len(f.NotTags) >= MaxNotTags }

// Bare reports whether the filters encode to nothing, which is the front page
// as a crawler first sees it. Only then is a sidebar tag link a plain
// "/tag/{slug}": with anything else applied, the destination has to keep it.
func (f Filters) Bare() bool { return len(f.Values()) == 0 }

// TabOnly is Bare with the catalog allowed: nothing but the tab is chosen. The
// three tabs' front pages are the same page over different catalogs, and the
// results line over each is out of sight, so choosing a tab moves nothing.
func (f Filters) TabOnly() bool {
	v := f.Values()
	v.Del("kind")
	return len(v) == 0
}

// Narrowed reports whether anything besides the query is narrowing the
// catalog, which is what separates "remove a filter" advice from "search for
// something broader" advice on an empty page.
func (f Filters) Narrowed() bool {
	return len(f.Tags) > 0 || len(f.NotTags) > 0 ||
		f.Price != "" || f.HasRange() || f.Author != "" || f.Like != "" || f.Kind != "" || f.HasDetails() || f.Sort == models.SortGems
}

// Values encodes the filters as query parameters, omitting anything at its
// default.
//
// Omitting defaults is what keeps the URL space small: /?q=x and
// /?q=x&price=&sort=relevance would otherwise be different cache keys for the
// same page, and a shared cache in front of the site would hold both.
func (f Filters) Values() url.Values {
	v := url.Values{}
	if f.Query != "" {
		v.Set("q", f.Query)
	}
	if len(f.Tags) > 0 {
		v.Set("tags", strings.Join(f.Tags, ","))
	}
	if len(f.NotTags) > 0 {
		v.Set("not", strings.Join(f.NotTags, ","))
	}
	if f.Like != "" {
		v.Set("like", f.Like)
	}
	if f.Author != "" {
		v.Set("author", f.Author)
	}
	if f.Price != "" {
		v.Set("price", f.Price)
	}
	if f.Min != "" {
		v.Set("min", f.Min)
	}
	if f.Max != "" {
		v.Set("max", f.Max)
	}
	if f.Kind != "" {
		v.Set("kind", f.Kind)
	}
	f.addDetailValues(v)
	if f.Currency != "" {
		v.Set("cur", f.Currency)
	}
	// Redundant when a required tag is explicit: that page shows them anyway, and
	// the one address for it has no parameter to say so.
	if f.Explicit && !f.RequiresExplicit() {
		v.Set(ExplicitParam, ExplicitShow)
	}
	// The default ordering depends on whether anything was searched for, so it
	// is only worth encoding when it differs from what the server would pick.
	if f.Sort != "" && f.Sort != f.defaultSort() {
		v.Set("sort", f.Sort)
	}
	return v
}

// ExplicitParam and ExplicitShow are the one query parameter of the explicit
// filter and its one value. Hiding is the default and has no parameter.
const (
	ExplicitParam = "explicit"
	ExplicitShow  = "show"
)

// RequiresExplicit reports whether a required tag is one of the explicit tags,
// which shows explicit listings whatever else was asked.
func (f Filters) RequiresExplicit() bool { return models.HasExplicitTag(f.Tags) }

// WithExplicit returns these filters showing explicit listings, or hiding them.
func (f Filters) WithExplicit(show bool) Filters {
	next := f
	next.Explicit = show
	return next
}

func (f Filters) defaultSort() string {
	if f.Like != "" {
		return models.SortSimilar
	}
	if f.Query == "" {
		return models.SortPopular
	}
	return models.SortRelevance
}

// ResolvedSort is the ordering actually in force, for rendering the control.
func (f Filters) ResolvedSort() string {
	if f.Sort == "" {
		return f.defaultSort()
	}
	return f.Sort
}

// ShareURL is the page address these filters correspond to: what the address
// bar should show, and what a visitor copies to share the result.
func (f Filters) ShareURL() string {
	v := f.Values()
	if len(v) == 0 {
		return "/"
	}
	return "/?" + v.Encode()
}

// PageURL is the shareable address of one page of results.
//
// It backs the href on the load-more control, so that with scripting off the
// control is an ordinary link to the next page rather than a dead element. Page
// 1 is left implicit, keeping the canonical URL of a filter unchanged.
func (f Filters) PageURL(page int64) string {
	v := f.Values()
	if page > 1 {
		v.Set("page", fmt.Sprint(page))
	}
	if f.AllTags {
		v.Set(MoreTagsParam, "1")
	}
	if len(v) == 0 {
		return "/"
	}
	return "/?" + v.Encode()
}

// FragmentURL is the endpoint htmx fetches one page of results from.
func (f Filters) FragmentURL(page int64) string {
	v := f.Values()
	v.Set("page", fmt.Sprint(page))
	return "/results?" + v.Encode()
}

// FeedURL is the /feed address for these filters, in the same canonical
// parameter order ShareURL uses. Sort is never carried onto it even when set:
// the feed's ordering is always newest-arrival-first, so encoding a sort that
// the feed itself ignores would only make two URLs cache-key the same feed.
//
// Like, unlike sort, is kept: "new arrivals similar to X" is exactly as
// coherent a feed as "new arrivals tagged pixel-art" - both are the same
// FirstSeen-stamped ordering, just narrowed differently.
func (f Filters) FeedURL() string {
	v := f.Values()
	v.Del("sort")
	if len(v) == 0 {
		return "/feed"
	}
	return "/feed?" + v.Encode()
}

// Any reports whether anything is filtering the catalog, which is what
// decides whether the "clear all" control is worth rendering.
//
// Currency is excluded on purpose: it changes how prices read, not which assets
// are shown, so offering to "clear filters" because someone chose to see euros
// would be describing a display preference as a constraint.
func (f Filters) Any() bool {
	return f.Query != "" || f.Narrowed()
}

// HasTag reports whether a tag is already applied.
func (f Filters) HasTag(tag string) bool {
	return contains(f.Tags, tag)
}

// HasNotTag reports whether a tag is already excluded.
func (f Filters) HasNotTag(tag string) bool {
	return contains(f.NotTags, tag)
}

func contains(list []string, want string) bool {
	for _, t := range list {
		if t == want {
			return true
		}
	}
	return false
}

// WithTag returns these filters plus one tag, or unchanged if it is already
// applied or the limit is reached. Tags stay sorted so that arriving at the
// same set by different routes produces the same URL, and therefore the same
// cache entry.
//
// Requiring a tag drops any exclusion of it. The two are contradictory, and
// resolving it in favor of the click that just happened is the only reading
// that leaves the control doing what it says.
func (f Filters) WithTag(tag string) Filters {
	if f.HasTag(tag) || f.AtTagLimit() {
		return f
	}
	next := f.WithoutNotTag(tag)
	next.Tags = insertSorted(f.Tags, tag)
	return next
}

// WithoutTag returns these filters minus one required tag.
func (f Filters) WithoutTag(tag string) Filters {
	next := f
	next.Tags = remove(f.Tags, tag)
	return next
}

// WithNotTag returns these filters with one tag excluded, dropping it from the
// required list for the same reason WithTag drops the exclusion.
func (f Filters) WithNotTag(tag string) Filters {
	if f.HasNotTag(tag) || f.AtNotTagLimit() {
		return f
	}
	next := f.WithoutTag(tag)
	next.NotTags = insertSorted(f.NotTags, tag)
	return next
}

// WithoutNotTag returns these filters minus one exclusion.
func (f Filters) WithoutNotTag(tag string) Filters {
	next := f
	next.NotTags = remove(f.NotTags, tag)
	return next
}

// WithAuthor returns these filters restricted to one creator, or unrestricted
// again if that creator was already the one selected.
func (f Filters) WithAuthor(author string) Filters {
	next := f
	if f.Author == author {
		next.Author = ""
	} else {
		next.Author = author
	}
	return next
}

// WithLike returns the filters of a new list of the listings similar to one
// asset, opened on that asset's own catalog: a game's list is of games, with
// the other tab one click away. It drops the search words, tags, hidden tags,
// and creator, which belonged to the list the visitor was reading and not to the
// new one (keeping the words made "similar to AutoPoke" search for listings that
// also say "autopoke"), and keeps the price and the currency. The visitor can
// narrow the new list afterward. The order starts as the likeness.
func (f Filters) WithLike(gameId, kind string) Filters {
	return Filters{Like: gameId, Kind: kind, Price: f.Price, Min: f.Min, Max: f.Max, Currency: f.Currency, Explicit: f.Explicit}
}

// LikeOnly is the similarity list with nothing added to it: the same source and
// catalog, and the currency, without the words, tags, creator, or price a visitor
// narrowed it by. For the way back from a list narrowed to nothing.
func (f Filters) LikeOnly() Filters {
	return Filters{Like: f.Like, Kind: f.Kind, Currency: f.Currency, Explicit: f.Explicit}
}

// LikeNarrowed reports whether anything narrows a similarity list further: a
// word, a tag, a hidden tag, a creator, a price, a detail filter, or the hidden
// gems sort.
func (f Filters) LikeNarrowed() bool {
	return f.Like != "" && (f.Query != "" || len(f.Tags) > 0 || len(f.NotTags) > 0 || f.Author != "" || f.Price != "" || f.HasRange() || f.HasDetails() || f.Sort == models.SortGems)
}

// WithoutLike returns these filters with the similarity filter removed, for
// the chip's remove control. The order a visitor chose stays; the likeness,
// which has nothing to rank by without a source, is the default no longer.
func (f Filters) WithoutLike() Filters {
	next := f
	next.Like = ""
	if next.Sort == models.SortSimilar {
		next.Sort = ""
	}
	return next
}

func remove(list []string, drop string) []string {
	out := make([]string, 0, len(list))
	for _, t := range list {
		if t != drop {
			out = append(out, t)
		}
	}
	return out
}

// WithKindSet returns these filters searching exactly this catalog; "" is both.
// The catalog tabs make All a real choice, so choosing the one already in
// force is a no-op rather than a way back.
func (f Filters) WithKindSet(kind string) Filters {
	next := f
	next.Kind = kind
	return next
}

// ChipCount is how many removable chips the filters produce, which is what the
// Filters button on a phone counts. The query, price, sort, and catalog are
// not among them: each has a control that shows its state.
func (f Filters) ChipCount() int {
	n := len(f.Tags) + len(f.NotTags)
	if f.HasRange() {
		n++
	}
	if f.Like != "" {
		n++
	}
	if f.Author != "" {
		n++
	}
	return n
}

// HasChips reports whether any chip would render. A similarity filter whose
// source asset matched nothing has no title to name and so no chip.
func (f Filters) HasChips(likeTitle string) bool {
	if f.Like != "" && likeTitle == "" {
		return len(f.Tags)+len(f.NotTags) > 0 || f.Author != "" || f.HasRange()
	}
	return f.ChipCount() > 0
}

// ChipsCleared drops what the chips show and nothing else, so "Clear filters"
// next to them leaves the query, price, sort, catalog, and currency alone.
func (f Filters) ChipsCleared() Filters {
	next := f
	next.Tags, next.NotTags, next.Like, next.Author = nil, nil, "", ""
	next.Min, next.Max = "", ""
	if next.Sort == models.SortSimilar {
		next.Sort = ""
	}
	return next
}

// WithSort returns these filters ordered differently.
func (f Filters) WithSort(sort string) Filters {
	next := f
	next.Sort = sort
	return next
}

// Cleared keeps only the search text, dropping every filter. Deliberately not
// "clear everything": a person clicking "clear filters" next to their own query
// means the tags, not the search they just typed.
func (f Filters) Cleared() Filters {
	next := Filters{Query: f.Query, Sort: f.Sort, Currency: f.Currency, Explicit: f.Explicit}
	if next.Sort == models.SortSimilar || next.Sort == models.SortGems {
		next.Sort = ""
	}
	return next
}

func insertSorted(tags []string, tag string) []string {
	out := make([]string, 0, len(tags)+1)
	inserted := false
	for _, t := range tags {
		if !inserted && tag < t {
			out = append(out, tag)
			inserted = true
		}
		out = append(out, t)
	}
	if !inserted {
		out = append(out, tag)
	}
	return out
}

// BoxText is what the search box holds: what was typed when a "#" search was
// shown in place with a message, otherwise the query.
func (f Filters) BoxText() string {
	if f.Typed != "" {
		return f.Typed
	}
	return f.Query
}

// HasRange reports whether a price range is set.
func (f Filters) HasRange() bool { return f.Min != "" || f.Max != "" }

// WithRange returns these filters with a price range, which replaces a preset
// price. The ends are put in canonical form, so equal ranges are one address;
// two empty ends clear it.
func (f Filters) WithRange(min, max string) Filters {
	next := f
	next.Min, next.Max = models.CanonicalRange(min, max)
	if next.HasRange() {
		next.Price = ""
	}
	return next
}

// WithoutRange returns these filters with no price range.
func (f Filters) WithoutRange() Filters {
	next := f
	next.Min, next.Max = "", ""
	return next
}

// RangeLabel is the active range in plain words: "$5 to $20", "$5 and up", "Up
// to $20", in the currency the amounts are typed in.
func (f Filters) RangeLabel() string {
	cur := f.Currency
	if cur == "" {
		cur = "USD"
	}
	amount := func(s string) string {
		v, _ := strconv.ParseFloat(s, 64)
		digits := money.MinorDigits(cur)
		minor := int64(math.Round(v * math.Pow10(digits)))
		return money.Money{Minor: minor, Currency: cur}.Pretty()
	}
	switch {
	case f.Min != "" && f.Max != "":
		return amount(f.Min) + " to " + amount(f.Max)
	case f.Min != "":
		return amount(f.Min) + " and up"
	case f.Max != "":
		return "Up to " + amount(f.Max)
	}
	return ""
}
