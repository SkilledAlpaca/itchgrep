# 0018: A daily read of the newest views finds new listings, and the weekly update publishes and checks them

Status: Accepted (implemented; it runs only with `LIGHT_CRAWL=true`, which is off by default)

## Context

itch.io's newest list stops at 200 pages, which is 7,200 listings. At about 4,800 new games a day that is about 1.5 days of new games, and at about 1,500 new assets a day it is 4.9 days of new assets. The weekly light update ([ADR 0016](0016-light-weekly-crawl.md)) reads the newest view of the assets and of every asset tag, so it sees most new assets, but it can't see most new games: the games it reached came only through the popular sample (`GAMES_MAX_PAGES`), which is aimed at the popular end. The full catalog scan ([ADR 0017](0017-full-catalog-scan.md)) finds a game when the sitemap lists it, which lags the site by days to weeks. All rates here are estimates from one probe on 2026-12-28.

## Decision

`DAILY_NEW` (default `true`) adds three things to the light crawl. Everything is off while `LIGHT_CRAWL=false`, whatever `DAILY_NEW` says. With `DAILY_NEW=false` a light run reads and publishes as ADR 0016 describes it, except that the listings earlier daily reads stored are still published (see "How the stored listings are told apart").

- **A daily read.** About every 24 hours the scheduler reads `/games/newest` and `/game-assets/newest` from page 1, two pages at a time (`runNewestSliceStop`, the walk the light run uses for tag views), and stops when two batches in a row have a median listing id under that view's mark, or at page 200. The mark is the median id of page 1 at the last complete read of the view. Late drafts, which carry old ids, can fill a whole batch, so one batch under the mark is not enough; the walk never stops on "known listings", which late drafts and gaps make unreliable. With no mark it reads all 200 pages. Each listing goes into `catalog.db` through `PutSighted`, and the read publishes nothing and builds no index. It holds one view, at most 7,200 listings, in memory at a time. The log line of a read says the pages read, the listings, and how many of them (and what share) were new to the catalog, so the delay between a listing appearing on the site and the next weekly publish can be measured from the log.
- **A weekly update that publishes what the daily reads stored.** The weekly light run does the daily read as its first step. After the assets phase it reads the newest view of every known game tag, back to that tag's own mark, and stores the listings with the tag of each view; the catalog unites the tags of a listing across views. Then it adds the stored assets that the published list does not hold, that it does not hold as games, and that this run did not see to the sighted assets, so they go through the same merge as any sighted asset (`mergeLight`), ranked behind every asset the root view ranked. Stored games reach the list through the existing scanned-games merge (`lightGamesFeed`). One index build and one publish follow, with the gates of ADR 0016 unchanged.
- **A weekly check.** After the publish the run compares the result with what it started from and with what the daily reads found, from local data only (`assets.json` and `catalog.db`), and writes it to the log and to the `Check` field of the history record. A warning never undoes a publish, because the gates before the publish refuse a bad one.

### The sitemap never reads these pages

The sitemap read does not find a missed listing and publish it. It adds the link to the catalog's queue, and a manual `dataservice catalog-scan` reads the page later ([ADR 0017](0017-full-catalog-scan.md)). Nothing in this ADR adds an automatic page read. When the daily read reaches page 200 without passing its mark, the listings between are missed until the sitemap lists them and an operator runs a scan.

### How the stored listings are told apart

A record in `catalog.db` has `Source` `browse` when it is a copy of the published dataset (the catalog scan seeds the catalog with one) and also when a browse read stored it, so `Source` can't tell the two apart. Four fields of `CatalogRecord`, all `omitempty`, do. An older build reads the file and ignores them; the catalog's format number is unchanged.

- `Found` (`n`) is the unix time a daily or weekly browse read first found the listing. It is zero for a seeded copy, for a listing only the full scan read, and for every record written before the field existed. `ClearFound` sets it back to zero.
- `Sighted` (`y`) is when a browse read last saw a listing that is found. A sighting is written again only when the last one is a day old, so a listing the browse reads keep showing is not rewritten at every read. `Sighted` stays set after `ClearFound`: a record with `Sighted` and no `Found` was found once and cleared, and a browse read that shows it again finds it again. It also says which of two found records that share an id was seen last.

