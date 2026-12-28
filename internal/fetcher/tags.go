package fetcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"itchgrep/internal/logging"
	"itchgrep/pkg/models"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// tagDirectoryURL is itch.io's own directory of asset tags, and the best seed
// available: it lists the whole asset tag vocabulary in one document (~607
// slugs, and ?page= does not extend it - later pages repeat the same set).
//
// It matters because the alternatives undercount badly. The browse sitemap
// carries only ~39 asset facets, and a breadth-first walk of co-tag links from
// those converges at ~135 tags - a clique of popular tags that link to each
// other. The long tail is invisible from there, and the long tail is exactly
// what makes assets reachable: an entry can only be paged through completely
// if it carries a tag small enough to fit under the 200-page cap.
//
// robots.txt disallows /search but not /tags.
var tagDirectoryURL = "https://itch.io/tags/assets"

// gameSeedURLs are the tag directories to seed game discovery from, in the
// same spirit as the asset directory: whole vocabularies in one document each.
// Genres are the canonical taxonomy; platforms, styles and tools carry the
// long tail of co-tags the BFS then widens from.
var gameSeedURLs = []string{
	"https://itch.io/tags/genres",
	"https://itch.io/tags/platforms",
	"https://itch.io/tags/styles",
	"https://itch.io/tags/tools",
}

// browseSitemapURL is the sitemap itch.io advertises in robots.txt. It is the
// fallback seed if the tag directory ever moves or stops parsing.
//
// Package-level vars so tests can point them at an httptest.Server.
var browseSitemapURL = "https://itch.io/sitemaps/browse.xml"

// DefaultMaxTags bounds discovery. itch.io's tag vocabulary has a long tail of
// near-empty tags that cost a request each and cover nothing, and without a
// bound a BFS over co-tag links has no natural stopping point.
//
// The bound matters for wall-clock, not just politeness: discovery costs one
// request per tag, so at one request per second a full 1000-tag pass takes
// ~17 minutes on its own. That is why the result is cached (see
// storage.PutTags) and why the limit is configurable.
const DefaultMaxTags = 1000

// tagLinkPattern matches the asset-facet links that appear both in the browse
// sitemap and in the co-tag lists on each facet page.
var tagLinkPattern = regexp.MustCompile(`/game-assets/tag-([a-z0-9][a-z0-9-]*)`)

// gameLinkPattern matches game-facet links, which appear in two canonical
// forms: tag-<slug> for most tags, and genre-<slug> for the genre taxonomy.
// Both refer to the same facet vocabulary and the slug alone is the identity -
// a genre slug requested as tag-<slug> is 301'd to the genre- form, which the
// client follows - so both forms collapse to one bare slug.
var gameLinkPattern = regexp.MustCompile(`/games/(?:tag|genre)-([a-z0-9][a-z0-9-]*)`)

// linkPatternFor returns the tag-link pattern for a catalog.
func linkPatternFor(catalog Catalog) *regexp.Regexp {
	if catalog == CatalogGames {
		return gameLinkPattern
	}
	return tagLinkPattern
}

// gameCountPattern extracts the result count from a facet page. It renders
// two ways on the same page - `<div class="game_count">36,324 results</div>`
// and `<nobr class="game_count"> (36,324 results)</nobr>` - so the leading
// space and parenthesis both have to be optional.
var gameCountPattern = regexp.MustCompile(`game_count[^>]*>\s*\(?([\d,]+)`)

// maxPausedTagRetries is how many times one facet page is asked again after a
// redirect hop was held back by a pause (ErrHopPaused).
const maxPausedTagRetries = 3

// DiscoverTags walks itch.io's tag universe for one catalog, returning each
// tag with the number of entries carrying it.
//
// It breadth-first searches from the facets listed in the catalog's tag
// directories, harvesting the co-tag links every facet page offers (~31 per
// page). Passing a non-nil seed skips the directory fetch entirely, which is
// how tests stay off the network.
//
// Every request goes through doGet, so discovery is paced by the same limiter
// as the scrape and carries the session cookie.
func DiscoverTags(catalog Catalog, seed []string, maxTags int) ([]models.Tag, error) {
	tags, _, err := DiscoverTagsCtx(context.Background(), catalog, seed, maxTags, 0)
	return tags, err
}

