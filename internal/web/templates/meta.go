package templates

import (
	"context"
	"encoding/json"
	"io"
	"strconv"

	"github.com/a-h/templ"
)

// MinIndexedListings is how many listings a tag needs before its page is
// offered to search engines: it is in the sitemap and on the All Tags page, and
// carries no noindex. A tag with fewer still has a page and still works; it is
// a thin one, and a few thousand of them would dilute the rest.
const MinIndexedListings = 20

// Robots values for the pages that stay out of search results. A tag page below
// the limit keeps follow, so the crawler still reaches the listings and the
// related tags; the others have nothing worth following.
const (
	RobotsNoIndex       = "noindex"
	RobotsNoIndexFollow = "noindex, follow"
)

// defaultDescription is what a page that names none says about the site.
const defaultDescription = "Full-text search over itch.io games and game assets, by title, author, description, and tag."

// The link-preview image: one fingerprinted static file, drawn from
// static/og-image.src.html. Its size and text go out with it, so a crawler can
// lay out the card before it has fetched the picture.
const (
	imageFile   = "og-image.png"
	imageWidth  = 1200
	imageHeight = 630
	imageAlt    = "itchgrep: search itch.io games and game assets, with the itchgrep wordmark on a dark brown background."
)

// siteName is the name the preview cards and the structured data give the site.
const siteName = "itchgrep"

// Meta is what a page says about itself to search engines and link previews:
// its description, whether it may be indexed, the one address it is indexed
// under, and its structured data. The zero value is a page with the site-wide
// description and nothing else. A canonical address makes a page indexable, so
// only an indexable page gets a card and structured data.
type Meta struct {
	// Description is the page's own summary. Empty falls back to the site's.
	Description string

	// Canonical is the page's absolute address. Empty on a page that is not to
	// be indexed, which must not name an address it asks to be left out of.
	Canonical string

	// Robots is the content of the robots meta tag. Empty adds none.
	Robots string

	// JSONLD is the page's structured data, already encoded (see JSONLD).
	JSONLD string

	// Adult adds the adult content rating (<meta name="rating" content="adult">),
	// which safe-search filters read. It is set on the explicit tag pages, on any
	// page that requires an explicit tag, and on any page showing explicit
	// listings by choice, and nowhere else.
	Adult bool
}

func (m Meta) text() string {
	if m.Description == "" {
		return defaultDescription
	}
	return m.Description
}

// Card reports whether the page gets link-preview tags.
func (m Meta) Card() bool { return m.Canonical != "" }

// PageMeta is the Meta of an indexable page at path.
func PageMeta(path, description string) Meta {
	return Meta{Description: description, Canonical: BaseURL + path}
}

// NoIndexMeta is the Meta of a page that stays out of search results.
func NoIndexMeta() Meta { return Meta{Robots: RobotsNoIndex} }

// ImageURL is the absolute address of the preview image. Absolute because
// whoever reads the tag is not the browser that loaded the page.
func ImageURL() string { return BaseURL + Asset(imageFile) }

// JSONLD encodes a structured-data document for a <script> element. It goes
// through encoding/json, which writes <, >, & and U+2028 and U+2029 as \u
// escapes, so nothing in a value can close the element, open a comment, or
// break a line: the result has no "</", no "<!--" and no raw separators. An
// error is returned rather than a half document.
func JSONLD(doc any) (string, error) {
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// jsonLDScript is the structured-data block. A script of a type the browser
// does not run is data, and the Content Security Policy governs scripts that
// run, so the block needs no allowance there (script-src stays as it is).
func jsonLDScript(doc string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, `<script type="application/ld+json">`+doc+`</script>`)
		return err
	})
}

func imageSize(n int) string { return strconv.Itoa(n) }

// siteNode is the WebSite every page's structured data points back to.
func siteNode() map[string]any {
	return map[string]any{"@type": "WebSite", "name": siteName, "url": BaseURL + "/"}
}

// HomeJSONLD is the structured data of the front page: the site itself, by its
// name and address. No SearchAction: Google retired the sitelinks search box
// that used it, and a search here is checked for bots.
func HomeJSONLD() string {
	node := siteNode()
	node["@context"] = "https://schema.org"
	node["description"] = HomeDescription
	node["inLanguage"] = "en"
	// The other names the site goes by, and who runs it, which the footer says.
	node["alternateName"] = "itchgrep.com"
	node["publisher"] = map[string]any{"@type": "Organization", "name": "FleeceForge", "url": "https://fleeceforge.com"}
	doc, err := JSONLD(node)
	if err != nil {
		return ""
	}
	return doc
}

// TagJSONLD is the structured data of an indexable tag page: a collection with
// the trail from the front page through All Tags to the tag, which is the trail
// the page shows (the header's wordmark, the All Tags link above the heading,
// the heading). It states only the names, the address, and the description the
// page itself carries. name is the tag's, pageName is the page's.
func TagJSONLD(slug, name, pageName, description string) string {
	crumb := func(pos int, label, url string) map[string]any {
		return map[string]any{"@type": "ListItem", "position": pos, "name": label, "item": url}
	}
	doc, err := JSONLD(map[string]any{
		"@context":    "https://schema.org",
		"@type":       "CollectionPage",
		"name":        pageName,
		"url":         BaseURL + "/tag/" + slug,
		"description": description,
		"inLanguage":  "en",
		"isPartOf":    siteNode(),
		"breadcrumb": map[string]any{
			"@type": "BreadcrumbList",
			"itemListElement": []any{
				crumb(1, siteName, BaseURL+"/"),
				crumb(2, "All Tags", BaseURL+"/tags"),
				crumb(3, name, BaseURL+"/tag/"+slug),
			},
		},
	})
	if err != nil {
		return ""
	}
	return doc
}

// breadcrumb is the trail of a page one step below the front page: the site's
// name, which is the wordmark in the header, then the page's own, which is its
// visible heading. Only names the page shows.
func breadcrumb(path, name string) map[string]any {
	crumb := func(pos int, label, url string) map[string]any {
		return map[string]any{"@type": "ListItem", "position": pos, "name": label, "item": url}
	}
	return map[string]any{
		"@type": "BreadcrumbList",
		"itemListElement": []any{
			crumb(1, siteName, BaseURL+"/"),
			crumb(2, name, BaseURL+path),
		},
	}
}

// BreadcrumbJSONLD is the structured data of a text page: its trail from the
// front page. name is the page's visible heading.
func BreadcrumbJSONLD(path, name string) string {
	doc := breadcrumb(path, name)
	doc["@context"] = "https://schema.org"
	out, err := JSONLD(doc)
	if err != nil {
		return ""
	}
	return out
}

// TagsJSONLD is the structured data of the All Tags page: a collection, with
// its trail. The title is the page's own and the description the one in its
// meta tag.
func TagsJSONLD(title, description string) string {
	out, err := JSONLD(map[string]any{
		"@context":    "https://schema.org",
		"@type":       "CollectionPage",
		"name":        title,
		"url":         BaseURL + "/tags",
		"description": description,
		"inLanguage":  "en",
		"isPartOf":    siteNode(),
		"breadcrumb":  breadcrumb("/tags", "All Tags"),
	})
	if err != nil {
		return ""
	}
	return out
}

// PageMetaWithTrail is PageMeta with the page's breadcrumb data.
func PageMetaWithTrail(path, description, name string) Meta {
	m := PageMeta(path, description)
	m.JSONLD = BreadcrumbJSONLD(path, name)
	return m
}
