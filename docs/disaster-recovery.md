# Disaster recovery

**Backups of itchgrep's data are managed at the host level** — the operator runs them, not the compose file. The one script in this repository is `scripts/offsite-backup.sh`, which the operator schedules to copy the data that cannot be rebuilt to Cloudflare R2 (see "Off-site backup to Cloudflare R2" below). This document explains what can fail, what would be lost without a backup, how to take a manual snapshot when you want one (for example, before a risky change), and how to restore.

This document assumes no prior familiarity with Docker or backup tooling. Every command below states where to run it and what to expect.

## What can fail, and how you recognize it

| Symptom | Likely cause | Where to check |
|---|---|---|
| `itchgrep.com` doesn't load at all | Cloudflare tunnel down, a Cloudflare-side outage, or the webserver container itself is down | `docker inspect -f '{{.State.Health.Status}}' itchgrep-webserver` (run on the host); Cloudflare dashboard tunnel status |
| Site loads, but search shows "no data yet" / every search returns `503` | No crawl has ever published (expected on a brand-new deployment) or every crawl since has failed | `crawler.log` under `LOG_EXPORT_DIR` for dataservice errors; `/stats` page's coverage figure |
| Search works, but `/new` is empty or results look stale | The scheduled crawl hasn't successfully published in a while (`CRAWL_INTERVAL` elapsed with no success), or the coverage gate is rejecting every run | `history.json`'s latest entries (via `/stats`); `crawler.log` for `"Coverage ... below COVERAGE_FLOOR"` |
| Site stays on `503` although crawls have published | `index.bleve/` is corrupted and the automatic self-heal is failing, or `/data` isn't writable by uid 65532 | `curl http://127.0.0.1:62686/readyz` (`503 no data` confirms); `crawler.log` for `"Self-heal rebuild"` lines or permission errors; see "Index corruption" below |
| The public site is unreachable but the local address (`http://127.0.0.1:62686`, from the host) works fine | Cloudflare-side problem specifically — tunnel disconnected, DNS issue, account issue | `docker logs` on the `cloudflared` container; Cloudflare dashboard |
| Host disk filling up unexpectedly | `index.bleve/` growth (the largest thing under `/data`) or logs not actually rotating | `df -h` on the Unraid host; confirm `scripts/export-logs.sh`'s logrotate reinstall is actually running — see [docs/observability.md](observability.md) |

For the full request-log-based signal set (what a normal `503` looks like vs. a real outage), see [docs/observability.md](observability.md).

## What data can be lost

Everything itchgrep persists lives under one directory (`/data` inside the containers; `DATA_PATH` on the host — see [docs/architecture.md](architecture.md) for the complete storage lifecycle). The table below is the backup-relevant summary — **regenerable** means a fresh crawl or an automatic rebuild recreates it with no permanent loss; **not regenerable** means, once it's gone, it's gone for good.

