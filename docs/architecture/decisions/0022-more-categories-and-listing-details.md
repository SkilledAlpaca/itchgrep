# 0022: Six more categories, and the details of a listing's page on the cards and in the filters

Status: Accepted (implemented)

## Context

The catalog scan ([ADR 0017](0017-full-catalog-scan.md)) reads every listing's page, and since [ADR 0020](0020-listing-page-details.md) it saves what the page says about itself: the score and number of ratings, platforms, engine, license, session length, inputs, languages, accessibility, and three dates. Nothing used them. The scan also finds listings in six categories the site never showed: tools, books, comics, soundtracks, physical games, and game mods. Two changes put both to use:

1. **More categories.** The catalog tabs gain Tools, Books, Comics, Soundtracks, Physical games, and Game mods, behind a More toggle.
2. **Details.** A card shows its score and rating count, Sort gains Hidden gems, and a More filters panel filters by platform, engine, license, session length, input, language, and accessibility.

The limits are the existing ones: about 1,000,000 listings live and 2.3 million after the scan, a 2 GB webserver (3 GB later) and a 3 GB data service (4 GB later), a first-time search under 100 ms, and a repeated one as fast as today.

## Decision

### Data

**One list, one kind each.** `Asset.Kind` takes six more values (`models.MoreKinds`), written by one shared list in `pkg/models/kinds.go` that the `?kind=` parameter, the tabs, titles, facets, structured data, and the publish all read. The catalog's `misc` category is never published. The category listings are in `assets.json` and `listings.dat` like the games, but are kept out of the tag counts, the new-listings feed and the recency rank, as games are.

**The details are published on the listing.** `Asset` gains `Score` (tenths), `Ratings`, `Platforms`, `Engines`, `Licenses`, `Session`, `Inputs`, `Languages`, and `Access`, all `omitempty`, so a listing with none is the bytes it was. Page text is untrusted, so each value is turned into a small vocabulary before it is published: platforms, inputs, session lengths, accessibility options, and languages are looked up in fixed lists (`pkg/models/details.go`) and anything else is dropped. Engines and licenses have no fixed list: names are cleaned, capped at 60 characters, at most 5 and 3 to a listing, and the publish keeps the 64 most common engines and 32 most common licenses it counted in a first pass over the catalog (`storage.DetailVocab`); the site serves the 32 and 16 most common. A score outside 1 to 50, or with no count of ratings, is dropped.

**The details survive every later publish.** `storage.DetailTable` holds the details by id, packed (about 40 bytes for each listing that has any, never its text). It is built once for each publish from the published `assets.json` (time zero) and the catalog (each record at the time of its read), and `listWriter.add` applies it to every listing on its way into the list, so the weekly crawl, the light update, the games publish, the game details rebuild, and `rebuild-index` all keep what is published, with or without `catalog.db`. A later read replaces an earlier one whole: a field the newer read left empty is empty afterwards. A catalog that cannot be read is a warning, and the published details are kept; a published list that cannot be read is an error, because publishing without it would drop every detail.

**One date per listing.** `Asset.Dated` is the page's Published date, else its Released date, else the day a browse read found the listing, as a day count from 1970-01-01 UTC (16 bits; 0 for none). A date that is unknown or later than the publish is passed over, so it is never a guess and never in the future. It is carried through later publishes like the other details. It is a different thing from `FirstSeen`, which games do not keep (`withoutFirstSeen`, `stampFirstSeen`); `/new`, `FirstSeen`, and `InvRecency` are unchanged. A record with a date and no page details is kept apart (`DetailTable.AddDate`) and only fills in a date the details leave open, so a date alone never removes the details already published.

