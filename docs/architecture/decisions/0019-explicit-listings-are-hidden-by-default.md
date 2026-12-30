# 0019: Explicit listings are hidden by default

Status: Accepted (implemented)

## Context

The index holds explicit listings beside everything else, and the front page, search, and tag pages showed their covers to every visitor. Search engines had nothing that told an adult page from an ordinary one, so the site has to say which is which. The owner wanted only listings that are explicitly tagged to be treated as adult, not whole genres (a visual novel or a dating sim is not explicit for being one), and wanted a plain way to turn them on, with a notice.

Tag counts had a second problem. The sitemap, the All Tags page, and the tag page each decided whether a tag had at least 20 listings from the same data, and any change to what a tag page lists would have made the three disagree.

## Decision

**What is explicit.** A listing is explicit when it carries one of the tags in `models.ExplicitTags`: `adult`, `nsfw`, `porn`, `hentai`, `sex`, `erotic`, `futa`, and `futanari`. The list is in one place and nothing else is inferred. Identity and genre tags, descriptions, and prices never make a listing explicit.

**What the choice changes.** Explicit listings are left out of search, the front page, tag pages, `/new`, `/feed`, and the Similar lists, and out of every number that describes those lists: totals, the All, Assets, and Games counts, the related tags and their counts, "Show all tags", titles, and descriptions. `explicit=show` in the address includes them. Without the parameter (and with any other value, which is dropped) they are hidden. The choice is not a narrowing filter, so it never makes "Clear filters" appear, and "Clear filters", "Similar", every filter link, every form, every htmx request and every load-more link keep it. Saved, Stats, and the coverage figures do not change.

**When nothing is hidden.** A request that requires an explicit tag (`/tag/nsfw`, or `#nsfw` typed in the box, or `tags=nsfw,pixel-art`) shows everything and says "Explicit tag, so nothing is hidden". The Similar list of an explicit listing does the same. With a required explicit tag, `explicit=show` is dropped from the address. With an explicit Similar source it stays, because the web layer cannot know that the source is explicit; the page still says nothing is hidden and offers no link. This holds whichever way the request asked, including `explicit=show` with `#nsfw` typed in the box. A dataset with no tags (nothing to tell explicit from ordinary) answers as it always did.

**What the page says.** The results line gets a second sentence: "N explicit listings hidden" with a Show link, "Including N explicit listings" with a Hide link, or "Explicit tag, so nothing is hidden". When every match is explicit, the page says "N explicit listings match and are hidden." with a "Show explicit listings" button in place of the usual spelling advice, because the advice would be wrong: the matches exist. `/new` says the same in the same place. The link is a plain `rel="nofollow"` link with a 44-pixel target, so it works without JavaScript. On the front page the results line is out of sight and the sentence stays visible.

**How it is computed.** The engine decides which listings are explicit once, when the data loads, from the tags already in memory (`engine.explicit`). There is no index field, so no index rebuild and no change to the index format. The default view (the front page, the unfiltered popularity order, its tag counts and catalog counts) is worked out once per load as `cache.visible`, so the front page is still a slice and a lookup. Any other request passes over the data once, as before, and counts the explicit matches it skips in the same pass. For a text search the same holds: the collector that already visits every match counts the hidden ones. The choice is part of the hit cache key, the engine key, the body cache key, and the singleflight key, so the two modes never share an answer. The cache's zero value hides nothing, and the web layer asks to hide by default; `degraded` settles each request (a required explicit tag or an explicit Similar source turns hiding off and sets `Results.ExplicitForced`).

**Search engine details.**

- `<meta name="rating" content="adult">` is on the eight explicit tag pages, on any page with a required explicit tag, and on any page shown with `explicit=show`, and nowhere else.
- An explicit tag page keeps the site's own preview image. A listing's cover is never in the head of a page.
- A page shown with `explicit=show` is `noindex` and has no canonical link.
- Ordinary tags count their visible listings everywhere: the tag page, its description, `/tags`, the sitemap, and the limit of 20. An explicit tag counts all of its listings, because its page shows all of them. The sitemap, `/tags`, and each tag page's robots value are decided from the same counts (`cache.TagListings`), and a test walks every tag to check they agree. A tag that the hidden listings used to carry over the limit becomes `noindex, follow` and leaves the sitemap.
- Pages link `/favicon.svg` and `/apple-touch-icon.png` instead of a `data:` icon, with a month of cache and an `ETag`. `/favicon.ico` serves the same drawing as before.
- `/tags`, `/new`, `/about`, `/stats`, and `/privacy` carry `BreadcrumbList` data with only names the page shows, and `/tags` is a `CollectionPage`. The home `WebSite` data names `itchgrep.com` as an alternate name and FleeceForge as the publisher.
- The titles of `/tags`, `/new`, and `/stats` name what the page holds. Visible headings are unchanged.
- `/llms.txt` says explicit listings are hidden and how `explicit=show` works.

## Measured

On the full data of 2026-12-29 (268,221 listings, 761 of them explicit, 0.28 percent), the median of five fresh starts of the web server, requests made to itself with curl in a container limited to 6 GB and 3 CPUs:

| Request | main | this change (hidden) | this change (shown) |
| --- | --- | --- | --- |
| Front page | 1.66 ms | 1.65 ms | 1.79 ms |
| `/tag/visual-novel`, first ask | 6.85 ms | 8.11 ms | 7.45 ms |
| `/tag/pixel-art`, first ask | 7.80 ms | 8.13 ms | 8.58 ms |
| `/?q=knight`, first ask | 5.12 ms | 5.30 ms | 4.92 ms |
| `/?q=horror`, first ask | 19.86 ms | 21.32 ms | 20.44 ms |
| `/?q=pixel+art+tileset`, first ask | 71.69 ms | 81.02 ms | 73.21 ms |
| Memory after load | 589 MB | 591 MB | 590 MB |
| Memory after the series | 647 MB | 650 MB | 651 MB |

Loading took about 3.4 seconds in each. The text searches with many matches cost the most when hiding (about 13 percent on the widest query), because the tab counts walk every match to tell how many are hidden.

## Alternatives considered

- **Blur the covers and keep the listings.** A blurred cover still leaves the title, and it does nothing for the counts or for search engines.
- **An index field.** It would have made every query cheaper to filter but needs a rebuild and a format change for a list of eight tags the engine already holds in memory.
- **Hide by genre or identity tags.** The owner asked for explicit tags only.
- **`noindex` for the explicit tag pages.** They are ordinary tag pages with real listings. The rating label tells crawlers what they are, and the 20-listing limit still decides whether to index one.

## Consequences

- A tag page for an ordinary tag can show a smaller number than itch.io does, and a tag that was just over the limit can drop out of the sitemap. On the full data, nine tags did: bdsm, eroge, feet, femdom, harem, insect, milf, netorare, and ntr (1,565 tag pages in the sitemap before, 1,556 after). The eight explicit tags stay in it, with 27 to 723 listings.
- Adding a tag to `models.ExplicitTags` takes effect at the next data load, with no rebuild.
- Every filter link and form has one more parameter to carry, and a new control has to carry it too (see [patterns.md](../../patterns.md#add-a-search-filter)).
