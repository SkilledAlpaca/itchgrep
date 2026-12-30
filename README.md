<!-- LTeX: language=en-US -->

<img src="internal/web/static/logo.svg" alt="itchgrep logo" width="120">

# itchgrep

Search itch.io's games and game assets by any word in the title, author, description, or tags. The live site is at [itchgrep.com](https://itchgrep.com/).

itch.io lets you browse by tag, but it has no text search scoped to assets, and any one browse view stops at 200 pages. itchgrep crawls the catalog into its own search index, so a search can reach listings that a browse view can't.

<table>
  <tr>
    <td>
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset=".github/screenshot-home-dark.png">
        <img src=".github/screenshot-home-light.png" alt="The itchgrep home page in the light theme: a header with the itchgrep wordmark and navigation, a wide search box, a block of popular tags, and a grid of listing covers.">
      </picture>
    </td>
    <td width="30%">
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset=".github/screenshot-phone-dark.png">
        <img src=".github/screenshot-phone-light.png" alt="The itchgrep home page on a phone in the light theme: the search box and tags stacked in one column above a two-column grid of listing covers.">
      </picture>
    </td>
  </tr>
</table>

The images follow your system's light or dark setting. The site has its own light and dark toggle too. Cover art and creator names are blurred in these images because they belong to the listings' creators, not to this project.

## Features