**`catalog-publish -categories`.** One new flag publishes the six categories from the catalog, replacing the ones published. Without it the result is what it was, plus the details, and the categories already published are kept as they are. Weekly and light crawls and games publishes carry the published categories (`carryCategories`); `-remove-scanned` removes the categories with the scanned games, and the marker file `scanned-games-removed` stops any publish from bringing either back until `catalog-publish` runs again without that flag. `-categories` and `-remove-scanned` cannot be combined. The guard against a publish with far fewer listings, the disk checks, the noindex and gone handling, duplicate ids, and cross-category collisions (an id in two categories is published once, in the first; an asset or game wins over a category) all hold for each category, and the fewer-listings error names the category.

### Files

**`listings.dat` stays at format 2.** The details are columns in a file of their own, `details.dat`, beside it: its own magic (`ITCHDETL`) and version, the build id and listing count of `listings.dat`, CRC-32 for each section, and 26 bytes a listing (score, session, platforms, inputs, ratings, access, license, engine bits, language bits, date) plus the engine and license names. A file that is missing, damaged, from another build, or for another count means no details, logged once (`File.DetailsProblem`), and the listings still work; `listings.Check` reports it and the self-heal path rebuilds it. A file that was written and has gone missing is damage too: `listings.build`, the small file that names the build, gets a third word, `details`, when the publish wrote a `details.dat`, and the data service's check treats a missing file as damage only when the word is there. A build from before this change reads the first two words and ignores the third, and the files live today have no third word, so none is tripped. The repair is the existing bounded one (at most a few attempts for one version of the data, then a day's wait); a rebuild that writes no details file records no word, so it is asked once and never loops. A `details.dat` that is there and cannot be used is also marked by the webserver itself (the `index-stale` marker, at most three times for each webserver process), so the repair starts at the marker's next look, about 30 seconds, and not at the six-hourly check. While the details are off, every page is `Cache-Control: no-store`, and the filters that need them match nothing; a results page that asked for one says "More filters are unavailable right now." A page that leaves a damaged listing out of `listings.dat` gets the same marker, until the next dataset replaces it. Such a page, and any response made within 5 seconds of one, is `no-store`; the other responses made while the data is damaged are `public, max-age=60, s-maxage=60`, so the edge still absorbs the load. While either fault is live, no redirect is cached (`no-store`), and the redirect that drops an unknown catalog, More filters word, or sort is not sent: the page renders in place, with the note above. Healthy, that redirect is `public, max-age=60, s-maxage=60`, so a value that appears after a publish is not masked for long. Damage is charged to the dataset whose file was read, not to whichever is live when the read happens. The category is in two more bits of the listing's flags (bits 2 to 4), which an older build reads as "asset".

**No rebuild on first start.** The index (bleve) format is unchanged, and the webserver reads today's live `assets.json`, `listings.dat`, and index without a crash: with no `details.dat` it simply has no details, no panel, and no Hidden gems sort, and the tabs look as they do now.

### Site

**Search layer.** The engine reads the columns; no per-listing text is held. `detailPred` compiles the seven filters and the gems rule into a few bit masks, and a pass tests each listing with a handful of comparisons. The Hidden gems order (score 4.5 or more and 5 to 50 ratings, best first, ranked by a score weighted by its ratings, ties by position) is built once at load, as is the dated order. Both live in `models` and `cache` constants in one place. The filters are in the hit-cache key and in every path that counts (tab counts, tag counts, the explicit count, similar listings). The text path applies the same predicate to the matches the index returns and counts the total itself. `models.SortDated` returns only listings with a date, newest first, ties in the order of the listings. A game asset (an empty kind counts as one, `models.IsAssetKind`, in the engine and in the feed template alike) is always dated by the minute it was first seen (`engine.feedKey`), never by a `Dated`, so the asset feeds are not empty once games have dates and an asset's date cannot jump later. Games and the more categories have only their `Dated`, counted as the end of that day, so that they sort after the assets first seen the same day and are not pushed out of the 50 newest entries by them; the feed shows the same time. It is combined with every filter; it is an option for the feeds, and the address does not accept it.