// DiscoverTagsCtx is DiscoverTags with a bound on its cost, and it reports
// what it spent. maxRequests, when positive, caps every request discovery
// makes - the directory documents and each facet page, failures included - and
// the walk stops when it is spent, having visited the seeds in the order the
// directories list them. That order is alphabetical, so an allowance smaller
// than the directory leaves out the tags late in the alphabet. Zero means no
// cap. ctx ends the walk early, the tags found so far still being returned. The
// second result is the number of requests made.
func DiscoverTagsCtx(ctx context.Context, catalog Catalog, seed []string, maxTags, maxRequests int) ([]models.Tag, int, error) {
	d, err := DiscoverTagsFull(ctx, catalog, seed, maxTags, maxRequests)
	return d.Tags, d.Requests, err
}

// TagDiscovery is what one discovery pass found and spent.
type TagDiscovery struct {
	Tags     []models.Tag
	Requests int
	// Failed are the slugs whose facet pages were requested and could not be
	// read, so a caller keeping an earlier vocabulary knows which entries the
	// pass said nothing about.
	Failed []string
}

// DiscoverTagsFull is DiscoverTagsCtx that also names the facets it could not
// read.
func DiscoverTagsFull(ctx context.Context, catalog Catalog, seed []string, maxTags, maxRequests int) (TagDiscovery, error) {
	if maxTags <= 0 {
		maxTags = DefaultMaxTags
	}
	requests := 0
	if seed == nil {
		var err error
		seed, requests, err = discoverySeed(ctx, catalog, maxRequests)
		if err != nil {
			return TagDiscovery{Requests: requests}, fmt.Errorf("seeding tag discovery: %w", err)
		}
	}
	if len(seed) == 0 {
		return TagDiscovery{Requests: requests}, fmt.Errorf("no seed tags found")
	}

	seen := make(map[string]bool, len(seed))
	queue := make([]string, 0, len(seed))
	for _, s := range seed {
		if !seen[s] {
			seen[s] = true
			queue = append(queue, s)
		}
	}

	tags := make([]models.Tag, 0, len(queue))
	var failed []string
	for len(queue) > 0 && len(tags) < maxTags && (maxRequests <= 0 || requests < maxRequests) && ctx.Err() == nil {
		slug := queue[0]
		queue = queue[1:]

		requests++
		count, coTags, err := fetchTagPage(ctx, catalog, slug)
		// A hop that would have waited out a pause past the request's time was not
		// sent, so it is tried again; the next attempt waits the pause out in front
		// of the first request, where the time is not bounded. Bounded, and each
		// try is a request against the allowance.
		for try := 0; errors.Is(err, ErrHopPaused) && try < maxPausedTagRetries && ctx.Err() == nil && (maxRequests <= 0 || requests < maxRequests); try++ {
			requests++
			count, coTags, err = fetchTagPage(ctx, catalog, slug)
		}
		if err != nil {
			// One unreachable facet must not abort a discovery pass that has
			// already cost hundreds of requests.
			logging.Warning("Tag discovery: skipping %q: %v", slug, err)
			failed = append(failed, slug)
			continue
		}
		tags = append(tags, models.Tag{Slug: slug, Count: count, Catalog: catalog.Kind()})

		for _, co := range coTags {
			if !seen[co] && len(seen) < maxTags {
				seen[co] = true
				queue = append(queue, co)
			}
		}
	}

	sort.Slice(tags, func(i, j int) bool { return tags[i].Count > tags[j].Count })
	logging.Info("Tag discovery: %d tags in %d requests, %d pages unreadable", len(tags), requests, len(failed))
	return TagDiscovery{Tags: tags, Requests: requests, Failed: failed}, nil
}

