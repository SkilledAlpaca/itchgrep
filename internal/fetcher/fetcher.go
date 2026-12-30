// Package fetcher talks to itch.io: it fetches and parses browse pages
// (this file), plans which views of the catalog are worth crawling
// (planner.go), and discovers the tag vocabulary those views are built from
// (tags.go). Every outbound request in the package goes through doGet, so
// request pacing and the crawler's identifying User-Agent apply no matter
// which of those three jobs is asking.
package fetcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"itchgrep/internal/logging"
	"itchgrep/pkg/models"
	"math"
	"math/rand"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// itchResponse is the JSON envelope itch.io's browse endpoint returns for
// one page: NumItems is how many results the whole view holds (used to work
// out how many items fit per page), Page echoes back the page number
// requested, and Content is a fragment of HTML holding that page's game
// cells - see ParseAssetPage.
type itchResponse struct {
	NumItems int64  `json:"num_items"`
	Page     int64  `json:"page"`
	Content  string `json:"content"`
}

// Catalog is an itch.io browse catalog: a root path whose views share one
// result space. itchgrep indexes two - game asset packs and games - and both
// speak the same browse URL grammar and the same cell markup, so the catalog
// is the only difference between them.
//
// The zero value is treated as CatalogAssets: every Slice, count and tag
// written before games were indexed came from the asset catalog, and the
// crawler's checkpoint grammar keeps working across the upgrade without a
// migration.
type Catalog string

const (
	CatalogAssets Catalog = "game-assets"
	CatalogGames  Catalog = "games"
)

// Path is the browse path segment the catalog owns. The zero value maps to
// the asset catalog, so an unset Catalog never produces an invalid URL.
func (c Catalog) Path() string {
	if c == CatalogGames {
		return "games"
	}
	return "game-assets"
}

// Kind is the models.Kind value entries from this catalog carry.
func (c Catalog) Kind() string {
	if c == CatalogGames {
		return models.KindGames
	}
	return models.KindAssets
}

// UserAgent identifies the crawler to itch.io and links back to the repo, so
// operators there can see who is hitting them and why.
//
// It points at this fork rather than upstream: the whole purpose of the link is
// to reach whoever is actually making the requests, and that is not the
// original author.
const UserAgent = "itchgrep/1.0 (+https://github.com/SkilledAlpaca/itchgrep)"

// httpClient is shared by all fetcher requests. http.DefaultClient has no
// timeout, so a hung connection would leak a goroutine permanently; this
// client bounds every request to 30s.
//
// The cookie jar is load-bearing, not incidental. itch.io sets an
// itchio_token cookie on every response and refuses cookieless clients with
// 429 about half the time no matter how slowly they ask - measured at 8/16
// refused without the jar versus 0/16 with it, at the same one request per
// second. Dropping the jar looks exactly like an aggressive rate limit and
// cannot be fixed by slowing down.
var httpClient = newHTTPClient()

func newHTTPClient() *http.Client {
	jar, err := cookiejar.New(nil) // documented never to fail for nil options
	if err != nil {
		panic(fmt.Sprintf("fetcher: building cookie jar: %v", err))
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		Jar:     jar,
		// itch.io canonicalizes some browse paths with a 301 that drops the
		// query string - /games/tag-action goes to /games/genre-action, and
		// two tags out of lexicographic order flip - which would silently
		// cost every page parameter: the followed request comes back as an
		// HTML page, not the JSON envelope. Restore the original query onto
		// the canonical path before the client follows (see checkRedirect).
		CheckRedirect: checkRedirect,
	}
}

// maxRedirects is how many redirects one browse request may follow. itch.io's
// canonicalizing redirects are one or two hops (a tag that became a genre, a
// tag pair out of order); a chain longer than this is a loop or a hostile
// server, and ends in an error rather than running until the client timeout.
const maxRedirects = 5

// hopEpochKey carries, in a request's context, the refusal epoch the request's
// latest hop was issued under. doGetClient reads it back so a 429 on a hop
// reports the epoch the hop went out under, not the first request's.
type hopEpochKey struct{}

// hopDeadlineKey carries, in a request's context, the moment the client's total
// timeout ends the request. The client enforces that timeout outside the
// context a redirect policy sees, so the policy has to be told.
type hopDeadlineKey struct{}