What `PutSighted` does with a record it is given:

- **A new listing** is stored as a browse record with `Found` set.
- **A listing already stored as a browse record** keeps its fields. Its tags are united with the new ones, and an empty tag list never erases stored tags, because the root newest views show none. `PutBrowse`, which a manual catalog scan uses to seed the catalog, does the same union for a record that has `Found` set, and replaces the tags of a record that has not.
- **A page read in full (outcome `ok`)** keeps everything it holds. Only `Found` and `Sighted` are set.
- **A page that answered gone, noindex, restricted or rejected** is left alone.
- **A page that failed or was refused** is replaced by the browse record, with `Found` set, and its link goes back in the queue.

### How a found listing reaches a page read

A found browse record is not final (`CatalogRecord.final`): it stays in the queue, or enters it when the link first appears, until a scan reads its page or the page has failed `CatalogMaxFails` times. `SaveResults` carries `Found` and `Sighted` over to the page record. A refusal of a found record counts as a failed attempt, like a failed fetch, so a find the site keeps refusing leaves the queue at the same limit; its find data stays. The queue count that `catalog-report` prints includes the found listings that wait, and the report shows them as source `browse found`. A scan that predates this change skips them, because it treats every browse record as final, and its queue count includes them. A copy of the published dataset still leaves the queue, as before.

### Which stored listings are published

- **Stored assets reach the weekly list only when `Found` is set.** Assets that only the full scan knows stay unpublished; that is still the owner's decision (ADR 0017, "Not built"). The stored assets that the published list holds as games are skipped.
- **A found listing that the sitemap does not list counts as listed anyway** (`CatalogMeta.FoundCountsAsListed`), because before this change `catalogScanned` dropped a game that had no link entry in the sitemap unless it was already published (the "unlisted" rule of ADR 0017), so a game found yesterday would have waited for the sitemap, which lags by days.
  - With no link entry it counts, whatever its age. Age alone never drops a listing, because that could remove live games the sitemap misses.
  - With a link entry before the first complete sitemap read it counts, as `LinkStates` counts every link then.
  - With a link entry after that, the sitemap listed it and dropped it, and it does not count.
- **A record the sitemap lists wins over one that only counts through this rule.** Two links can hold one id after a listing is renamed. `catalogScanned` reads the first kind first, and the second kind in a second sweep that runs only when the first met one, so the one the sitemap lists claims the id whichever link sorts first. Among found records that the sitemap does not list and that share an id, the one sighted last (`Sighted`) claims it. The second sweep first reads those records for their ids, into a map that holds only them, and never holds the ids of the whole catalog.
- **A removed asset does not come back.** Before the publish of a run that removed assets (`LIGHT_CRAWL_REMOVE=true`), the run clears `Found` on their records, and `storedNewAssets` skips the ids the run removes. Clearing first means a crash between the clear and the publish cannot bring the removed assets back. If the publish then fails, nothing is lost: the assets are still published, and the retry removes them again. Only a browse read that shows the listing again finds it again.

### Marks and failures

The state is in `daily.json` (`storage.DailyState`), a file of its own, so an older build never reads it. Each daily view has a mark and the time of its last complete read, and every game tag has a mark, a time of its last complete read, and a time it was last tried. A mark and its complete time move only after the listings are stored, and only when no page of the view failed, so a failed view keeps its old mark and the next read covers the gap. The time of the last try moves on every try, a failed one too. A read that reaches the 200-page limit of a view without passing a mark logs a warning that listings may have been missed; a short tag that simply ends at its last page does not. Repeated refusals stop a read, as in a light run: five batches in a row of failed pages. The newest-sort check of ADR 0016 applies to the daily views: a view whose page 1 is far below its mark is not stored, and its mark stays.

