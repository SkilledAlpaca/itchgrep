package fetcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"itchgrep/internal/logging"
	"itchgrep/pkg/models"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// A game's own page lists its full tags and genres in an info table, which the
// browse views never show. This file reads that table: one request per game,
// through the same limiter, User-Agent and refusal handling as every other
// request, but on a client of its own (see newGamePageClient) because the page
// links are on creator subdomains and the browse client follows redirects
// anywhere.

const (
	// maxGamePageBytes bounds what is read of a page. A page is about 70 KB; the
	// info table is well inside the first megabyte, and a body past two is not a
	// game page.
	maxGamePageBytes = 2 << 20

	// gamePageTimeout bounds one request, headers and body.
	gamePageTimeout = 20 * time.Second

	// maxGamePageRedirects is how many hops a game page may take. A creator
	// page redirects at most once or twice (a renamed game, a moved account).
	maxGamePageRedirects = 3

	// gamePageAttempts is how many times one page is tried on an error, a 429 or
	// a 503. Far fewer than a browse page's 21: a game page is one of ninety
	// thousand, and the stage stops on sustained refusals instead of waiting each
	// one out.
	gamePageAttempts = 3

	// maxPageSlugs bounds the slugs taken from one page.
	maxPageSlugs = 60
)

// robotsDisallowed are the path prefixes itch.io's robots.txt disallows. A page
// link or a redirect into one of them is never requested.
var robotsDisallowed = []string{
	"/embed/", "/embed-upload/", "/search", "/checkout/", "/game/download/",
	"/bundle/download/", "/register-for-purchase/", "/email-feedback/",
}