// ErrHopPaused is what a redirect hop fails with when the fleet pause or the
// limiter's queue would outlast the time the client has left for the request.
// The hop was not sent, so nothing was asked of itch.io and the page was not
// refused: the caller tries it again once the pause is over. Without it the hop
// waits the pause out and then the request dies on the client's timeout.
var ErrHopPaused = errors.New("a redirect hop would wait longer than the request has time left; not sent")

// paceHop makes a redirect hop wait for the limiter's next slot and for any
// fleet pause, like a request of its own. The first request is paced by
// doGetClient before the client is called; the client follows redirects on its
// own, so without this a chain of hops costs itch.io several requests for one
// slot, and a pause opened by a 429 does not hold the hops back.
//
// A wait that would run past the request's deadline ends the hop with
// ErrHopPaused instead of sleeping it out.
func paceHop(req *http.Request) error {
	if deadline, ok := req.Context().Value(hopDeadlineKey{}).(time.Time); ok {
		if limiter().wait() >= time.Until(deadline) {
			return ErrHopPaused
		}
	}
	epoch, err := limiter().acquireCtx(req.Context())
	if err != nil {
		return err
	}
	if holder, ok := req.Context().Value(hopEpochKey{}).(*atomic.Uint64); ok {
		holder.Store(epoch)
	}
	return nil
}

// sameOrigin reports whether two URLs have the same scheme and host:port.
func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && a.Host == b.Host
}

// hopStaysOnItch reports whether a redirect hop may be followed: it goes to the
// origin that was first asked, or to https on an itch.io host by name, on the
// default port and without credentials. The first origin is allowed as it is,
// so a test server on a loopback address still works; in production it is
// https://itch.io.
func hopStaysOnItch(first, hop *url.URL) bool {
	if hop.User != nil || hop.Opaque != "" {
		return false
	}
	if sameOrigin(first, hop) {
		return true
	}
	if hop.Scheme != "https" {
		return false
	}
	if p := hop.Port(); p != "" && p != "443" {
		return false
	}
	return itchHost(hop.Hostname())
}

// checkRedirect is the client's redirect policy. It keeps a limit of five
// redirects, which a custom policy replaces, so a loop ends in an error rather
// than running until the client timeout. It follows only hops that stay on
// itch.io over https (see hopStaysOnItch). It restores each parameter a hop
// lost, not only a query lost whole: itch.io's genre redirects keep page and
// drop format, and without format the page comes back as HTML. A parameter the
// redirect does carry keeps the redirect's value. It does so on every hop, since
// two canonicalizing redirects in a row each drop them, and only onto the host
// that was asked, so the page parameters never go to a different site. Last, it
// paces the hop (paceHop).
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	if !hopStaysOnItch(via[0].URL, req.URL) {
		return fmt.Errorf("redirect refused: %s is not an itch.io https address", req.URL.Redacted())
	}
	prev := via[len(via)-1]
	if req.URL.Host == prev.URL.Host {
		if req.URL.RawQuery == "" {
			req.URL.RawQuery = prev.URL.RawQuery
		} else {
			query, lost := req.URL.Query(), false
			for name, values := range prev.URL.Query() {
				if !query.Has(name) {
					query[name], lost = values, true
				}
			}
			if lost {
				req.URL.RawQuery = query.Encode()
			}
		}
	}
	return paceHop(req)
}

// defaultScrapeRPS is the outbound request rate used when SCRAPE_RPS is
// unset, unparseable, or non-positive. itch.io returns 429 aggressively
// above a low single-digit rate, so this is deliberately conservative.
const defaultScrapeRPS = 2

// maxScrapeRPS bounds SCRAPE_RPS. Beyond this the request spacing would
// round down to zero and the limiter would stop pacing at all.
const maxScrapeRPS = 1000

