# Deployment

This document is the path from a bare Unraid host to a running, publicly
reachable itchgrep, and the update runbook for every deploy after the first.
It assumes the reader has completed [docs/getting-started.md](getting-started.md)
and understands what the two services do; it does not repeat that here.

Production facts referenced throughout this document:

- Host: Unraid.
- Checkout: `/mnt/user/appdata/itchgrep/src`
- Data: `/mnt/user/appdata/itchgrep/data`
- Exported logs: `/mnt/user/appdata/itchgrep/logs`

For the system design behind these choices, see
[docs/architecture.md](architecture.md). For the Cloudflare-side setup (DNS,
[creating the tunnel itself](infrastructure.md#creating-the-tunnel), WAF
rules), see [docs/infrastructure.md](infrastructure.md) — this document only
covers what runs the containers.

## Prerequisites

### The host has no `git` binary

Every Git operation on the host runs through a throwaway `alpine/git`
container instead of an installed `git` command. `-c safe.directory=/git` is
required because Git refuses to operate on a repository it doesn't own by
default, and the repository's on-disk owner (whatever user created it) will
rarely match the user Git runs as inside that container. The commands in this document write the image as a bare `alpine/git` for readability; `scripts/update.sh` pins the image by tag and digest in its `GIT_IMAGE` line, so use that reference if you want the exact same image.

### Create the base and checkout directories by hand

`scripts/bootstrap-host.sh` lives inside this repository, so it isn't
available yet on a bare host — the checkout has to exist before it can be
run. Create just enough by hand to clone into:

COMMAND:
```
mkdir -p /mnt/user/appdata/itchgrep
mkdir -p /mnt/user/appdata/itchgrep/src
```
Purpose: Creates the base directory and the empty `src/` the clone step
below populates.
When to use: Once, before the very first deploy on a new host.
Prerequisites: Shell access to the Unraid host (its own **Terminal** icon
in the web UI, or SSH).
Expected result: No output; `ls /mnt/user/appdata/itchgrep` shows an empty
`src/` directory.
Common failures: `Permission denied` means the shell you're running this
from doesn't have write access to `/mnt/user/appdata` — check you're on the
Unraid host itself, not a remote machine.
How to undo or recover: `rm -r /mnt/user/appdata/itchgrep` to remove
everything created so far and start over; nothing else has been created yet.

### Clone the repository into `src/`

COMMAND: `docker run --rm -v /mnt/user/appdata/itchgrep/src:/git alpine/git -c safe.directory=/git clone https://github.com/SkilledAlpaca/itchgrep.git .`
Purpose: Populates the empty `src/` directory with the repository, using a
throwaway container instead of a host-installed `git`.
When to use: Once, on first deploy only — every deploy after this one uses
`scripts/update.sh`'s pull instead (see below).
Prerequisites: `src/` exists and is empty (from the step above);
Docker installed on the host (Unraid ships it).
Expected result: A `Cloning into '.'...` progress message, then the prompt
returns with no error; `ls /mnt/user/appdata/itchgrep/src` shows the
repository's files, including `docker-compose.yml`.
Common failures: `fatal: destination path '.' already exists and is not an
empty directory` means `src/` already has something in it — either a
previous partial clone (delete its contents and retry) or you're re-running
this on an already-deployed host (use the update flow instead).
How to undo or recover: Delete everything under `src/` and retry.

### Bootstrap the remaining host directories

COMMAND: `BASE_PATH=/mnt/user/appdata/itchgrep scripts/bootstrap-host.sh`,
run from the freshly cloned checkout (or `scripts/bootstrap-host.sh` alone —
it defaults `BASE_PATH` to `/mnt/user/appdata/itchgrep` already)
Purpose: Creates `logs/` and `data/` under `BASE_PATH` (`src/` already
exists from the step above, so it's reported as already existing rather than
created again), and — when run as root, which the Unraid Terminal is —
`chown`s `data/` to `65532:65532` so the container images (which run as that
uid) can write to it.
When to use: Once, right after the clone, before the first `docker compose
up`. Idempotent — safe to re-run any time after that too (for example, after
restoring an Unraid appdata backup, or to double-check a manual setup).
Prerequisites: The clone above completed, so the script exists at
`/mnt/user/appdata/itchgrep/src/scripts/bootstrap-host.sh`.
Expected result:
```
bootstrap-host: already exists: /mnt/user/appdata/itchgrep/src
bootstrap-host: created: /mnt/user/appdata/itchgrep/logs
bootstrap-host: created: /mnt/user/appdata/itchgrep/data
bootstrap-host: chowned /mnt/user/appdata/itchgrep/data to 65532:65532
bootstrap-host: done
```
On a re-run, the first three lines instead read `already exists: ...`.
Common failures: `Permission denied` means the shell you're running this
from doesn't have write access to `/mnt/user/appdata` — check you're on the
Unraid host itself, not a remote machine. A `WARNING: not running as root,
skipped chown` line means the script wasn't run as root — see "The one-time
ownership fix for `data/`" below for the manual command it would have run.
How to undo or recover: `rm -r` `logs/` or `data/` to remove them; the
`chown` is always safe to re-run.

### Write the production `.env` file

Create `/mnt/user/appdata/itchgrep/src/.env` (copy `.env.example` as a
starting point — `cp .env.example .env` from inside `src/`). At minimum, a
public production deployment needs:

| Variable | Example value | Why it's required here |
| --- | --- | --- |
| `COMPOSE_PROJECT_NAME` | `itchgrep` | Pins the Compose project name. Without it, running `docker compose` from a directory not literally named `itchgrep` (this checkout lives in `src/`) creates a differently named, independent stack instead of managing the existing one — see [docs/troubleshooting.md](troubleshooting.md) for exactly what that failure looks like. |
| `DATA_PATH` | `/mnt/user/appdata/itchgrep/data` | Points the shared data volume at the host directory `bootstrap-host.sh` created, instead of the named Docker volume `itchgrep-data`. |
| `CLOUDFLARE_TUNNEL_TOKEN` | *(secret — see [Creating the tunnel](infrastructure.md#creating-the-tunnel))* | Required only if deploying with `--profile public` (see below); without it `cloudflared` starts and immediately exits. |
| `TRUST_PROXY_HEADERS` | `true` | Required alongside the tunnel token — tells the webserver to read the visitor's real address from Cloudflare's headers instead of treating every request as coming from the tunnel container. |

Every variable here — its exact format, default, and what happens if it's
missing or wrong — is documented once, in
[docs/configuration.md](configuration.md); this table only says which ones a
production deploy actually needs to set. Tuning variables
(`CRAWL_INTERVAL`, `SCRAPE_RPS`, `COVERAGE_FLOOR`, and the rest) have working
defaults and don't need to be in this file unless you're deliberately
changing them.

**`.env` is never committed** — it's excluded by `.gitignore`, and pulling
the latest source (the update flow below) never touches it.

### The one-time ownership fix for `data/`

Both container images run their process as uid `65532` (a non-root user
baked into the `distroless:nonroot` base image — see `Dockerfile.webserver`
and `Dockerfile.dataservice`). Docker only sets ownership automatically for
a *named* Docker volume; a bind-mounted host path like `DATA_PATH` above is
never `chown`'d for you.

**On a first deploy that followed the steps above, this is already done** —
`scripts/bootstrap-host.sh` runs this same command automatically when it's
run as root (the normal case on Unraid). The command below is what it ran;
keep it for two cases: `bootstrap-host.sh` warned it wasn't running as root
and skipped the step, or you're upgrading an older deployment that predates
the switch to this non-root image and never had `bootstrap-host.sh` chown
its `data/` at all.

COMMAND: `chown -R 65532:65532 /mnt/user/appdata/itchgrep/data`
Purpose: Gives the container process permission to create and open
`index.bleve/`, `assets.json`, and everything else it writes to `data/`.
When to use: Once, before the very first `docker compose up` against this
`DATA_PATH`, if `bootstrap-host.sh` didn't already do it. Also required
again after upgrading an older deployment that predates the switch to this
non-root image — check [docs/troubleshooting.md](troubleshooting.md) if a
previously working deployment suddenly can't write to `/data` after an
update.
Prerequisites: The `data/` directory exists (from the bootstrap step).
Expected result: No output; `ls -ln /mnt/user/appdata/itchgrep/data` shows
`65532 65532` as the owner and group of its contents (once the containers
have written something).
Common failures: `Permission denied` running `chown` itself means you're
not running as a user with rights over `/mnt/user/appdata` — use the
Unraid host's own root shell.
How to undo or recover: Not destructive — re-running it is always safe.
Skipping it is not a degraded mode: both services fail to write anything at
all, and the webserver can never take the search index's lock file, so it
never serves real data.

## First deploy vs. update

**First deploy** is everything above, plus bringing the stack up for the
first time:

COMMAND: `cd /mnt/user/appdata/itchgrep/src && docker compose --profile public up -d --build`
Purpose: Builds both service images from source and starts the full
production stack — `dataservice`, `webserver`, `webserver-standby`, and
`cloudflared` — detached (`-d`, so it keeps running after the terminal
closes).
When to use: Once, after every prerequisite above is in place.
Prerequisites: All of the "Prerequisites" steps above completed, in order.
Expected result: Build output for both images, then
`Container itchgrep-webserver  Started` (and similarly for the other
services). The dataservice begins a full crawl immediately, since no data
has ever been published on this volume — expect several hours before
the site shows real results; see "Verification" below for what to check in
the meantime.
Common failures: `Pool overlaps with other one on this address space`, a
container-name conflict, or `Bind for 127.0.0.1:62685 failed: port is already
allocated` — see
[docs/troubleshooting.md](troubleshooting.md#compose-says-port-already-in-use-or-the-network-pool-overlaps);
all three usually mean `COMPOSE_PROJECT_NAME` is missing.
How to undo or recover: `docker compose --profile public down` stops
everything without deleting data.

### Reading the game pages by hand

`dataservice game-tags` runs the game details stage alone against the published data and exits, like `rebuild-index`. Use it for a trial or to read the whole backlog at once. Both commands, the service's publishes and its stage's rebuild take the publish lock (`publish.lock` in the data directory), so they can run beside each other: one waits up to 30 minutes for another's build and publish, and then fails naming it, having changed nothing.

COMMAND: `docker compose --profile public run --rm --no-deps dataservice /dataservice game-tags -limit 300`
Purpose: Reads at most 300 game pages (a trial), saves the readings, then rebuilds and republishes the index once if any were read.
When to use: Before the first full run, to see the log lines and the effect; add `-no-rebuild` to keep the readings without republishing.
Expected result: `Game details: reading 300 pages ...`, then `Game details finished: 300 pages, ...`, a rebuild, and `game-tags: done`.

COMMAND: `docker compose --profile public run --rm --no-deps dataservice /dataservice game-tags`
Purpose: Reads every indexed game that has no current reading, then republishes once. Ignores `GAME_TAGS_MAX_PAGES`.
When to use: To finish the backlog in one run, about 12.8 hours at 2 requests a second and 6.4 at 4.

To stop it, send `SIGINT` or `SIGTERM` (Ctrl-C, `docker stop`): it saves what it read and exits without rebuilding. Run the same command again to resume; games already read are not read again. A lock file (`gametags.lock`) keeps two runs from overlapping. The command does not see a crawl in the running service, so do not run it while a crawl is in its publish steps; the scheduled stage yields to crawls, the manual command does not.

**Every deploy after the first** uses `scripts/update.sh`, which encodes the
same pull-rebuild-verify sequence every time instead of relying on an
operator to remember the right order by hand. Read the script itself
(`scripts/update.sh`) for the exact commands it runs — this section
describes what it does and what to expect, not a copy of its logic.

COMMAND: `scripts/update.sh`
Purpose: Pulls the latest `main` branch, rebuilds both images, restarts the
stack, and waits for the webserver to report healthy — or prints rollback
guidance if it doesn't.
When to use: For every deploy after the first, whenever there's a new
commit on `main` you want running in production.
Prerequisites: Run from the checkout directory
(`/mnt/user/appdata/itchgrep/src`), which the script itself confirms in its
first line of output. The production `.env` from the previous section
already in place — this script doesn't touch it.
Expected result:
```
update: checking out directory is /mnt/user/appdata/itchgrep/src
update: pulling latest main...
...
update: building the images...
...
update: replacing itchgrep-webserver while the standby serves...
...
update: waiting up to 90s for itchgrep-webserver to report healthy...
update: itchgrep-webserver is healthy
update: updating the standby and the other services...
...
update: running image creation timestamps:
  itchgrep-webserver: image created 2026-...
  itchgrep-webserver-standby: image created 2026-...
  itchgrep-dataservice: image created 2026-...
  itchgrep-cloudflared-1: image created 2026-...
update: done
```
Four lines, not two — the loop iterates every container `docker compose
--profile public ps -q` returns, which includes the standby and `cloudflared`
alongside the two application services. No leading slash on any of the names: the script
strips it (`sed 's#^/##'`) before printing. The trailing image-creation
timestamps are worth actually reading, not just glancing past — they're how
you confirm the stack is running images that were *just built*, not stale
ones left over from a build that silently no-opped.
Common failures: If the webserver doesn't report healthy within 90 seconds,
the script exits non-zero and prints rollback guidance directly to your
terminal (find the previous commit, check it out via the same `alpine/git`
container pattern, rebuild). See "Rollback" below.
How to undo or recover: See "Rollback" below if it fails; if it succeeds
but something is still wrong, see
[docs/troubleshooting.md](troubleshooting.md) or
[docs/disaster-recovery.md](disaster-recovery.md) for data-loss scenarios.

**What visitors see during an update.** The script replaces `webserver` alone
first. On the stop signal the old `webserver` answers `/healthz` with 503 for 2
seconds while it still serves pages, then closes; `webserver-standby`, which
has been holding the same data loaded, sees that within a quarter of a second
and opens its port 8080 for the name `webserver` that `cloudflared` connects
to. When the new `webserver` is healthy (it loads its data before it
listens), the script updates everything else, the standby included. If the new
`webserver` never gets healthy, the script stops there and the old standby
keeps serving. Three things to know:

- Don't update with a single `docker compose --profile public up -d --build`.
  It stops `webserver` and the standby together before it starts either, so
  the site is down until one has loaded its data: about 6 to 10 seconds when it
  was measured on 2026-12-29, and longer with a larger index.
- A `webserver` that is killed instead of stopped (an out-of-memory kill, a
  host crash) is covered after about a second, not at once: nothing answers
  the standby's probe, so it waits out the probe's 1-second timeout.
- A standby needs its own data load after every update and every publish. It
  does not open until its data is loaded, and `docker logs
  itchgrep-webserver-standby` says when it opens (`opened the public port`)
  and closes (`closing the public port`). Its few requests are not counted on
  the Stats page and are not in the exported logs.

See [ADR 0013](architecture/decisions/0013-standby-web-server.md).

**The build is mandatory, on the first deploy and on every update.** Plain `docker compose up
-d`, without it, happily leaves a stale image running if the image tag
hasn't changed — silently undoing whatever the `git pull` just fetched.

## The `--profile public` distinction

`docker-compose.yml` defines the `cloudflared` container under an opt-in
Compose **profile** named `public` — a Compose feature that excludes a
service from the stack unless its profile is explicitly requested. This
means:

- **`docker compose up -d --build`** (no `--profile public`) starts only
  `dataservice` and `webserver` (no standby: nothing connects to the shared
  name without `cloudflared`). Nothing is reachable from outside the
  host; only `http://127.0.0.1:62685` (dataservice, loopback-only — see the
  warning below) and `http://127.0.0.1:62686` (webserver) work, and only from
  the host itself: both ports are bound to loopback.
- **`docker compose --profile public up -d --build`** (the
  first-deploy command above) additionally starts
  `webserver-standby` and `cloudflared`, which dials out to Cloudflare and makes the site reachable
  at the public hostname configured in the Cloudflare dashboard (see
  [docs/infrastructure.md](infrastructure.md)).

Every command in this document uses `--profile public`, because production
is always meant to be publicly reachable. If you ever need to take the
public site down while leaving the origin running locally (for host
maintenance, for instance), `docker compose stop cloudflared` does that
without touching the other services.

**Never route a public hostname at the dataservice.** Its
`/trigger-fetch` endpoint takes no authentication by design — it's protected
by network position (bound to `127.0.0.1:62685`, reachable only from the
host itself), not a credential. A public route to it, on any port, hands
anyone a button that starts a multi-hour crawl.

## Verification

After either a first deploy or an update, confirm the stack is actually
healthy before considering the deploy done:

COMMAND: `docker inspect -f '{{.State.Health.Status}}' itchgrep-webserver`
Purpose: Reads the webserver container's Docker healthcheck state directly
— the same state `scripts/update.sh` polls automatically.
When to use: Any time you want to check the webserver's health outside of
running a full update.
Prerequisites: The stack is running (`docker compose ps` shows
`itchgrep-webserver`).
Expected result: `healthy`. Immediately after a restart it briefly reads
`starting` (the healthcheck's 30-second `start_period`); anything other
than `healthy` after that grace period needs investigating — see
[docs/troubleshooting.md](troubleshooting.md).
Common failures: `Error: No such object: itchgrep-webserver` means the
container isn't running at all — check `docker compose ps` and the
container's logs.
How to undo or recover: Not applicable — this is a read-only check.

COMMAND: `curl -o /dev/null -s -w "%{http_code}\n" http://127.0.0.1:62686/healthz`
Purpose: Confirms the webserver actually answers HTTP requests on its
published port, from the host itself — independent of Docker's own
healthcheck bookkeeping.
When to use: As a second, independent check alongside the healthcheck
state above, or when troubleshooting a container Docker reports healthy
but that still seems unreachable from outside.
Prerequisites: The stack is running.
Expected result: `200`.
Common failures: Connection refused means the container isn't up or isn't
bound to that port — check `docker compose ps`. A `503` means the
webserver is up but has no data loaded yet — expected right after a first
deploy, before the initial crawl publishes; see
[docs/troubleshooting.md](troubleshooting.md) to tell that apart from a
genuinely broken index.
How to undo or recover: Not applicable — this is a read-only check.

COMMAND: `docker inspect -f '{{.HostConfig.Memory}} {{.HostConfig.PidsLimit}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}}' itchgrep-webserver`
Purpose: Confirms the container is running with the limits and hardening
`docker-compose.yml` asks for, which an old container from before they were
added does not have.
When to use: After the first deploy that brings in the container limits, and
whenever you suspect a service is running unconstrained.
Prerequisites: The stack is running.
Expected result: `2147483648 512 true [ALL] [no-new-privileges:true]` for the
webserver with default settings; `3221225472` for `itchgrep-dataservice`. A
`0` memory value or `false` means the container was not recreated: run
`docker compose up -d` again so Compose recreates it with the new settings.
Common failures: A different memory value means `WEBSERVER_MEM_LIMIT` or
`DATASERVICE_MEM_LIMIT` is set in `.env`.
How to undo or recover: Not applicable — this is a read-only check.

Finally, load the public hostname in a browser (or `curl -I
https://itchgrep.com/`) to confirm the tunnel itself is routing traffic —
this exercises the full path (Cloudflare → `cloudflared` → `webserver`)
that the two checks above don't cover on their own. If the loopback checks
pass but the public site doesn't load, the problem is in the tunnel, not
the origin — see
[docs/troubleshooting.md](troubleshooting.md)'s "site unreachable publicly
but fine on loopback" section.

### Purging the edge cache after a deploy

A deploy changes the pages without publishing data, so Cloudflare keeps serving
the previous release's pages until their edge lifetime (`EDGE_TTL_SECONDS`, one
hour by default) ends. After a deploy, rollback or data restore, once the
webserver reports healthy, the gate purges the cache:

COMMAND: `docker compose --profile public run --rm --no-deps dataservice /dataservice purge-cache`
Purpose: Asks Cloudflare to drop everything it holds for the zone, at once.
`run` replaces the image's `CMD` (`/dataservice`) with the command given, so
the container runs `/dataservice purge-cache`; `--no-deps` keeps it from
starting or restarting anything else, and `--rm` removes the container when it
exits.
When to use: After a healthy deploy, a rollback, or a data restore. Publishes
purge by themselves.
Prerequisites: `CF_ZONE_ID` and `CF_PURGE_TOKEN` set in `.env` (see
[configuration.md](configuration.md#cloudflare-cache-purge-after-a-publish)).
Expected result: `purge-cache: done` in the output and exit code `0`. Without
both variables it logs that it is off and also exits `0`.
Common failures: exit code `1` with the Cloudflare answer in the log (a wrong
zone id, or a token without the cache purge permission for that zone). The
token is never printed.

Raising `EDGE_TTL_SECONDS` above `3600` is safe only once the gate purges after
deploys, rollbacks and restores like this, because until then a new release is
invisible at the edge for that long.

## Rollback

`scripts/update.sh` prints this guidance itself when the post-update health
check fails, so you don't need to remember it (it prints its pinned `GIT_IMAGE`
reference where the commands below say `alpine/git`) — but the sequence is:

1. Find the previous working commit:
   ```
   docker run --rm -v "$(pwd)":/git alpine/git -c safe.directory=/git log --oneline -5
   ```
2. Check it out:
   ```
   docker run --rm -v "$(pwd)":/git alpine/git -c safe.directory=/git checkout <previous-commit>
   ```
3. Rebuild on that commit, then replace the web server alone so the standby keeps serving. Do not use one `up -d --build` for everything: it stops the web server and its standby together, and the site is down until one has loaded.
   ```
   docker compose --profile public build
   docker compose --profile public up -d --no-deps webserver
   ```
   Wait until the web server reports healthy (up to 90 seconds):
   ```
   docker inspect -f '{{.State.Health.Status}}' itchgrep-webserver
   ```
   Then update the rest of the stack:
   ```
   docker compose --profile public up -d --remove-orphans
   ```

After the rollback is healthy, purge the edge cache the same way as after a deploy (see
"Purging the edge cache after a deploy" above).

This rolls back the **code**, not the data — the crawl database on
`DATA_PATH` is untouched by any of this, for better or worse. If the
problem you're rolling back from is data corruption rather than a bad code
change, rolling back the code alone won't fix it; see
[docs/disaster-recovery.md](disaster-recovery.md).

### Rolling back past the first games publish

The release before the games index has no notion of games. After this release has published games once (the first crawl that finishes the games phase, or the first game details rebuild), `assets.json` holds game entries and the index holds their documents. The older release has no field for the entry kind and no games catalog, so what it does with those entries is untested: expect them to be read as assets, and expect its next crawl to replace the data with assets only. Rolling back the code therefore does **not** return you to the data the older release wrote. To go back cleanly, restore a copy of the data directory taken before the deployment.

Take the copy before you update, while the stack is stopped so every file is from one moment (the index is included, so the restore needs no rebuild; it is large, about as large as `assets.json`, so check the free space first):

```
docker compose --profile public down
cp -a /mnt/user/appdata/itchgrep/data /mnt/user/appdata/itchgrep/data-before-games
docker compose --profile public up -d
```

If you cannot stop the stack, use the backup command in [docs/disaster-recovery.md](disaster-recovery.md#manual-backup-procedure) instead. It leaves the index out, so the older release rebuilds it from the restored `assets.json` on its first start, which takes minutes.

To roll back, after you have checked out the previous commit (steps 1 and 2 above):

1. Stop the stack: `docker compose --profile public down`. Do not use `down -v`.
2. Move the current data aside rather than deleting it: `mv /mnt/user/appdata/itchgrep/data /mnt/user/appdata/itchgrep/data-with-games`.
3. Put the copy back: `cp -a /mnt/user/appdata/itchgrep/data-before-games /mnt/user/appdata/itchgrep/data`.
4. Build and start on the previous commit: `docker compose --profile public up -d --build`.

What you lose is whatever the site recorded after the copy: the traffic counters since then (`traffic.json`) and any crawl that published in between. The game details readings in `gametags.json` are not read by the older release; keep `data-with-games/gametags.json` if you plan to roll forward again, because the new release can then skip rereading the pages. Delete `data-before-games` and `data-with-games` when you no longer need them.

## Logs

Both containers' only log sink is their own stdout, captured by Docker with a
10 MB × 3 rotation cap per service (see the `x-logging` block in
`docker-compose.yml`) — a safety valve against unbounded growth, not a
retention policy. `scripts/export-logs.sh` is what actually retains it:
a host-side script that follows both containers' log streams continuously
and appends them to durable, rotated files. See
[docs/observability.md](observability.md) for the record formats and how to
query them; this section only covers installing the follower itself.

### Installing the log-export follower

The follower needs to run continuously, starting every time the Unraid
array starts (containers can restart or rebuild; the follower needs to be
there to catch the gap), and it follows **both** containers — webserver
into `access.jsonl`/`security.jsonl`/`app.log`, dataservice into
`crawler.log` — reconnecting on its own after either one restarts. Unraid's
**User Scripts** plugin is what runs it:

1. In the Unraid web UI, go to **Plugins → User Scripts**.
2. Add a new script named `itchgrep-log-export`. A User Scripts entry is
   script *content*, typed or pasted into the plugin's own editor — there's
   no field to point it at a file path on disk. Paste exactly this two-line
   wrapper as the script's contents:
   ```sh
   #!/bin/bash
   exec /mnt/user/appdata/itchgrep/src/scripts/export-logs.sh
   ```
   The `exec` matters, not just a plain call: it replaces the wrapper
   process with `export-logs.sh` itself, so that script's own `$0` is the
   real checkout path. `export-logs.sh` derives `SCRIPT_DIR` from `$0` to
   find `itchgrep-logrotate.conf` beside itself and (re)install it to
   `/etc/logrotate.d/itchgrep` — pasting the script's full contents into
   User Scripts directly (instead of this wrapper) would leave `$0` pointing
   at User Scripts' own copy instead, and the log follower would keep
   working while the logrotate reinstall silently failed to find its
   template, quietly disabling the 30-day retention with no visible error.
3. Set its schedule to **At Startup of Array**, and enable the **Run in
   Background** option — the script runs an infinite follow loop and never
   exits on its own, so without this the array's startup sequence would
   wait on it forever.
4. Start it once by hand, for the current session (User Scripts entries set
   to "At Startup of Array" don't retroactively run for an array that's
   already up).
5. Confirm the logrotate config actually landed: `ls /etc/logrotate.d/itchgrep`
   should show the file. If it doesn't, check the script's own output in the
   User Scripts log for a `WARNING` line naming why (see
   `scripts/export-logs.sh`'s "logrotate reinstall" section for what it
   checks).

Because the wrapper always `exec`s the checked-out script rather than a
copy, `export-logs.sh` (re)installs `scripts/itchgrep-logrotate.conf` to
`/etc/logrotate.d/itchgrep` on every run, since Unraid's `/etc` is a
ramdisk wiped on every boot — this is why the follower needs to run at
every array start, not just once.

### After changing `scripts/export-logs.sh`

Because the User Scripts entry above is a thin wrapper that `exec`s the
checked-out script rather than a pasted copy, pulling new source into
`src/` (via `scripts/update.sh` or a manual `git pull`) is sufficient on its
own — there is no separate copy-paste step to remember. The next time the
follower (re)starts — the next array start, or stopping and restarting the
script by hand for the current session — it picks up the change
automatically.

## Recovery from a failed deploy

A deploy that fails health verification is a code problem — use "Rollback"
above. A deploy that succeeds but the *data* turns out to be missing,
corrupted, or wildly wrong is a different situation with its own recovery
path: see [docs/disaster-recovery.md](disaster-recovery.md).