var (
	creatorHostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.itch\.io$`)
	tagHrefPattern     = regexp.MustCompile(`^/games/(?:tag|genre)-([a-z0-9][a-z0-9-]*)$`)
)

// robotsAllowedPath reports whether the path may be requested. Each rule is a
// prefix, as robots.txt reads it, compared on the cleaned, lowercased path.
func robotsAllowedPath(p string) bool {
	p = strings.ToLower(path.Clean("/" + p))
	for _, d := range robotsDisallowed {
		if strings.HasPrefix(p+"/", d) || strings.HasPrefix(p, d) {
			return false
		}
	}
	return true
}

// itchHost reports whether host is itch.io or a subdomain of it, by name.
func itchHost(host string) bool {
	host = strings.ToLower(host)
	return host == "itch.io" || creatorHostPattern.MatchString(host)
}

// plainURLOK is what every URL on a game page's path must satisfy: https, the
// default port, no credentials, an itch.io host by name and an allowed path.
func plainURLOK(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || u.Opaque != "" {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	if !itchHost(u.Hostname()) {
		return false
	}
	return robotsAllowedPath(u.Path)
}

// ValidGameLink parses a game's link and reports whether it may be requested: a
// creator page, https://NAME.itch.io/..., and nothing else. The bare itch.io
// host is not accepted as a starting point, only as a redirect hop.
func ValidGameLink(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || !plainURLOK(u) || !creatorHostPattern.MatchString(strings.ToLower(u.Hostname())) {
		return nil, false
	}
	u.Fragment = ""
	return u, true
}

var errGamePageRedirect = errors.New("redirect refused")

// checkGamePageRedirect is the redirect policy of the game page client: every
// hop must itself pass plainURLOK, and there are at most maxGamePageRedirects.
// A redirect to another site, a private address, another port or a disallowed
// path is an error, never followed. A hop that passes is paced like a request
// of its own (paceHop).
func checkGamePageRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxGamePageRedirects {
		return fmt.Errorf("%w: more than %d hops", errGamePageRedirect, maxGamePageRedirects)
	}
	if !plainURLOK(req.URL) {
		return fmt.Errorf("%w: %s", errGamePageRedirect, req.URL.Redacted())
	}
	return paceHop(req)
}

// publicDial refuses a connection to any address that is not a public unicast
// one, after the name is resolved, so an itch.io name pointing at a private
// address (or a redirect to one) cannot reach it.
func publicDial(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return fmt.Errorf("refusing to connect to non-public address %s", ip)
	}
	return nil
}

// newGamePageClient is the client for game pages. rt nil builds the production
// transport, which refuses non-public addresses and ignores proxy settings;
// a test passes its own. It shares the browse client's cookie jar, because
// itch.io refuses cookieless clients (see httpClient).
func newGamePageClient(rt http.RoundTripper) *http.Client {
	if rt == nil {
		rt = &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, Control: publicDial}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: gamePageTimeout,
			MaxIdleConns:          4,
			IdleConnTimeout:       30 * time.Second,
			ForceAttemptHTTP2:     true,
		}
	}
	return &http.Client{
		Timeout:       gamePageTimeout,
		Jar:           httpClient.Jar,
		CheckRedirect: checkGamePageRedirect,
		Transport:     rt,
	}
}

var gamePageClient = newGamePageClient(nil)

// userContentSelector matches the containers that hold what a creator
// typed. An info table found inside one is the creator's, not itch.io's.
var userContentSelector = ".formatted_description, .user_formatted, .user_content, .game_description, .game_comments_widget, .community_topic_post, .post_body, blockquote"

// ParseGamePage reads the tag and genre slugs from a game page's info table:
// the rows labelled Tags and Genre in the first game_info_panel_widget that is
// not inside something a creator wrote. The slug comes from each link's href
// (/games/tag-SLUG or /games/genre-SLUG), never from its text. The result is
// sorted, free of duplicates and malformed slugs, and holds at most 60. HTML
// that is truncated or hostile yields what could be read, possibly nothing.
func ParseGamePage(r io.Reader) []string {
	slugs, _ := parseGamePagePanel(r)
	return slugs
}

// parseGamePagePanel is ParseGamePage that also says whether the info panel was
// found at all. A page without it is not a page that lists no tags: it is a
// challenge page, an error page served with a 200, or changed markup, and the
// caller must not take it as an answer.
func parseGamePagePanel(r io.Reader) (slugs []string, panelFound bool) {
	doc, err := goquery.NewDocumentFromReader(io.LimitReader(r, maxGamePageBytes))
	if err != nil {
		return nil, false
	}
	var panel *goquery.Selection
	doc.Find(".game_info_panel_widget").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if s.ParentsFiltered(userContentSelector).Length() > 0 {
			return true
		}
		panel = s
		return false
	})
	if panel == nil {
		return nil, false
	}
	seen := map[string]struct{}{}
	panel.Find("tr").Each(func(_ int, row *goquery.Selection) {
		cells := row.ChildrenFiltered("td")
		if cells.Length() < 2 {
			return
		}
		label := strings.TrimSpace(cells.Eq(0).Text())
		if !strings.EqualFold(label, "Tags") && !strings.EqualFold(label, "Genre") {
			return
		}
		cells.Eq(1).Find("a[href]").Each(func(_ int, a *goquery.Selection) {
			href, _ := a.Attr("href")
			u, err := url.Parse(strings.TrimSpace(href))
			if err != nil || (u.Host != "" && !itchHost(u.Hostname())) {
				return
			}
			m := tagHrefPattern.FindStringSubmatch(u.Path)
			if m == nil || !models.ValidTagSlug(m[1]) {
				return
			}
			if _, dup := seen[m[1]]; dup || len(slugs) >= maxPageSlugs {
				return
			}
			seen[m[1]] = struct{}{}
			slugs = append(slugs, m[1])
		})
	})
	sort.Strings(slugs)
	return slugs, true
}

// GamePageOutcome is how reading one game's page ended.
type GamePageOutcome int

const (
	GamePageOK          GamePageOutcome = iota // the page listed tags or genres
	GamePageNoTags                             // the page had its info panel and listed no tags or genres
	GamePageNoPanel                            // a 200 with no info panel: a challenge page or changed markup, not an answer
	GamePageGone                               // 404 or 410
	GamePageRefused                            // 429, 403 or 503 after the retries
	GamePageFailed                             // an error or unexpected status
	GamePageRejected                           // the link or a redirect was not allowed; nothing was fetched past it
	GamePageAborted                            // ctx ended first; not the page's failure
	GamePageUnavailable                        // a 5xx, or no answer (an error or a timeout) after the retries: the server's trouble, not the page's
)

// GamePage is the result of FetchGamePage.
type GamePage struct {
	Slugs   []string
	Outcome GamePageOutcome
}

// FetchGamePage reads one game's own page and returns its tag slugs. Pacing,
// the User-Agent and the pause a 429 opens for every request are those of the
// rest of the fetcher; a 429 or 503 is retried up to gamePageAttempts times, and
// a 403 is not retried. A 5xx other than 503, or an error that outlasts the
// attempts, is GamePageUnavailable. See GamePageOutcome for how it ends.
func FetchGamePage(ctx context.Context, link string) GamePage {
	u, ok := ValidGameLink(link)
	if !ok {
		return GamePage{Outcome: GamePageRejected}
	}
	target := u.String()
	baseDelay := time.Second

	for attempt := 0; attempt < gamePageAttempts; attempt++ {
		resp, epoch, err := doGetClient(ctx, gamePageClient, target)
		if err != nil {
			if ctx.Err() != nil {
				return GamePage{Outcome: GamePageAborted}
			}
			if errors.Is(err, errGamePageRedirect) {
				logging.Warning("Game page %s: %v", target, err)
				return GamePage{Outcome: GamePageRejected}
			}
			logging.Warning("Failed to fetch game page %s at attempt %d: %v", target, attempt, err)
			if attempt < gamePageAttempts-1 && sleepCtx(ctx, calculateBackoff(attempt, baseDelay)) != nil {
				return GamePage{Outcome: GamePageAborted}
			}
			continue
		}

		switch {
		case resp.StatusCode == http.StatusOK:
			slugs, panel := parseGamePagePanel(resp.Body)
			io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			resp.Body.Close()
			if ctx.Err() != nil {
				return GamePage{Outcome: GamePageAborted}
			}
			if !panel {
				return GamePage{Outcome: GamePageNoPanel}
			}
			if len(slugs) == 0 {
				return GamePage{Outcome: GamePageNoTags}
			}
			return GamePage{Slugs: slugs, Outcome: GamePageOK}
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			resp.Body.Close()
			return GamePage{Outcome: GamePageGone}
		case resp.StatusCode == http.StatusTooManyRequests:
			handleTooManyRequests(resp, epoch, attempt, gamePageAttempts, baseDelay, "game page "+target)
			if ctx.Err() != nil {
				return GamePage{Outcome: GamePageAborted}
			}
		case resp.StatusCode == http.StatusForbidden:
			resp.Body.Close()
			return GamePage{Outcome: GamePageRefused}
		case resp.StatusCode == http.StatusServiceUnavailable:
			resp.Body.Close()
			if attempt < gamePageAttempts-1 && sleepCtx(ctx, calculateBackoff(attempt, baseDelay)) != nil {
				return GamePage{Outcome: GamePageAborted}
			}
		default:
			logging.Warning("Unexpected status %d for game page %s", resp.StatusCode, target)
			resp.Body.Close()
			if resp.StatusCode >= 500 {
				return GamePage{Outcome: GamePageUnavailable}
			}
			return GamePage{Outcome: GamePageFailed}
		}
		if attempt == gamePageAttempts-1 {
			return GamePage{Outcome: GamePageRefused}
		}
	}
	return GamePage{Outcome: GamePageUnavailable}
}
