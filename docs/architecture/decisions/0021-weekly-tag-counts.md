# 0021: The site saves how many listings carry each tag, once a week

Status: Accepted (implemented; nothing reads the counts yet)

## Context

A tag trends page is planned, and it needs history: how many listings carried each tag in each week. The counts can't be worked out afterwards, because the listings of an earlier week are gone once a new one is published. So they are saved from now on, before the page exists, and the page can show a long history on its first day.

Two things make a plain count misleading or costly. A catalog scan import adds up to a few hundred thousand games with no rank at once ([ADR 0017](0017-full-catalog-scan.md)), which would read as a jump in every tag if it were counted with the ranked games. And at a million listings now and 2.3 million later, with a long tail of tags that only a handful of listings carry, a week's entry could be large, and two years of them larger.

## Decision

**When.** `storage.PutAssetsFrom` is the one place every publish that changes what is served ends: the crawl, the light update, the games publish, the catalog publish, the game details rebuild, and `rebuild-index` when it rewrites the list (`storage.PutAssets` goes through it too). It counts the tags of each listing in the pass that writes `assets.json`, so no listing is read an extra time, and after the file is in place it saves the counts. A publish that fails before then saves nothing. Saving the counts only logs a warning when it fails and never changes the result; a panic in it is caught.

**What.** One entry per ISO week (UTC) in a gzip file `tagcounts/<year>-W<week>.json.gz`: `version`, `week`, `time`, and for each of `assets`, `games` (games with a rank) and `gamesUnranked` (games only the catalog scan found, `Asset.Unranked`) the number of listings (`listings`), the number of distinct tags (`distinct`), and the count of each tag with at least 5 listings (`tags`). A later publish in the same week replaces that week's file, so the week holds the last publish; the 104 newest weeks are kept, as in `history.json`. The tags are those the published list carries, genre included, reduced by `models.NormalizeTagSlug`, the function the tag pages use for `/tag/{slug}` (the web layer's own `normalizeTag` now calls it), so every counted tag has a page. A tag named twice on a listing counts once, and a listing with no tags still counts in `listings`. Explicit tags are stored like any other: hiding them is for the page that shows the counts.

**Why one file per week, gzipped.** One `tagcounts.json` for all weeks would be rewritten whole by each publish, and at 104 weeks it measured 83 to 186 MB (see below), far over what a file of small facts should be. A gzip file per week is written once, is a fifth of the size, and losing or damaging one costs one week. The folder is new, so a build that does not know it never opens it. It is written like every other file here: a temporary file in the folder, synced, renamed into place, and the folder synced.

**Damage.** `storage.GetRecentTagCounts` returns the newest weeks, oldest first (written as `GetTagCounts` for every week; that function was dropped on 2027-01-01 in favor of `GetRecentTagCounts(math.MaxInt)`). A file that does not decompress or parse, whose week is not its name, or whose `version` is higher than this build's is moved aside as `<name>.corrupt-<unix>`, logged, and left out; the others are still read. The next publish of that week starts again with a file of its own, so a newer build's file is kept and not overwritten. A missing folder is no weeks and no error.

## Measured

A synthetic list of 1,000,000 listings (150,000 assets, 50,000 ranked games, 800,000 scanned games), one to eleven tags each (six on average), drawn with a Zipf spread (`BenchmarkTagCounterMillionListings`, three CPUs):

| Vocabulary | Counting time | Heap held | Distinct tags (assets / games / unranked) | Kept at 5 or more | One week | 104 weeks |
| --- | --- | --- | --- | --- | --- | --- |
| 20,000 tags | 0.6 s | 6 MB | 19,929 / 18,063 / 20,000 | 15,762 / 6,819 / 20,000 | 0.79 MB JSON, 0.17 MB gzip | 83 MB JSON, 18 MB gzip |
| 200,000 tags | 0.8 s | 28 MB | 101,544 / 54,044 / 183,255 | 16,231 / 6,005 / 73,351 | 1.79 MB JSON, 0.38 MB gzip | 186 MB JSON, 39 MB gzip |

Building the entry takes under 20 ms and writing it (JSON and gzip) under 60 ms. The counting time is for the 6 million tag occurrences and is spent inside a pass the publish makes anyway; the publish itself takes minutes. Memory is the map of distinct tags, which the entry's own size bounds, and nothing of the list is kept. The real vocabulary is probably nearer the first row: the page readings are merged only for tags in itch.io's vocabulary ([ADR 0012](0012-game-pages-supply-the-full-tag-list.md)), and the crawl finds tags only through the views it visits.

## Alternatives considered

- **One `tagcounts.json`.** Matches `history.json`, but rewrites every week on every publish and passes 30 MB at about 40 weeks even for the smaller vocabulary.
- **A second pass over the published list after the publish.** Simpler to hook into each publish, but it reads a gigabyte again for a figure the writing pass already has in hand.
- **Raising the threshold or keeping only the top tags.** Saves space and loses the rising tag that is small now, which is what a trends page is for. The threshold of 5 keeps those and drops only the long tail.

## Consequences

- Nothing visible changes: no page, no route. `storage.GetRecentTagCounts` is there for the page to come.
- The weekly entry is not regenerable, so `tagcounts/` is listed among the files to back up ([disaster recovery](../../disaster-recovery.md)).
- A rewrite of the same data (`rebuild-index` with a rewrite) saves an entry too, with the same counts as the publish before it; it only replaces the week's file.
- The tags of the two games groups can't be added to match the old combined counts without the page choosing to do so; it has to add `games` and `gamesUnranked` itself.
- A fixture or test that writes `assets.json` with `storage.PutAssets` also writes the current week's file into its data directory.
