# 0011: Genres are tags, and the Games tab ranks its tags by our count

Status: Accepted (implemented)

## Context

The Games tab showed no tags at all, only "Prices in", so choosing a tab moved the page. Measured on the real data (175,834 assets and 92,387 games) the cause was the ranking of the sidebar, not the markup.

A narrowed or catalog-filtered request ranks its tags by lift and drops any tag under a floor of one percent of the matches (`minFacetCount`, `internal/cache/search.go`). That suits assets, where the biggest tags cover tens of thousands of entries. The crawler learns a game's tags only from the tag pages it reads, about 216 games per tag, so every game tag holds about the same few hundred games. Against 92,387 games the floor is 924, and not one tag reached it. Of the 715 game tags, 65,727 games carried exactly one, and the count of a game tag said how much the crawler read, not how big the tag is.

Separately, 81,699 games carry itch.io's own genre label (17 values), which `Asset.Genre` stored and the index kept as text, but which was not a tag, so it could not be filtered by, counted, or listed.

## Decision

**A game's genre is one of its tags.** `models.Asset.WithGenreTag` adds the genre's slug to `Tags` (kept sorted, never duplicated), mapping each label to the slug itch.io files it under: the label lowercased with hyphens, except Role Playing, which is `rpg`. All 17 slugs are in itch.io's games vocabulary in `tags.json`. A label outside the table, including Other and anything itch.io adds later, gets no tag, because a tag nobody can find on itch.io would be a `/tag` page that 404s; the game still carries its label. Assets have no genre and are unchanged.

The step is idempotent and runs at the three places the asset list crosses a boundary: `storage.PutAssets` (publish), `storage.GetAssets` (read, which both the cache and the offline rebuild use), and `models.NewIndexedAsset` (index build). Data crawled before this change therefore gets the tags on the next rebuild, with no new crawl. `dataservice rebuild-index` is that rebuild as one offline step: it rebuilds the index from `assets.json` and `rates.json`, then rewrites `assets.json` last (the order of [ADR 0005](0005-index-before-assets-publish-order.md)), which is what tells a running webserver to reload.

**Each tab is ranked against its own catalog.** `Cache.kindCatalog` holds the tag histogram per catalog. With genres counted as tags, ranking the assets tab against the mixed histogram would have made "action" and "puzzle" look under-represented among assets.

**The Games tab's own front page is ordered by our count, with itch.io's total as the tie-break.** Its matches are the whole catalog, so every tag's lift is the same. It is ordered by our own count for the tag, highest first, then by itch.io's own total for the tag in the games catalog (`Cache.gameTotals`, from `tags.json`), then by slug, with a floor of three results so the block is never empty. The same order applies to the block, the pool of 100 the front page draws its ten from, and the "Show all tags" list over the Games tab; `app.js` keeps the server's order when it draws the ten from the pool. An earlier version ranked by itch.io's total first, while showing no counts.

**Counts are ours, on every tab.** The number beside a tag is our count of indexed games with that tag, which is what a click returns. `TestEveryGamesTagCountIsWhatAClickReturns` checks it on the Games tab and on narrowed searches there. itch.io's totals only break ties and are never shown. A game's tags are known only from the tag pages the crawler read, so a count is exact for what is indexed, not for itch.io as a whole, and the tab says nothing more than the number of listings.

**A result set whose tags are all small lowers its floor** (`tagFloor`). When fewer than 40 tags reach the one-percent floor and at least 40 have three results or more, the floor falls to the count of the fortieth. A narrowed games search (free games, a query) otherwise ends up with only the genres. Result sets with ordinary tags reach the floor with room to spare and are unchanged.

## Consequences

- Text search finds a game by its genre word ("puzzle", "visual novel", and "rpg" for Role Playing), because `Tags` is searched with a boost. It did not before, since the `Genre` field is indexed but not part of the text query.
- "Similar" (then called "More like this") over a game now includes its genre among the tags it matches, so a game with no other tag has similar games for the first time. The genre is one tag among several and common, so it carries little weight against rarer shared tags.
- Counts for the genre slugs rise in `tagCatalog` (and so on the All tab) by the number of games with that genre. The sitemap and `/tag/{slug}` vocabulary do not change: the 17 slugs are already in the discovered games vocabulary.
- A new genre itch.io adds shows as a label but not as a tag until it is added to `genreSlugs` in `pkg/models/genre.go`.
- The fixture (`cmd/fixture`) writes games in the shape of the real dataset (one tag for most, a flat cap per tag, itch.io's totals in `tags.json`, genres), because a flat fixture is what hid this fault.