// discoverySeed returns the slugs to start the walk from, preferring the
// catalog's tag directories and falling back to the browse sitemap for assets.
//
// The fallback is deliberately quiet about which one it used only in the happy
// path: a silent drop from ~607 seeds to ~39 would cost most of the catalog's
// reachability while still producing a plausible-looking crawl.
//
// The second result is the number of requests made, and maxRequests, when
// positive, stops the directories being read once it is spent. The slugs come
// back in document order, directory by directory, genres first.
func discoverySeed(ctx context.Context, catalog Catalog, maxRequests int) ([]string, int, error) {
	requests := 0
	if catalog == CatalogGames {
		var slugs []string
		for _, u := range gameSeedURLs {
			if maxRequests > 0 && requests >= maxRequests {
				break
			}
			requests++
			got, err := fetchTagLinks(ctx, catalog, u)
			if err != nil {
				logging.Warning("Game tag directory %s unavailable: %v", u, err)
				continue
			}
			slugs = append(slugs, got...)
		}
		if len(slugs) == 0 {
			return nil, requests, fmt.Errorf("no game tag seeds parsed")
		}
		logging.Info("Game tag directories: %d seeds", len(slugs))
		return slugs, requests, nil
	}
	requests++
	slugs, err := fetchTagLinks(ctx, catalog, tagDirectoryURL)
	switch {
	case err != nil:
		logging.Warning("Tag directory %s unavailable (%v), falling back to the browse sitemap; expect far fewer tags and lower coverage", tagDirectoryURL, err)
	case len(slugs) == 0:
		logging.Warning("Tag directory %s parsed to zero tags, falling back to the browse sitemap; expect far fewer tags and lower coverage", tagDirectoryURL)
	default:
		logging.Info("Tag directory: %d asset tags", len(slugs))
		return slugs, requests, nil
	}
	requests++
	slugs, err = fetchTagLinks(ctx, catalog, browseSitemapURL)
	return slugs, requests, err
}

// fetchTagLinks pulls every facet slug referenced by a document. It serves
// every seed source, which happen to need identical handling: the sitemap is
// XML and the directories are HTML, but the slugs are in <loc> and href
// attributes that the catalog's link pattern matches the same way.
func fetchTagLinks(ctx context.Context, catalog Catalog, url string) ([]string, error) {
	resp, _, err := doGetCtx(ctx, url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(limitBody(resp.Body))
	if err != nil {
		return nil, err
	}
	return uniqueTagSlugs(linkPatternFor(catalog), string(body)), nil
}

// fetchTagPage returns a facet's entry count and the co-tags it links to.
//
// Genre slugs are requested in their tag- form and itch.io 301's them to the
// canonical genre- page; the client follows that redirect, and the HTML it
// lands on carries the same game_count and co-tag links either way.
func fetchTagPage(ctx context.Context, catalog Catalog, slug string) (int64, []string, error) {
	s := Slice{Catalog: catalog, Tags: []string{slug}}
	resp, _, err := doGetCtx(ctx, baseURL+s.Path())
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, nil, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(limitBody(resp.Body))
	if err != nil {
		return 0, nil, err
	}
	html := string(body)

	count, err := parseGameCount(html)
	if err != nil {
		return 0, nil, err
	}

	coTags := uniqueTagSlugs(linkPatternFor(catalog), html)
	// A page always links to itself; that is not a new tag.
	filtered := coTags[:0]
	for _, c := range coTags {
		if c != slug {
			filtered = append(filtered, c)
		}
	}
	return count, filtered, nil
}

// parseGameCount reads the "(36,324 results)" figure off a browse page.
func parseGameCount(html string) (int64, error) {
	m := gameCountPattern.FindStringSubmatch(html)
	if m == nil {
		return 0, fmt.Errorf("no game_count found")
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parsing game_count %q: %w", m[1], err)
	}
	return n, nil
}

// uniqueTagSlugs extracts every distinct facet slug referenced in a document,
// in first-seen order, using the catalog's link pattern.
func uniqueTagSlugs(pattern *regexp.Regexp, doc string) []string {
	matches := pattern.FindAllStringSubmatch(doc, -1)
	seen := make(map[string]bool, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}
