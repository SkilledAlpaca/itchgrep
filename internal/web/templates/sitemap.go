package templates

import (
	"encoding/xml"
	"slices"
	"sort"
	"time"

	"itchgrep/pkg/models"
)

// urlset is the document encoding/xml renders for /sitemap.xml. Typed
// structs rather than a hand-built string, for the same reason atomFeed is
// (see feed.go): the reader is somebody else's XML parser.
type urlset struct {
	XMLName xml.Name     `xml:"http://www.sitemaps.org/schemas/sitemap/0.9 urlset"`
	URLs    []sitemapURL `xml:"url"`
}

type sitemapURL struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod,omitempty"`
}

// MaxSitemapURLs is the most addresses the sitemap protocol allows in one file.
const MaxSitemapURLs = 50000

// sitemapPage is a fixed destination. FromData marks the pages whose content
// is the loaded data, which are the ones that can say when it last changed; the
// text pages carry no date, because a date that moves with every deploy tells a
// crawler nothing.
type sitemapPage struct {
	Path     string
	FromData bool
}

// sitemapPages are the site's fixed, non-tag destinations. /new is here
// because it is a genuine page; /results, /feed, /saved and every filtered /?...
// URL are not, because robots.txt disallows query strings and this must not
// advertise paths it tells crawlers to skip, and /saved says noindex. /stats
// changes with traffic as well as with the data, so it names no date.
var sitemapPages = []sitemapPage{
	{"/", true},
	{"/tags", true},
	{"/new", true},
	{"/trends", true},
	{"/help", false},
	{"/about", false},
	{"/privacy", false},
	{"/stats", false},
}

// NewSitemap builds the sitemap document: the fixed pages above, plus one
// /tag/{slug} entry per tag in tags. tags is the listing counts already cut to
// those at or above MinIndexedListings (cache.TagListings); this shapes them
// into XML. updated is when the loaded data was published, and dates the pages
// that come from it; a zero time leaves them undated. Past MaxSitemapURLs the
// tags with the fewest listings are the ones left out.
func NewSitemap(tags []models.TagListing, updated time.Time) urlset {
	var lastmod string
	if !updated.IsZero() {
		lastmod = updated.UTC().Format(time.RFC3339)
	}
	if room := MaxSitemapURLs - len(sitemapPages); len(tags) > room {
		tags = slices.Clone(tags)
		sort.SliceStable(tags, func(i, j int) bool { return tags[i].Total > tags[j].Total })
		tags = tags[:room]
		sort.Slice(tags, func(i, j int) bool { return tags[i].Slug < tags[j].Slug })
	}
	doc := urlset{URLs: make([]sitemapURL, 0, len(sitemapPages)+len(tags))}
	for _, p := range sitemapPages {
		u := sitemapURL{Loc: BaseURL + p.Path}
		if p.FromData {
			u.LastMod = lastmod
		}
		doc.URLs = append(doc.URLs, u)
	}
	for _, t := range tags {
		doc.URLs = append(doc.URLs, sitemapURL{Loc: BaseURL + "/tag/" + t.Slug, LastMod: lastmod})
	}
	return doc
}

// Render serializes the sitemap as a complete XML document, including the
// declaration a consumer expects at the top of the response body.
func (doc urlset) Render() ([]byte, error) {
	body, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), body...), nil
}