| File | Regenerable? | How |
|---|---|---|
| `index.bleve/` (the search index) | **Yes, fully** | The dataservice self-heals it automatically at startup if it's missing or corrupt, rebuilding from `assets.json` in minutes with no crawl needed — see "Index corruption" below. |
| `assets.json` — the asset list itself | **Mostly** | A fresh crawl of itch.io rebuilds it from scratch. |
| `assets.json` — the `FirstSeen` timestamp on each asset | **No** | `FirstSeen` is carried forward, id by id, from `firstseen.json` and the previous publish (`stampFirstSeen` in `cmd/dataservice/main.go`). A crawl run with neither to carry it forward from stamps *everything* it finds as newly arrived at that moment — permanently losing every asset's true arrival date. This is what powers `/new` and the Atom feed. |
| `firstseen.json` (id → first-seen map) | **No** | The memory of each asset's arrival date across crawls; an id missed by a crawl keeps its date until 6 consecutive crawls miss it. If it is lost or corrupt, the next crawl rebuilds it from `assets.json`'s `FirstSeen` values (a corrupt file is kept as `firstseen.json.corrupt-<unix>`). Losing it together with `assets.json` resets every arrival date. |
| `tags.json` (cached tag vocabulary) | **Yes** | Rediscovered automatically once `TAG_CACHE_MAX_AGE` (default 168h) elapses, or immediately if the file is simply missing. Costs several hundred extra itch.io requests to rebuild — a performance cost, not a data-loss risk. |
| `rates.json` (exchange-rate snapshot) | **Yes** | Refetched from the European Central Bank on every crawl; falls back to a baked-in table if unavailable. See [docs/dependencies.md](dependencies.md). |
| `gametags.json` (what each game's own page listed as tags) | **Yes, slowly** | Reread by the game details stage or `dataservice game-tags`: one request per indexed game, about 6.4 hours for the full set at four requests a second, in budgeted runs by default (ADR 0012). Until then the games carry the tags already in `assets.json`; nothing is lost from the published data, because the merged tags were written into `assets.json` and the index. A corrupt file is moved aside as `gametags.json.corrupt-<unix>` and read as empty; it never stops a publish. Worth backing up to avoid the rereading, not needed for correctness. |
| `catalog.db` (the full catalog scan: sitemap links, queue and page records) | **Yes, slowly** | Rebuilt by `dataservice catalog-scan`: about 2.6 million requests, 7.6 days at four a second (ADR 0017). A scan continues from what the file holds, so back it up to save the days: stop the scan first (`SIGTERM` saves what it read and releases the file; give the service a stop timeout of 180 seconds so the last save is not killed), then copy `catalog.db`. Start the scan again by hand: `-retry` is a one-time flag, and in an automatic restart it would put the same pages back in the queue every time. To take every scanned game off the site, run `catalog-publish -remove-scanned`, which keeps the choice in `scanned-games-removed` in the data directory; copy that file with the rest, or the next games publish after a restore adds the games back. A copy taken while the scan runs can be a moment out of date and, since bbolt locks the file while it is open, can wait for a save. Without the file, or with a damaged one, the next games publish keeps the scanned games already published and adds none; a catalog that yields under half as many scanned games as are published is not used either, and `catalog-publish` needs `-allow-fewer` to publish it. |
| `stats.json` (crawl coverage) | **Yes** | Rewritten every crawl; describes only the current publish, carries no history of its own. |
| `checkpoint.json` (in-progress crawl resume state) | **Transient by design** | Deleted automatically on every successful publish. A missing one just means the next crawl starts from zero instead of resuming a partial one — never worth backing up. |
| `history.json` (per-crawl record, up to ~2 years) | **No** | Append-only; nothing else recreates lost entries. |
| `traffic.json` (visitor traffic counters and the 90-day daily search ring) | **No** | Accumulated since counting began; nothing else recreates lost counts. |
| `tagcounts/` (one gzip file per ISO week: how many published listings carried each tag, up to 104 weeks) | **No** | Each week's counts describe what was served that week; nothing recreates a lost week, and a new publish adds only the current one. Nothing reads them yet, and an older build ignores the folder. A damaged file is moved aside as `<name>.corrupt-<unix>` and never stops a publish (ADR 0021). Roughly 0.2 to 0.4 MB a week, 20 to 40 MB for two years at a million listings. |
| `daily.json` (the marks and times of the daily newest-listing reads and the per-tag reads, [ADR 0018](architecture/decisions/0018-daily-new-listings.md)) | **Yes, at a cost** | Without it the next daily read has no marks and reads whole views (up to 200 pages each) again, and the weekly run rereads every game tag's newest view. Nothing is lost from the published data. Small; written often, so a copy is at most one read out of date. |

**In short: back up `assets.json`, `firstseen.json`, `tags.json`, `rates.json`, `stats.json`, `history.json`, and `traffic.json`, plus the `tagcounts/` folder (not regenerable, small), `daily.json` (to skip the whole-view rereads), and `gametags.json` to save rereading about 92,000 pages. Also `scanned-games-removed` if it exists, and `catalog.db` (see below). Skip `checkpoint.json` and `index.bleve/`.**

## Backup

### Backups are handled at the host level, outside this repository

Nothing in this repository — no cron job, script, or compose service — backs up `/data`; the operator manages backups at the host level instead. The manual procedure below is therefore not the primary backup: it exists for ad hoc snapshots, for example right before a risky change or upgrade, and as the reference for what is and isn't safe to copy while the stack runs.

### Is it safe to copy `/data` while the stack is running?

**Mostly yes, with one exception.** Every file in the "regenerable/not regenerable" table above except `index.bleve/` is written by `internal/storage`'s `writeAtomic`: a new version is written to a temporary file in the same directory, flushed to disk, and only then **renamed** into place. A rename is atomic — anyone reading the file at the same moment sees either the complete old version or the complete new one, never a half-written file. So copying `assets.json`, `history.json`, `traffic.json`, and the rest while the stack keeps running will never hand you a corrupted file.

What it *can* hand you is a set of files taken at slightly different moments relative to each other — a crawl publishes `index.bleve/`, then `assets.json`, then (moments later, as a separate step) `stats.json` and `history.json`. A backup taken in the middle of that sequence could pair a brand-new `assets.json` with the *previous* crawl's `history.json` entry. This is a few minutes of skew between files at the exact moment a crawl is publishing — not corruption, and given the default weekly crawl schedule, a narrow window to hit at all.

**`index.bleve/` is different, and is excluded from the backup below for exactly this reason.** Publishing a new index (`storage.PublishIndex` in `internal/storage/storage.go`) is a *three-step* rename dance across an entire directory tree (move the current index aside, move the new one into its place, delete the old one) — not one atomic operation the way a single file's rename is. A backup tool that reads the directory at the wrong instant mid-publish could see the published index briefly missing entirely. Since the index is fully regenerable from `assets.json` regardless (see "Index corruption" below), the simplest safe answer is: never back it up at all.

For a perfectly consistent snapshot with zero skew risk, stop the stack first (`docker compose --profile public down` — **not** `down -v`, see the warning below) before copying. For a routine, low-effort backup while the site stays up, copying live is safe against corruption and the skew risk is small in practice — just avoid treating a backup taken during an active crawl as more precise than it is.

### Manual backup procedure

Run this **on the Unraid host**, from any directory:

```
tar -czf /mnt/user/appdata/itchgrep/data-backup-$(date +%Y%m%d-%H%M).tar.gz \
  -C /mnt/user/appdata/itchgrep/data \
  assets.json firstseen.json tags.json rates.json stats.json history.json traffic.json gametags.json daily.json tagcounts
```

If `gametags.json` or `daily.json` does not exist yet (no game details run or daily read has finished), `tar` stops with an error; leave it out of the command until the file exists. Add `scanned-games-removed` if it exists.

This creates a single compressed archive containing the files and the `tagcounts/` folder worth keeping, named with the current date and time so successive backups don't overwrite each other. Adjust the first path (where the archive is written) if you have a dedicated backup location — see the note below.

**NOT TESTED** — this repository has never actually been backed up or restored end to end; the command above is derived directly from `internal/storage`'s file names and the atomicity analysis above, not verified against a live restore.

**Where to put the resulting archive** is not something this repository specifies — the operator's host-level backup arrangement is the primary copy of this data, so an ad hoc snapshot from this procedure only needs to live somewhere outside `/mnt/user/appdata/itchgrep/` (so it doesn't share fate with the files it protects) for as long as the risky change that prompted it is in flight.