// rateLimiter paces every outbound request across all workers at a fixed
// rate, and provides a fleet-wide pause so that a 429 holds back every worker
// rather than only the one that saw it.
//
// A plain ticker is not enough for that second part. The scrape runs several
// workers against one shared limiter, so a worker that sleeps in a
// per-request backoff just hands its slot to another worker: the aggregate
// rate offered to itch.io stays pinned no matter how many 429s come back, and
// a Retry-After honored by one worker is ignored by the rest. A pause has to
// be global to mean anything.
//
// The rate itself is deliberately NOT adaptive. An earlier version halved its
// own rate on each 429 and crept back up; measurement then showed itch.io's
// 429s are not rate-driven at all - they come of sending no itchio_token
// cookie, see httpClient above - so the adaptation cost throughput without
// reducing refusals, and could ratchet itself down to a floor that took
// minutes of clean traffic to escape. Refusals are surfaced through Refusals
// instead, where they are visible rather than silently throttling the scrape.
//
// next is the earliest wall-clock time the next request may start. acquire
// reserves a slot by advancing it, so concurrent callers queue up in a
// stable order rather than bunching.
type rateLimiter struct {
	mu       sync.Mutex
	rps      int           // requests per second, from SCRAPE_RPS
	interval time.Duration // fixed spacing between requests, from SCRAPE_RPS
	next     time.Time     // earliest start time for the next request

	// epoch identifies the current refusal episode. Every request carries the
	// epoch it was issued under, and only a 429 from the current epoch opens
	// a new pause. Without this, the several requests already in flight when
	// itch.io starts refusing all report 429 within moments of each other,
	// and a single page retrying with a growing backoff could keep pushing
	// the global pause out and strangle every other worker with it.
	epoch uint64

	// pausedUntil is a hard fleet-wide gate, kept separate from the queue in
	// next because a pause has to be able to hold back workers that already
	// took a slot before the 429 landed.
	pausedUntil time.Time
}

// wait is how long a request asking now would wait for its slot and for any
// pause, without reserving the slot.
func (l *rateLimiter) wait() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return max(time.Until(l.next), time.Until(l.pausedUntil), 0)
}

// acquire blocks until this caller's reserved slot comes up. It returns the
// refusal epoch the request is being issued under, which must be handed back
// to pause if the request comes back 429.
func (l *rateLimiter) acquire() uint64 {
	epoch, _ := l.acquireCtx(context.Background())
	return epoch
}

// acquireCtx is acquire that gives up when ctx ends, returning its error. A
// pause can be two minutes long, so a caller with a deadline must be able to
// leave the queue instead of sleeping the pause out.
func (l *rateLimiter) acquireCtx(ctx context.Context) (uint64, error) {
	for {
		l.mu.Lock()
		start := l.next
		if now := time.Now(); start.Before(now) {
			start = now
		}
		if start.Before(l.pausedUntil) {
			start = l.pausedUntil
		}
		l.next = start.Add(l.interval)
		l.mu.Unlock()

		if err := sleepCtx(ctx, time.Until(start)); err != nil {
			return 0, err
		}

		// The slot above was reserved before this request's turn came round. A
		// 429 reported in the meantime may have opened a cooldown that this
		// worker must respect too, so re-check rather than firing on the strength
		// of a stale reservation, and take a new slot: every worker that slept
		// through the 429 would otherwise fire in the instant the pause lifts.
		// The epoch is read here, after the wait, so a request that sat out a
		// cooldown is correctly issued under the new one.
		l.mu.Lock()
		paused := time.Now().Before(l.pausedUntil)
		epoch := l.epoch
		l.mu.Unlock()
		if !paused {
			return epoch, nil
		}
	}
}

// sleepCtx sleeps for d, or until ctx ends, whichever comes first. It returns
// ctx's error in the second case, and also when ctx had already ended.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// pause holds the whole fleet off until wait has elapsed, so a 429's
// Retry-After applies to all workers rather than only the one that saw it.
// It takes effect at most once per refusal episode.
func (l *rateLimiter) pause(epoch uint64, wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	// Requests issued before the last pause were already in flight when we
	// backed off; their 429s are echoes of that same episode, not fresh cause
	// to hold everyone back again.
	if epoch != l.epoch {
		return
	}
	l.epoch++

	if resume := time.Now().Add(wait); l.pausedUntil.Before(resume) {
		l.pausedUntil = resume
		// Push the queue out too, so the fleet does not all fire the instant
		// the pause lifts.
		if l.next.Before(resume) {
			l.next = resume
		}
	}
}

