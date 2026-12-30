# 0020: The catalog scan saves the score and the details of each listing page

Status: Accepted (implemented; nothing reads the new fields yet)

## Context

The full catalog scan ([ADR 0017](0017-full-catalog-scan.md)) downloads every listing's own page and saves the rating count, but not the score, the platforms, the engine, the license, or the dates, although the same page holds them. A view such as hidden gems (a high score with few ratings) or a filter by platform would need a second full scan, at four pages a second for about a week. The page is already in hand, so saving more from it costs no request.

The scan was running when this was decided, and every hour it adds about 18,000 pages without these fields. The change has to take over a live `catalog.db` of 256 MB or more with 2.6 million records, and must not change what any existing record, outcome, title, price, tag, merge, or published file says.

## Decision

**What is read.** `fetcher.ParseListingWithHeader` reads the fields below from the info panel itch.io writes and never from what a creator wrote: a row inside creator content (`userContentSelector`) is skipped, and the first row with a label wins, as for the fields read before. The score alone comes from the Product record's `aggregateRating.ratingValue` (a string or a number), with the panel's Rating row ("Rated 4.8 out of 5 stars") as the fallback.

| Field | Source | Stored as |
| --- | --- | --- |
| Score | `ratingValue`, else the Rating row | Tenths, 1 to 50. Zero is none. Dropped when the page has no rating count, and for a value that is not a number or is outside 0 to 5 |
| Status | Status row | Text, as shown |
| Platforms | Platforms row | Comma separated names |
| Engine | Made with row | Comma separated names |
| License | Asset license and Code license rows | Text; the two joined with `; `, once when they match |
| Session | Average session row | Text, as shown |
| Languages, Inputs, Accessibility | rows of the same names | Comma separated names |
| Published, Updated, Released | Published, Updated, Release date rows | Unix seconds, from the `title` attribute of the row's `abbr` ("10 December 2026 @ 09:10 UTC") or else from the cell's text |

Each value is cleaned like every other page field (control characters dropped, white space made single spaces, invalid UTF-8 removed) and capped at 60 characters. A list keeps its first 20 different names; a comma inside a name becomes a space, so a list never holds a name that splits wrongly. A date before 2010 or more than a year ahead is dropped. A row that is missing or odd leaves its field empty and never changes the page's outcome or any other field. The Mentions and Jams rows are not read.

**What is stored.** New `omitempty` keys of `CatalogRecord`, none of which matches an older key in any letter case:

| Key | Field |
| --- | --- |
| `v` | `Details`, the version of the details: 1 for a page read by this build, absent for any other record |
| `q` | `Score` |
| `e` | `Status` |
| `l` | `Platforms` |
| `m` | `Engine` |
| `z` | `License` |
| `j` | `Session` |
| `lg`, `in`, `ac` | `Languages`, `Inputs`, `Accessibility` |
| `dp`, `du`, `dr` | `Published`, `Updated`, `Released` |
| `rd` | `Reread`, the mark of a page waiting to be read again for its details |

A page read with this build always gets `v`, whether or not it holds any detail row, so "has no details" always means "not read by this build". The catalog's format number stays 1. A record with every field set on the fixtures grows by about 206 bytes, and one with only `v` by 6 bytes; the average on a real catalog depends on how many pages carry each row, and is less than the first number.

**Reading older pages again.** `catalog-scan -details rated` and `-details all` put pages that hold no details back in the queue. `rated` takes the pages read with a rating count above zero and the copies of published listings, whose count is unknown. `all` takes every page that qualifies. A page qualifies when its outcome is `ok`, it has no details, it is not marked already, it is not a find waiting for its first page read, it has a link entry that the sitemap still lists, and it is not queued. The command logs both sizes before it queues anything.

