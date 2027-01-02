# Infrastructure

itchgrep depends on several things that live outside this repository: a physical host, Docker, Cloudflare, GitHub, and itch.io itself. This document describes each piece, what it's for, and what breaks if it disappears. It assumes no prior familiarity with Docker, DNS, or Cloudflare.

For the application's own configuration (environment variables), see [docs/configuration.md](configuration.md). For step-by-step deployment procedures, see [docs/deployment.md](deployment.md). For the CI pipeline, see [docs/ci-cd.md](ci-cd.md).

## The Unraid host

Production runs on an Unraid server. The operator reports this is owner-operated hardware, not a cloud VM or a managed host — there is no provider dashboard or SLA behind it; if the machine fails, someone has to physically repair or replace it.

### Directory layout

Three directories under `/mnt/user/appdata/itchgrep/` hold everything the deployment needs:

| Directory | Purpose |
|---|---|
| `src/` | The git checkout of this repository — what `docker compose` is run from, and what `scripts/update.sh` pulls into. |
| `logs/` | `LOG_EXPORT_DIR` — where `scripts/export-logs.sh` writes `access.jsonl`, `security.jsonl`, `app.log`, and `crawler.log`. See [docs/observability.md](observability.md). |
| `data/` | `DATA_PATH` — the crawl database, bind-mounted into both containers at `/data`. See [docs/disaster-recovery.md](disaster-recovery.md) for what's in it. |

`scripts/bootstrap-host.sh` creates all three (`mkdir -p`, idempotent — safe to re-run) on first-time setup, or after restoring an appdata backup. When run as root (the normal case on Unraid), it also `chown`s `data/` to `65532:65532`, the uid both container images run as; run as any other user, it skips that step and prints the command to run by hand.

### The host has no `git` binary

Unraid does not ship `git`. `scripts/update.sh` (the production update runbook) and any manual clone both work around this by running the `alpine/git` Docker image instead of a native command. The command below uses the bare image name for readability; `scripts/update.sh` pins the image by tag and digest in its `GIT_IMAGE` line.

```
docker run --rm -v "$(pwd)":/git alpine/git -c safe.directory=/git pull https://github.com/SkilledAlpaca/itchgrep.git main
```

`-c safe.directory=/git` is required because git refuses to operate on a repository it doesn't itself own by default, and the checkout's on-disk owner (whatever uid created it) rarely matches the uid git runs as inside this throwaway container.

**What breaks if this is missed:** nothing automatically — but running a bare `git pull` on the host will fail with "git: command not found," which can look like a broken deployment rather than a missing tool.

### `/etc` is a ramdisk, wiped every boot

Unraid's root filesystem — including `/etc` — is a tmpfs ramdisk rebuilt from scratch on every array start. Anything dropped into `/etc` by hand (for example, a `logrotate` config) silently disappears at the next boot. `scripts/export-logs.sh` works around this for its own `logrotate` config by reinstalling `/etc/logrotate.d/itchgrep` from `scripts/itchgrep-logrotate.conf` on every single run — see [docs/observability.md](observability.md) for the detail.

**What breaks if you forget this quirk:** any manual system-level config change made directly under `/etc` (not just the logrotate one) is lost on the next reboot with no warning, unless the thing that depends on it also reinstalls it the way `export-logs.sh` does.

### The log follower's User Scripts entry

`scripts/export-logs.sh` is not run by Docker Compose — it runs continuously on the host as an Unraid **User Scripts** plugin entry named `itchgrep-log-export`, configured **"At Startup of Array,"** background-only. See [docs/deployment.md](deployment.md) for the install steps.

**What breaks if this entry is missing or stops running:** request, security, webserver application, and crawler logs stop being captured into durable, rotated files. The application itself is unaffected — logs still accumulate inside Docker's own capped 30 MB `json-file` buffer per container (see [docs/observability.md](observability.md)) — but you lose the ability to investigate anything older than that buffer, and the 30-day retention guarantee silently stops applying to nothing (there's nothing left to rotate).