// refusals counts the 429s itch.io has returned since the process started.
var refusals atomic.Int64

// Refusals reports that count. It is surfaced in the scrape's progress log so
// that refusals show up as a number rather than as unexplained slow progress.
func Refusals() int64 {
	return refusals.Load()
}

var (
	rateLimiterOnce sync.Once
	sharedLimiter   *rateLimiter
)

// newRateLimiter builds a limiter that spaces requests at 1/rps.
func newRateLimiter(rps int) *rateLimiter {
	return &rateLimiter{rps: rps, interval: time.Second / time.Duration(rps)}
}

// RequestsPerSecond is the outbound request rate the shared limiter paces at.
// The crawler divides a page budget by it to say how long that budget takes.
func RequestsPerSecond() int {
	return limiter().rps
}

// initRateLimiter reads SCRAPE_RPS (once, via rateLimiterOnce) and builds the
// package-level limiter.
func initRateLimiter() {
	rps := defaultScrapeRPS
	if v := os.Getenv("SCRAPE_RPS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			rps = parsed
		}
	}
	// Clamped so an absurd value can't make the spacing round down to zero,
	// which would disable pacing entirely.
	if rps > maxScrapeRPS {
		logging.Warning("SCRAPE_RPS=%d exceeds the maximum of %d, clamping", rps, maxScrapeRPS)
		rps = maxScrapeRPS
	}
	logging.Info("Fetcher rate limit: %d requests/second", rps)
	sharedLimiter = newRateLimiter(rps)
}

// limiter returns the package-level limiter, building it on first use.
func limiter() *rateLimiter {
	rateLimiterOnce.Do(initRateLimiter)
	return sharedLimiter
}

// doGet issues a GET request to url via the shared httpClient, setting the
// crawler's identifying User-Agent header. Every call is paced by the
// package-level limiter, including calls made from inside retry loops, so no
// code path can bypass the configured request rate.
// It returns the refusal epoch the request went out under, which the caller
// must pass to pause on a 429.
func doGet(url string) (*http.Response, uint64, error) {
	return doGetCtx(context.Background(), url)
}

// doGetCtx is doGet bounded by ctx: the wait for the limiter's slot, a fleet
// pause included, and the request itself end when ctx does.
func doGetCtx(ctx context.Context, url string) (*http.Response, uint64, error) {
	return doGetClient(ctx, httpClient, url)
}