### Should an ad hoc snapshot include `catalog.db`?

Yes, when a full catalog scan has run: it takes days to rebuild (see the table). But do not put it in the `tar` command above as it is. The scan holds the file with a lock and saves to it while it runs, so a plain copy can wait for a save or be a moment out of date. Take a consistent copy under a shared lock instead, the same way `scripts/offsite-backup.sh` does. Run this on the Unraid host (the data path is the bind mount used in production):

```
flock -s -w 60 /mnt/cache/appdata/itchgrep/data/catalog.db \
  cp --reflink=auto /mnt/cache/appdata/itchgrep/data/catalog.db /mnt/user/appdata/itchgrep/catalog-$(date +%Y%m%d).db
```

The scan cannot save while the lock is held, which is a few seconds for the copy. Put the copy outside `data/` (as above) so it does not share fate with the file it protects. The weekly off-site job below already keeps four compressed copies, so an ad hoc one is only needed right before a risky change.

### What a backup of this data needs to cover, and how often

Whatever backs up this directory — the operator's host-level arrangement is the primary one — the facts that matter when judging its coverage and schedule:

- `traffic.json` is rewritten every 5 minutes while the webserver runs (see [docs/observability.md](observability.md)) — some loss here is already an accepted trade-off even without any backup (a hard container kill loses up to 5 minutes of counts on its own), so anything daily or better fully covers it.
- `assets.json`'s `FirstSeen` data and `history.json` change **once per crawl** — weekly by default (`CRAWL_INTERVAL=168h`; see [docs/configuration.md](configuration.md) for overriding it). A backup at least once per crawl interval means an outage never costs more than one crawl's worth of arrival-date and history data.
- The files worth archiving are small JSON documents (a few megabytes for the whole catalog); `index.bleve/` is regenerable and safe to exclude entirely (see above).