- **Games and assets.** Search both, or use the All, Assets, and Games tabs to pick one. Each tab shows how many results it holds for your current search and filters. If a tab shows 0, opening it can still list looser matches that have only some of your words. Games are still being added, so a game you can't find may still be on itch.io.
- **Text search.** One search matches titles, authors, descriptions, and tags. Small typos are fine, and quotation marks match an exact phrase.
- **Hashtag search.** Type `#` to find a tag, and `-#` to hide one. `knight #low poly -#horror` searches for "knight" in listings tagged "low poly" and hides listings tagged "horror". You can combine up to four shown and four hidden tags.
- **Explicit listings.** Listings with an explicit tag (adult, nsfw, porn, hentai, sex, erotic, futa, or futanari) are hidden by default, and every count leaves them out. The line under the results offers a Show link, and `explicit=show` in the address does the same. A search for one of those tags shows its listings without asking.
- **Price.** Filter by Free, Paid, Under $5, Under $20, or a custom range with your own minimum and maximum.
- **Currencies.** Show prices as listed, or converted to another currency with European Central Bank reference rates. A converted price is marked as approximate and carries the date of its rate.
- **Similar.** Each listing in the search results has a Similar link that opens the listings most like it. Sharing more tags ranks higher, and rare tags count for more than common ones.
- **Sorting.** Best match (when you searched for text), Most similar (on a Similar list), Popular, Recently added, Cheapest, or A to Z.
- **Saved.** Save listings to a page of your own. The list stays in your browser and never reaches the server.
- **New.** A page of assets by the date itchgrep first found them, newest first, with an Atom feed. Games aren't on it.
- **Stats.** Searches over time and the size of the index at each update, with a table behind each chart.
- **Privacy.** No accounts, no ads, and no cookies of its own. The [privacy policy](https://itchgrep.com/privacy) is one short page.
- **Light and dark.** A toggle in the header remembers your choice.
- **Full width.** A header button that stretches the listing grid to the window edges.
- **How to search.** A popup with examples, opened with the `?` button in the search box or with Shift + `/`.
- **Keyboard shortcuts.** Ctrl + F (Command + F on a Mac) goes to the search box, and a second press opens the browser's own find. A checkbox in the How to search popup turns off both shortcuts.
- **Loading more results.** The "Load more results" button loads the next page. Infinite scroll is off by default. The infinity button beside the filters turns it on and remembers your choice.
- **Works without JavaScript.** Every filter is a plain link or form, and every search is a URL you can share. The app itself needs no JavaScript, but on itchgrep.com the Cloudflare check needs it for searches opened as a full page:

  ```text
  /?q=pixel+art                                text search
  /?q="pixel art"                              exact phrase
  /?tags=2d,pixel-art&not=3d                   require tags, hide one
  /?kind=games&price=free&sort=popular         games only, free, most popular
  ```

itchgrep aims to conform to WCAG 2.2 Level AA. The [accessibility statement](ACCESSIBILITY.md) explains how that was evaluated, lists the known limitations, and says how to report a barrier.

## How it works

Two Go programs share one data directory and nothing else:

- **`dataservice`** crawls itch.io on a schedule, builds a search index, and publishes it. It collects assets first and publishes them, then refreshes the popular games and publishes again, so a games problem never costs the site its assets. A separate scan, started by hand, reads itch.io's sitemap to add the rest of the games. An optional light mode reads new listings daily and refreshes the older ones in turn, with far fewer requests.
- **`webserver`** serves the pages from the index that `dataservice` last published. It never contacts itch.io.

In production, a Cloudflare Tunnel sits in front of `webserver`, so the origin has no open inbound port. [docs/architecture.md](docs/architecture.md) has the full picture.

## Quick start

You need [Docker Engine and the Docker Compose plugin](https://docs.docker.com/get-docker/).

To build and start both programs, run the following:

```sh
git clone https://github.com/SkilledAlpaca/itchgrep.git
cd itchgrep
docker compose up --build
```

The site is at [localhost:62686](http://localhost:62686). The pages that search answer `503` until the first crawl publishes, and a full crawl takes hours. To get a small, fast crawl instead, set `SCRAPE_MAX_PAGES` first. To work on the source without rebuilding containers, follow [docs/getting-started.md](docs/getting-started.md).

## Configuration

Everything is an environment variable. [docs/configuration.md](docs/configuration.md) lists each one with its default, where it's read, and what happens when it's wrong. `.env.example` is the template for your own `.env` file.

## Being polite to itch.io

itchgrep is a guest on itch.io's servers. The crawler keeps to these rules, and a fork should too:

- It sends two requests a second by default (`SCRAPE_RPS`), and it backs off and pauses when itch.io answers `429` or an error.
- It identifies itself with its own User-Agent, and it never requests the paths that itch.io's `robots.txt` disallows.
- It stops instead of pushing through when itch.io refuses it.
- The webserver never calls itch.io, so visitors don't add load there. Every listing links to its itch.io page, where people download or buy it.

If you raise the rate or add a new kind of request, keep to the same limits. [docs/configuration.md](docs/configuration.md#scrape_rps) explains the rate setting.

## Documentation

| To do this | Read |
| --- | --- |
| Set up a dev environment, build, and run | [docs/getting-started.md](docs/getting-started.md) |
| Understand how the system fits together | [docs/architecture.md](docs/architecture.md) |
| Look up an environment variable | [docs/configuration.md](docs/configuration.md) |
| Deploy or update the production host | [docs/deployment.md](docs/deployment.md) |
| Understand the hosting setup | [docs/infrastructure.md](docs/infrastructure.md) |
| Diagnose a problem | [docs/troubleshooting.md](docs/troubleshooting.md) |
| Back up, restore, or recover | [docs/disaster-recovery.md](docs/disaster-recovery.md) |
| Read logs, metrics, and health checks | [docs/observability.md](docs/observability.md) |
| See why a design decision was made | [docs/architecture/decisions/](docs/architecture/decisions/) |

[docs/README.md](docs/README.md) indexes every page. [MAINTAINER.md](MAINTAINER.md) covers running the site day to day.

## Contributing

Outside pull requests are welcome, but one person maintains the project, so open an issue first for anything large. [CONTRIBUTING.md](CONTRIBUTING.md) has the checks a change must pass. To report a security problem, see [SECURITY.md](SECURITY.md).

## Credit and license

itchgrep was created by [winterveil](https://github.com/wintermute-cell), and the original is at [wintermute-cell/itchgrep](https://github.com/wintermute-cell/itchgrep). This repository is a fork run by FleeceForge. winterveil isn't involved in it. The fork rebuilt the search index and its scoring, the crawler that reaches past a browse view's page limit, games, the interface, and the operational tooling, on top of winterveil's original interface and crawler design.

The fork was written with [Claude Code](https://claude.com/claude-code), Anthropic's coding agent, under human direction and review. It runs in production and its tests pass, but it's agent-written code, so read it before you trust it with anything of yours.

itchgrep is licensed under [GPL-3.0](LICENSE).