**What breaks if the whole host disappears:** total outage of everything — the site, the crawl, the logs. See [docs/disaster-recovery.md](disaster-recovery.md#full-host-loss-recovery) for the rebuild procedure.

## Docker and Compose

### Project name is pinned

The operator reports `COMPOSE_PROJECT_NAME=itchgrep` is set explicitly in the production `.env` file. Docker Compose otherwise derives the project name from the checkout directory's own name — and every container, network, and named-volume name it creates is derived from that project name. Pinning it means those names stay stable regardless of what the checkout directory is actually called.

**What breaks if it isn't pinned (or is changed):** `scripts/export-logs.sh`'s two container-name defaults (`itchgrep-webserver` and `itchgrep-dataservice`) still work regardless, because both are separately pinned by `container_name:` in `docker-compose.yml` — the project name doesn't govern either. What does still shift with the project name is the named Docker volume (when `DATA_PATH` is unset): an unpinned or changed project name means Compose creates (or looks for) a *different* named data volume than the one already holding the crawl database — effectively starting from an empty `/data` on the next `docker compose up`, invisibly, with no error. A bind-mounted `DATA_PATH` (production's setup) isn't affected by this, since it names an absolute host path rather than a project-derived volume name.

### Two services, two optional ones

`dataservice` (crawls itch.io, builds the index) and `webserver` (serves the site) always run. `cloudflared` and `webserver-standby` are opt-in, behind a Compose profile:

```
docker compose --profile public up -d
```

`webserver-standby` is a second copy of the web server that keeps the site up while `webserver` is replaced on an update (see [ADR 0013](architecture/decisions/0013-standby-web-server.md)). It runs the same image and shares the data volume, the limits and the hardening of `webserver`, so it holds a second copy of the data in memory: about 0.4 GB at rest with the full index, up to about 1 GB while it reloads. Its container is `itchgrep-webserver-standby`, it publishes no port, and its network alias is `webserver`, the same name `webserver` answers to; `webserver` also has the alias `webserver-main`, which only it answers to and which the standby probes. It is in the `public` profile because `cloudflared` is the only thing that connects to the shared name.

**What breaks if the standby is missing or stopped.** Nothing at normal times. The site still works from `webserver` alone, and the next update has the short gap while `webserver` is replaced. **What breaks if the standby's alias is lost:** `cloudflared` never reaches it, so it covers nothing. **What breaks if `webserver-main` is lost from `webserver`:** the standby's probe never succeeds and it keeps its port open, so a share of the new connections goes to it and the Stats page misses those requests.

A local `docker compose up` (no `--profile public`) never starts `cloudflared` or the standby and needs no Cloudflare account at all — the webserver is still reachable directly at `http://localhost:62686` (from the host; the port is bound to loopback).

### The pinned network subnet

`docker-compose.yml`'s `networks:` block pins the Compose network to a specific subnet rather than letting Docker allocate one automatically:

```yaml
networks:
  default:
    ipam:
      config:
        - subnet: 172.30.99.0/24
```

This exists for one specific reason: `cloudflared` is pinned to `172.30.99.10` on this network (its `networks: default: ipv4_address:` entry), and the webserver's `TRUSTED_PROXY_CIDRS` (see [docs/configuration.md](configuration.md#trusted_proxy_cidrs)) defaults to exactly that one address, `172.30.99.10/32` — not the whole subnet, because traffic through Docker's userland proxy can arrive from the bridge gateway, which sits inside the `/24`. Without a *pinned* subnet, Docker's automatic address assignment can shift across a daemon restart or a second stack on the same host, so that address could stop belonging to `cloudflared`: real visitor IPs stop being honored, or the wrong peer gets trusted.

**What breaks if the subnet changes without updating `TRUSTED_PROXY_CIDRS` to match:** the webserver stops honoring the proxy headers Cloudflare sends, so every visitor is logged and rate-limited as if they were the single IP of the Cloudflare tunnel connection itself — one visitor's abusive traffic can rate-limit every other visitor.

### `restart: unless-stopped`

