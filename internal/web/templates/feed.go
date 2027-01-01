package templates

import (
	"encoding/xml"
	"strings"
	"time"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
)

// BaseURL is the site's public origin. Atom ids/self links, sitemap
// locations and the OpenSearch descriptor's URLs must all be absolute - none
// of them are read by something that has "relative to wherever this was
// fetched from" the way a browser does - so none of them can be derived from
// the incoming request the way every other link in the templates package is.
//
// A plain const rather than something read from the environment: nothing else
// in this codebase parameterizes the public origin (see internal/config,
// which only holds settings the two binaries must agree on), and a
// self-referential feed id, sitemap entry or search descriptor is wrong
// precisely when this drifts from where the site is actually reachable,
// which argues for it being visible in source rather than configurable per
// deployment.
const BaseURL = "https://itchgrep.com"

// atomFeed is the document encoding/xml renders. Typed structs rather than a
// hand-built string: a feed reader is somebody else's XML parser, and the
// surest way to keep it parseable is to never hand-assemble angle brackets.
type atomFeed struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Updated string      `xml:"updated"`
	Links   []atomLink  `xml:"link"`
	Entries []atomEntry `xml:"entry"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
	Href string `xml:"href,attr"`
}

type atomAuthor struct {
	Name string `xml:"name"`
}

type atomEntry struct {
	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Author  atomAuthor  `xml:"author"`
	Updated string      `xml:"updated"`
	Link    atomLink    `xml:"link"`
	Summary atomSummary `xml:"summary"`
}

type atomSummary struct {
	Type string `xml:"type,attr"`
	Text string `xml:",chardata"`
}

// NewFeed builds the Atom document for one filtered search. assets is
// expected to already be the bounded, newest-first, FirstSeen-stamped set
// HandleFeed asked the cache for - this only shapes it into XML, it does not
// re-filter or re-sort. likeTitle is the ?like= source asset's title, the
// same way cache.Results.LikeTitle threads it to the results page - empty
// when f.Like is unset or matched nothing.
func NewFeed(f Filters, assets []models.Asset, rates money.Rates, newestCrawl time.Time, likeTitle string, choices *DetailChoices) atomFeed {
	return newFeed(f.FeedURL(), f.ShareURL(), feedTitle(f, likeTitle, choices), f, assets, rates, newestCrawl, false)
}

// newFeed is NewFeed with the feed's address, the page address it describes and
// its title already decided, so the scoped feeds (see NewScopedFeed) share the
// whole of the document code. With dated set each entry's date is the listing's
// own Dated, else the first-seen date for a game asset, and any other listing
// without a Dated is not an entry; otherwise it is the first-seen date, and a
// listing without one is not an entry either, because no date is made up.
func newFeed(selfURL, pageURL, title string, f Filters, assets []models.Asset, rates money.Rates, newestCrawl time.Time, dated bool) atomFeed {
	feed := atomFeed{
		ID:    BaseURL + selfURL,
		Title: title,
		Links: []atomLink{
			// self: what a reader re-fetches on its own schedule. alternate:
			// the human-readable page the same filters describe, so a client
			// that shows "view on site" has somewhere to send a click.
			{Rel: "self", Type: "application/atom+xml", Href: BaseURL + selfURL},
			{Rel: "alternate", Type: "text/html", Href: BaseURL + pageURL},
		},
	}

	// updated is the newest entry's FirstSeen, since that is the most recent
	// thing this document is claiming happened. An empty result set has no
	// entry to take it from, but is still a valid feed - it falls back to
	// when the underlying data was last published, which is the newest true
	// statement available.
	updated := newestCrawl

	for _, a := range assets {
		seen := a.FirstSeen
		if dated {
			// A game asset is always dated by when it was first seen, as the
			// original feed does, so its date never jumps later. Any other
			// listing is dated by the end of its Dated day, the key the cache
			// orders the feed by; with no Dated it has no date.
			seen = time.Time{}
			if a.IsAsset() {
				seen = a.FirstSeen
			} else if a.Dated > 0 {
				seen = datedTime(a.Dated).Add(24*time.Hour - time.Minute)
				// Not later than the data the feed describes: the end of today is
				// in the future. Capping keeps the order the cache sorted by, since
				// a cap never puts an earlier entry after a later one.
				if !newestCrawl.IsZero() && seen.After(newestCrawl) {
					seen = newestCrawl
				}
			}
		}
		if seen.IsZero() {
			continue
		}
		if len(feed.Entries) == 0 {
			updated = seen
		}
		feed.Entries = append(feed.Entries, atomEntry{
			// The itch.io page, not a synthetic itchgrep URL: it is the one
			// stable, dereferenceable identifier this site already has for
			// the asset, and it is also where "read more" should send you.
			ID:      a.Link,
			Title:   displayTitle(a.Title),
			Author:  atomAuthor{Name: a.Author},
			Updated: formatAtomTime(seen),
			Link:    atomLink{Rel: "alternate", Href: a.Link},
			Summary: atomSummary{Type: "text", Text: feedSummary(f, a, rates)},
		})
	}
	feed.Updated = formatAtomTime(updated)
	return feed
}

// Render serializes the feed as a complete Atom document, including the XML
// declaration a feed reader expects at the top of the response body.
func (feed atomFeed) Render() ([]byte, error) {
	body, err := xml.MarshalIndent(feed, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), body...), nil
}

// formatAtomTime renders a timestamp as RFC 3339, the profile Atom's
// xsd:dateTime requires. UTC rather than local time, so the document does not
// depend on the server's timezone to be read correctly.
func formatAtomTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// feedTitle describes the filters a feed was built from, so a subscriber with
// several itchgrep feeds in a reader can tell them apart without opening one.
func feedTitle(f Filters, likeTitle string, choices *DetailChoices) string {
	parts := f.feedParts(likeTitle, choices)
	if len(parts) == 0 {
		return "itchgrep — New Assets"
	}
	return "itchgrep — " + strings.Join(parts, ", ")
}

// feedParts is the words of a feed's title that come from the filters. choices
// are the names of the More filters options the data offers, so a choice is
// written as its name ("Godot") and not its address word.
func (f Filters) feedParts(likeTitle string, choices *DetailChoices) []string {
	var parts []string
	if f.Query != "" {
		parts = append(parts, "“"+f.Query+"”")
	}
	if len(f.Tags) > 0 {
		parts = append(parts, strings.Join(f.Tags, " + "))
	}
	if f.Like != "" {
		if likeTitle != "" {
			parts = append(parts, "similar to "+displayTitle(likeTitle))
		} else {
			// An id that matched nothing - a stale or hand-edited link -
			// still needs a title; naming the id keeps it distinguishable
			// without claiming a source asset this feed could not find.
			parts = append(parts, "similar to game "+f.Like)
		}
	}
	if f.Author != "" {
		parts = append(parts, "by "+f.Author)
	}
	if f.HasRange() {
		parts = append(parts, f.RangeLabel())
	}
	if f.Price != "" {
		parts = append(parts, priceFilterLabel(f.Price))
	}
	if label := f.DetailFilterLabel(choices); label != "" {
		parts = append(parts, label)
	}
	if len(f.NotTags) > 0 {
		parts = append(parts, "without "+strings.Join(f.NotTags, " + "))
	}
	return parts
}

// feedSummary is an entry's body: the description, with the price appended so
// a reader shows it without a click through to itch.io. Description first,
// since it is the more interesting sentence and readers tend to truncate long
// summaries from the end.
func feedSummary(f Filters, a models.Asset, rates money.Rates) string {
	price := feedPriceLabel(f, a, rates)
	if a.Description == "" {
		return price
	}
	return a.Description + " — " + price
}

// feedPriceLabel is the price as a feed entry quotes it: itch.io's own string,
// unchanged, because a feed reader is an echo of the listing and not a page
// with a layout to keep consistent. Free and pay-what-you-want read as they do
// on a card, and a converted figure carries the approximation sign.
func feedPriceLabel(f Filters, asset models.Asset, rates money.Rates) string {
	if asset.Free() {
		if asset.PayWhatYouWant {
			return "Name your price"
		}
		return "Free"
	}
	shown := asset.Price
	if f.Currency != "" {
		if parsed, ok := money.Parse(asset.Price); ok {
			if converted, ok := rates.Convert(parsed, f.Currency); ok {
				shown = "≈ " + converted.Display
			}
		}
	}
	if asset.PayWhatYouWant {
		return shown + "+"
	}
	return shown
}
