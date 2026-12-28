# 0005: Publish the index before `assets.json`, always in that order

Status: Accepted (implemented)

## Context

The webserver has no signal, webhook, or IPC channel telling it a new crawl has published — it simply notices that `assets.json`'s modification time is newer than what it currently has loaded (`Cache.IsCacheExpired`, `internal/cache/cache.go`), checked at most once every 5 seconds, and then reloads in the background (`Cache.doRefresh`, `cache.go`). `doRefresh` reads `assets.json` and opens `index.bleve/` as two separate operations, not one atomic snapshot of "the dataset as of one instant."

If the two files could become visible to a reader in either order, there is a real window where the webserver could observe a *freshly written* `assets.json` alongside a *stale or entirely missing* index (or vice versa) — the two would describe different datasets, and search results would silently disagree with the asset list they're supposedly serving.

## Decision

`publishCrawl` (`cmd/dataservice/main.go`) writes the two artifacts in a fixed, non-negotiable order: `storage.PublishIndex()` first, `storage.PutAssets()` second. The doc comment on `publishCrawl` states the invariant this guarantees plainly: *"by the time a webserver notices a fresh asset list, the index it will open already matches it."* Reversed, a webserver could open a fresh asset list against a stale or missing index — the failure this ordering exists to rule out.

This composes with two other decisions that make the ordering actually safe under concurrent access:
- `storage.PublishIndex` (`internal/storage/storage.go`) itself publishes the index via atomic directory renames, so a reader never observes a half-written index directory.
- `storage.PutAssets` goes through `writeAtomic` (`storage.go`) — write to a temp file, `fsync`, then `os.Rename` into place — so a reader never observes a half-written `assets.json` either.

Given both individual writes are atomic, ordering them index-then-assets is what makes the *pair* consistent from any reader's point of view: a reader that sees the new `assets.json` is guaranteed the new index was already fully visible before that moment.

## Alternatives considered

- **Write `assets.json` first, then publish the index.** Would create exactly the inverted failure: a webserver polling `assets.json`'s timestamp could reload against a stale or (worse, on a first-ever publish) nonexistent index.
- **A single atomic transaction covering both.** Not available — they are two different kinds of on-disk artifact (a directory tree vs. a single file), and there's no cross-artifact atomic rename primitive on a normal filesystem. Sequencing single-artifact atomic writes in the right order is the achievable substitute.
- **A separate "ready" marker file, written last, that the webserver waits for instead of `assets.json`'s own timestamp.** Would work, but adds a third artifact and a second thing that has to stay synchronized with the two real ones, for no benefit over simply fixing the order of the two writes that already have to happen.

## Consequences

- Anyone editing `publishCrawl` (or writing a similar publish sequence elsewhere) must preserve this order. A refactor that reorders these two lines "for readability" would silently reintroduce the race this ADR exists to prevent — there is no test that would catch it directly (the webserver's refresh path and the dataservice's publish path are tested separately), so this has to be preserved by whoever reads the comment, not caught by CI.
- `selfHealIndexFormat`'s rebuild path (`cmd/dataservice/selfheal.go`, see [ADR 0008](0008-self-healing-index-rebuild.md)) follows the same order for the same reason, even though it never touches `assets.json` at all (it only republishes the index) — see its own comment for why that's safe.
- A crawl publishes twice (see [ADR 0010](0010-bounded-games-phase.md)): `publishCrawl` for the assets, then `publishGames` for the games. Both keep this order, and `publishGames` rebuilds from the published `assets.json` rather than from memory. `TestTheGamesPublishWritesTheIndexBeforeAssetsJSON` pins the second one: while the new index is being published, `assets.json` still holds the previous games.
- The order protects readers; it does not protect a process that is killed between the two writes, which leaves a new index beside an old `assets.json`. Every publish that writes both (`publishCrawl`, `publishGames`, and the offline rebuild that the game details stage and `dataservice rebuild-index` use) therefore leaves the `index-stale` marker (`storage.MarkIndexStale`) right before the first write and removes it after the last (`markIndexStaleBeforePublish` and `clearIndexStaleMarker`, `cmd/dataservice/selfheal.go`). A kill in between leaves the marker, and the next start rebuilds the index from the published `assets.json`. A publish whose index write fails removes the marker, because nothing was written. A rebuild that publishes only the index writes nothing that can disagree, so it leaves no marker.
- A marker that cannot be repaired does not loop. Each start that tries a marker-only repair adds a line to the marker (`storage.NoteIndexStaleAttempt`), and after `maxIndexStaleAttempts` (three) starts the marker is dropped with an error in the log; the next crawl replaces both files. A marker left behind by a publish that finished (the kill came after the last write) costs one rebuild, and the repair removes it. `TestAKillBetweenTheIndexAndAssetsJSONLeavesAMarkerTheNextStartRepairs`, `TestAMarkerThatCannotBeRepairedIsGivenUpOnAfterAFewStarts` and `TestAMarkerLeftByACompletedPublishCostsOneRebuildNotALoop` pin this.

## Note, 2026-12-27: one lock around every build and publish

The order does not help when two processes build at once: they share `index.bleve.staging`, and the second can publish what the first was still writing while logging success. Every path that writes the index or `assets.json` (the crawl and games publishes, the rebuilds, `rebuild-index`, `game-tags`, the fixture tool) now holds `storage.LockPublish`, an flock on `publish.lock`, from the start of the build to the last write. A second caller waits up to 30 minutes and then fails naming the holder, having changed nothing. The lock goes with its process however it ends, and taking it removes a leftover staging directory; the dataservice also removes one at start when no build is running. `restoreIndexAgreement` rebuilds under the lock `publishGames` already holds, without taking it again.

## Note, 2026-12-28: the webserver can leave the marker, and a repair rewrites assets.json

- A webserver whose open of the index panics keeps the bolt file locked inside its own process, so the dataservice's open times out, and `indexNeedsRebuild` reads that as an index in use. The webserver now leaves the marker itself (`storage.MarkIndexUnopenable`), naming the file (device and inode of `store/root.bolt`). It never replaces a marker that is already there, since a publish's marker names no file and is always acted on. `storage.IndexStaleObsolete` drops a marker whose file a publish has since replaced, which settles the race where the webserver marks as a publish lands: the publish's own clear removes a marker that came earlier, and one that came later is recognized as about the old file.
- The dataservice acts on the marker while it runs, not only at start (`watchIndexMarker`, every 30 seconds, `repairMarkedIndexIfDue`). It takes the crawl guard, so it never runs beside a crawl, a games publish or a game details rebuild, and the publish lock with a one-minute wait, and it looks at the marker again under the lock. A failed try waits five minutes, and the attempt count in the marker (three) still ends it.
- A repair for a marker publishes the index and then rewrites `assets.json` (`repairMarkedIndex`), as `rebuild-index` does, because a webserver with data loaded watches only `assets.json`'s time. The crawl time is not read from `assets.json`, so the "Last index" date stays.