## Off-site backup to Cloudflare R2

Every other copy of the data is in the same house as the server. `scripts/offsite-backup.sh` copies what cannot be rebuilt to an R2 bucket, so one copy survives the loss of the host. R2's free tier is 10 GB of storage, and the script stays under 9.5 GB (`MAX_TOTAL_BYTES`).

What it uploads, and where:

| Key in the bucket | Contents |
|---|---|
| `data/<name>.gz` | A gzip copy of each of `assets.json`, `firstseen.json`, `tags.json`, `rates.json`, `stats.json`, `history.json`, `traffic.json`, `daily.json`, `gametags.json`, and `scanned-games-removed`, when the file exists (a missing file is skipped, not an error). Each is overwritten every run. |
| `tagcounts/` | The weekly tag counts, as they are. Files are added, never deleted. |
| `catalog/catalog-YYYYMMDD.db.gz` | A consistent gzip copy of `catalog.db`, taken under a shared lock so the scan cannot save during the copy. One key a week. The last four are kept; fewer if four would not fit under the limit. |

It only adds and overwrites, except that it deletes the oldest catalog copies after the new one is uploaded and its size is checked. An empty or missing local folder never deletes what is already in the bucket. It does not stop the stack. It needs about twice the size of `catalog.db` in free space for a few minutes, in `STAGE_DIR`, and it empties that folder when it ends.

### Set it up (owner, once)

1. In the Cloudflare dashboard, go to **R2 object storage** and create a bucket, for example `itchgrep-backup`. Leave public access off.
2. Create an R2 API token: **R2 object storage > Manage API tokens > Create API token**, permission **Object Read & Write**, restricted to that one bucket. Copy the Access Key ID and Secret Access Key (the secret is shown once). Your account ID is on the R2 overview page.
3. Add four lines to the stack's `.env` on the host, next to `docker-compose.yml`:
   ```
   R2_ACCOUNT_ID=<account id>
   R2_ACCESS_KEY_ID=<access key id>
   R2_SECRET_ACCESS_KEY=<secret access key>
   R2_BUCKET=itchgrep-backup
   ```
   Compose ignores these keys (no service uses them), and the script never prints them. The file stays out of Git.
4. The script is in the checkout on the host after an update. Test it with a dry run, which checks the keys and the bucket and writes nothing:
   ```
   /mnt/user/appdata/itchgrep/src/scripts/offsite-backup.sh --dry-run
   ```
   Expect it to list the files it would upload and the catalog key, and to say `dry run done`. Then run it once without `--dry-run`. The first run uploads the whole catalog copy and takes as long as the upload does.
5. In the Unraid **User Scripts** plugin, add a script that runs the same command, scheduled weekly (custom cron `0 6 * * 1`, Monday 06:00), after the weekly publish has finished. Check `/mnt/user/appdata/itchgrep/data/history.json` or `/stats` for when the weekly publish usually ends.

Settings you may need to change are documented at the top of the script: `DATA_DIR` (default `/mnt/cache/appdata/itchgrep/data`, the path production uses), `ENV_FILE`, `STAGE_DIR`, `KEEP_CATALOGS`, and `MAX_TOTAL_BYTES`. The script pulls `rclone/rclone` pinned by digest and runs it with the data mounted read-only.

### Restore from R2

Use the same `R2_*` values and pinned image as the script. On the host, with the stack stopped (`docker compose --profile public down`, not `-v`):

