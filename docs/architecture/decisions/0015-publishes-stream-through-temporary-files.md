# 0015: Publishes stream through temporary files, not memory

Status: Accepted (implemented)

## Context

At 2.2 million listings the dataservice held the whole list in memory for every publish. The games publish and `catalog-publish` merged the previous list, the fresh games and the scanned games into one slice (about 5.6 GB of heap before the index build), `storage.GetAssets` decoded all of `assets.json` for every repair, and `BuildIndex` and `listings.Write` each held the list and its titles again. Measured on the full dataset with no limit, a games publish peaked at 7.1 GB in the container (3.9 GB anonymous) and a rebuild at 6.3 GB (2.9 GB anonymous). The container limit is 3 GB, and the scan and the webserver share the host.

## Decision

Every publish reads and writes its list as a stream. The memory kept for a listing is a small fixed-size key; text (titles, descriptions, links, tags) never accumulates.

- **The spool.** `internal/spool` holds the temporary files. One folder, `publish-tmp/` in `DATA_DIR` (never `/tmp`, which can be memory), has a subfolder `run-<pid>-<nanos>` for each publish or repair and a lock file `run-<pid>-<nanos>.lock` beside it, held with `flock` for as long as the run lives. `Run.Close` removes the subfolder after success and after failure. `CleanStale` removes the subfolders of runs whose lock it can take (the process died), and orphans with no lock file when they are over a minute old. The dataservice calls it at every start and in `storage.LockPublish`; a folder of a process that is running is never touched. Files are synced every 32 MiB (`spool.File`), so dirty pages stay bounded under the memory limit.
- **The list file.** `storage.AssetFile` is a spool file of listings in a compact binary form (`storage.EncodeAsset`; exact bytes, so invalid UTF-8 is kept as it is, and a nil tag list stays different from an empty one) with the offsets of the listings in memory (8 bytes each). `storage.AssetSource` (`Len`, `Each`, `At`) is what `BuildIndexFrom` and `PutAssetsFrom` take; `SliceSource` is the in-memory form, and `BuildIndex(slice)` and `PutAssets(slice)` are thin wrappers over them. `assets.json` is byte-identical to what the slice form wrote (tested against `json.Marshal` of the list with the genre tag and page readings merged). The index and `listings.dat` hold the same documents, columns and records (the build id and author key differ by design).
- **Sorting.** `spool.Sorter` sorts pairs of a key and a value with a bounded buffer (48 MiB by default), writes sorted runs, and merges at most 48 at once, in as many passes as needed. It lets go of its buffer when the last run is written, and the iterator removes the run files when it is closed, so the disk they use is free as soon as the pairs have been read. The scanned games are sorted this way, by popularity and then by id, as the old in-memory sort did. `listings.WriteStream` writes `listings.dat` in one pass over a source in popularity order: titles go through a sorter for their ranks, and author names through another keyed by hash (a collision is found by the sort, and the author numbers are made again from a file of the names with a new key, as `Compute` retries). Only the fixed-width columns (about 57 bytes a listing), the record offsets, the tag lists, the ids and the tag vocabulary are in memory. `listings.Compute`, which the webserver uses when there is no file, keeps its titles in memory as before.
- **The order of a publish is unchanged**: lock, build the index, publish the index (the stale marker is left before and cleared after `assets.json`), write `assets.json`. A failure at any step leaves the published data usable and the spool folder empty. The merge rules, first-seen dates, author cleaning, the removed-scanned-games file and the "never publish far fewer" checks are the same code on a stream. Every writer of `assets.json` or an index, the listings repair included, cleans authors as it adds a listing to the list file.
- **Disk space.** A publish checks free space three times and refuses with `spool.ErrNoSpace`, keeping the current data online: before any temporary file, from the size of the published `assets.json`, or of the catalog for a publish that reads scanned games from it (2.3 times it plus 256 MiB; a crawl publish, an index rebuild and `catalog-publish -remove-scanned` do not count the catalog); once the list file exists, from its size (6.0 times it plus 256 MiB); and once the index is built, just before it is published, for `assets.json` (a bound of 2.0 times the list file plus 256 MiB, with 1.33 measured). A refusal at the third check removes the unpublished index, leaves no stale marker and changes nothing published. The factor of 6.0 comes from measuring the new index, `listings.dat` and `assets.json` together at 4.45 times the list file at full size and 5.84 times on 250,000 synthetic listings; the old index's space may still be held by the webserver, so none of it is counted as free.
- **Refusals are not attempts.** The index-stale repair and the listings repair count their attempts (at most three, and then 24 hours for the listings) before they rebuild, so that a repair that is killed still counts. A refusal for lack of space wraps `spool.ErrNoSpace`, took no action, and is taken back: it does not count, the marker stays, and the repair is tried again after 30 minutes with a warning in the log at most once every 6 hours. Failures that are not a refusal count as before.
- **Damage to a temporary file is an error.** Every record in a spool file ends with a CRC-32 (Castagnoli) that is checked when it is read, including a listing read by its offset. The sorter counts the pairs in each run and fails when a merge, at the final read or when runs are merged into one, gives fewer than were written, which a run cut at a record boundary would otherwise do without an error. The reader grows its buffer as the bytes arrive and refuses a record over 64 MiB, so a damaged length does not allocate more than the file holds. Spool files are temporary, so the format has no versions. `NewRun` checks, after taking its lock, that the lock file still has its name and tries another name (up to eight) when a cleanup took or removed it, and `CleanStale` leaves a folder whose lock file appeared after it listed the folder.