**Pages.** The More toggle shows only categories with listings and the active one stays open; without scripting the toggle is not drawn and the categories are always shown. Hidden gems is in Sort only when at least 100 listings have a score. The score line is drawn only when both the score and the count are known, with an accessible name ("Rated 4.9 out of 5, 31 ratings"). The More filters panel is a plain `GET` form; its options and counts come from the published data and it shows only when details exist. The parameters (`platform`, `engine`, `license`, `session`, `input`, `lang`, `access`) are validated against the fixed lists, or against a lower-case slug shape of at most 40 characters for engines and licenses (a name the data does not have matches nothing, as an unknown tag does), so an address can carry at most seven short words. Wording such as "game assets and games" is kept where it is true; a tag page that includes the new categories says "listings".

## Measured

1,000,000 synthetic listings (one sixth assets, the rest games; 3 to 9 tags each from a 4,000-tag Zipf vocabulary; 30% with the details and 40% with a date), 4 CPUs, 6 GB. `cmd/bench` was a throwaway program: the base is commit ec3a6d0 and "new" this change. The two ran one after the other.

| | Base | This change |
| --- | --- | --- |
| Build and publish the index (`BuildIndex`, `PutAssets`) | 90 s | 93 s |
| `assets.json` | 332 MB | 381 MB (+49 MB: the details and dates) |
| `listings.dat` | 420 MB | 469 MB (+49 MB: it holds each listing as `assets.json` does, so it carries the details too) |
| `details.dat` | none | 25 MB |
| Index folder | 961 MB | 1.1 GB |
| Webserver RSS after the first load | 251 MB | 301 MB |
| Webserver RSS peak during a reload (old and new held together) | 533 MB | 583 MB |
| Heap in use after a load | 290 MB (two datasets) | 345 MB |
| Front page, first / repeated | 0.27 / 0.17 ms | 0.35 / 0.18 ms |
| One tag, p95 first / repeated | 17.9 / 0.21 ms | 18.9 / 0.28 ms |
| Kind and tag, p95 first / repeated | 21.2 / 0.18 ms | 19.2 / 0.22 ms |
| Text search, one word, p50 / p95 first | 95 / 282 ms | 87 / 277 ms |

The new options, same data (first-time p50 / p95, repeated p50), each combined with one of 60 different tags unless noted:

| Option | First p50 / p95 | Repeated p50 |
| --- | --- | --- |
| Platform | 11.8 / 14.3 ms | 0.29 ms |
| Engine | 11.7 / 13.5 ms | 0.26 ms |
| License | 12.0 / 13.3 ms | 0.25 ms |
| Session length | 10.1 / 17.5 ms | 0.25 ms |
| Input | 12.9 / 16.9 ms | 0.25 ms |
| Language | 11.6 / 15.5 ms | 0.33 ms |
| Accessibility | 13.5 / 17.7 ms | 0.26 ms |
| Four filters together | 9.7 / 10.9 ms | 0.01 ms |
| Filters alone, no tag | 0.25 / 9.9 ms | 0.24 ms |
| Hidden gems with a tag | 11.9 / 13.2 ms | 0.26 ms |
| Hidden gems, no filter | 0.25 / 11.5 ms | 0.24 ms |
| Dated order with a tag | 20.4 / 30.9 ms | 0.21 ms |
| Dated order, no filter | 0.20 / 19.7 ms | 0.20 ms |
| Text search with a filter | 118 / 261 ms | 0.34 ms |
| Hidden gems with text | 104 / 248 ms | 0.25 ms |
| Dated order with text and a catalog | 185 / 379 ms | 0.20 ms |

Every search the engine answers without text stays under 31 ms at the 95th percentile. **A text search does not meet the 100 ms goal at this size, in the base or here**: it is bleve's cost, the synthetic vocabulary is skewed (the commonest word matches a tenth of the listings), and the figures are within noise of each other. Nothing in this change touches how the index finds matches; it only adds a filter to the matches it returns. The dated order with text and a catalog is slower because the catalog tab counts need a second look at every match.

