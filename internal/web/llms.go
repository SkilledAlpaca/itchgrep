package web

import (
	"net/http"
	"strconv"

	"itchgrep/internal/web/templates"
)

// llmsTxt is the plain-Markdown guide for language models and the people
// building on them, in the llmstxt.org shape: a title, a one-paragraph summary
// in a quote, then sections of links. It says what the site is and whose the
// listings are, which pages to read, how addresses work, how fresh the data is,
// and which paths a script can read freely and which are checked for bots.
//
// It holds no figures that change with the data (no counts of listings or
// tags, no dates), so it never goes stale and one copy serves every request.
// The tag limit is the one constant the sitemap and the All Tags page use.
// templates.BaseURL, not a literal, so the addresses cannot drift from the
// canonical ones.
var llmsTxt = `# itchgrep

> itchgrep is an independent search index of the games and game assets listed on itch.io. It is free, has no accounts or ads, and is not affiliated with itch.io. Every listing belongs to itch.io and to the creator who published it. itchgrep holds only a title, an author, a short description, tags, and a cover link for each one, and every result links to its page on itch.io, where the listing is downloaded or bought.

Search matches titles, authors, descriptions, and tags at the same time and forgives small typos. The index holds a large share of itch.io game assets and a growing share of its games, so a listing missing here may still be on itch.io. It is updated from itch.io about once a week, so a listing removed from itch.io can still appear here until the next update, and a new or changed one can take up to a week to show.

## Main pages

- [Search](` + templates.BaseURL + `/): the front page, with the search box and the most used tags.
- [All Tags](` + templates.BaseURL + `/tags): every tag with at least ` + minListings + ` listings, from A to Z, each linking to its page.
- [New](` + templates.BaseURL + `/new): the newest game assets itchgrep has found.
- [Trends](` + templates.BaseURL + `/trends): the tags that grew the most, the tags on the most listings, and the new tags, compared week to week.
- [How to Search](` + templates.BaseURL + `/help): examples and notes on words, phrases, tags, and filters.
- [About](` + templates.BaseURL + `/about): what is indexed, how search works, and credits.
- [Privacy](` + templates.BaseURL + `/privacy): what the server logs and what stays in the browser.
- [Stats](` + templates.BaseURL + `/stats): how much of itch.io is indexed and how often the site is used.
- [Sitemap](` + templates.BaseURL + `/sitemap.xml): every page meant to be indexed, with the date of the last data update.

## Addresses

- A tag page is ` + templates.BaseURL + `/tag/{slug}, where the slug is the tag in lowercase with hyphens, such as ` + templates.BaseURL + `/tag/pixel-art. It lists the games and game assets with that tag, most popular first, and states how many there are. A tag with fewer than ` + minListings + ` listings has a page that says noindex and is left out of the sitemap and the All Tags page.
- A search is ` + templates.BaseURL + `/?q={words}. Filters go in the same query string: tags=a,b to require tags, not=a to hide one, kind=games or kind=assets, price=free, and sort=popular. Search pages are not meant to be indexed.
- Listings with an explicit tag (adult, nsfw, porn, hentai, sex, erotic, futa, or futanari) are hidden by default, in search, tag pages, /new, /feed, and the counts. Add explicit=show to an address to include them, as in ` + templates.BaseURL + `/?q={words}&explicit=show. A page for one of those tags shows its listings without the parameter. Pages that show them because of explicit=show are not meant to be indexed. Those pages and the pages of the explicit tags carry an adult content rating, and an explicit tag page with at least ` + minListings + ` listings is in the sitemap like any other.
- ` + templates.BaseURL + `/feed is an Atom feed of the newest game assets. It takes the same tags, not, q, and price parameters.
- Pages and links are the same for everyone. Nothing here depends on a login, and saved listings stay in the visitor’s browser and never reach the server.

## Access

- Open to automated readers: /tag/ pages, /tags, /trends, /help, /new, /about, /privacy, /stats, /feed, /sitemap.xml, and /robots.txt.
- Searches at /?q= and the other query-string pages are checked for bots, and an automated client may get a challenge instead of results. Use a tag page or the feed to read listings, and link people to the search for anything else.
- The site rate limits every client, so please keep to no more than a few requests a second.
- The listing data is itch.io content. Link to the itch.io page for any listing you cite, and credit its creator.
`

var minListings = strconv.Itoa(templates.MinIndexedListings)

// HandleLLMs serves /llms.txt. Registered for both GET and HEAD in
// cmd/webserver/main.go; net/http strips the body of a HEAD response itself.
// Plain text, which every browser shows instead of offering a download, and
// which a language model reads as the Markdown it is.
func HandleLLMs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write([]byte(llmsTxt))
}