Every long-running service carries this restart policy, so Docker brings each back up after a crash or a full host reboot — without it, a reboot would leave `cloudflared` in particular reconnecting its tunnel to an origin that never came back up, serving public `502`s while the Cloudflare tunnel dashboard reports the tunnel itself as healthy (because the tunnel connection *is* fine — only the origin behind it is down).

### Container limits and hardening

Every long-running service (`dataservice`, `webserver`, `webserver-standby`, `cloudflared`) carries the same hardening, written once in `docker-compose.yml` as the `x-hardening` block and merged into each service:

| Setting | Effect |
|---|---|
| `cap_drop: [ALL]` | The process holds no Linux capabilities. None is needed: the Go services bind `8080`, above the privileged range, and run as uid `65532`. |
| `security_opt: [no-new-privileges:true]` | A setuid binary or file capability cannot raise the process above what it started with. |
| `read_only: true` | The container's root filesystem is read-only. The Go services write only to the `/data` volume (their temporary files go there too, so a rename stays on one filesystem), and `cloudflared` writes nothing, so no `tmpfs` is mounted. |

Each service also has its own limits: `mem_limit` (2 GB for the webserver, 3 GB for the dataservice, 512 MB for `cloudflared`), `pids_limit`, and for the Go services `GOMEMLIMIT` at about 80% of the memory limit. They use the `mem_limit` and `pids_limit` keys because plain `docker compose` honors those and ignores `deploy.resources.limits`. Every value can be overridden from the environment; see [docs/configuration.md](configuration.md#container-limits).

**What breaks if a limit is too low.** A container over its memory limit is OOM-killed and restarted, which looks like a restart loop (see [docs/troubleshooting.md](troubleshooting.md#webserver-container-unhealthy-or-restart-looping)). The webserver's search concurrency and result depth are bounded in code (`internal/cache/slots.go`, `cache.MaxIndexResults`), so a flood of searches queues and is refused with a `503` instead of growing memory toward the limit.

**What breaks if a service needs to write elsewhere.** A write outside `/data` fails with `read-only file system`. Nothing in the current code does this. A new feature that needs scratch space should write under `/data`, or its service should get a small `tmpfs: [/tmp]` entry; do not drop `read_only`.

## Cloudflare

### What a Cloudflare Tunnel is

`cloudflared`, running as a container in this stack, dials **outbound** to Cloudflare and keeps that connection open. Cloudflare then proxies public requests for `itchgrep.com` down that same outbound connection to the webserver. No inbound port is ever opened on the host, no port forwarding is configured on the router, and the origin's real network address never appears anywhere in DNS — it cannot be reached at all except through Cloudflare. This is a stronger property than a firewall rule: there is no port to scan or forget to close.

The tunnel routes the public hostname at `http://webserver:8080` — the Compose service name, resolved on the Compose network, not `localhost`. That name resolves to two containers, `webserver` and `webserver-standby`: the standby listens only while `webserver` is not serving, and a connection refused by one goes on to the other address (see [Two services, two optional ones](#two-services-two-optional-ones)).

**The `cloudflared` version.** The image on the `cloudflared` service's `image:` line in `docker-compose.yml` is pinned by release tag and by the digest of its multi-architecture index, and the tunnel runs with `tunnel --no-autoupdate run`, so the version changes only when someone edits that line. Releases from 2026.12.1 on look up their bootstrap settings through DNS when the container starts, so the container needs working DNS at startup, and 2026.12.2 requires TLS 1.3 for its connections to Cloudflare's edge. A network that blocks or rewrites either might keep the tunnel from connecting. After a version change, watch `docker logs` for the tunnel registering its connections before you rely on it. Since 2026.10.6 the official image also turns auto-update off itself (`NO_AUTOUPDATE`), so the flag is now redundant but harmless.

**The dataservice must never be given a public hostname.** Its `/trigger-fetch` endpoint takes no authentication and starts a multi-hour crawl on a bare `POST` — see [docs/configuration.md](configuration.md) and `cmd/dataservice/main.go`'s `handleFetchTrigger`. A public route to it, on any port, would hand any visitor who finds it a button to fire at will.

### Creating the tunnel

This is a one-time setup step, needed before the first `--profile public`
deploy (see [docs/deployment.md](deployment.md)) and again if the tunnel
itself is ever recreated from scratch (rather than just re-tokened — see
[docs/disaster-recovery.md](disaster-recovery.md#rotating-the-cloudflare-tunnel-token)).

1. In the Cloudflare dashboard for the account that owns `itchgrep.com`, go
   to **Networking** → **Tunnels** (moved out of the separate Zero Trust
   dashboard in February 2026), and create a new tunnel. **Dashboard navigation labels change over time** — Cloudflare
   has already reorganized tunnel management once (see
   [docs/disaster-recovery.md](disaster-recovery.md#rotating-the-cloudflare-tunnel-token)
   for the dated note on that move); if this path doesn't match what you
   see, look for "Tunnels" under whatever networking section the current
   dashboard shows, and correct this document once you've found it.
2. Copy the token the dashboard shows you into the production `.env` file as
   `CLOUDFLARE_TUNNEL_TOKEN` — see
   [docs/configuration.md](configuration.md#cloudflare_tunnel_token).
3. Add a public hostname route: `itchgrep.com` → `http://webserver:8080`.
   `webserver` is the Compose service name, not `localhost` — `cloudflared`
   resolves it on the Compose network, the same way `docker-compose.yml`'s
   own header comment for the `cloudflared` service describes.
4. Bring the stack up with `--profile public` (see
   [docs/deployment.md](deployment.md)) and confirm the tunnel shows
   connected in the dashboard.

**This project's existing production tunnel's exact configuration** (when it
was created, its exact route list beyond the one described above, any
additional settings) is `UNKNOWN — REQUIRES HUMAN CONFIRMATION` — see
[docs/open-questions.md](open-questions.md#4-full-cloudflare-account-inventory)
for the standing entry covering the full Cloudflare account inventory; this
section isn't a second copy of that question, just the creation steps for
setting up a tunnel from nothing.

### WAF rules

Last changed on 2026-12-29. The rules were created after an incident in August 2026, when Googlebot (from the `66.249.64.0/19` range) and OpenAI's `OAI-SearchBot` exhaustively crawled every filter-permutation query URL the site's UI can generate — an effectively unbounded URL space, since every tag/price/sort combination is its own URL. The code-level fix for the same incident is `robots.txt`'s `Disallow: /*?*` (`internal/web/robots.go`); both bots respect it, so the WAF rules are a backstop for crawlers and scanners that don't.

There are three kinds of rule: one blocks known scanner and scraper traffic, one asks for a browser check on some search pages, and one limits the request rate. Passing the browser check needs JavaScript and sets a Cloudflare cookie, which the privacy page mentions.

The exact expressions, exceptions, and limits aren't in this repository, because it is public and they would tell a scraper how to avoid the rules. The operator keeps them in private notes, and the Cloudflare dashboard is the source of truth. Before you change how the site requests pages in the background, check the change against the live rules.

**What breaks if these rules are removed:** nothing breaks immediately, but the site is exposed to the same exhaustive-crawl pattern from any bot that ignores `robots.txt` — each such crawl runs the expensive fuzzy-search path on every hit (see `internal/web/robots.go`'s own comment).

### Page and fragment caching

The pages (`/`, `/tags`, `/tag/{slug}`, `/trends`, `/help`, `/new`, `/about`, `/privacy`, `/saved`, `/shared`) and the fragments htmx fetches (`/results`, `/results/tags`) send `Cache-Control: public, max-age=300` and `Cloudflare-CDN-Cache-Control: public, max-age=3600, stale-while-revalidate=86400, stale-if-error=604800`, and a `Last-Modified` (below). Browsers reuse a copy for five minutes. Cloudflare's edge may reuse it for an hour. `/stats` sends `max-age=60` and no edge lifetime, because a stale traffic page invites "is the site down?" reports. `/feed` keeps its own one-hour lifetime, for scoped feeds too, and `/sitemap.xml` its one-day lifetime. Both carry the same `Last-Modified` as the pages and answer `If-Modified-Since` with a `304`, so a reader or a crawler that polls gets no body until a publish or a release changes it. `/help` lists only the controls the loaded data has (categories, Hidden gems, More filters), so it changes with a publish and is stamped with the data time like the other pages. `/shared` is the same shell for every link, and the cards it asks for are never cached.

The full policy on a cacheable page is two headers. `Cache-Control: public, max-age=300` is all a browser sees. `Cloudflare-CDN-Cache-Control: public, max-age=3600, stale-while-revalidate=86400, stale-if-error=604800` is read by Cloudflare only: it uses it for the edge, ignores `s-maxage` in `Cache-Control` while it is present, and strips it before the response leaves for a visitor. With the two stale directives the edge may answer from an expired copy for up to a day while it refreshes in the background, and for up to a week when the origin or the tunnel is down, so recently seen pages stay up through an outage. Keeping them out of `Cache-Control` matters because browsers honour `stale-while-revalidate` and `stale-if-error` there too. A `304` repeats both headers. Neither the CDN header nor the stale directives are sent on anything else: `no-store`, the short policy for damaged data and for a page past the last result, the 404, redirects (which keep `Cache-Control: public, max-age=300, s-maxage=<edge>` and no stale directives), `/shared/listings`, rate-limit answers, and `/stats`. The edge lifetime is `EDGE_TTL_SECONDS`, one hour by default, for every cacheable page except searches: a narrowed first page of results on `/` and `/results` stays at one hour whatever the setting, because searches are counted when they reach the origin and a longer edge lifetime would make the public counter undercount more (tag pages are on the setting). That choice is made from the request's path and query alone (`narrowedFirstPage`), never from `HX-Current-URL` or another header, because Cloudflare's cache key has the URL and no headers: two requests for one URL share one cached copy and must get the same lifetime. The search counter (`isSearchRequest`) may still read `HX-Current-URL`. Raise `EDGE_TTL_SECONDS` above 3600 only once the gate purges the cache after deploys, rollbacks and data restores as well as after publishes (`dataservice purge-cache`, see [deployment.md](deployment.md)); until then a new release or restored data is invisible at the edge for that long.

**Early Hints.** The full pages that answer `200` (`web.EarlyHints`, by path: the home and search pages, `/new`, `/tag/{slug}`, `/tags`, `/trends`, `/help`, `/about`, `/privacy`, `/saved`, `/shared`, `/stats`) carry a `Link` header with a `preload` (`as=style`) for each fingerprinted stylesheet, in the order the page links them (`templates.StylesheetURLs`), and, on the pages that show covers (home and search, `/new`, tag pages), a `preconnect` to `https://img.itch.zone`. Cloudflare sends a cached page's `Link` header as a `103 Early Hints` response, so the browser starts on the stylesheets and the image connection before the HTML arrives. Fragments, errors, redirects, and `304` answers get none. The hashes come from the same function the templates use, so they change with each release, and a test holds the list to the `<link>` tags. Early Hints has to be switched on for the zone (Speed, Optimization, Early Hints).

The data changes only on a crawl publish, which is weekly by default, so up to an hour of edge staleness after a publish is accepted. The zone's Cache Rule respects origin headers, so the lifetime needs no dashboard change. The rule makes these paths eligible for caching, with edge TTL "use cache-control header if present, bypass cache if not" and browser TTL "respect origin": `(http.request.uri.path in {"/" "/results" "/about" "/stats" "/new" "/feed" "/saved" "/shared" "/trends" "/help" "/results/tags" "/sitemap.xml" "/opensearch.xml"}) or starts_with(http.request.uri.path, "/tag/")`. A new cacheable route needs adding to that expression, or Cloudflare treats it as dynamic. Respect origin matters: the zone's browser cache TTL is 4 hours, and it would otherwise override the five-minute browser lifetime. Smart Tiered Cache is on, so edge locations fill from a regional upper tier instead of each asking the origin. Edge caching also means `/stats` counts only requests that reach the origin. A page past the last result (a stale deep link after a publish shrinks a result list) keeps the short browser lifetime and gets no edge lifetime, so the edge does not pin "no more results". Every page after the first sends the short policy on a `304` too, because answering one takes no search and so cannot tell whether the page is past the end.

**Validator.** `Last-Modified` is the later of the data time and the moment the webserver process started (`handler.lastModified`, to the second). The data time alone would let a deploy that changes only code answer `304` to a client holding a page rendered by the previous release, with its old markup and old script names. A restart therefore invalidates every client copy once. The data time is never later than the clock: an `assets.json` stamped in the future sends the current time as `Last-Modified` and shows the current time as the index date, and the cache reloads whenever the file's time differs from the loaded one, so a later publish is picked up even when its time is earlier. While no dataset has loaded, every page (including `/about`, `/saved`, and `/sitemap.xml`) sends `Cache-Control: no-store` and no `Last-Modified`, so a shared cache cannot hold the not-ready site after data arrives.

A reload that fails (a panicking or corrupt index, an unparseable `assets.json`) leaves the loaded data in place and is logged once. The same unchanged files are not tried again for 5 seconds, then 10, doubling to a minute, so a broken publish costs one parse and not one per request, and any change to `assets.json`, the index directory, or its bolt file is tried at once. A `tags.json`, `stats.json`, or `rates.json` that exists but cannot be read keeps its last good value (logged once); only a file that is gone clears what it fed. A bolt file that panicked on open is not opened again, because the panic leaves a descriptor open on it that nobody can close, and a second open would read the same damage again (or, for the dataservice's read-write open, wait out the lock timeout); a repair made in place to that same file needs a restart, while a new publish replaces the directory and loads by itself. A new publish replaces the directory and loads by itself.

When a copy expires, the client revalidates with `If-Modified-Since`. Each cacheable handler first brings the cache up to date if storage holds a newer `assets.json` (`Cache.EnsureFresh`, which starts the reload in the background and never waits for it when data is already loaded, and waits as long as it takes when nothing is loaded), then answers `304 Not Modified` without running a search or rendering when the client's date is at least the validator (`handler.notModified`). A client whose copy is older than the data or the process, or a request that carries `If-None-Match` (the server sends no `ETag`), gets a full `200`. `HEAD` is answered the same way, with no body, on every cacheable route including `/results` and `/results/tags`.

**Time-dependent words.** The pages write the index's age as absolute dates, because a cached or revalidated copy can be read long after it was rendered: "Last index" and the date under the header logo, and "Next update about" in the note in the disclaimer (the disclaimer leaves the last update's date to the header, and leaves the index line out on Stats, which has its own "Updated" and "Next update about" under the title, and on Trends, About, and the 404). A date can't be wrong later, and the data time behind it is also the page's `Last-Modified`, so a publish changes the validator and the next revalidation brings the new date. The one wording that depends on the clock is the stale-crawl warning ("The crawl may have stopped."). The server renders it, for scripting off and for the first paint, from the clock at render time. `app.js` recomputes it from `data-stale-at` on load and after every swap, so a cached copy shows the right state. The update is a text change only, with no live region. `app.js` can also write relative labels ("3 days ago") for any `<time data-relative>` element, with the same bucket rules as `templates.Freshness`, but no page template emits one today. `internal/web/templates/testdata/freshness_wording.json` pins the age wording and the stale threshold for the Go side in CI. CI has no JavaScript runtime, so the `app.js` side is held to the same table by a manual, local browser check with a mocked clock; change a rule in Go, update the table, and rerun that check.

**Tag list fragment.** `/results/tags` returns the whole ranked tag list for a set of filters. The page links it as `/results/tags?...&v=<data time>-<app.js fingerprint prefix>`, so each data generation, and each deploy that changes the script, is its own cache key, and `app.js` replaces the tag list with the response instead of appending to it. A page from before a publish and a fragment from after can then never leave a repeated or missing tag. `app.js` treats any non-200 answer as a failed fetch: the existing list stays, a "More tags" press falls back to its link, and a later focus of "Find a tag" retries. The request is not a page view: `/stats` counts it under `other`, not under `/results`. The rows are parsed once and then moved, not copied, into the open list (and out of it again when the list closes, changes order, or is replaced), so the fetched rows stay the one source for the finder and for both orders. Before a swap replaces the results region, `app.js` takes the open list out of the page, so htmx does not walk thousands of rows or copy them into the history snapshot, and puts it back if the swap does not happen. In the open list, `content-visibility: auto` lays out and paints only the rows near the view; a row with a name over 24 characters, which may wrap to a third line, is always laid out.

**Release mismatch.** The edge caches a page and the fragments it fetches independently, so for up to the edge lifetime after a deploy a page rendered by the old release can request a fragment that the new origin renders (or the reverse). The two disagree about markup, and swapping one into the other once nested the whole results region inside a tag link. Every full page therefore carries `<meta name="itchgrep-build">` and every `/results` and `/results/tags` response, errors included, carries `X-Itchgrep-Build` with the same value: the first 12 hex characters of the SHA-256 of the executable, so a restart of one binary keeps its ID and only a new build changes it. The header is stored with the cached response, which is how a cache hit the origin never saw still names its release, and there is no `Vary`. In `htmx:beforeSwap`, `app.js` compares the two, and on a difference cancels the swap and navigates to the page-level URL (the `HX-Push-Url` header, else `/results?...` mapped to `/?...`; `/results/tags` reloads), once per target build per tab through `sessionStorage`. A purge does not cover this, because it cannot reach a tab left open across the deploy or a browser copy inside `max-age`. Pages already open on a release that predates the check cannot run it, so they age out with the edge TTL.

### Static asset caching

The zone's Browser Cache TTL (4 hours) overrides the origin's `Cache-Control` for anything shorter, and Cloudflare's edge keeps its own copy. Serving CSS and JS at fixed URLs therefore meant a deploy could pair new HTML with the old stylesheet and script for hours.

The templates now link content-fingerprinted paths, such as `/static/app.3f2a9c1b7d04.css` (`internal/web/static/static.go`, `templates.Asset`). The hash is the first 12 hex characters of the file's SHA-256, computed at startup, so every release that changes a file names a URL no cache has seen. A request whose hash matches the current file is served with `Cache-Control: public, max-age=31536000, immutable`. The bare name (`/static/app.css`) is served with `max-age=300`. So is a well-formed but stale hash (`/static/app.<any other 12 hex characters>.css`): the handler serves the current file, never with `immutable`. This covers the window after every deploy. Cloudflare caches the HTML pages for the origin's `s-maxage` (an hour), and browsers keep back/forward copies, so for up to an hour after a deploy some HTML can still name the previous hashes. (A browser's own copy is revalidated against the process start time, so a deploy is never answered with a `304` for old markup, but a shared cache that has not yet expired is not asked.) A `404` there would give those visitors an unstyled page without scripts, which is the incident this scheme exists to prevent. Unknown files, the wrong extension, and a hash segment that is not exactly 12 lowercase hex characters return `404`.

The image build strips the comments and extra whitespace from `app.css`, `app.js`, `collections.js`, and `width.js` before `go build` embeds them (`Dockerfile.webserver`, with the `esbuild` pinned in `tools/go.mod`). Only the image's copy changes: the repository keeps the commented sources, and `go run`, `go test`, and the CI run use them as they are. The fingerprint is computed from the embedded bytes, so it names the minified file that is served. The flags allow nothing else: whitespace and comments only (no renaming, no CSS rewriting, no lowered syntax, non-ASCII text kept as written), and a `/*!` or `@license` comment stays. `htmx.min.js` is already minified, and `vendor/fleeceforge-chrome/` is left as the kit published it, so the manifest check in `vendor_test.go` describes the bytes that are served.

The CSS, JS, and SVG files are also compressed once at startup, at gzip level 9 (`static.Gzipped`), and the handler sends that copy, with `Content-Encoding: gzip`, `Content-Length`, and `Vary: Accept-Encoding`, to a client that accepts gzip. No compression runs per request, and the copy is smaller than the level 5 the middleware makes. A `HEAD` or a `Range` request gets the plain file. Brotli would need a new Go module, so it is not used.

The fingerprint is in the path on purpose, not a `?v=` query string. That keeps asset caching independent of the zone's cache level (whether it keys on the query string) and of the query-string WAF rules above. Nothing in the zone needs to be purged on deploy.

### DNS

`itchgrep.com` resolves through Cloudflare's DNS (the operator owns the domain — see the README for the project's ownership and attribution note). DNS records and the domain registration are managed by the operator outside this project's scope. The zone's TLS/proxy mode is not verifiable from this repository — see [docs/open-questions.md](open-questions.md).

**What breaks if Cloudflare (the account, or the service generally) disappears:** total outage of the public site — `itchgrep.com` stops resolving to anything reachable, and even if DNS somehow still resolved, the tunnel that makes the origin reachable at all depends on the same account. The stack itself keeps running unaffected and stays reachable from the host itself (`http://127.0.0.1:62686`) the entire time, since the webserver's port binding doesn't depend on Cloudflare in any way. It is not reachable from the LAN: the port is bound to loopback.

## GitHub

The repository is `SkilledAlpaca/itchgrep` (public), a GPL-3.0 fork of `wintermute-cell/itchgrep`. It hosts:

- The source code and commit history.
- GitHub Actions CI — see the `on:` block in `.github/workflows/ci.yml` and [docs/ci-cd.md](ci-cd.md) for when it runs.
- The issue tracker, which is the contact address both `security.txt` and the crawler's own `User-Agent` header point back to (see below, and [docs/open-questions.md](open-questions.md) for who actually monitors it).

**What breaks if GitHub access is lost:** no new deploys can be pulled — `scripts/update.sh` pulls from this exact URL, and a first deploy clones from it — and CI stops running for anyone. The already-running production stack is entirely unaffected until the next update is needed. Security reports sent to the linked issue tracker would go unseen.

## itch.io

itch.io is the upstream data source: everything the site indexes and serves comes from crawling itch.io's public browse pages. There is no API key or partnership — this is a polite, identified scraper.

### Identification

Every outbound request carries a `User-Agent` header identifying the crawler and linking back to this repository:

```
itchgrep/1.0 (+https://github.com/SkilledAlpaca/itchgrep)
```

(`internal/fetcher/fetcher.go`, constant `UserAgent`, set in `doGet`.) This points at the fork, not the original upstream project — the fork is who is actually making the requests, and the whole point of the link is to reach them.

### Rate and politeness posture

- **2 requests/second by default** (`SCRAPE_RPS`, `defaultScrapeRPS` in `internal/fetcher/fetcher.go`), paced by a shared rate limiter across every concurrent worker. This rate is fixed, not adaptive — see [docs/dependencies.md](dependencies.md) for why.
- A **fleet-wide pause**: if itch.io returns `429 Too Many Requests`, every worker (not just the one that saw the 429) is held back for the `Retry-After` duration itch.io sent.
- A **shared cookie jar**: itch.io was measured to refuse cookieless clients with a `429` about half the time regardless of request rate — the fetcher carries a persistent cookie jar specifically to avoid this.

**What breaks if itch.io blocks the crawler, or changes its page markup enough to break parsing:** crawls fail or under-collect. A coverage gate (`COVERAGE_FLOOR`, default 0.75) refuses to *publish* a run that collected too little of the catalog, leaving the previous, still-good dataset in place rather than replacing it with a worse one. The site keeps serving the last successfully published data indefinitely — there is no automatic alert for "the crawl has been failing for weeks," so this is something to watch for (see [docs/observability.md](observability.md)'s "what warrants attention" table) rather than something the system surfaces on its own.

## Summary: single points of failure

| Dependency | If it disappears | Blast radius |
|---|---|---|
| Unraid host | Total outage | Everything — see [docs/disaster-recovery.md](disaster-recovery.md) |
| Cloudflare | Public site unreachable | Public access only — the stack keeps running, and is reachable from the host itself on `127.0.0.1:62686` |
| GitHub | No new deploys, CI stops, security contact unreachable | Deployment and maintenance workflow, not the running site |
| itch.io | Crawl data goes stale | Search results age; the site keeps serving what it already has |
| The `itchgrep-log-export` User Scripts entry | Logs stop being durably captured | Observability only — the site itself is unaffected |