1. Export the credentials for this shell only, and list the bucket to see what is there:
   ```
   export RCLONE_CONFIG_R2_TYPE=s3 RCLONE_CONFIG_R2_PROVIDER=Cloudflare RCLONE_CONFIG_R2_NO_CHECK_BUCKET=true
   export RCLONE_CONFIG_R2_ENDPOINT=https://<account id>.r2.cloudflarestorage.com
   export RCLONE_CONFIG_R2_ACCESS_KEY_ID=<access key id> RCLONE_CONFIG_R2_SECRET_ACCESS_KEY=<secret access key>
   RC="docker run --rm -e RCLONE_CONFIG_R2_TYPE -e RCLONE_CONFIG_R2_PROVIDER -e RCLONE_CONFIG_R2_NO_CHECK_BUCKET -e RCLONE_CONFIG_R2_ENDPOINT -e RCLONE_CONFIG_R2_ACCESS_KEY_ID -e RCLONE_CONFIG_R2_SECRET_ACCESS_KEY -v /mnt/user/appdata/itchgrep/restore:/restore docker.io/rclone/rclone:1.76.1@sha256:4210019c0fae52884a114ea46cff9430ebe50adab4a093a10ee95941e7203417"
   mkdir -p /mnt/user/appdata/itchgrep/restore
   $RC lsf -R r2:itchgrep-backup
   ```
2. Download everything into a scratch folder, not straight into `data/`:
   ```
   $RC copy r2:itchgrep-backup /restore
   ```
3. Unpack the JSON files and the newest catalog copy into the data directory. Each file in `restore/data/` is `<name>.gz`:
   ```
   cd /mnt/user/appdata/itchgrep/restore
   for f in data/*.gz; do gzip -dc "$f" > "/mnt/cache/appdata/itchgrep/data/$(basename "${f%.gz}")"; done
   cp -a tagcounts /mnt/cache/appdata/itchgrep/data/
   gzip -dc "catalog/$(ls catalog | sort | tail -n 1)" > /mnt/cache/appdata/itchgrep/data/catalog.db
   ```
   Skip the last line if you do not want the scan back, and use an older file from `catalog/` if the newest is damaged (`gzip -t` checks each).
4. Continue at step 4 of "Restore" below (fix ownership with `chown -R 65532:65532`, start the stack, wait for the index rebuild, verify). The index is rebuilt from `assets.json`, so it is not in the bucket.
5. Delete the scratch folder: `rm -rf /mnt/user/appdata/itchgrep/restore`.

**NOT TESTED against R2.** The script was run against a local S3 server (`rclone serve s3` on loopback) with a fixture data folder: a dry run, a full run, pruning down to four catalog copies, the size ceiling, and a byte-for-byte check that the uploaded catalog copy decompresses to the original. It has not been run against a real R2 bucket, and the restore commands above have not been run at all.

## Restore

Follow these steps **on the Unraid host**, in order, assuming you have a backup archive from the procedure above.

1. **Stop the stack.** From the repository checkout (for example, `/mnt/user/appdata/itchgrep/src`):
   ```
   docker compose --profile public down
   ```
   Expect the command to print each container stopping and being removed. This does **not** delete the data volume — only the containers.

2. **Confirm the data path is what you expect to restore into.**
   ```
   ls /mnt/user/appdata/itchgrep/data
   ```
   If this already contains files you want to keep, back those up separately first — the next step overwrites anything with the same name.

3. **Extract the backup archive into the data directory:**
   ```
   tar -xzf /path/to/your/data-backup-YYYYMMDD-HHMM.tar.gz -C /mnt/user/appdata/itchgrep/data
   ```

4. **Fix ownership.** Both containers run as uid `65532` (a non-root user baked into the distroless base image — see [ADR 0006](architecture/decisions/0006-distroless-nonroot-digest-pinned.md)), and a bind-mounted data path is never automatically `chown`'d by Docker:
   ```
   chown -R 65532:65532 /mnt/user/appdata/itchgrep/data
   ```
   Skipping this step is not a degraded mode — neither container can write to `/data`, so the containers start and the webserver reports healthy, but the crawl refuses to run and the site stays on `503` (`/readyz` answers `503 no data`).

5. **Start the stack:**
   ```
   docker compose --profile public up -d
   ```

6. **Watch for the automatic index rebuild.** Because the backup deliberately excludes `index.bleve/`, the dataservice will find no usable index on this fresh restore and rebuild one from `assets.json` on its own — no action needed from you. Watch its logs for confirmation:
   ```
   docker logs -f itchgrep-dataservice
   ```
   Expect a line like `Published index is unusable (...); rebuilding as scorch from assets.json`, followed within a few minutes by `Self-heal rebuild complete`.

   The rebuild also writes `index.bleve/listings.dat`, the file the webserver reads listing text from, with the same random build id as the index. If you restore `assets.json` by hand into a running stack (without restoring the index with it), the index and `listings.dat` no longer describe that `assets.json`: run `rebuild-index` afterward (see "Index corruption" below), or the webserver serves the old listings. The dataservice's scheduled check rebuilds a missing, damaged, or mismatched `listings.dat` by itself, but it cannot know that an `assets.json` you replaced is newer than the index.