## Rolling back

- **Details alone** (no `-categories`) are ignored by the build before this change: the new keys of `assets.json` are skipped by its decoder and it never opens `details.dat`. Nothing needs doing.
- **After `catalog-publish -categories`** the published list holds listings of kinds the older build does not know, and it shows them as game assets. Run `dataservice catalog-publish -remove-scanned` first, which republishes without the categories (and without the scanned games), then roll back; run `catalog-publish` again without the flag to bring the scanned games back, and with `-categories` once the new build is running again.
- The index format did not change, so neither direction needs the index rebuilt.

## Alternatives considered

- **Format 3 for `listings.dat`.** Columns in the one file, as the first draft did. Rejected: a build from before the change would refuse the file, so a rollback would need a rebuild first. A file beside it lets it ignore what it does not know.
- **A category field in the index.** The index is the costly thing to build and the only one an older build reads strictly; the flags word of the listings already carries the games bit.
- **Per-listing text for filtering.** The filters would be a bleve query each. A bit mask for each listing costs 26 bytes and a comparison.
- **A search option for a date in the tabs.** The date is an internal option because the feeds need it and the pages do not.

## Consequences

- A weekly publish does one more pass over `catalog.db` when there is one (two counts of the engine and license names, then the table), and holds the table in memory while the list is written, then lets it go (it is not kept through the index build). The first version of the table held 40 bytes an entry for the sort and again for the packed copy, and was first described as about 40 MB; measured, that was wrong. The first version peaked at 1,247 MiB of Go heap (417 MiB live) building the table for 2.3 million published listings and 2.3 million catalog records that all carry details, and a whole games publish at that size peaked at 2,016 MiB of heap, with 546 MiB still held when the index build began. Measured in a container with `--memory=3g` and `GOMEMLIMIT=2400MiB` (`TestMergeMemory`, `ITCHGREP_MERGE_MEMORY=2300000`, which now gives every listing details), the table that merges entries as they arrive, with compact records (bit masks and numbered names) written over the entry they replace, peaks at 279 MiB (144 MiB live), and the whole publish at 677 MiB, with 129 MiB held at the index build. The process's resident size (about 2.8 to 3.0 GB in both) is mostly the catalog file's pages the read maps, which the system can take back; it is not heap.
- An engine or license past the cap is not filterable; its listings simply have no bit.
- **Explicit tags are never dropped.** The rules that keep a tag only when five or more listings share it (more as the scan grows) and that cap a listing at 30 tags (`models.CapTags`, and the page-tag merge in `models.MergeGameTags`) exempt every tag for which `models.IsExplicitTag` is true, for the games and for every category. Without that a listing whose only explicit tag was rare would show to visitors who hide explicit content. The other places tags are added or joined (the weekly crawl, the light merge, the daily new reads, the asset file codec) trim nothing. A rare explicit tag does not get a public page for it: the tag list and the sitemap list a tag only from 20 listings, and a page below that says noindex.
- **License names.** `Creative Commons Zero` is CC0, and a Creative Commons license is named CC BY only when it says attribution (or "by"); a name no rule knows keeps its own text and is never given another license's name. The twenty names found on pages are test cases.
- **A damaged catalog page.** Reading the catalog for details can fail after the file opens. The publish then logs a warning, drops the partly filled table and uses the details the published list holds. Only a publish that needs the catalog to say what to publish (a plain `catalog-publish`) stops, as before, with nothing changed.
- **Category listings the catalog marks gone or noindex** are dropped when a publish carries the categories, when the catalog can be read, under the guard the scanned games have: a category that would keep under half of what it holds is left whole and a warning says so.
- A newer read with nothing in it does not replace older details when it has no page details at all (a browse record). This is deliberate: a record that is only a sighting must not delete what an earlier page read found.
- Stats still count the assets and games the crawl records; the categories are not in those figures.