// doGetClient is doGetCtx on a given client: the pacing, the pause and the
// User-Agent are the same whichever client carries the request.
func doGetClient(ctx context.Context, client *http.Client, url string) (*http.Response, uint64, error) {
	epoch, err := limiter().acquireCtx(ctx)
	if err != nil {
		return nil, 0, err
	}

	// Each redirect hop is paced by the client's redirect policy and records the
	// epoch it went out under here, which is the one a 429 on it belongs to.
	holder := new(atomic.Uint64)
	holder.Store(epoch)
	hopCtx := context.WithValue(ctx, hopEpochKey{}, holder)
	if client.Timeout > 0 {
		hopCtx = context.WithValue(hopCtx, hopDeadlineKey{}, time.Now().Add(client.Timeout))
	}
	req, err := http.NewRequestWithContext(hopCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, epoch, err
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := client.Do(req)
	return resp, holder.Load(), err
}

// maxBrowseBodyBytes bounds every browse-side body that is read whole: a JSON
// page, a tag directory or sitemap, a facet page, the count page. The largest
// real one is a little over a megabyte, so this leaves ample room and still
// stops a server that never ends a body from filling memory. A variable so a
// test can lower it.
var maxBrowseBodyBytes int64 = 32 << 20

var errBodyTooLarge = errors.New("response body larger than the limit")

// limitedBody reads from r and fails with errBodyTooLarge once more than limit
// bytes have been read, rather than ending quietly as io.LimitReader does: a
// body cut off at the limit would parse as a short, valid page.
type limitedBody struct {
	r         io.Reader
	remaining int64
}

func (l *limitedBody) Read(p []byte) (int, error) {
	if l.remaining < 0 {
		return 0, errBodyTooLarge
	}
	if int64(len(p)) > l.remaining+1 {
		p = p[:l.remaining+1]
	}
	n, err := l.r.Read(p)
	l.remaining -= int64(n)
	if l.remaining < 0 {
		return n, errBodyTooLarge
	}
	return n, err
}

// limitBody wraps a response body with the browse body limit.
func limitBody(r io.Reader) io.Reader {
	return &limitedBody{r: r, remaining: maxBrowseBodyBytes}
}

// maxFetchAttempts bounds the retry loop in both FetchAssetPage and
// GetCatalogCount. Paired with calculateBackoff's exponential delay (capped at
// maxBackoff), this lets a fetch keep retrying for roughly ten minutes
// before giving up - long enough to ride out a transient outage or a run of
// 429s without letting one stuck page hang the crawl forever.
const maxFetchAttempts = 21

// ParseAssetPage extracts the asset cards out of one page's HTML fragment
// (respData.Content), stamping each with pageNum as its InvPopularity - see
// that field's own doc comment on models.Asset for why the page number
// doubles as a popularity rank.
func ParseAssetPage(respData itchResponse, pageNum int64) ([]models.Asset, error) {
	// parse html
	queryDoc, err := goquery.NewDocumentFromReader(strings.NewReader(respData.Content))
	if err != nil {
		return nil, fmt.Errorf("failed to parse HTML: %w", err)
	}

	// iterate over each asset
	assets := make([]models.Asset, 0)
	queryDoc.Find(".game_cell").Each(func(i int, s *goquery.Selection) {
		// For each item found, get the band and title
		gameId, _ := s.Attr("data-game_id")
		title := s.Find(".title").Text()
		author := s.Find(".game_author").Children().First().Text()
		description := s.Find(".game_text").Text()
		linkNode := s.Find(".thumb_link")
		link, _ := linkNode.Attr("href")
		// A display name that holds an email address is a person's address, not a
		// name to publish: the creator's subdomain stands in for it.
		author = SafeAuthor(author, link)
		thumbUrl, _ := linkNode.Children().First().Attr("data-lazy_src")
		// Price comes from the listing itself, so free-versus-paid is read off
		// every view rather than inferred from which views an asset turned up in.
		// The inference would have been partial by construction: an asset is only
		// known to be free if the crawl happened to reach it through the free
		// view, and the free view is capped at 7,200 of ~53,000.
		price := strings.TrimSpace(s.Find(".price_value").First().Text())
		// itch.io says "Pay $0 or more for this asset pack" in the price tag's
		// title attribute, and nowhere else in the listing. Without it the two
		// very different things it distinguishes - an asset that is simply free
		// and one whose author accepts a tip - are the same empty price.
		tagTitle, _ := s.Find(".price_tag").First().Attr("title")
		payWhatYouWant := strings.Contains(tagTitle, "or more")
		// Games carry itch.io's own genre label on the cell; asset cells
		// carry none, so this reads empty for them and the field is only
		// ever set on entries from the games catalog.
		genre := strings.TrimSpace(s.Find(".game_genre").First().Text())
		assets = append(assets, models.Asset{
			GameId:         gameId,
			Title:          title,
			Author:         author,
			Description:    description,
			Link:           link,
			ThumbUrl:       thumbUrl,
			Price:          price,
			PayWhatYouWant: payWhatYouWant,
			Genre:          genre,
			InvPopularity:  pageNum,
		})
	})
	return assets, nil
}

// FetchOutcome distinguishes the ways fetching a page can end. A 404 is
// not a failure: itch.io serves at most MaxPagesPerView pages per view, and a
// view holding fewer than that 404s past its end. Folding that into the error
// path would make a slice's normal termination indistinguishable from a real
// problem, and would log an error for every page past the end.
type FetchOutcome int

const (
	FetchOK        FetchOutcome = iota // page fetched and decoded successfully
	FetchExhausted                     // 404: past the last page of this view, not an error
	FetchFailed                        // network error, unexpected status, or retries exhausted
	FetchAborted                       // the caller's context ended first; not a failure of the page
)

// FetchAssetPage fetches and decodes one page of a slice, retrying on
// failure or a 429 up to maxFetchAttempts times. See FetchOutcome for how
// the ways this can end are told apart.
func FetchAssetPage(slice Slice, pageNum int64) (itchResponse, FetchOutcome) {
	return FetchAssetPageCtx(context.Background(), slice, pageNum)
}

// FetchAssetPageCtx is FetchAssetPage bounded by ctx. When ctx ends - a phase's
// wall-clock deadline - the retry loop stops at once: it does not sleep out a
// backoff, wait out a fleet pause, or start another attempt. It returns
// FetchAborted, which is not the page's failure.
func FetchAssetPageCtx(ctx context.Context, slice Slice, pageNum int64) (itchResponse, FetchOutcome) {
	maxAttempts := maxFetchAttempts
	baseDelay := 1 * time.Second

	for attempt := 0; attempt < maxAttempts; attempt++ {
		url := slice.PageURL(pageNum)
		resp, epoch, err := doGetCtx(ctx, url)
		if err != nil {
			if ctx.Err() != nil {
				return itchResponse{}, FetchAborted
			}
			logging.Warning("Failed to fetch data at attempt %d: %v", attempt, err)
			if attempt < maxAttempts-1 {
				if sleepCtx(ctx, calculateBackoff(attempt, baseDelay)) != nil {
					return itchResponse{}, FetchAborted
				}
			}
			continue
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			handleTooManyRequests(resp, epoch, attempt, maxAttempts, baseDelay,
				fmt.Sprintf("%s page %d", slice.Label(), pageNum))
			if ctx.Err() != nil {
				return itchResponse{}, FetchAborted
			}
			continue
		}

		// Past the last page of this view. Normal termination, not an error.
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			return itchResponse{}, FetchExhausted
		}

		if resp.StatusCode != http.StatusOK {
			logging.Error("Unexpected status code %d %s for %s page %d",
				resp.StatusCode, resp.Status, slice.Label(), pageNum)
			resp.Body.Close()
			return itchResponse{}, FetchFailed
		}

		var respData itchResponse
		err = json.NewDecoder(limitBody(resp.Body)).Decode(&respData)
		resp.Body.Close()
		if err != nil {
			if ctx.Err() != nil {
				return itchResponse{}, FetchAborted
			}
			logging.Error("Failed to decode %s page %d: %v", slice.Label(), pageNum, err)
			return itchResponse{}, FetchFailed
		}
		return respData, FetchOK
	}

	logging.Error("Failed to fetch %s page %d after %d attempts", slice.Label(), pageNum, maxAttempts)
	return itchResponse{}, FetchFailed
}

