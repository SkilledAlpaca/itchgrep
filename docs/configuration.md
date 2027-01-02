# Configuration reference

itchgrep is configured entirely through **environment variables**: named
values that the operating system (or, for a container, the container
runtime) hands to a running program, kept outside the program's source code.
This document lists every environment variable either binary (`webserver`,
`dataservice`) or operational script in this repository reads, where each one
is read, and what happens if you set it wrong.

If you only want to run the app locally, see
[docs/getting-started.md](getting-started.md) — it links back here for
detail but doesn't require reading this whole page first.

## How a setting reaches the process

Three different paths deliver an environment variable, and which one applies
determines whether editing `.env` actually does anything:

1. **`docker compose up`.** Compose reads a file named `.env`, next to
   `docker-compose.yml`, and uses it in two ways: to fill in `${VAR}`
   placeholders inside `docker-compose.yml` itself, and — only for variables
   that `docker-compose.yml` explicitly lists under a service's
   `environment:` block — to set the value the container's process actually
   sees. **A variable in `.env` that no `${VAR}` placeholder in
   `docker-compose.yml` references never reaches the container**, no matter
   how it's spelled. `MAX_TAGS` is exactly this trap — see its entry below.
2. **A host script** (`scripts/export-logs.sh`, `scripts/update.sh`,
   `scripts/bootstrap-host.sh`). These are plain shell scripts run directly
   on the Unraid host, outside Docker Compose entirely. They read the
   environment variables listed in their own `${VAR:-default}` lines,
   inherited from whatever shell (or Unraid User Scripts entry) launches
   them. Setting these in the compose `.env` file does nothing — that file
   is only read by `docker compose`.
3. **Running a binary directly** (`go run ./cmd/webserver`, `task webserver`,
   `task smoke`). Here the Go process reads its environment directly with no
   Compose layer in between, so exporting a variable in your shell (or
   setting it in a Taskfile `env:` block) always reaches it.

Copy `.env.example` to `.env` to start (see
[docs/getting-started.md](getting-started.md)); it's read automatically by
`docker compose` and is excluded from Git by `.gitignore`.

## All configuration values

Change safety:

- **Safe to change** — a normal operational knob; changing it can't corrupt
  data or take the site down by itself.
- **Change only if you understand the consequences** — changing it wrong can
  degrade the crawl, break rate limiting, or take the tunnel down; read the
  variable's detail section first.
- **Never change manually** — fixed by design for this deployment; changing
  it requires also changing something else it's paired with (a volume mount,
  a container name a script depends on), or it has no effect where you'd
  expect it to.