A failed daily read never fails or delays the weekly run, and it never touches published data. A read that is due while a crawl or a catalog scan holds the guard or the scan lock waits for the scheduler's next check, which is not a failure. A read that did not complete is tried again after 6 hours and not at the next 15-minute check. When the weekly run is due too, the weekly run goes first, so a day with both has one daily read.

The scheduler keeps ticking every 15 minutes while a failed crawl backs off, which can take a week, so the daily read runs during it. It keeps a not-before time for the next crawl instead of sleeping the backoff. With `LIGHT_CRAWL=false` it sleeps as it always did.

### The weekly game tag views

Each known game tag (from `tags.json`) has a newest-first view that stops where it passes the tag's own mark: the median id of page 1 of that tag's view at the last read of it that was complete and stored. A tag with no mark reads 8 pages. The tags are read the longest untried first, never-tried tags before all, so a tag the budget did not reach comes first in the next run. They are sorted by the time of the last try and not by the last complete read, because a tag that keeps failing would otherwise always come first: two dead tags would use up the five failed batches that end the walk every week, and no healthy tag would be read. A try that failed sends the tag to the back of the line.

The mark of a tag moves to the page 1 median of the read that covered it, and it is saved when the view is stored, before the view counts as done. One tag's failed page therefore holds back that tag only, and a restart can only read a view again from a mark that already covers it, and so read less. The pages are a budget of their own, 12,000 a run, logged when it's reached, and `GAMES_MAX_PAGES` is not touched. A view that would pass the budget is cut at it and not counted as read. A failed batch counts on into the next view, so a site that refuses every page stops the walk after five failed batches in a row, not five in each view.

The light checkpoint holds every asset the run read, so it is written at its usual interval and once when the views end, and not after each view. It keeps the done views and the pages spent (`GameTagPages`, omitted when empty). A restart between two writes reads some finished views again; they stop at the marks saved when they were stored.

### The weekly check

The check records, in the log and in `CrawlRecord.Check` (omitted when empty):

- Listings before and after, added, and removed, for assets and games.
- New listings the daily and weekly reads found since the last check, and how many of them are published. A warning below 98%.
- Published listings without tags, and how many of the new published listings have none. A warning when over 20% of the new ones have none.
- Sitemap links that aren't published and aren't queued, by category: a link nothing has read ("unknown"), or a page read in full (outcome `ok`) that isn't published. A page that answered gone or noindex isn't a gap.
- Days since the last complete daily read. A warning over two days, or when none has ever completed.

## Requests

About 180 requests a day for the daily read (two views, most reads under 40 pages each), 1,250 a week. The weekly update adds up to 8,700 for the game tag views to the 27,600 of ADR 0016. The total is about 37,500 a week, against about 88,700 for the full crawl.

## Trade-offs

- A daily read that finds more than 7,200 new listings in a view misses the oldest ones. The log warns; the sitemap will list them in time and a manual `catalog-scan` reads them. New games appear on the site once a week, when the weekly run publishes. Publishing daily needs one index build a day (measured at about 4 minutes and 3.2 GB of temporary and new disk for 2.2 million listings) and no extra requests; that is an open choice and is not built.
- The weekly game tag views have a fixed budget. A tag the budget does not reach is read first in the next run, and reads further back because its mark is older, so a tag that is cut keeps costing more until it is caught up.
- A found game that the sitemap never lists stays published. If such a game is deleted on itch.io, it stays as a dead link, because age alone never drops a listing. A later version could check its page and drop it only when the page says gone or noindex. A game the sitemap listed and then dropped is still dropped.
- A found listing is stored with the tags of the views it was seen in, which are the browse views of the tags and the root newest views. A game found only in a root view has none until a tag view or a page read shows them. Published scanned games rank by ratings, so a found game sorts last until a page read gives it a ratings count.
- A weekly update with all game tags reads about 1,700 views, so `daily.json` is written about 1,700 times a week, 100 KB or so each. That is small beside the checkpoint, which the same loop used to write 1,700 times.