// handleTooManyRequests processes one 429 response, shared by FetchAssetPage
// and GetCatalogCount: it closes the body, works out how long to pause -
// preferring itch.io's own Retry-After over our own backoff schedule - and
// applies that pause fleet-wide via the rate limiter rather than sleeping
// locally, so it holds back every worker rather than just the one that saw
// the 429 (see rateLimiter's own doc comment for why that matters). context
// names what was being fetched, for the log line only; it changes nothing
// about the pause itself.
func handleTooManyRequests(resp *http.Response, epoch uint64, attempt, maxAttempts int, baseDelay time.Duration, context string) {
	retryAfterHeader := resp.Header.Get("Retry-After")
	resp.Body.Close()
	wait := calculateBackoff(attempt, baseDelay)
	source := "backoff"
	if d, ok := parseRetryAfter(retryAfterHeader); ok {
		wait = d
		source = "Retry-After"
	}
	// The pause is applied to the limiter rather than slept here, so it holds
	// back every worker instead of just this one.
	refusals.Add(1)
	limiter().pause(epoch, wait)
	logging.Warning("429 on %s (attempt %d/%d): pausing all fetches for %s (%s)",
		context, attempt+1, maxAttempts, wait.Round(time.Millisecond), source)
}

// maxBackoff caps the delay calculateBackoff can return, so a large attempt
// number can't stall the scrape indefinitely.
const maxBackoff = 60 * time.Second