7. **Verify.**
   - `curl http://127.0.0.1:62686/healthz` from the host should return `ok`.
   - Open `/stats` in a browser and confirm the crawl history and traffic counters look like what you expected to restore, not empty.
   - Open `/new` and confirm it shows a spread of arrival dates, not everything dated "today" — that would indicate the `FirstSeen` data didn't actually restore.

**NOT TESTED** — steps 1–7 are the logical restore sequence derived from reading `docker-compose.yml`, `cmd/dataservice/selfheal.go`, and the Dockerfiles' ownership comments; they have not been exercised against a real backup archive in this environment.

## Full-host-loss recovery

If the Unraid host itself is destroyed or unavailable, and you're rebuilding on new hardware (or any other Docker host):

1. Provision the new host with Docker and Docker Compose installed. Out of scope for this document.
2. Recreate the three appdata directories. Either run `scripts/bootstrap-host.sh` after cloning the repo (step 3 below gets you the script), or create them by hand first:
   ```
   mkdir -p /mnt/user/appdata/itchgrep/{src,logs,data}
   ```
3. Clone the repository. The Unraid host has no native `git`, so this uses the `alpine/git` Docker image the same way `scripts/update.sh` does (which pins the image in its `GIT_IMAGE` line; the short name below is for readability) — see [docs/infrastructure.md](infrastructure.md):
   ```
   docker run --rm -v /mnt/user/appdata/itchgrep/src:/git alpine/git clone https://github.com/SkilledAlpaca/itchgrep.git /git
   ```