- It is safe to repeat. A page that is marked or queued is skipped, so a second run queues nothing, and `all` after `rated` queues only the rest.
- It is refused together with `-retry` or `-sample`: the first would mark two kinds of page at once, and a sample would be picked from a queue that the same command changed.
- It walks the pages bucket in link order and marks them in transactions of 5,000 pages, looking at no more than 200,000 records in one, so memory does not depend on the size of the catalog. It runs before the published listings are copied in and before any page is read.
- The old record stays, marked `Reread` (`rd`). The record is still `ok` and still published, because `Reread`, unlike `Recheck`, does not take a page out of the merge. Only a completed read, which saves a new record, replaces it and clears the mark. A scan that stops midway loses nothing: the marked pages keep their old answers and stay queued, and the next run continues.
- A failed or panel-less attempt leaves the old record and counts. After `CatalogMaxFails` attempts the mark is cleared and the page leaves the queue; a later `-details` queues it again. A refusal never counts. A read that answers gone, noindex, restricted, or another outcome saves that outcome, as for any page.

**Where the queue puts them.** Queue keys are the inverted sequence number, read from the smallest, so the newest link comes first. The pages put back use a longer key: eight bytes of `0xFF` and then the same inverted number. Keys sort bytewise and a longer key with the same eight first bytes sorts after the largest key a page never read can have, so every page never read is handed out first, and the pages put back follow, newest first. Nothing in the file's layout changes: the value is still the link. `todoDequeue` and `todoQueued` look under both keys wherever a page leaves the queue or its presence is checked (a saved read, `ClearFound`, a browse copy), and the count in the meta record counts each entry once.

**Copies and sightings.** A copy of the published dataset (`PutBrowse`) and a sighting of a listing (`PutSighted`) carry the details and the `Reread` mark of the record they meet and keep its queue entry. A found browse record that was queued for a second read stays queued when its find is cleared. A page read in full already kept everything it held when a sighting arrived; that is unchanged.

**The report.** `catalog-report` prints one more line after the first: `details N, scores N, -details rated would queue N, all N`. The two last numbers use the same rules as the command.

### Rolling back

An older build opens the same `catalog.db` and continues. The record keys are new, so its JSON decoding ignores them (`TestANewRecordIsReadByAnOlderBuildAndAnOlderRecordByTheNewOne` decodes a record into the older field set, and `TestTheNewKeysDoNotCollideWithTheOldOnesInAnyCase` checks that no new key matches an old one in any case, which `encoding/json` does when it matches names). The queue entries are read as links, like any other. The older build treats a marked page as final, since it knows no mark, so it skips those entries when it plans, and it reaches the end of the queue after them. Two costs remain, both small:

- An older build that rewrites a record (a save of a failed attempt, `ClearFound`, a sighting of a page read in full) writes it back without the keys it does not know, so that record loses its details and its mark. The next `-details` run queues it again.
- Queue entries of marked pages stay in the file until a new build saves a read for them, and the older build's queue count includes them.

### What this does not do

Nothing shows or publishes the new fields. The published files and the search index don't change, and neither does the merge of the catalog into the published data. A copy of a published listing that a `-details` run reads again can come back as gone, noindex, or restricted, and is then no longer published at the next merge, as any scanned page that answers so; that is the page's own answer, and it is why `-details` is a flag for a run started by hand.

Queueing adds one queue entry for each page and writes the page's record once more with its mark. On a copy of the scan's catalog from 2026-12-30 (1.16 GB, 1.13 million `ok` records, 1.49 million queued), `-details rated` queued 303,518 pages in 25 seconds and grew the file by 52 MB, about 170 bytes a page, which makes about 195 MB for the 1.13 million pages `all` would take. The walk held under 60 MB of Go heap. Check the free space first.

## Consequences

- One more flag, `-details`, that is not for a service definition: like `-retry` it queues pages, and every restart would find nothing to queue only because the first run already did.
- The reading of the panel is the first code that reads the Rating, Platforms, Made with, and the other rows. A change in itch.io's markup shows as empty fields and a `v` with no details, never as a failed page.
- Hidden gems, filters by platform and engine, and the dates have data to work from once the scan has read, or read again, the pages.