// calculateBackoff calculates the delay for the next retry attempt using
// exponential backoff with bounded jitter. The jitter factor is drawn from
// [0.5, 1.5), so it can only ever scale the delay up or down by half - it
// can never collapse the delay toward zero the way a multiplicative
// rand.Float64() jitter (which ranges over [0, 1)) can.
func calculateBackoff(attempt int, baseDelay time.Duration) time.Duration {
	expFactor := math.Pow(1.36, float64(attempt))
	delay := expFactor * float64(baseDelay)

	jitterFactor := 0.5 + rand.Float64() // [0.5, 1.5)
	result := time.Duration(delay * jitterFactor)

	if result > maxBackoff {
		return maxBackoff
	}
	return result
}

// maxRetryAfter bounds how long we'll honor a server-supplied Retry-After
// value, so a hostile or misconfigured response can't stall the scrape.
const maxRetryAfter = 120 * time.Second

// parseRetryAfter parses an HTTP Retry-After header value, which per RFC
// 9110 is either delta-seconds (an integer) or an HTTP-date. It returns the
// duration to wait and whether the header parsed to a usable, positive
// duration. The result is clamped to maxRetryAfter.
func parseRetryAfter(value string) (time.Duration, bool) {
	if value == "" {
		return 0, false
	}

	if secs, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
		d := time.Duration(secs) * time.Second
		if d <= 0 {
			return 0, false
		}
		if d > maxRetryAfter {
			d = maxRetryAfter
		}
		return d, true
	}

	if t, err := http.ParseTime(value); err == nil {
		d := time.Until(t)
		if d <= 0 {
			return 0, false
		}
		if d > maxRetryAfter {
			d = maxRetryAfter
		}
		return d, true
	}

	return 0, false
}

// countURL is where each catalog's root view lives - the page GetCatalogCount
// scrapes for that catalog's total. Both roots render the same game_count
// element the count is read from.
//
// A package-level var (rather than inlined) so tests can point it at an
// httptest.Server.
var countURL = map[Catalog]string{
	CatalogAssets: "https://itch.io/game-assets",
	CatalogGames:  "https://itch.io/games",
}

// GetCatalogCount fetches itch.io's own reported total for one catalog, off
// the "(N results)" figure on the root browse page. It is the denominator
// runAssetsPhase (cmd/dataservice) measures coverage against.
func GetCatalogCount(catalog Catalog) (int64, error) {
	return GetCatalogCountCtx(context.Background(), catalog)
}

// GetCatalogCountCtx is GetCatalogCount bounded by ctx, like FetchAssetPageCtx.
func GetCatalogCountCtx(ctx context.Context, catalog Catalog) (int64, error) {
	maxAttempts := maxFetchAttempts
	baseDelay := 1 * time.Second
	url, known := countURL[catalog]
	if !known {
		return 0, fmt.Errorf("fetcher: unknown catalog %q", catalog)
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		resp, epoch, err := doGetCtx(ctx, url)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			logging.Warning("Failed to fetch catalog count at attempt %d: %v", attempt, err)
			if attempt < maxAttempts-1 {
				if err := sleepCtx(ctx, calculateBackoff(attempt, baseDelay)); err != nil {
					return 0, err
				}
			}
			continue
		}

		if resp.StatusCode == http.StatusOK {
			queryDoc, err := goquery.NewDocumentFromReader(limitBody(resp.Body))
			resp.Body.Close()
			if err != nil {
				return 0, fmt.Errorf("failed to parse HTML: %w", err)
			}

			// parse "(53,665 results)" -> 53665
			resultCountStr := queryDoc.Find(".game_count").Text()
			re := regexp.MustCompile(`[\d,]+`)
			match := re.FindString(resultCountStr)
			numberStr := strings.ReplaceAll(match, ",", "")
			number, err := strconv.ParseInt(numberStr, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("failed to parse result count: %w", err)
			}
			return number, nil
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			handleTooManyRequests(resp, epoch, attempt, maxAttempts, baseDelay, catalogLabel(catalog))
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			continue
		}

		resp.Body.Close() // Ensure the response body is closed before returning
		return 0, fmt.Errorf("unexpected status code: %d %s", resp.StatusCode, resp.Status)
	}

	return 0, fmt.Errorf("failed to fetch asset count after %d attempts", maxAttempts)
}

// catalogLabel names a catalog for log lines.
func catalogLabel(catalog Catalog) string {
	if catalog == CatalogGames {
		return "games count"
	}
	return "asset count"
}