4. Reconstruct `.env` in the `src/` directory, starting from `cp
   .env.example .env`. See [docs/configuration.md](configuration.md) for the
   complete variable list and their defaults. The four values a public
   production deployment needs — matching
   [docs/deployment.md](deployment.md#write-the-production-env-file)'s
   table exactly — are:
   - `CLOUDFLARE_TUNNEL_TOKEN` — **re-obtained**, from the Cloudflare
     dashboard; see "Credential loss" below for where and how.
   - `COMPOSE_PROJECT_NAME=itchgrep` — **re-obtained** as a fact, not a
     secret: the operator reports this is pinned in production, so set it
     explicitly so the network, the `cloudflared` container name, and any
     named volume match what this document's commands expect (the webserver
     and dataservice container names are pinned independently). See
     [docs/infrastructure.md](infrastructure.md).
   - `DATA_PATH` — a host path; set to `/mnt/user/appdata/itchgrep/data` to
     match `scripts/bootstrap-host.sh`'s layout.
   - `TRUST_PROXY_HEADERS=true` — **not** re-obtained from anywhere, but
     must be set explicitly: it defaults to `false`, and a rebuilt host
     behind the tunnel with this left at its default logs and rate-limits
     every visitor as the single `cloudflared` container address instead of
     their own. See [docs/configuration.md](configuration.md#trust_proxy_headers).
   Everything else in `.env.example`, including `TRUSTED_PROXY_CIDRS`, ships
   with a workable default and does not need to be sourced from anywhere
   external. `LOG_EXPORT_DIR` is not part of `.env` at all — see step 6
   below.
5. Restore the latest data backup into the freshly created `data/` directory — follow the RESTORE procedure above (steps 3–4 specifically: extract, then `chown -R 65532:65532`).
6. Install the log follower as an Unraid User Scripts entry (`itchgrep-log-export`, "At Startup of Array," background-only) — see [docs/deployment.md](deployment.md) for the exact steps. If you want logs written somewhere other than the default `/mnt/user/appdata/itchgrep/logs`, set `LOG_EXPORT_DIR` in that User Scripts entry's own environment, not in `.env` — `scripts/export-logs.sh` runs outside Docker Compose entirely, so `.env` has no effect on it. See [docs/configuration.md](configuration.md#log_export_dir).
7. Bring up the stack:
   ```
   docker compose --profile public up -d --build
   ```
8. Verify per the RESTORE procedure's step 7 above.

**If no backup exists at all,** the stack still recovers on its own with zero manual data intervention — the dataservice starts a full crawl unconditionally the moment it finds no published index (see `scheduleCrawls` in `cmd/dataservice/main.go`). What you permanently lose in that case: every asset's true `FirstSeen` date (everything will show as arriving the moment the fresh crawl publishes), the entire `history.json` crawl record, and every `traffic.json` visitor count ever accumulated. This is the concrete cost of having no backup at all, and the reason even an infrequent one is worth keeping.

**NOT TESTED, end to end.** No rebuild-from-scratch has been rehearsed against this host. Every step above is derived from reading `scripts/bootstrap-host.sh`, `scripts/update.sh`, `docker-compose.yml`, and `cmd/dataservice/main.go`'s `scheduleCrawls`, not from a live exercise.

## Credential loss

### GitHub account access

The operator reports the project is hosted under the `SkilledAlpaca` GitHub organization/account. Losing access to it blocks pulling new code (`scripts/update.sh`'s pull step) and CI, and makes the security-contact link in `security.txt` and the crawler's `User-Agent` (both pointing at this repo's issue tracker) unreachable to fix. The already-running production stack is unaffected until the next deploy is needed. Who else has admin access, and the account's own 2FA recovery setup, are not verifiable from this repository — see [docs/open-questions.md](open-questions.md).

### Cloudflare account access

Losing this blocks DNS for `itchgrep.com` and the tunnel entirely — the public site goes down the moment the existing `cloudflared` connection drops for any reason (a container restart, a host reboot) and can't reconnect. Account recovery details are not verifiable from this repository — see [docs/open-questions.md](open-questions.md).

### Rotating the Cloudflare Tunnel token

Per Cloudflare's own published documentation (current as of 2026 — Cloudflare moved tunnel management from the separate "Zero Trust" dashboard into the main Cloudflare dashboard in a February 2026 change, so confirm the exact current menu path yourself, since dashboards do get reorganized):

1. In the Cloudflare dashboard, go to **Networking > Tunnels**.
2. Select the itchgrep tunnel.
3. Choose **Rotate token**.
4. Copy the new token shown.

After rotating, the *old* token immediately stops being able to establish new connections, but an already-connected `cloudflared` keeps running on its existing connection until it's restarted — so rotating the token doesn't cause an immediate outage, but the new token must be deployed before the next restart or the tunnel won't reconnect.

To deploy the new token to this stack:

1. On the host, edit the production `.env` file (in the repository checkout directory, next to `docker-compose.yml`) and set `CLOUDFLARE_TUNNEL_TOKEN` to the new value. `.env` is gitignored — this is a host-local edit, never committed.
2. Recreate the `cloudflared` container so it picks up the new value:
   ```
   docker compose --profile public up -d --no-deps cloudflared
   ```
3. Confirm the tunnel shows as connected in the Cloudflare dashboard.

**Rotate immediately if the token is ever exposed.** The token is a credential, and the operator reports it is also visible to anyone who can run `docker inspect` on the host (it appears in the container's environment) — so host access effectively grants tunnel access too.

**NOT TESTED** against this specific deployment. The rotation procedure above is Cloudflare's own general documentation, not something exercised against this project's tunnel.

## `docker compose down -v` destroys unregenerable data

**Never run `docker compose down -v` as a casual reset.** The `-v` flag deletes the named Docker volume outright — and if you're running on the default named volume (`itchgrep-data`, used whenever `DATA_PATH` isn't set), that command permanently destroys `history.json`, `traffic.json`, and every asset's `FirstSeen` stamp, with **no self-heal path back** — those are exactly the three things this document classifies as not regenerable, above.

`docker compose down` (no `-v`) is safe: it stops and removes the containers only, leaving the volume — and everything in it — untouched.

If you've set `DATA_PATH` to a host bind-mount instead of the named volume (production does this — see [docs/configuration.md](configuration.md)), `-v` doesn't touch it at all, since a bind mount is a plain host directory, not a Docker-managed volume. But a bare `rm -rf` on that host path is equally destructive and just as unrecoverable without a backup.

## Rebuilding the index without a crawl

An upgrade that changes how documents are built (the one that made each game's genre one of its tags is the example) leaves the published index and `assets.json` as the old build wrote them. The webserver reads genres from `assets.json` as tags either way, but the index only gets them when it is rebuilt. A crawl does that on its next run; this does it now, from the data already on disk, with no request to itch.io:

1. Stop the crawler, which is not required (every writer takes the publish lock, so a rebuild waits for a publish in flight and a publish waits for it) but keeps the rebuild from queueing behind a crawl's publish: `docker compose --profile public stop dataservice`
2. Run the rebuild: `docker compose --profile public run --rm --no-deps dataservice /dataservice rebuild-index`
3. Start it again: `docker compose --profile public start dataservice`

The command rebuilds the index from `assets.json` and `rates.json`, publishes it, then rewrites `assets.json` (with each game's genre among its tags) last, which is what makes a running webserver reload. It takes minutes on the full dataset, the webserver keeps serving the old data meanwhile, and running it again changes nothing. It exits with an error if nothing is published in the data directory, or if the publish lock stays held for 30 minutes by another process (the error names the holder and nothing was changed). A leftover `index.bleve.staging` from a killed run is removed by the next run and by the next dataservice start.

The rebuild, like every publish, streams the list through temporary files in `publish-tmp/` under the data directory ([ADR 0015](architecture/decisions/0015-publishes-stream-through-temporary-files.md)): it needs about 5 GB of free disk space on the full dataset (the temporary files, the new index and `listings.dat`, and the new `assets.json` all exist beside the old ones until it ends) and under 1 GB of anonymous memory, and it refuses with a "not enough free disk space" error, before it changes anything published, when the volume has less. It checks again after the index is built and before it is published, so a disk that filled meanwhile stops it with the old data still online and no marker left. If the disk is full, free space and run it again; the automatic repairs of the `index-stale` marker and of `listings.dat` do not count a refusal for lack of space as one of their attempts, so they run again by themselves once there is room. A killed run leaves its folder in `publish-tmp/`; the next dataservice start and the next publish lock remove it, and never the folder of a run that is still going, so you can also delete the folder by hand when no dataservice is running.

## Index corruption

**This is normally self-correcting, with no downtime.** `cmd/dataservice/selfheal.go`'s `selfHealIndexFormat` runs once, automatically, every time the dataservice starts, before it schedules any crawl. It tries to open the published index the same way the webserver does; if that fails — a wrong-format index left over from an old bleve version, or a half-written directory from a crash mid-publish — it (or an open that panics, which bbolt does on some structural damage) rebuilds a fresh index from `assets.json` in minutes, with **no recrawl of itch.io needed**. The webserver keeps serving the previous (stale but working) index the entire time this runs, and swaps to the new one automatically once it's published. The same repair runs when the `index-stale` marker file is present: every publish that writes both the index and `assets.json` leaves it before the first write and removes it after the last, so a process killed between the two writes is repaired on the next start. The repair is tried at most three times (at starts, and from a check every 30 seconds while the service runs); after that the marker is dropped with an error in `crawler.log` and the next crawl replaces both files. The webserver leaves the same marker when opening the index panics, which locks the file inside its own process so the dataservice cannot see the damage by opening it; the marker names that file and is dropped if a publish has replaced it. A repair of a marked index publishes the index and then rewrites `assets.json`, as `rebuild-index` does, so a running webserver reloads without a restart. It waits while a crawl, a games publish or a game details rebuild is running, and the crawl time shown as "Last index" does not change.

Watch for this pair of log lines in `crawler.log` (see [docs/observability.md](observability.md)):

```
Published index is unusable (<reason>); rebuilding as scorch from assets.json - this takes minutes, the webserver keeps serving the old data meanwhile
Self-heal rebuild complete
```

**Manual fallback,** if you ever want to force this deliberately (for example, to test it, or if you suspect an index problem the automatic check somehow isn't catching):

1. Stop the stack: `docker compose --profile public down` (not `-v`).
2. Delete the index directory from the data path: `rm -rf /mnt/user/appdata/itchgrep/data/index.bleve`
3. Restart: `docker compose --profile public up -d`
4. The dataservice will find no openable index on its next startup and run the exact same automatic rebuild described above.

This is the same code path the automatic self-heal already exercises on a genuinely corrupt index — forcing it manually is deliberately no different.