## Measurements

2.2 million listings (176,000 assets, 100,000 ranked games and 1.9 million scanned games in `catalog.db`), 4 CPUs. Old is the commit before this work with an 8 GB limit and no `GOMEMLIMIT`; new runs under a real 3 GB limit with `GOMEMLIMIT=2200MiB`, with no OOM kill. "Total" is the cgroup `memory.peak`: it reaches the limit because clean page cache fills what is free, and the kernel reclaims it. "Anon" is the peak anonymous memory from `memory.stat`.

| Path | Old total / anon | Old time | New total / anon | New time | New extra disk (of it temporary) |
|---|---|---|---|---|---|
| `rebuild-index` (the first deploy with no `listings.dat`; earlier data set, all games ranked) | 6.3 GB / 2.9 GB | 479 s | 3.0 GB / 0.71 GB | 399 s | 2.9 GB (0.6 GB) |
| games publish | 7.1 GB / 3.9 GB | 390 s | 3.0 GB / 0.85 GB | 441 s | 2.9 GB (1.0 GB) |
| `catalog-publish` | 6.3 GB / 3.8 GB | 364 s | 3.0 GB / 0.75 GB | 452 to 719 s | 2.9 GB (1.0 GB) |
| crawl publish | 6.6 GB / 4.4 GB | 371 s | 3.0 GB / 0.95 GB | 313 s | 2.8 GB (0.6 GB) |
| `catalog-scan` start (copy the published list into the catalog) | 4.2 GB / 3.2 GB | 105 s | 1.1 GB / 0.05 GB | 95 s | none |
| game details stage, planning the reads | 2.6 GB / 1.9 GB | 32 s | 0.04 GB / 0.04 GB | 47 s | none |

After the CRC-32 per record, the pair counts and the third space check were added, `rebuild-index` and `catalog-publish` were run again on the same data under the same 3 GB limit and `GOMEMLIMIT=2200MiB` (with another job running on the host): `rebuild-index` took 460 s with a peak anonymous 0.81 GB and 3.1 GiB of extra disk (0.7 GiB of it temporary); `catalog-publish` with 1.9 million scanned games took 504 s with 0.76 GB anonymous and 3.1 GiB of extra disk (1.1 GiB temporary). No OOM kill in either.

The index build, timed by itself with `rebuild-index`:

| Setting | Time | Peak anon |
|---|---|---|
| batch of 1,500 documents (the default, kept) | 399 s (505 s on a busier host) | 0.73 to 0.80 GB |
| batch of 300 | 362 s | 0.76 GB |
| batch of 6,000 | 330 s | 0.80 GB |
| `GOMEMLIMIT` 1200 MiB, batch of 1,500 | 357 s | 0.81 GB |

The batch size and the heap target hardly move the anonymous peak, because the index is written from a file and not from a held list, and none makes the build slower, so the batch stays at 1,500. Fewer scorch merge workers and a limit on the size of in-memory segments were not tried: the anonymous peak is already a quarter of the limit. Opening and search speed were not measured again; the index is built by the same calls.

`DATASERVICE_GOMEMLIMIT` can stay at 2400 MiB: the anonymous peak is under 1 GB, so it does not bind. A publish needs about 5 GB free in `DATA_DIR` beyond the data it replaces (the new index, `listings.dat` and `assets.json` are written beside the old ones, and the temporary files come on top; "extra disk" above is the peak measured in the data folder, and the check allows more than that on purpose).

## Trade-offs

- A publish writes up to 1.0 GB of temporary files at once (1.2 GB before the sorter's iterator removed its run files at Close; the games publish's extra disk went from 3.6 GB to 2.9 GB). The owner accepted using disk to save memory.
- The catalog publish took 452 s to 719 s against 364 s before (the second figure with the host busy); the others are not slower.
- The crawl's own results (`result.assets` and `result.games`, bounded by the page budget) are still slices. `listings.Compute` in the webserver keeps titles in memory. The tag lists of `listings.dat` are kept in memory (at most 30 tags of 4 bytes each, about 70 MB at this size).
- The carried games of a crawl publish are read from `assets.json` under the publish lock, not before it, so a publish that waited for the lock reads the newer file.
- The listings repair now cleans authors in `assets.json`; it did not before.
- `listings.dat` has its fixed-width columns before its records; the section table makes the order invisible to readers.
