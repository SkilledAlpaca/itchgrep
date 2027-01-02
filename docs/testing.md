# Testing

The suite is expected to pass in full on every commit (`go test ./...
-count=1`). Some packages have no test files at all — see "What is not
tested, and why" below. This page explains what that suite actually covers,
what it honestly does not, how to run it, how to add to it, and how to read a
failure.

This page deliberately quotes no test counts, because they change with almost
every pull request. To count them yourself, list the top-level test functions
and the packages that have none:

```
go test ./... -list . | grep -c '^Test'
go test ./... -list . | grep '^?'
```

The second command prints one line per package with `[no test files]`.

## What is tested

Nearly everything that does not require a live network connection to itch.io is covered, and covered thoroughly — this codebase favors many small, narrowly-named tests over few broad ones. Some examples of what's exercised:

- **Pure logic with no I/O at all** — the crawl planner (`internal/fetcher/planner_test.go`: slice validity, URL grammar, page-count arithmetic), the rate limiter's pause/epoch bookkeeping (`internal/fetcher/fetcher_test.go`), price parsing (`pkg/money/money_test.go`), the coverage-floor and backoff decisions (`cmd/dataservice/main_test.go`).
- **HTML/XML parsing against fixed input** — `ParseAssetPage` against real captured HTML fragments (`internal/fetcher/parse_test.go`), the Atom feed and sitemap XML (`internal/web/templates/render_test.go`, `internal/web/sitemap_test.go`).
- **HTTP behavior against a fake server** — `internal/fetcher/tags_test.go` points `baseURL`/the tag-directory URL at an `httptest.Server` to test `DiscoverTags`, `FetchAssetPage`'s 404-as-exhausted handling, and retry/429 behavior, without ever reaching the real itch.io.
- **Storage round-trips against a real temporary filesystem** — `internal/storage/storage_test.go` writes and reads back every artifact listed in [Data lifecycle](architecture.md#data-lifecycle) using `t.TempDir()`, including the atomic-rename publish sequence.
- **The index-self-heal decision and rebuild** — `cmd/dataservice/selfheal_test.go` builds real fixture indexes (a valid scorch one, a mangled `index_meta.json`, a missing directory) and asserts `indexNeedsRebuild` and the rebuild path both behave correctly against each.
- **HTTP handlers end to end, in-process** — `internal/web/handlers_test.go` builds a real `cache.Cache` loaded from fixture data and drives handlers through `httptest.NewRecorder()`, asserting on status codes, headers, and rendered content.
- **Rendered templates** — `internal/web/templates/render_test.go` renders real `templ` components to a string and asserts on the resulting HTML, including cross-cutting properties like "every page credits the original author" (`TestAttributionSurvivesOnEveryPage`).
- **Concurrency-sensitive code** — `internal/cache`'s single-flight background refresh (including swaps landing mid-request, in `internal/web/swap_test.go`), the crawler's mutex-guarded `record`/`checkpoint` methods, and the rate limiter's fleet-wide pause all have tests that exercise them from multiple goroutines.

## The fixture dataset

`cmd/fixture` writes a deterministic dataset to `DATA_DIR` with no network, through `storage.BuildIndex`, `storage.PublishIndex`, and the other `storage.Put*` functions the dataservice publishes with. It is what the webserver, browser tests, and chaos tests run against.

```sh
go run ./cmd/fixture -data ./data-fixture             # 5,000 assets, 2,000 games
go run ./cmd/fixture -data ./data-fixture -n 500 -games 200
DATA_DIR=./data-fixture PORT=8081 go run ./cmd/webserver
```

Flags: `-n` (assets, default 5,000), `-games` (default 2,000), `-seed` (default 1), `-history` (crawl records, default 12), `-data` (default `$DATA_DIR`, else `./data`), and `-now` (the RFC 3339 instant the dataset is dated against). The same flags and seed write the same `assets.json`, `firstseen.json`, `tags.json`, `stats.json`, `history.json`, `traffic.json`, and `rates.json`; only file modification times follow the clock. Running it again into the same directory replaces the dataset.

The most popular entries are the worst cases: an 84-character unbroken title, a 64-character tag, right-to-left, Chinese, Japanese, and emoji titles, HTML-like text in titles, authors, descriptions, and a tag, entries with no description, no thumbnail, or no tags, one with 40 tags, a huge price, a `$0` pay-what-you-want entry, a price in every currency `pkg/money` reads plus one it cannot, and names that differ only by accents. Thumbnails are data URIs or `img.itch.zone`-shaped URLs, so they stay inside the content security policy; most of the second kind fail to load offline, which is what exercises the placeholder. `cmd/fixture/fixture_test.go` checks all of it.

## What is not tested, and why

Be honest with yourself about this list before changing any of it — a passing suite does not mean these paths are safe to assume correct.

- **The live crawl path itself.** `runAssetsPhase` and `runGamesPhase` (`cmd/dataservice/main.go`) are the functions that actually call `fetcher.GetCatalogCount` and `fetcher.FetchAssetPage` against `https://itch.io` for real. Nothing in the suite runs them against the real site, which would be fragile, slow, and rude to itch.io. They are variables (`crawlAssetsPhase`, `crawlGamesPhase`), so `cmd/dataservice/games_test.go` replaces them with fakes and runs the whole of `fetchAndStoreAssets` around them against a temporary data directory: the publish order, the carry-over, a games failure, panic, or thin result, the first-seen rules, per-catalog coverage, and a restart in the games phase are all tested that way, with the real index build and the real storage. What is tested below that is every piece the two phases are built from: the coverage-floor gate (`TestCheckCoverageFloorRejectsBelowFloor`), the `FirstSeen`-stamping diff logic (`TestStampFirstSeenMarksOnlyGenuineNewcomers`), tag/recency accumulation (`TestRecordAccumulatesTagsAcrossSlices`), and the index build itself (`storage.BuildIndex`, exercised through `selfheal_test.go`'s rebuild tests and the publish tests). The actual live crawl is verified in practice by the [smoke test](glossary.md#smoke-test-scrape_max_pages) (`SCRAPE_MAX_PAGES`), run by hand — see [getting-started.md](getting-started.md). A smoke crawl with `SCRAPE_MAX_PAGES=30` fetches at most 60 pages: 30 for the assets phase and 30 for the games phase.
- **`fetcher.GetCatalogCount`.** The live request to itch.io is not tested. The per-catalog address it reads (`countURL`, a map keyed by catalog) is overridden by a few tests (`internal/fetcher/deadline_test.go`, `crawlfix_test.go`) to check how it stops on a canceled context or a refusal, but no test feeds it a real count page, so the reading of the number itself is covered only by those paths and by inspection. It is a small function (fetch one page, regex out a number).
- **`cmd/dataservice/rates.go`'s `fetchECBRates`.** The real HTTP call to the European Central Bank is not tested; only the resulting XML *parsing* is, indirectly, via `pkg/money`'s own parse tests. `chooseRates`'s fallback chain (live fetch → stored snapshot → baked-in table) is exercised in comments and by inspection, not by a test that forces the live fetch to fail.
- **`internal/logging`.** This package has no test file at all. It is a thin wrapper around the standard library's `log` package, which lowers the risk, but a change here is genuinely unverified by the suite.
- **`pkg/models`.** Mostly covered, but not all of it: it has tests for the dates, page details, game tags, genres, price ranges and tag slugs (`dated_test.go`, `details_test.go`, `gametags_test.go`, `genre_test.go`, `pricerange_test.go`, `tagslug_test.go`, `models_test.go`). The rest of its data-shape definitions (`Asset`, `IndexedAsset`, and so on) and small derived-field methods (`AuthorKey`, `RecencyRank`) are exercised indirectly through the packages that call them (`internal/storage`, `internal/cache`).
- **Real container behavior** — the Dockerfiles, the `nonroot` user's filesystem permissions, `docker-compose.yml`'s health checks and restart policies. These are infrastructure, not Go code, and are outside what `go test` can reach; see [deployment.md](deployment.md) for how that's verified instead.

If you're about to touch any of the above, treat it as changing untested code: read it slowly, and consider whether the change is small enough to reason about by hand or whether it's worth writing the test that's missing first.

## How to run everything

Generate the `templ` files first — nothing in `internal/web/templates` compiles without them (see [languages/go.md#templ](languages/go.md#templ)):

```sh
templ generate
go test ./... -count=1
```

`-count=1` forces every package to actually re-run its tests rather than reusing a cached "this package's inputs haven't changed" result from Go's test cache — worth using whenever you want to be sure, at some small cost in speed.

**A single package:**

```sh
go test ./internal/cache/...
```

**A single test, or every test matching a pattern** (`-run` takes a regular expression matched against test names):

```sh
go test ./internal/cache/... -run TestTagUniverseIsLoadedFromDiscoveryNotFromThisPublishsAssets
go test ./cmd/dataservice/... -run TestBackoff       # matches every test starting with TestBackoff
```

**Verbose output**, showing every test name and its pass/fail as it runs, rather than only a summary:

```sh
go test ./... -v -count=1
```

## How to add a test

Follow the convention every existing test file already uses (see [languages/go.md#testing-convention](languages/go.md#testing-convention) for the mechanics of `t.Helper()`, `t.TempDir()`, and `t.Setenv()`):

1. Put it in `<subject>_test.go`, in the same directory and `package` as the code it tests.
2. Name it `TestSomethingDescriptive` — state the behavior being verified in the name itself, long if it needs to be. A reader should be able to understand what's guaranteed just from `go test -v` output, without opening the file.
3. Use `require` (from `testify`) for a precondition the rest of the test can't proceed without (a fixture that failed to load, a nil that would panic on the next line); use `assert` for the actual behavior being checked, so one failing assertion doesn't hide a second one right after it.
4. If the test needs the filesystem, use `t.TempDir()` and, if the code under test reads `DATA_DIR`, `t.Setenv("DATA_DIR", t.TempDir())` — see `internal/cache/cache_test.go` for the pattern. Go cleans both up automatically when the test ends, including on failure.
5. If the test needs to fake an HTTP dependency, point the relevant package-level `var` (`baseURL`, `countURL` (a map, one address per catalog), `tagDirectoryURL`, `browseSitemapURL` — all in `internal/fetcher`) at an `httptest.Server`, and restore it with `t.Cleanup` — see `internal/fetcher/tags_test.go` for the pattern.
6. Run the new test on its own first (`go test ./path/... -run TestYourNewTest -v`) to confirm it actually exercises what you think it does before running the full suite.

## How to read a failure

`go test` prints, for each failing test, the file and line of the failed assertion, what was expected, and what was actually found — `testify`'s `assert`/`require` output is deliberately verbose about this. A few things specific to this codebase's failure modes:

- **A failure in `internal/web/templates`** almost always means either a `.templ` file was edited without running `templ generate` afterward (the compiled template still reflects the old source — re-run it and try again), or a rendered string genuinely changed shape; the assertion will usually show the offending HTML fragment directly.
- **A failure in `internal/storage` or `internal/cache`** that mentions a path under `/tmp` is almost always fine to re-run once — but if it persists, check whether the test's `t.TempDir()`/`t.Setenv("DATA_DIR", ...)` setup is missing, since a test that accidentally reads the *real* `DATA_DIR` (or no `DATA_DIR` at all, falling back to `./data`) will behave inconsistently between machines and between runs.
- **A `panic` inside a test**, rather than a clean `assert`/`require` failure, usually means a `nil` was dereferenced where a fixture should have supplied a real value — check the setup a few lines above the panic's line number, not the line itself.
- **CI failures that don't reproduce locally** are most often the `gofmt` check (`.github/workflows/ci.yml`) — run `gofmt -l .` (excluding `*_templ.go` files) locally before pushing — or `govulncheck` flagging a newly disclosed vulnerability in an existing dependency, which is a real finding to investigate, not a flake.