| Setting | Location | Required | Default | Valid values | Purpose | Change safety |
| --- | --- | --- | --- | --- | --- | --- |
| [`CRAWL_INTERVAL`](#crawl_interval) | `docker-compose.yml` (both services), `.env.example` (commented), `internal/config/config.go` | No | `168h` (1 week) | Go duration string, or `0` | How stale the index may get before an automatic rebuild | Safe to change |
| [`SCRAPE_RPS`](#scrape_rps) | `docker-compose.yml`, `.env.example`, `internal/fetcher/fetcher.go` | No | `2` | Positive integer, ≤ `1000` | Outbound requests per second to itch.io during a crawl | Change only if you understand the consequences |
| [`SCRAPE_MAX_PAGES`](#scrape_max_pages) | `docker-compose.yml`, `.env.example`, `cmd/dataservice/main.go` | No | Unset (unlimited) | Positive integer | Caps pages fetched per phase, for a fast partial "smoke" crawl | Change only if you understand the consequences |
| [`GAMES_MAX_PAGES`](#games_max_pages) | `docker-compose.yml`, `.env.example`, `internal/config/config.go`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `5000` | Non-negative integer; `0` turns games off | Page budget for the games phase, which bounds both the crawl and the index | Change only if you understand the consequences |
| [`GAME_TAGS_MAX_PAGES`](#game_tags_max_pages) | `docker-compose.yml`, `.env.example`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `30000` | Non-negative integer; `0` turns the stage off | Page budget per run of the game details stage, which reads each game's own page for its full tags | Change only if you understand the consequences |
| [`LIGHT_CRAWL`](#light_crawl) | `docker-compose.yml`, `.env.example`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `false` | Boolean | Makes the scheduled crawl a light update that reads the newest listings and one part of the rest | Safe to change; set it back to `false` and trigger a full crawl to roll back |
| [`LIGHT_CRAWL_WEEKS`](#light_crawl_weeks) | `docker-compose.yml`, `.env.example`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `8` | Integer from 1 to 52 | Parts in the light rotation, which is how many weeks an older listing waits for a refresh | Safe to change |
| [`LIGHT_CRAWL_REMOVE`](#light_crawl_remove) | `docker-compose.yml`, `.env.example`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `false` | Boolean | Lets a light run remove the listings its page checks confirm are gone | Check the log by hand before turning it on |
| [`DAILY_NEW`](#daily_new) | `docker-compose.yml`, `.env.example`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `true` | Boolean | With `LIGHT_CRAWL` on, reads the newest games and assets daily, adds the newest view of every game tag to the weekly update, and checks each weekly publish | Safe to change; has no effect while `LIGHT_CRAWL` is `false` |
| [`COVERAGE_TARGET`](#coverage_target) | `docker-compose.yml`, `.env.example`, `internal/config/config.go`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `0.95` | Non-negative float | Stops the crawl once this fraction of the catalog is collected | Safe to change |
| [`COVERAGE_FLOOR`](#coverage_floor) | `docker-compose.yml`, `.env.example`, `internal/config/config.go`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `0.75` | Non-negative float | Refuses to publish a crawl that covers less than this fraction | Change only if you understand the consequences |
| [`SLICE_MIN_YIELD`](#slice_min_yield) | `docker-compose.yml`, `.env.example`, `internal/config/config.go`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `0.05` | Non-negative float | Abandons a crawl view once it stops finding new assets | Change only if you understand the consequences |
| [`TAG_CACHE_MAX_AGE`](#tag_cache_max_age) | `docker-compose.yml`, `.env.example`, `internal/config/config.go`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `168h` | Positive Go duration | How long the cached tag list is reused before rediscovery | Safe to change |
| [`CHECKPOINT_MAX_AGE`](#checkpoint_max_age) | `docker-compose.yml`, `.env.example` (commented), `internal/config/config.go`, `cmd/dataservice/main.go` (`loadCrawlConfig`) | No | `24h` | Positive Go duration | How stale an in-progress crawl checkpoint may be before it's ignored | Safe to change |
| [`MAX_TAGS`](#max_tags) | `.env.example`, `internal/config/config.go`, `cmd/dataservice/main.go` (`loadCrawlConfig`), `internal/fetcher/tags.go` | No | `1000` | Positive integer | Upper bound on the discovered tag vocabulary | Change only if you understand the consequences |
| [`DATA_DIR`](#data_dir) | `docker-compose.yml`, `internal/storage/storage.go` | No | `data` (relative to the working directory) | Filesystem path | Where the crawl database (`assets.json`, `index.bleve/`, and so on) lives | Never change manually (under Compose) |
| [`DATA_PATH`](#data_path) | `docker-compose.yml` (top level) | No | Named Docker volume `itchgrep-data` | Absolute host path, or omit | Whether the shared data directory is a host folder or a Docker-managed volume | Change only if you understand the consequences |
| [`COMPOSE_PROJECT_NAME`](#compose_project_name) | `docker-compose.yml` (Compose built-in) | Yes in production | Basename of the checkout directory | Any short identifier, no spaces | Names the Compose project (containers, networks, volumes) | Never change manually |
| [`CLOUDFLARE_TUNNEL_TOKEN`](#cloudflare_tunnel_token) | `docker-compose.yml` (`cloudflared` service) | Only with `--profile public` | Empty (tunnel refuses to start) | Opaque token string from Cloudflare | Authenticates the `cloudflared` tunnel to your Cloudflare account | Change only if you understand the consequences |
| [`CF_ZONE_ID`](#cloudflare-cache-purge-after-a-publish), [`CF_PURGE_TOKEN`](#cloudflare-cache-purge-after-a-publish) | `docker-compose.yml` (`dataservice` service), `cmd/dataservice/purge.go` | No | Unset (purge off) | Cloudflare zone id; API token with only the cache purge permission for that zone | Lets the dataservice purge Cloudflare's cache after each publish. Both must be set | Safe to change |
| [`CF_PURGE_ORIGIN_URL`](#cloudflare-cache-purge-after-a-publish), [`CF_PURGE_DELAY`](#cloudflare-cache-purge-after-a-publish), [`CF_PURGE_MAX_WAIT`](#cloudflare-cache-purge-after-a-publish) | `docker-compose.yml` (`dataservice` service), `cmd/dataservice/purge.go` | No | `http://webserver:8080/help` in Compose (unset elsewhere), `2m`, `10m` | URL; Go durations | How the purge waits for the webserver to serve the new data | Safe to change |
| [`TRUST_PROXY_HEADERS`](#trust_proxy_headers) | `docker-compose.yml`, `internal/web/ratelimit.go` | No | `false` | `true`/`false` (any `strconv.ParseBool` spelling) | Whether to trust `CF-Connecting-IP` / `X-Forwarded-For` for the visitor's real address | Change only if you understand the consequences |
| [`TRUSTED_PROXY_CIDRS`](#trusted_proxy_cidrs) | `docker-compose.yml`, `internal/web/clientip.go` | Only if `TRUST_PROXY_HEADERS=true` | `172.30.99.10/32` (Compose default only) | Comma-separated CIDR list | Which peers' proxy headers are trusted | Change only if you understand the consequences |
| [`RATE_LIMIT_RPS`](#rate_limit_rps) | `docker-compose.yml`, `internal/web/ratelimit.go` | No | `5` | Float; `0` or negative disables limiting | Per-client request budget for the webserver | Safe to change |
| [`RATE_LIMIT_BURST`](#rate_limit_burst) | `docker-compose.yml`, `internal/web/ratelimit.go` | No | `20` | Float | How many requests a client may burst above the steady rate | Safe to change |
| [`WEBSERVER_MEM_LIMIT`](#container-limits) | `docker-compose.yml` | No | `2g` | Docker memory size (`512m`, `2g`) | Memory limit of the `webserver` container | Change only if you understand the consequences |
| [`WEBSERVER_GOMEMLIMIT`](#container-limits) | `docker-compose.yml` | No | `1600MiB` | Go memory size (`1600MiB`, `1GiB`) | The webserver's soft heap target, kept near 80% of its limit | Change only if you understand the consequences |
| [`WEBSERVER_PIDS_LIMIT`](#container-limits) | `docker-compose.yml` | No | `512` | Positive integer | Process and thread limit of the `webserver` container | Change only if you understand the consequences |
| [`DATASERVICE_MEM_LIMIT`](#container-limits) | `docker-compose.yml` | No | `3g` | Docker memory size | Memory limit of the `dataservice` container | Change only if you understand the consequences |
| [`DATASERVICE_GOMEMLIMIT`](#container-limits) | `docker-compose.yml` | No | `2400MiB` | Go memory size | The dataservice's soft heap target, kept near 80% of its limit | Change only if you understand the consequences |
| [`DATASERVICE_PIDS_LIMIT`](#container-limits) | `docker-compose.yml` | No | `512` | Positive integer | Process and thread limit of the `dataservice` container | Change only if you understand the consequences |
| [`CLOUDFLARED_MEM_LIMIT`](#container-limits) | `docker-compose.yml` | No | `512m` | Docker memory size | Memory limit of the `cloudflared` container | Change only if you understand the consequences |
| [`CLOUDFLARED_PIDS_LIMIT`](#container-limits) | `docker-compose.yml` | No | `256` | Positive integer | Process and thread limit of the `cloudflared` container | Change only if you understand the consequences |
| [`PAGE_SIZE`](#page_size) | `docker-compose.yml`, `Dockerfile.webserver`, `cmd/webserver/main.go` | No | `36` | Positive integer | Assets shown per page of results | Safe to change |
| `EDGE_TTL_SECONDS` | `cmd/webserver/main.go`, `internal/web/handlers.go` (must also be listed under the webserver and standby `environment:` in `docker-compose.yml` to reach the container) | No | `3600` (1 hour) | Whole seconds, `60` to `2592000`; anything else is logged and the default is used | How long Cloudflare may reuse a cacheable page (the `max-age` of `Cloudflare-CDN-Cache-Control` on the home page, tag pages, `/tags`, `/new`, `/about`, and the other data pages; the browser lifetime stays 5 minutes). Raise it above `3600` (for example to `86400`) only once the cache is purged after each publish and also after each deploy, rollback and data restore (the gate runs `dataservice purge-cache` for those, see [Cloudflare cache purge](#cloudflare-cache-purge-after-a-publish)), or a new release or restored data shows up at the edge up to that much later | Change only if you understand the consequences |
| [`PORT`](#port) | `docker-compose.yml`, `cmd/webserver/main.go`, `cmd/dataservice/main.go` | No | `8080` | Numeric TCP port | Which port the binary listens on inside its container | Change only if you understand the consequences |
| [`LOG_EXPORT_DIR`](#log_export_dir) | `.env.example` (comment only), `scripts/export-logs.sh` | No | `/mnt/user/appdata/itchgrep/logs` | Absolute host path | Where the host-side log follower writes `access.jsonl`, `security.jsonl`, `app.log`, and `crawler.log` | Safe to change |
| [`CONTAINER_NAME`](#container_name) | `scripts/export-logs.sh`, `scripts/update.sh` | No | `itchgrep-webserver` | Docker container name | Which container the script targets | Change only if you understand the consequences |
| [`DATASERVICE_CONTAINER_NAME`](#dataservice_container_name) | `scripts/export-logs.sh` | No | `itchgrep-dataservice` | Docker container name | Which container the dataservice-side log follower targets | Change only if you understand the consequences |
| [`RECONNECT_DELAY_SECONDS`](#reconnect_delay_seconds) | `scripts/export-logs.sh` | No | `5` | Positive integer (seconds) | Delay between reconnect attempts when the log follower loses the container | Safe to change |
| [`BASE_PATH`](#base_path) | `scripts/bootstrap-host.sh` | No | `/mnt/user/appdata/itchgrep` | Absolute host path | Base directory under which `src/`, `logs/`, `data/` are created | Change only if you understand the consequences |
| [`STANDBY_OF`](#standby_of) | `docker-compose.yml` (`webserver-standby` only), `cmd/webserver/main.go` | No | Unset (main server); `http://webserver-main:8080/healthz` on the standby | URL of the main server's `/healthz` | Makes the web server a standby that listens only while that URL is failing | Never change manually |
| [`HEALTH_PORT`](#health_port) | `docker-compose.yml` (`webserver-standby` only), `cmd/webserver/main.go` | No | `8081` (read only when `STANDBY_OF` is set) | Port number | The standby's own health port, for the Compose healthcheck | Never change manually |

Two host-facing knobs are single numbers hardcoded inside their scripts, not
environment variables — you can't override them without editing the script:
`update.sh`'s health-check wait (`HEALTH_TIMEOUT_SECONDS=60`, fixed at 60
seconds) and `export-logs.sh`'s give-up threshold
(`MAX_CONSECUTIVE_FAILURES=60`, fixed at 60 consecutive failed reconnect
attempts — about 5 minutes at the default `RECONNECT_DELAY_SECONDS`).

## Crawl behavior (dataservice)

### `CRAWL_INTERVAL`

Read by **both** binaries — `internal/config/config.go`'s `CrawlInterval()`
— which is deliberate: the dataservice uses it to decide when to start the
next crawl, and the webserver uses the same value to tell visitors when the
next rebuild is due. A single shared reader means the two can't drift onto
different schedules.

- **Format**: a Go duration string — a number followed by a unit, such as
  `24h`, `30m`, or `168h`. Not a secret.
- **Obtaining a value**: pick any duration; there's nothing to look up.
- **Example**: `CRAWL_INTERVAL=72h`
- **Counted from**: the time the assets were last crawled (`CrawledAt` in `stats.json`), not from the last write of `assets.json`, which the games publish, the game details rebuild and `rebuild-index` also move. "Next update" is that time plus this interval. The "Last index" and "Updated" dates show the later of that time and `CatalogPublishedAt` (set by `catalog-publish`, which never moves the crawl time or this schedule). Data from before `CrawledAt` existed is dated by its newest `history.json` record.
- **If missing**: uses the default, `168h` (one week).
- **If set but invalid** (doesn't parse, or is negative): the value is
  ignored, a warning is logged, and the default is used. A typo here is
  deliberately *not* read as "never crawl again" — only the literal value
  `0` disables scheduled rebuilds (the index then only changes when
  something calls `/trigger-fetch`). At startup the dataservice still
  finishes a games phase that a restart cut short, even with `0`.

### `SCRAPE_RPS`

Read only by the dataservice, in `internal/fetcher/fetcher.go`'s
`initRateLimiter()`. Paces every outbound request to itch.io, including
retries.

- **Format**: a positive integer, requests per second.
- **Obtaining a value**: the shipped default (`2`) is deliberately polite;
  see [docs/troubleshooting.md](troubleshooting.md) before raising it if
  you're seeing `429` responses — the likely cause is a missing cookie jar,
  not an insufficient rate.
- **Example**: `SCRAPE_RPS=3`
- **If missing**: uses the default, `2`.
- **Effect on the games phase**: its time scales with the rate. 5,000 requests
  take about 42 minutes at `2`, 28 at `3`, and 21 at `4`, and the phase's
  wall-clock limit (three times that, at least 30 minutes) shrinks with it.
- **If set but invalid** (non-numeric, zero, or negative): silently ignored,
  **no warning is logged** — this is one of the few variables in this table
  that doesn't warn on a bad value, because it's read with a bare
  `strconv.Atoi` rather than the shared `internal/config` helpers the other
  crawl-tuning variables use. The default of `2` is used regardless.
- **If set above `1000`**: clamped to `1000` (`maxScrapeRPS` in the code)
  with a logged warning, so an absurd value can't collapse the request
  spacing to zero and disable pacing entirely.

### `SCRAPE_MAX_PAGES`

Read only by the dataservice, in `cmd/dataservice/main.go`'s
`loadCrawlConfig()`. Caps the number of pages fetched across every crawl
view, producing a deliberately partial index. The cap applies to each phase
on its own: the assets phase may fetch this many pages, and then the games
phase may fetch this many more, or `GAMES_MAX_PAGES` if that is lower. So
`SCRAPE_MAX_PAGES=30` fetches at most 60 pages in total — this is the mechanism
behind the local "smoke crawl" described in
[docs/getting-started.md](getting-started.md).

- **Format**: a positive integer (page count).
- **Obtaining a value**: `40` finishes in a couple of minutes against a
  fresh, empty catalog view; the `task smoke` recipe in `Taskfile.dist.yml`
  uses this value.
- **Example**: `SCRAPE_MAX_PAGES=40`
- **If missing**: unset, meaning no cap — a full crawl (several hours at the default rate).
- **If set but invalid** (non-numeric, zero, or negative): ignored with a
  logged warning; behaves as if unset.
- **Side effects when set to any valid value**: `COVERAGE_FLOOR` is forced to
  `0` for that run (a deliberately partial crawl must not be blocked by the
  publish floor), and — only if `MAX_TAGS` itself is not also set —
  `MAX_TAGS` is shrunk to `25` for that run, so tag discovery doesn't spend
  ~17 minutes walking the full tag universe before a "couple of minutes"
  smoke test even starts fetching pages. **Never set this in production**;
  it produces an index covering roughly 1% of the catalog.

### `GAMES_MAX_PAGES`

Read only by the dataservice, in `cmd/dataservice/main.go`'s
`loadCrawlConfig()`, through `internal/config/config.go`'s
`EnvNonNegativeInt`. The page budget of the games phase, the second half of a
crawl (see [architecture.md](architecture.md#how-a-crawl-flows) and
[ADR 0010](architecture/decisions/0010-bounded-games-phase.md)).

- **Format**: a non-negative integer (page count). Each page holds 36 games.
- **Example**: `GAMES_MAX_PAGES=1000`
- **If missing**: uses the default, `5000` requests — at most 180,000 games,
  a sample leaning toward the popular end, in about 42 minutes at the default
  `SCRAPE_RPS` (requests divided by rate: about 28 minutes at `3`, 21 at `4`).
  Every request counts against it, tag discovery included (at most a fifth of
  it), and the views overlap, so the sample is smaller than 180,000.
- **Time limit**: the phase also stops after three times that duration, never
  under 30 minutes (125 minutes at the defaults), including inside a `429`
  pause or a retry, and after five batches in a row in which every page failed.
  What it collected until then is published.
- **`0`**: turns games off. The games phase does not run, and the next
  publish holds no games, including ones carried over from an earlier crawl.
- **If set but invalid** (non-numeric or negative): ignored with a logged
  warning; default used.
- **Why a cap at all**: itch.io lists about 1.9 million games, roughly twenty
  times the asset catalog. An unbounded walk at two requests a second would
  take days, and every game is an index document, so the cap also bounds the
  index size and the webserver's memory.
- **Lowering it**: a games phase that collects fewer than half of the smaller
  of the previous dataset's games and what the new budget can reach is
  discarded and the previous games stay (see ADR 0010). A lowered cap that its
  phase fills therefore replaces the old, larger sample.
- **With `SCRAPE_MAX_PAGES`**: the smaller of the two bounds the games phase.

### `GAME_TAGS_MAX_PAGES`

Read only by the dataservice, in `cmd/dataservice/main.go`'s `loadCrawlConfig()`, through `EnvNonNegativeInt`. The page budget of one run of the game details stage, which reads each indexed game's own itch.io page once for its full tag list and keeps the answer in `gametags.json` ([ADR 0012](architecture/decisions/0012-game-pages-supply-the-full-tag-list.md)).

- **Format**: a non-negative integer (page count). One page is one request, paced by `SCRAPE_RPS` like every other request.
- **Example**: `GAME_TAGS_MAX_PAGES=10000`
- **If missing**: uses the default, `30000` pages: 4.2 hours at the default `SCRAPE_RPS` (2.1 hours at `4`), a small part of the week between crawls. The backlog of about 92,000 games is read in four runs. After that a run only reads games that are new, retries failures (at most a tenth of the budget), and refreshes readings older than 90 days, roughly 7,000 pages a week.
- **When it runs**: after a crawl's games phase has published and released the crawl guard, and, while a backlog exists, at start-up and on each of the scheduler's checks once the last finished run ended more than six hours ago. A run that a restart cut short resumes at once. It never runs inside a crawl, and a crawl that starts while it reads makes it stop at once, keeping what it read.
- **Stops early**: after five pages in a row are refused (`429`, `403` or `503`), when the wall-clock limit passes (three times the budget's time at the request rate, at least 30 minutes), or on shutdown. Everything read is saved first, and the next run resumes.
- **`0`**: turns the stage off. The readings already stored are still merged at every publish.
- **Manual run**: `dataservice game-tags [-limit N] [-no-rebuild]` runs the stage alone against the published data and exits. Without `-limit` it reads everything the plan holds, whatever this variable says. See [deployment.md](deployment.md#reading-the-game-pages-by-hand).

### `LIGHT_CRAWL`

Read only by the dataservice, in `cmd/dataservice/main.go`'s `loadCrawlConfig()`, through `EnvBool`. Turns the scheduled crawl into a light update ([ADR 0016](architecture/decisions/0016-light-weekly-crawl.md)): the root and newest views of the assets, the newest view of every tag, one part of the rest of the full plan, the sitemap, the games phase, and one publish. It needs about 27,600 requests a week where a full crawl needs about 88,700, and builds the index once instead of three times.

- **Format**: a boolean (`true`, `false`, `1`, `0`).
- **If missing, or invalid**: `false`. Every code path is then the full crawl's, and an invalid value is ignored with a logged warning.
- **Full crawls**: `POST /trigger-fetch` is always a full crawl. Run one about every three months: it is the only run that drops an old tag, and the best check for drift. With no published assets, a scheduled crawl is a full crawl as well.
- **Trial**: with this on, `POST /trigger-fetch?mode=light` starts a light run at once, and it is refused (`400`) with this off.
- **Catalog scan**: a light run holds the scan lock for its whole length. If a scan holds it, the run is not a failure and is tried again at every 15-minute check until the scan ends, which can take days. No full crawl takes its place, and the game details stage goes on as usual. The log warns when the wait starts, repeats the warning at most every 6 hours, and warns once more, plainly, when the published data is older than two crawl intervals. To end the wait, let the scan finish or stop it.
- **Restarts**: a light run that a restart cut short is resumed at startup at most 3 times, and its checkpoint (`checkpoint-light.json`) keeps the results of the page checks, so a retry after a failed publish does not read those pages again. The checkpoint's age for [`CHECKPOINT_MAX_AGE`](#checkpoint_max_age) counts from when the run began, not from the last time a retry wrote the file.
- **See what it reads**: `dataservice light-plan [-weeks N]` prints the views and pages of each part from `tags.json`, and sends nothing.
- **Roll back**: set it to `false` and trigger a full crawl.

### `LIGHT_CRAWL_WEEKS`

Read only by the dataservice, through `EnvInt` in `loadCrawlConfig()`. The number of parts the rest of the full plan is split into. A run reads one part, so an older listing's price or title can be as old as this many runs; at the default `CRAWL_INTERVAL` of 168 hours, that is this many weeks.

- **Format**: an integer from 1 to 52.
- **If missing, or invalid** (`0`, negative, over 52, not a number): `8`, with a logged warning for an invalid value.
- **Total requests a week** (an estimate; `light-plan` has the exact reading): about 37,200 at 4 weeks, 27,600 at 8 and 24,400 at 12.
- **Changing it** restarts the rotation at part 1 and drops a light checkpoint of another part count.

### `LIGHT_CRAWL_REMOVE`

Read only by the dataservice, through `EnvBool` in `loadCrawlConfig()`. It decides whether a light run drops anything the sitemap says is gone: published assets and published scanned games.

For assets, a light run nominates a listing for removal when the sitemap dropped it (it was missing from two complete reads in a row), or, once a cycle, when it was never in the sitemap. The listing's own page decides: a `404` or `410`, a page that asks not to be indexed, another listing id or a Category row that names another category removes it, and every other answer keeps it. A page with no recognizable Category row keeps the listing, because that points to a markup change and not to a change in the listing. Nothing is checked until the sitemap has been read twice (generation 2), or while the read that began the catalog has failed files. Before and after the checks the run reads a page it knows is good, and removes nothing unless that page reads as its own asset page both times.

For scanned games, a light run publishes the games the catalog holds that the sitemap still lists. A published scanned game that the sitemap has dropped is a game missing from two complete reads in a row.

- **Format**: a boolean.
- **If missing, or invalid**: `false`. The run then logs each nominated asset and what its page answered, counts them in the log summary and removes no asset. It also keeps every published scanned game the sitemap dropped, and logs how many it would have dropped.
- **`true`**: the run removes the assets its page checks confirm, and drops the scanned games the sitemap dropped, logging how many. A full crawl, the games publish and `catalog-publish` always drop those scanned games, whatever this setting says.
- **Before turning it on**: read the log lines `Light crawl: nominated` of a few runs and check about 50 of the nominated pages by hand. The first dropped listings need sitemap generation 3, so expect none for the first weeks.

### `DAILY_NEW`

Read only by the dataservice, through `EnvBool` in `loadCrawlConfig()`. Turns on the daily new-listings features of the light crawl ([ADR 0018](architecture/decisions/0018-daily-new-listings.md)). It has no effect while [`LIGHT_CRAWL`](#light_crawl) is `false`: every code path is then today's, and `LIGHT_CRAWL=true` alone turns both on.

- **Format**: a boolean.
- **If missing, or invalid**: `true`, with a logged warning for an invalid value.
- **Daily read**: about every 24 hours the dataservice reads `/games/newest` and `/game-assets/newest` from page 1, back to the point where two batches of pages in a row are older than the median id of page 1 at the last complete read (all 200 pages with no mark), and stores the listings in `catalog.db`. It makes about 180 requests a day, takes under two minutes at two requests a second, builds no index and publishes nothing. The marks and times are in `daily.json` in the data directory. A read that did not complete is tried again after 6 hours, and when the weekly run is due, it does the daily read first. The log line says the pages read and the share of new listings.
- **Weekly update**: reads the newest view of every game tag in `tags.json`, back to the mark of that tag (each tag has its own, saved when its view is stored), the longest untried tags first, within 12,000 pages a run (separate from [`GAMES_MAX_PAGES`](#games_max_pages)); adds the stored assets that the published list lacks; publishes the stored games; and writes the weekly check to the log and to the `Check` field of the history record. About 8,700 more requests a week, 37,500 in all against about 88,700 for the full crawl.
- **Missed listings**: nothing reads the page of a listing the daily reads missed. The sitemap read adds its link to the queue, and a manual `dataservice catalog-scan` reads the page.
- **Catalog scan**: a daily read takes the same lock as a light run. A scan that holds it is not a failure; the read waits for the scheduler's next check.
- **A failed crawl**: while a scheduled crawl backs off, the scheduler checks every 15 minutes, and the daily read runs. With `LIGHT_CRAWL=false` it sleeps the backoff, as it always did.
- **`false`**: a light run does not read the newest views daily or the game tags, adds no stored assets, and writes no weekly check. The finds that earlier daily reads stored are still published: the games, through the scanned-games merge, which counts a found game the sitemap has not listed as listed. The stored data stays in `catalog.db` and `daily.json`, and the marks of an old `daily.json` make a later read start from where it stopped, so delete the file to read whole views again.
- **Roll back**: set it to `false`, or delete `daily.json`; the next daily read then has no marks and reads whole views.

### The full catalog scan (`dataservice catalog-scan`)

The full catalog scan ([ADR 0017](architecture/decisions/0017-full-catalog-scan.md)) has no setting of its own. It is a command, `dataservice catalog-scan [-limit N [-sample]] [-retry OUTCOMES] [-details rated|all]`, that reads every listing's own page and keeps what it finds in `catalog.db` in `DATA_DIR`. Without `-limit` it reads the whole queue, newest listings first. `-limit N -sample` reads N pages picked at random from the whole queue instead, which shows what the pages are like before a full run; they leave the queue like any other page.

`-retry rejected,failed` puts the pages whose last outcome was one of those (any of `gone`, `restricted`, `noindex`, `nopanel`, `failed`, `rejected`, `refused`) back in the queue, with their failure count reset, before the scan starts. The old record stays, marked as waiting for another read, so an opt-out (`noindex`, `gone`) is not forgotten: copying the published listings never replaces it, and only a completed read clears the mark. `-retry` is a one-time flag for a run you start by hand. Don't put it in a service definition or an automatic restart: every restart would put the same pages back and read them again.

Each page the scan reads also gives the record its details ([ADR 0020](architecture/decisions/0020-listing-page-details.md)): the score in tenths (`q`), the status (`e`), the platforms (`l`), the engine or tool (`m`), the license (`z`), the average session (`j`), the languages (`lg`), the inputs (`in`), the accessibility options (`ac`), the published, updated, and release dates in unix seconds (`dp`, `du`, `dr`), and the version `v` that says the page was read with them. Every key is left out when the page doesn't say. A publish carries the details to the site (see **Page details** below). `-details rated` puts the pages that hold no details and have ratings, and the copies of published listings, back in the queue, and `-details all` every page that holds none, behind every page never read, with the old answers kept and published until a new read is saved. The command logs how many each choice would queue before it queues anything, and `catalog-report` prints the same numbers. It is safe to repeat, can't be used with `-retry` or `-sample`, and, like `-retry`, belongs in a run you start by hand, not in a service definition. `-details all` grows `catalog.db` by roughly 200 MB, so check the free space first.

Give the service that runs the scan a stop timeout of 180 seconds (`docker stop -t 180`, `stop_grace_period: 180s`, or `TimeoutStopSec=180`). After a signal the scan finishes the pages in flight and makes one last save of up to 60 seconds, lock waits included; the default 10 seconds would kill it first and lose the pages not yet saved, which then stay queued and are read again.

- **`SCRAPE_RPS`** sets the pace and the number of workers (as many as the rate, at most 64). The scan shares the limiter's pace only within its own process: a scan and a crawl are separate processes, so their request rates add up. Don't run both at once.
- **`GAMES_MAX_PAGES`, `GAME_TAGS_MAX_PAGES` and the other crawl settings** don't apply to it.
- **Streaks and the check**: five refusals or server errors in a row, ten pages in a row that answer 200 with no listing id, or 50 answers in a row without a page read in full make the scan read a page that is known to be good: the last page that read in full in this run, then published games (about 20 links, read once when the scan starts and never again), up to three. When one reads, the trouble is the pages': panel-less answers are recorded as attempts, and refused pages go to the end of the run's queue with their ask count kept. After three asks in a run a refused page is stored as `refused`, which is final and never published. The scan does not pause. After 20 checks in a row that pass while no page of the queue reads in full, it pauses anyway; at the end of the queue, when only retries are left, that limit does not apply.
- **Pauses**: only when no known good page reads. The scan puts the held pages back and waits 15 minutes, then 30, 60 and 120, and then 2 hours at a time, and checks a known good page again before it hands out any more pages. A run that has reached `-limit` ends instead of pausing, and pages a pause puts back do not count against the limit twice.
- **Stops early** after 48 hours of pauses without a good page, when the queue can't be read for 30 minutes, or when the last save does not work in five minutes (60 seconds in total after a signal). The command then exits with an error. It also does when no links are known. A signal or `-limit` is a normal end. With 5,000 results unsaved the scan stops handing out pages until a save works. At the end it logs how many pages stay queued because their answers were still held.
- **`dataservice catalog-report`** prints the counts by outcome, category and source, one line with the pages that hold details and a score and what `-details rated` and `-details all` would queue, and 20 random records of each outcome, after it has closed the catalog file. **`dataservice catalog-publish [-allow-fewer | -remove-scanned]`** merges the catalog into the published dataset (index first, `assets.json` last, under the publish lock), and so does every games publish. With no `catalog.db` and no scanned games published before, a publish is what it was before the scan existed. A missing, unreadable or damaged catalog, or one that yields under half as many scanned games as are published, keeps the scanned games already published; `catalog-publish` refuses that last case unless `-allow-fewer` says it is meant.
- **`catalog-publish -remove-scanned`** republishes without any scanned games, with or without a catalog file, and keeps that choice in the file `scanned-games-removed` in `DATA_DIR`. While the file exists every games publish adds no scanned games and logs a warning saying so. `catalog-publish` run again without the flag merges the catalog and deletes the file; deleting the file by hand has the same effect on the next games publish.
- **`catalog-publish -categories`** also publishes the six more categories the scan found (tools, books, comics, soundtracks, physical games, game mods; the catalog's `misc` is never published), replacing the ones already published. Without the flag the result is as it was, plus the page details, and the published categories are kept as they are. Every later weekly or light crawl and games publish keeps the published categories, until `catalog-publish -remove-scanned` removes them (it removes the scanned games too, and no publish adds either back until `catalog-publish` runs again without it). The fewer-listings guard (`-allow-fewer`) applies to each category and its error names the category. `-categories` cannot be combined with `-remove-scanned`. **Before rolling the webserver back to a build without categories, run `catalog-publish -remove-scanned`**, or that build will show the category listings as game assets; see [ADR 0022](architecture/decisions/0022-more-categories-and-listing-details.md).
- **Page details** (score, rating count, platforms, engine, license, session length, inputs, languages, accessibility) come from `catalog.db` on every publish and are kept on each listing from then on: later publishes carry them over by id, with or without `catalog.db`, and a newer read replaces an older one. They are served from `details.dat`, a file beside `listings.dat` in the index folder; a missing or damaged one means no details, and the listings still work (the self-heal check reports it and rebuilds it). A `details.dat` that is there and cannot be used also makes the webserver leave the `index-stale` marker, so the dataservice rebuilds it within about a minute and not at its next six-hourly look; until then every page is sent `Cache-Control: no-store`, and a results page that asked for a More filter says "More filters are unavailable right now." The same holds while a page has left a damaged listing out of `listings.dat`. The webserver shows only what the loaded data has: the category tabs, the score line, the More filters panel, the Hidden gems sort, and their entries in `/help` stay hidden until a publish carries them. The date of each listing (`Dated`: the page's published date, else its release date, else the day the listing was found) is what the scoped search feeds list by. Game assets never get one, because only scanned pages give a date, so a scoped feed always dates a game asset by the time it was first seen, the date the original feed uses, and never by a `Dated`; games and the other categories need a `Dated` of their own, dated as the end of that day (23:59 UTC), and are left out without one. Until a publish carries dates, a scoped feed for assets or all listings is the original assets feed, and a feed for any other category is empty.
- **`cmd/fixture -more N -details`** writes N listings in each more category and about a third of all listings with a score, the details, and a date (one of the last 400 days), for the browser checks.
- **Refusal rate**: when more than 5% of the last 500 page reads were refused (429 replies that a retry got past count), the scan logs a warning and pauses as for a failed check, then starts a new window. At the end of the queue, with only retries left, this does not apply.
- **A fresh process** with little or nothing published takes about 20 random pages that an earlier run read in full from `catalog.db` as its check pages. With no check page at all, pages a pause puts back go to the end of the queue.
- **Sitemap**: the first complete read needs at least 1,000,000 links to become the baseline, and it may have up to two files that failed when it passes that minimum (their names are logged as a warning, and the sitemap is read again every six hours until a read is complete); later reads need every file. After a read that did not complete the next waits six hours.
- **Authors**: a name that holds an email address anywhere in it is replaced by the creator's subdomain (or by nothing, when the listing has none) in every listing a publish writes, in the index and in `assets.json`, whichever way the listing was found. A name that only contains `@`, such as `@studio`, is left as it is.
- **Disk and memory**: the catalog file holds about 2.2 million records after a full scan, and a publish that merges them holds the scanned games in memory while it builds the index (see the memory notes in ADR 0017).

### `COVERAGE_TARGET`

Read only by the dataservice, via `internal/config/config.go`'s
`EnvNonNegativeFloat`. An upper bound the crawl stops at once reached.

- **Format**: a decimal fraction between `0` and `1`.
- **Example**: `COVERAGE_TARGET=0.9`
- **If missing**: uses the default, `0.95`.
- **If set but invalid** (doesn't parse, or negative): ignored with a logged
  warning; default used.
- **In practice**: a full crawl exhausts every reachable view at roughly
  89% coverage, well under this default, so it essentially never triggers.

### `COVERAGE_FLOOR`

Read only by the dataservice, via the same `EnvNonNegativeFloat` helper.
Publishing safeguard: a crawl that ends below this fraction leaves the
previously published index in place rather than replacing it with something
worse. The same fraction guards three comparisons:

- The crawl's coverage of the catalog size the count page claims.
- The number of assets found against the number the last publish held
  (`checkNotShrunk`). The count page is one number off one page, and a wrong
  one used to end a crawl at 95% of it and publish the thin result. A crawl
  under this fraction of the previous assets fails, the previous data stays
  live and `crawler.log` says so.
- The claimed catalog size against the previous publish's catalog and indexed
  counts. A claim below this fraction of the larger of them is not trusted: the
  crawl measures itself against the previous figure instead and logs a warning.

To accept a real shrink (itch.io removed a large part of the catalog), lower
the value for one crawl, to `0.5` or to `0` to turn the three comparisons off,
then restore it. `SCRAPE_MAX_PAGES` sets it to `0` for its run.

- **Format**: a decimal fraction between `0` and `1`.
- **Example**: `COVERAGE_FLOOR=0.7`
- **If missing**: uses the default, `0.75`.
- **If set but invalid**: ignored with a logged warning; default used.
- **Zero**: turns off the coverage gate and the shrink check. A deliberately
  small dataset needs this once, because the shrink check compares with what
  was published.
- **The constraint that matters**: keep this **below** what a healthy full
  crawl actually reaches (measured at roughly 89% coverage), or every
  successful run gets rejected as "below floor" and the index never updates
  again. See [docs/troubleshooting.md](troubleshooting.md) for the log line
  this produces when it trips.

### `SLICE_MIN_YIELD`

Read only by the dataservice, via `EnvNonNegativeFloat`. Abandons one
tag-filtered crawl view once it stops yielding assets not already seen from
other views.

- **Format**: a decimal fraction, measured as new assets per page.
- **Example**: `SLICE_MIN_YIELD=0.1`
- **If missing**: uses the default, `0.05` (under roughly 2 new assets per
  36-item page).
- **If set but invalid**: ignored with a logged warning; default used.
- **Trade-off**: raising it ends views sooner (a faster, less complete
  crawl); lowering it walks more overlap for a small coverage gain.

### `TAG_CACHE_MAX_AGE`

Read only by the dataservice, via `internal/config/config.go`'s
`EnvDuration`. Tag discovery costs roughly one itch.io request per tag, so
the discovered vocabulary is cached and only refreshed once it's this old.

- **Format**: a Go duration string.
- **Example**: `TAG_CACHE_MAX_AGE=336h`
- **If missing**: uses the default, `168h` (one week).
- **If set but invalid** (doesn't parse, zero, or negative): ignored with a
  logged warning; default used. Unlike `CRAWL_INTERVAL`, zero has no special
  "disabled" meaning here — it's rejected like any other bad value.

### `CHECKPOINT_MAX_AGE`

Read only by the dataservice, via `EnvDuration`. A crawl checkpoints itself
periodically so a killed run can resume instead of restarting from zero;
this bounds how old a checkpoint may be before it's ignored and the crawl
starts fresh instead. The age of a light crawl checkpoint counts from when
that light run began.

- **Format**: a Go duration string.
- **Example**: `CHECKPOINT_MAX_AGE=12h`
- **If missing**: uses the default, `24h`.
- **If set but invalid**: ignored with a logged warning; default used.

### `MAX_TAGS`

Read only by the dataservice, via `internal/config/config.go`'s `EnvInt`,
falling back to `internal/fetcher/tags.go`'s `DefaultMaxTags` constant.
Upper bound on how many tags discovery will visit.

- **Format**: a positive integer.
- **Example**: `MAX_TAGS=1500`
- **If missing**: uses the default, `1000`. In practice, discovery converges
  at roughly 130 asset tags on its own, well under either bound.
- **If set but invalid** (non-numeric, zero, or negative): ignored with a
  logged warning; default used.
- **The gotcha**: **`docker-compose.yml` never lists `MAX_TAGS` in the
  dataservice's `environment:` block**, so under `docker compose up`, setting
  `MAX_TAGS` in `.env` has no effect whatsoever — verified by rendering the
  Compose config with a test override present and confirming the variable
  never reaches the container. `docker-compose.yml`'s own comment on this
  already says so directly: there is no pass-through line, so exporting
  `MAX_TAGS` in the shell or `.env` has no effect on a compose run, and a
  production override requires adding a literal `MAX_TAGS: "<value>"` line
  to that block for the run, then removing it afterward. `.env.example`
  matches this: it ships `MAX_TAGS` commented out, with a note that it only
  applies to a direct run (`go run ./cmd/dataservice`, `task dataservice`,
  `task smoke`), never to `docker compose up`.

## Storage and networking (both services, Compose)

### `DATA_DIR`

Read by both binaries, in `internal/storage/storage.go`'s `Dir()`. The single
directory both processes treat as the entire storage layer:
`assets.json`, `firstseen.json`, `tags.json`, `checkpoint.json`, `rates.json`,
`stats.json`, `traffic.json`, `history.json`, and the `index.bleve/` search index.

It also holds `publish-tmp/`, the temporary files of the publish or repair in
progress ([ADR 0015](architecture/decisions/0015-publishes-stream-through-temporary-files.md)).
A publish streams its list through files there instead of holding it in memory,
so the volume needs about 5 GB free beyond the data for a publish of 2.2 million
listings (the temporary files, the new index with its `listings.dat`, and the new
`assets.json`, which exist beside the old ones until the publish ends); a publish
that finds less refuses with "not enough free disk space" and changes nothing.
It checks three times: before its first temporary file, when the list file is
built, and once more after the index is built and just before it is published,
so a disk that filled during the build still stops the publish before anything
published changes. A scheduled repair that the disk refuses does not count as an
attempt: the `index-stale` marker and the listings repair record keep their
counts, the repair is tried again every 30 minutes, and the refusal is logged
as a warning once every 6 hours. The folder is emptied when the
publish ends, whether it worked or not, and at every dataservice start for a
process that died. The dataservice's memory peaks at about 1 GB of anonymous
memory in a publish, so `DATASERVICE_GOMEMLIMIT` does not bind at its default.

- **Format**: a filesystem path, relative or absolute.
- **Not a secret.**
- **Example** (local dev only): `DATA_DIR=./data`
- **If missing**: defaults to `data`, relative to wherever the process was
  started — convenient for a bare `go run`, since it keeps data in the
  working directory.
- **Under Docker Compose**: both services hardcode `DATA_DIR=/data` directly
  in `docker-compose.yml` — it is **not** wired to a `${DATA_DIR}`
  placeholder, so it cannot be overridden through `.env` at all for the
  containerized deployment. What *is* configurable is which host location
  `/data` maps to — see `DATA_PATH` below. Do not add a `DATA_DIR`
  environment override to `docker-compose.yml` unless you also change the
  volume's mount target to match; the two must agree, or the container reads
  and writes to a directory the volume never touches.

### `DATA_PATH`

A Compose-only variable — substituted into the top-level `volumes:` mapping
in `docker-compose.yml` (`${DATA_PATH:-itchgrep-data}`). No Go code reads it;
it decides what backs the container's `/data` mount.

- **Format**: either an absolute host path (a **bind mount** — the container
  reads and writes a real folder on the host filesystem) or left unset (a
  **named volume** — Docker manages the storage location itself, under
  `itchgrep-data`).
- **Not a secret.**
- **Example**: `DATA_PATH=/mnt/user/appdata/itchgrep/data`
- **If missing**: uses the named Docker volume `itchgrep-data`.
- **If set to a path that doesn't exist**: Docker creates it automatically
  on first `up`, owned by whichever user Docker runs as on the host — **not**
  the uid the container needs. See the next paragraph.
- **The consequence that matters**: both `webserver` and `dataservice` run
  as uid `65532` (a non-root user baked into their distroless base image —
  see `Dockerfile.webserver` and `Dockerfile.dataservice`). A **fresh named**
  volume works with no extra step: both images ship an empty `/data`
  directory owned by `65532:65532` (a `COPY --chown` in each Dockerfile), and
  Docker seeds a brand-new named volume's ownership from the image's own
  mount point on first use. A **named volume created by an older image
  build** (before that `COPY --chown` existed) is still root-owned, and
  upgrading onto this image alone doesn't fix it — see
  [docs/troubleshooting.md](troubleshooting.md) for the fix. A
  **bind-mounted** `DATA_PATH` is never `chown`'d automatically by Docker
  either way, so the first time you point it at a host directory you must
  run, once (`scripts/bootstrap-host.sh` does this automatically when run as
  root — see [docs/deployment.md](deployment.md)):

  ```
  chown -R 65532:65532 <DATA_PATH>
  ```

  Skipping this is not a degraded mode — both services fail to write, and
  the webserver can never open the search index at all. See
  [docs/troubleshooting.md](troubleshooting.md).

### `COMPOSE_PROJECT_NAME`

A Docker Compose built-in, not something any file in this repository
declares a default for — Compose falls back to the basename of the directory
`docker-compose.yml` lives in when this is unset.

- **Format**: a short identifier — letters, digits, underscores, hyphens; no
  spaces.
- **Not a secret.**
- **Example**: `COMPOSE_PROJECT_NAME=itchgrep`
- **If missing**: Compose derives it from the checkout directory's name. On
  the production host the checkout lives at
  `/mnt/user/appdata/itchgrep/src`, so an unset value there produces the
  project name `src`, **not** `itchgrep`.
- **Why it must be pinned in production**: both `container_name:` values in
  `docker-compose.yml` (`itchgrep-webserver`, `itchgrep-dataservice`) are
  fixed regardless of project name, but the project name still governs the
  network, the named volume, and the `cloudflared` container's name
  (`<project>-cloudflared-1`, the one service with no pinned name). Running
  `docker compose up` from `src/` without `COMPOSE_PROJECT_NAME` set creates
  a second, independent stack that fails to start — usually at network
  creation, because the pinned `172.30.99.0/24` subnet overlaps the first
  stack's, otherwise on the container-name conflict or the already-bound host
  ports. This happened in production; see
  [docs/troubleshooting.md](troubleshooting.md) for the fix and
  [docs/deployment.md](deployment.md) for why the production `.env` pins it.

### `CLOUDFLARE_TUNNEL_TOKEN`

Read only by the `cloudflared` service in `docker-compose.yml`
(`TUNNEL_TOKEN: "${CLOUDFLARE_TUNNEL_TOKEN:-}"`), which only exists at all
when the stack is brought up with `--profile public`.

- **Format**: an opaque token string issued by Cloudflare — long, base64-like
  text.
- **This is a secret.** It lives only in the production `.env` file, which
  is excluded from Git. Never print it, paste it into an issue, or commit it.
- **Obtaining a value**: creating a new tunnel from scratch is covered in
  [docs/infrastructure.md](infrastructure.md#creating-the-tunnel); rotating
  the token on an existing tunnel is covered in
  [docs/disaster-recovery.md](disaster-recovery.md#rotating-the-cloudflare-tunnel-token)
  (the authoritative page for the current dashboard path, since it does get
  reorganized over time). This entry only documents the variable itself.
- **Example** (obviously not real): `CLOUDFLARE_TUNNEL_TOKEN=example-fake-token-do-not-use`
- **If missing**: defaults to an empty string. Deliberately defaulted rather
  than required, so a plain local `docker compose up` (no `--profile
  public`) never needs a Cloudflare account. With the `public` profile
  active and this unset, `cloudflared` starts and exits immediately, saying
  so in its own logs.
- **If wrong** (expired, revoked, or mistyped): `cloudflared` fails to
  authenticate and keeps retrying; the tunnel never comes up, so the public
  site is unreachable while the loopback port keeps working normally. See
  [docs/troubleshooting.md](troubleshooting.md).

### `TRUST_PROXY_HEADERS`

Read only by the webserver, via `internal/web/ratelimit.go`'s
`TrustProxyHeaders()` (a `config.EnvBool` call). Governs whether the
per-client rate limiter and the access log trust the `CF-Connecting-IP` /
`X-Forwarded-For` request headers as the visitor's real address, instead of
the raw TCP connection address.

- **Format**: any string `strconv.ParseBool` accepts — `true`, `false`,
  `1`, `0`, `t`, `f`, `T`, `F`, `TRUE`, `FALSE`, `True`, `False`.
- **Not a secret.**
- **Example**: `TRUST_PROXY_HEADERS=true`
- **If missing**: defaults to `false` — the raw connection address is used.
  This is the only safe default for a stack that might also be reached
  directly, with no Cloudflare in front of it at all (a plain local `docker
  compose up`).
- **If set but invalid** (not a recognized boolean spelling): ignored with a
  logged warning; default (`false`) used.
- **Why the default matters**: those headers are attacker-controlled unless
  something upstream (Cloudflare) overwrites them first. Turning this on
  without a trusted proxy in front lets any client mint a fresh identity per
  request and bypass the rate limiter entirely. Turn it on only when
  `--profile public` (the Cloudflare tunnel) is in use, and always alongside
  `TRUSTED_PROXY_CIDRS` below.

### `TRUSTED_PROXY_CIDRS`

Read only by the webserver, in `internal/web/clientip.go`. Restricts which
peers' `TRUST_PROXY_HEADERS` trust actually applies to — a request must
arrive from **within** one of these networks (checked against the real
socket address, which a header can never spoof) before its proxy headers are
believed at all.

- **Format**: one or more CIDR blocks (a network address plus a prefix
  length, such as `172.30.99.0/24`), comma-separated.
- **Not a secret.**
- **Example**: `TRUSTED_PROXY_CIDRS=172.30.99.0/24`
- **If missing**: `docker-compose.yml` supplies `172.30.99.10/32` —
  `cloudflared`'s own fixed address on the Compose network (see its
  `networks:` entry in `docker-compose.yml`), not the whole subnet. A single
  address rather than the whole `172.30.99.0/24` matters because the
  webserver's host port, although bound to loopback, can still be reached by
  other host processes: Docker's userland proxy can
  deliver locally originated traffic to the container with the bridge
  gateway (which sits inside that /24) as the peer address, so trusting the
  whole subnet would let anything that can reach the published port at all
  impersonate a Cloudflare hop — a single `/32` only ever matches the one
  peer that is actually `cloudflared`. Running the webserver binary directly
  (outside Compose) with this unset means **no network is trusted at all**,
  even if `TRUST_PROXY_HEADERS=true` — the code has no built-in fallback of
  its own, only Compose supplies one.
- **If set but every entry is malformed**: each bad entry is skipped and
  logged individually; if nothing valid remains and
  `TRUST_PROXY_HEADERS=true`, a warning names the situation explicitly ("proxy
  headers will not be trusted from any peer").

### `RATE_LIMIT_RPS`

Read only by the webserver, in `internal/web/ratelimit.go`'s `NewLimiter()`
(a `config.EnvFloat` call). Per-client steady-state request budget — search
is not a cheap request (a fuzzy pass per word over the whole index), and
nothing else in the request path pushes back on a client sending many at
once.

- **Format**: a number (integer or decimal), requests per second.
- **Example**: `RATE_LIMIT_RPS=10`
- **If missing**: uses the default, `5`.
- **If set but invalid** (doesn't parse as a float): ignored with a logged
  warning; default used.
- **Special value**: `0` or any negative number **disables rate limiting
  entirely** — logged explicitly at startup so it's visible rather than
  silent.

### `RATE_LIMIT_BURST`

Read only by the webserver, alongside `RATE_LIMIT_RPS`. How many requests a
single client may send in a burst before the steady per-second rate applies.

- **Format**: a number.
- **Example**: `RATE_LIMIT_BURST=40`
- **If missing**: uses the default, `20`.
- **If set but invalid**: ignored with a logged warning; default used.

### `STANDBY_OF`

Read only by the webserver binary. When set, the process runs as a standby: it loads the same data and listens on `PORT` only while a GET of this URL does not answer 200 (see [ADR 0013](architecture/decisions/0013-standby-web-server.md)). It never writes `traffic.json`. `docker-compose.yml` sets it on `webserver-standby` and nowhere else; setting it on the main server would make that server close its own port.

- **Format**: an `http://` URL.
- **Example**: `STANDBY_OF=http://webserver-main:8080/healthz`
- **If missing**: the process is the main server.

### `HEALTH_PORT`

Read only by the webserver binary when `STANDBY_OF` is set. The standby's public port is closed most of the time, so its healthcheck (`/server -healthcheck`) asks this port instead.

- **Format**: a port number.
- **Example**: `HEALTH_PORT=8081`
- **If missing**: uses the default, `8081`.

### Container limits

`docker-compose.yml` gives every long-running service a memory limit (`mem_limit`), a process and thread limit (`pids_limit`), and, for the two Go services, a `GOMEMLIMIT`. They are the eight `*_MEM_LIMIT`, `*_GOMEMLIMIT`, and `*_PIDS_LIMIT` variables in the table above, named for their service (`WEBSERVER_`, `DATASERVICE_`, `CLOUDFLARED_`). Each is read from `.env` or the shell, and the default applies when it is unset.

- **Sizes.** The defaults are about three times the measured peak at full catalog size: the webserver peaks near 700 MB and gets 2 GB, the dataservice near 855 MB and gets 3 GB, and `cloudflared` gets 512 MB. A container that reaches its limit is killed by the kernel (`docker inspect` shows `OOMKilled=true`) and restarted by `restart: unless-stopped`.
- **`GOMEMLIMIT`.** Set it near 80% of the matching memory limit, and change the two together: a `GOMEMLIMIT` above the limit does nothing, and one far below makes the runtime collect garbage constantly. Raising only `*_MEM_LIMIT` leaves the Go service collecting as if it still had the old limit.
- **Process limit.** Go threads count against `pids_limit`, so the default of 512 is generous; a service that fails with `can't create new thread` or `resource temporarily unavailable` has hit it.
- **Why `mem_limit`.** It is the form plain `docker compose` applies. The `deploy.resources.limits` form is a Swarm setting that plain Compose ignores, so the file does not use it.
- **Not variables.** `cap_drop: [ALL]`, `no-new-privileges`, and `read_only: true` are fixed in the file; see [docs/infrastructure.md](infrastructure.md#container-limits-and-hardening).

### `PAGE_SIZE`

Read only by the webserver, in `cmd/webserver/main.go`'s
`initializeCache()`. How many assets are shown per page of search results.

- **Format**: a positive integer.
- **Example**: `PAGE_SIZE=48`
- **If missing or invalid** (doesn't parse as an integer): logged as an
  error naming the bad value, and `36` is used. Note this variable is parsed
  with its own inline `strconv.ParseInt` call rather than the shared
  `internal/config` helpers the crawl-tuning variables use, so the exact log
  wording differs, though the fallback behavior is the same in spirit.
- **Worth knowing before you change it**: it's fixed for the life of a
  running server. Changing it changes what "page 2" of a previously shared
  search URL means, so treat it as a deploy-time setting, not something to
  flip casually on a live site.

### `PORT`

Read by both binaries — `cmd/webserver/main.go`'s `resolvePort()` and the
equivalent inline logic in `cmd/dataservice/main.go` — as the TCP port each
listens on **inside its own container or process**. Not the port a browser
or `curl` uses from outside a container; see `docker-compose.yml`'s `ports:`
mappings for that (`127.0.0.1:62685:8080` for the dataservice,
`127.0.0.1:62686:8080` for the webserver, both mapping to the same internal `8080`).

- **Format**: a numeric TCP port, `1`–`65535`.
- **Example**: `PORT=8081`
- **If missing**: defaults to `8080` for both binaries.
- **If set to something that isn't a usable port** (non-numeric, or a port
  already in use): the process fails to bind and exits — logged as `Server
  failed: ...` (webserver) or `Server failed to start: ...` (dataservice).
  See [docs/troubleshooting.md](troubleshooting.md) for what that looks like
  from `docker ps`.
- **Under Docker Compose**: both services hardcode this to `8080` inside the
  container; changing it there also requires updating the matching `ports:`
  mapping in `docker-compose.yml` (and, for the webserver, the tunnel's
  `http://webserver:8080` route). The `healthcheck:` needs no change:
  `/server -healthcheck` reads the same `PORT` through `resolvePort()`.
  When running two binaries directly on the same machine (see
  [docs/getting-started.md](getting-started.md)), they need **different**
  values — `Taskfile.dist.yml` sets `8080` for `dataservice` and `8081` for
  `webserver` for exactly this reason.

### Cloudflare cache purge after a publish

Read only by the dataservice (`cmd/dataservice/purge.go`). After a publish
succeeds (a crawl, a light update, a games publish, `catalog-publish`
with or without `-remove-scanned`, or a rebuild of the index that rewrites
`assets.json`), the dataservice asks Cloudflare to purge everything cached for
the zone, so visitors see the new data at once instead of when each cached page
expires. It is off unless **both** `CF_ZONE_ID` and `CF_PURGE_TOKEN` are set,
and it says so once in the log at start. The purge never blocks or fails a
publish: it runs after the publish, in the background (a one-shot command waits
for it before it exits), tries twice, and logs a failure.

- **`CF_ZONE_ID`**: the zone's id, from the Cloudflare dashboard's overview page.
- **`CF_PURGE_TOKEN`**: an API token limited to *Zone, Cache Purge, Purge* for
  that one zone. It is sent as a bearer token to
  `https://api.cloudflare.com/client/v4/zones/<id>/purge_cache` and is never
  logged. Keep it in the server's `.env`, not in the repository.
- **`CF_PURGE_ORIGIN_URL`** (optional): the address of any cacheable page of
  the webserver as the dataservice reaches it, for example
  `http://webserver:8080/help`, which is the default in `docker-compose.yml`. The webserver loads a new dataset in the
  background on the first request after `assets.json` changes, so the
  dataservice asks this page, and purges only once its `Last-Modified` (the
  time of the data it serves) is not before `assets.json`'s. It asks every
  3 seconds with the User-Agent `itchgrep-purge-check`, which the webserver
  leaves out of its request log, its counters and `traffic.json` only for a
  direct `GET /help` that answers 200 with no `CF-Connecting-IP` or
  `X-Forwarded-For` header (so the default URL's path matters); the same
  User-Agent from anyone else is logged and counted. Left empty, the
  purge just waits `CF_PURGE_DELAY` and relies on a request arriving in that
  time.
- **`CF_PURGE_DELAY`** (default `2m`): the wait used without
  `CF_PURGE_ORIGIN_URL`. A Go duration.
- **`CF_PURGE_MAX_WAIT`** (default `10m`): how long to wait for the webserver
  with `CF_PURGE_ORIGIN_URL`; when it runs out the purge is sent anyway and
  the log says so.
- **If missing**: no purge is sent.

**`dataservice purge-cache`** purges the same zone at once, with no wait for
the origin and no publish. The server's gate runs it after a healthy deploy, a
rollback or a data restore, because none of those publishes and the edge would
otherwise keep the previous release's or the previous data's pages until they
expire:

```
docker compose --profile public run --rm --no-deps dataservice /dataservice purge-cache
```

It uses the same settings and the same request as the purge after a publish
(`CF_ZONE_ID` and `CF_PURGE_TOKEN`; `CF_PURGE_ORIGIN_URL`, `CF_PURGE_DELAY` and
`CF_PURGE_MAX_WAIT` do not apply) and never logs the token. Without both
settings it logs that it is off and exits `0`. It tries twice, ten seconds
apart, and exits `1` only if both attempts fail, with the reason in the log. It
reads nothing from the data directory.

## Host log-export scripts

These three variables are read by shell scripts that run directly on the
Unraid host, outside Docker Compose. See
[docs/deployment.md](deployment.md) for when and how they run, and
[docs/observability.md](observability.md) for what the files they produce
contain.

### `LOG_EXPORT_DIR`

Read by `scripts/export-logs.sh`. Where the follower writes `access.jsonl`,
`security.jsonl`, and `app.log` (webserver) and `crawler.log` (dataservice).

- **Format**: an absolute host filesystem path.
- **Not a secret.**
- **Example**: `LOG_EXPORT_DIR=/mnt/user/appdata/itchgrep/logs`
- **If missing**: defaults to `/mnt/user/appdata/itchgrep/logs`, which is
  also the default `BASE_PATH`-relative `logs/` directory
  `scripts/bootstrap-host.sh` creates.
- **If set to a path that doesn't exist**: the script creates it (`mkdir
  -p`) on startup.
- **Changing it on an existing deployment**: also update the matching path
  in `scripts/itchgrep-logrotate.conf` (or let `export-logs.sh` reinstall it
  automatically — it rewrites that file's path on every run when
  `LOG_EXPORT_DIR` differs from the checked-in default), and update the
  Unraid User Scripts entry if it references the path directly.

### `CONTAINER_NAME`

Read independently by **two** scripts with the same default:
`scripts/export-logs.sh` (the webserver container to follow the logs of —
see `DATASERVICE_CONTAINER_NAME` below for the dataservice side of that same
script) and `scripts/update.sh` (which container to poll for a healthy
status after an update). They are not linked to each other — setting one
does not set the other.

- **Format**: a Docker container name.
- **Not a secret.**
- **Example**: `CONTAINER_NAME=itchgrep-webserver`
- **If missing**: defaults to `itchgrep-webserver`, matching the
  `container_name:` pinned in `docker-compose.yml`.
- **If wrong** (names a container that doesn't exist, or isn't running):
  `export-logs.sh` logs repeated "cannot inspect" retries and eventually
  exits non-zero after about 5 minutes; `update.sh` waits out its 60-second
  health-check timeout and then prints rollback guidance, even if the actual
  deploy succeeded under a different container name.
- **When to change it**: only for a second, differently named stack on the
  same host (a staging copy) — not for normal operation.

### `DATASERVICE_CONTAINER_NAME`

Read only by `scripts/export-logs.sh`, the dataservice-side counterpart to
`CONTAINER_NAME` above — the follower now runs two independent reconnect
loops, one per container, so each needs its own name.

- **Format**: a Docker container name.
- **Not a secret.**
- **Example**: `DATASERVICE_CONTAINER_NAME=itchgrep-dataservice`
- **If missing**: defaults to `itchgrep-dataservice`, matching the
  `container_name:` pinned in `docker-compose.yml`.
- **If wrong**: the same "cannot inspect" retry-then-give-up behavior as
  `CONTAINER_NAME` above, but scoped to the dataservice follower only — the
  script treats either follower giving up as a reason to stop both and exit
  non-zero (see `scripts/export-logs.sh`'s own comment on `main`), so a wrong
  value here still takes down webserver log capture too, not just the
  dataservice's.
- **When to change it**: only for a second, differently named stack on the
  same host — not for normal operation.

### `RECONNECT_DELAY_SECONDS`

Read only by `scripts/export-logs.sh`. Delay between attempts to reattach to
the container's log stream after a disconnect (a restart, an image rebuild,
a Docker daemon reload).

- **Format**: a positive integer, seconds.
- **Example**: `RECONNECT_DELAY_SECONDS=10`
- **If missing**: defaults to `5`.
- **If set but not a valid positive integer**: the script's `sleep` call
  fails on that value at runtime — treat this as a script parameter to set
  correctly rather than one with graceful fallback behavior.

## Host bootstrap script

### `BASE_PATH`

Read only by `scripts/bootstrap-host.sh`. The parent directory under which
`src/` (the checkout), `logs/` (`LOG_EXPORT_DIR`'s default), and `data/`
(`DATA_PATH`'s typical value) are created.

- **Format**: an absolute host filesystem path.
- **Not a secret.**
- **Example**: `BASE_PATH=/mnt/user/appdata/itchgrep`
- **If missing**: defaults to `/mnt/user/appdata/itchgrep`, matching every
  other default in this table that assumes the standard Unraid layout.
- **If changed from the default**: every other path-based default in this
  document (`DATA_PATH`, `LOG_EXPORT_DIR`, `CONTAINER_NAME`'s implicit
  assumptions) is written relative to `/mnt/user/appdata/itchgrep` and does
  **not** follow a changed `BASE_PATH` automatically — you'd need to set
  each of them explicitly to match. This script is normally run once, at
  first setup; see [docs/deployment.md](deployment.md).

## A variable you might find in old notes

If you find `INDEXER_TIMEOUT_SECONDS` in old notes or shell history, it's
dead: no Go source, script, or `docker-compose.yml` reads it. It belonged to
a one-shot "indexer" bootstrap sidecar container that has since been removed
(`docker-compose.yml`'s own header comment describes the removal);
`scheduleCrawls` in `cmd/dataservice/main.go` now starts the first crawl on
its own, with no sidecar or timeout involved.
