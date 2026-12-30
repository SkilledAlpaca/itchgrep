package fetcher

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"itchgrep/internal/logging"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
)

// The full catalog scan (ADR 0017) reads every listing's own page, not only the
// games the browse views reach. One page holds everything the index needs: id,
// title, description, author, category, genre, tags, price, cover and rating
// count. This file reads it. The request goes through the same client as a game
// details read (FetchGamePage), with the same redirect and address rules, the
// same limiter and the same refusal handling.
//
// Everything on a page is untrusted. The fields are read from itch.io's own
// markup in the page head and the info panel, never from what a creator wrote,
// and every one is capped.

const (
	maxListingTitle       = 300
	maxListingAuthor      = 200
	maxListingDescription = 1000
	maxListingGenre       = 60
	maxListingPrice       = 40
	maxListingThumb       = 300
	maxListingCategory    = 32
	maxListingID          = 12
	maxListingRatings     = 1_000_000_000

	maxListingDetail     = 60
	maxListingListItems  = 20
	listingMinDate       = 1262304000 // 2010-01-01 UTC
	listingMaxDateAhead  = 366 * 24 * time.Hour
	maxListingScoreTenth = 50
)

// listingNow is the clock the date bounds use, a variable so a test can fix it.
var listingNow = time.Now

// thumbHost is where itch.io serves covers. A cover at any other address is not
// taken.
const thumbHost = "img.itch.zone"

var (
	listingIDPattern       = regexp.MustCompile(`^games/([0-9]{1,` + strconv.Itoa(maxListingID) + `})$`)
	listingCategoryPattern = regexp.MustCompile(`^/([a-z0-9][a-z0-9-]{0,` + strconv.Itoa(maxListingCategory-1) + `})$`)
	listingSlugPattern     = regexp.MustCompile(`^/[a-z0-9][a-z0-9-]{0,31}/(tag|genre)-([a-z0-9][a-z0-9-]*)$`)
	emailLikePattern       = regexp.MustCompile(`[^@\s]+@[^@\s]+\.[^@\s]+`)
	priceCodePattern       = regexp.MustCompile(`\s+([A-Z]{3})$`)
)

// ListingOutcome is how reading one listing's page ended. Only ListingOK is
// ever published.
type ListingOutcome int

const (
	ListingOK          ListingOutcome = iota // the page was read in full
	ListingGone                              // 404 or 410
	ListingRestricted                        // an id but no info panel, such as a content warning
	ListingNoIndex                           // the page asks not to be indexed
	ListingNoPanel                           // a 200 with no id: a challenge page or changed markup, not an answer
	ListingRefused                           // 429, 403 or 503 after the retries
	ListingUnavailable                       // a 5xx, or no answer after the retries: the server's trouble, not the page's
	ListingFailed                            // an error or unexpected status
	ListingRejected                          // the link or a redirect was not allowed; nothing was fetched past it
	ListingAborted                           // ctx ended first; not the page's failure
)

// String is the outcome's name as the scan logs and stores it.
func (o ListingOutcome) String() string {
	switch o {
	case ListingOK:
		return "ok"
	case ListingGone:
		return "gone"
	case ListingRestricted:
		return "restricted"
	case ListingNoIndex:
		return "noindex"
	case ListingNoPanel:
		return "nopanel"
	case ListingRefused:
		return "refused"
	case ListingUnavailable:
		return "unavailable"
	case ListingFailed:
		return "failed"
	case ListingRejected:
		return "rejected"
	case ListingAborted:
		return "aborted"
	}
	return "unknown"
}

// Listing is what one page says about its listing. Slugs are sorted and free of
// duplicates.
type Listing struct {
	ID             string
	Link           string
	Title          string
	Author         string
	Description    string
	Thumb          string
	Price          string // as a browse cell shows it ("$7.50", "9.97€"); empty when free
	PayWhatYouWant bool
	Category       string // the first path segment of the Category row's link; "games" when the page has none
	// CategoryFound says Category was read from a link of the Category row. It is
	// false when the page has no such row ("games" is then a default) or the row's
	// link names no category ("other" is then a default), so a check that acts on
	// the category can tell a page that says it from one that does not.
	CategoryFound bool
	Genre         string
	Slugs         []string
	Ratings       int

	// The page details (ADR 0020), read from the info panel and the Product
	// record. Each is empty or zero when the page does not say. Lists are
	// comma separated names, at most maxListingListItems of them.
	Score         int // the average rating in tenths, 1 to 50; zero when unknown or when the page has no rating count
	Status        string
	Platforms     string
	Engine        string
	License       string
	Session       string
	Languages     string
	Inputs        string
	Accessibility string
	Published     int64 // unix seconds
	Updated       int64
	Released      int64
}

// FetchListing reads one listing's page. It returns the parsed listing, which
// is only meaningful for ListingOK, and how the read ended. A 429 or 503 is
// retried up to gamePageAttempts times, and a 403 is not retried, as for a game
// details read.
func FetchListing(ctx context.Context, link string) (Listing, ListingOutcome) {
	u, ok := ValidGameLink(link)
	if !ok {
		return Listing{}, ListingRejected
	}
	target := u.String()
	baseDelay := time.Second

	for attempt := 0; attempt < gamePageAttempts; attempt++ {
		resp, epoch, err := doGetClient(ctx, gamePageClient, target)
		if err != nil {
			if ctx.Err() != nil {
				return Listing{}, ListingAborted
			}
			if errors.Is(err, errGamePageRedirect) {
				logging.Warning("Listing %s: %v", target, err)
				return Listing{}, ListingRejected
			}
			logging.Warning("Failed to fetch listing %s at attempt %d: %v", target, attempt, err)
			if attempt < gamePageAttempts-1 && sleepCtx(ctx, calculateBackoff(attempt, baseDelay)) != nil {
				return Listing{}, ListingAborted
			}
			continue
		}

		switch {
		case resp.StatusCode == http.StatusOK:
			l, outcome := ParseListingWithHeader(resp.Body, target, strings.Join(resp.Header.Values("X-Robots-Tag"), ","))
			io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			resp.Body.Close()
			if ctx.Err() != nil {
				return Listing{}, ListingAborted
			}
			return l, outcome
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			resp.Body.Close()
			return Listing{}, ListingGone
		case resp.StatusCode == http.StatusTooManyRequests:
			handleTooManyRequests(resp, epoch, attempt, gamePageAttempts, baseDelay, "listing "+target)
			if ctx.Err() != nil {
				return Listing{}, ListingAborted
			}
		case resp.StatusCode == http.StatusForbidden:
			resp.Body.Close()
			return Listing{}, ListingRefused
		case resp.StatusCode == http.StatusServiceUnavailable:
			resp.Body.Close()
			if attempt < gamePageAttempts-1 && sleepCtx(ctx, calculateBackoff(attempt, baseDelay)) != nil {
				return Listing{}, ListingAborted
			}
		default:
			logging.Warning("Unexpected status %d for listing %s", resp.StatusCode, target)
			resp.Body.Close()
			if resp.StatusCode >= 500 {
				return Listing{}, ListingUnavailable
			}
			return Listing{}, ListingFailed
		}
		if attempt == gamePageAttempts-1 {
			return Listing{}, ListingRefused
		}
	}
	return Listing{}, ListingUnavailable
}

// productLD is the part of a page's Product record this reads.
type productLD struct {
	Type            any    `json:"@type"`
	Name            string `json:"name"`
	AggregateRating *struct {
		RatingCount any `json:"ratingCount"`
		RatingValue any `json:"ratingValue"`
	} `json:"aggregateRating"`
}

// ratingScore is the record's average rating in tenths, from 1 to 50, or zero
// when it is missing, not a number or outside 0 to 5.
func (p productLD) ratingScore() int {
	if p.AggregateRating == nil {
		return 0
	}
	var v float64
	switch x := p.AggregateRating.RatingValue.(type) {
	case float64:
		v = x
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0
		}
		v = f
	default:
		return 0
	}
	return scoreTenths(v)
}

// scoreTenths is v, an average out of 5, in tenths; zero for anything that is
// not a number between 0 and 5, and for a value that rounds to zero.
func scoreTenths(v float64) int {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 5 {
		return 0
	}
	n := int(math.Round(v * 10))
	if n < 1 || n > maxListingScoreTenth {
		return 0
	}
	return n
}

func (p productLD) isProduct() bool {
	switch t := p.Type.(type) {
	case string:
		return t == "Product"
	case []any:
		for _, v := range t {
			if s, _ := v.(string); s == "Product" {
				return true
			}
		}
	}
	return false
}

func (p productLD) ratingCount() int {
	if p.AggregateRating == nil {
		return 0
	}
	var n float64
	switch v := p.AggregateRating.RatingCount.(type) {
	case float64:
		n = v
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0
		}
		n = f
	}
	if n < 0 || n > maxListingRatings {
		return 0
	}
	return int(n)
}

// ParseListing reads a listing page. link is the page's own address, used for
// the creator subdomain. The result is only meaningful for ListingOK; the other
// outcomes a page can answer with are ListingRestricted, ListingNoIndex and
// ListingNoPanel (see ListingOutcome). HTML that is truncated or hostile yields
// one of those, never a panic.
func ParseListing(r io.Reader, link string) (Listing, ListingOutcome) {
	return ParseListingWithHeader(r, link, "")
}

// ParseListingWithHeader is ParseListing for a page that came with an
// X-Robots-Tag header (all the header's values, joined with commas). A header
// that says noindex or none answers ListingNoIndex like a meta tag does.
func ParseListingWithHeader(r io.Reader, link, xRobots string) (Listing, ListingOutcome) {
	doc, err := goquery.NewDocumentFromReader(io.LimitReader(r, maxGamePageBytes))
	if err != nil {
		return Listing{}, ListingNoPanel
	}
	// A page longer than the limit was cut off, so a missing info panel may only
	// be the part that was never read.
	var probe [1]byte
	cut := false
	if n, _ := r.Read(probe[:]); n > 0 {
		cut = true
	}

	// The page's own metadata sits in its head. A tag a creator manages to put in
	// their text lands in the body, so only the head is read.
	meta := func(attr, key string) (string, bool) {
		var out string
		found := false
		doc.Find("head meta").EachWithBreak(func(_ int, s *goquery.Selection) bool {
			if v, ok := s.Attr(attr); ok && strings.EqualFold(strings.TrimSpace(v), key) {
				out, _ = s.Attr("content")
				found = true
				return false
			}
			return true
		})
		return out, found
	}

	path, _ := meta("name", "itch:path")
	m := listingIDPattern.FindStringSubmatch(strings.TrimSpace(path))
	if m == nil {
		return Listing{}, ListingNoPanel
	}
	l := Listing{ID: m[1], Category: models.KindGames}

	noindex := robotsForbidsIndex(xRobots)
	doc.Find("head meta").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		name, _ := s.Attr("name")
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "robots", "googlebot", "itchgrep":
			content, _ := s.Attr("content")
			if robotsForbidsIndex(content) {
				noindex = true
				return false
			}
		}
		return true
	})
	if noindex {
		return Listing{}, ListingNoIndex
	}

	panel := findInfoPanel(doc)
	if panel == nil {
		if cut {
			return Listing{}, ListingFailed
		}
		return Listing{}, ListingRestricted
	}

	var product productLD
	doc.Find(`head script[type="application/ld+json"]`).EachWithBreak(func(_ int, s *goquery.Selection) bool {
		var p productLD
		if json.Unmarshal([]byte(s.Text()), &p) == nil && p.isProduct() {
			product = p
			return false
		}
		return true
	})
	l.Ratings = product.ratingCount()

	rows := map[string]*goquery.Selection{}
	panel.Find("tr").Each(func(_ int, row *goquery.Selection) {
		cells := row.ChildrenFiltered("td")
		if cells.Length() < 2 || row.ParentsFiltered(userContentSelector).Length() > 0 {
			return
		}
		label := strings.ToLower(strings.TrimSpace(cells.Eq(0).Text()))
		if _, dup := rows[label]; !dup {
			rows[label] = cells.Eq(1)
		}
	})

	if cell, ok := rows["category"]; ok {
		l.Category = "other"
		cell.Find("a[href]").EachWithBreak(func(_ int, a *goquery.Selection) bool {
			href, _ := a.Attr("href")
			u, err := url.Parse(strings.TrimSpace(href))
			if err != nil || (u.Host != "" && !itchHost(u.Hostname())) {
				return true
			}
			if cm := listingCategoryPattern.FindStringSubmatch(u.Path); cm != nil {
				l.Category, l.CategoryFound = cm[1], true
				return false
			}
			return true
		})
	}

	authorFromTitleTag := ""
	title := cleanText(product.Name, maxListingTitle)
	if t := strings.TrimSpace(doc.Find("head title").First().Text()); t != "" {
		// The title tag reads "TITLE by AUTHOR". It stands in for a missing Product
		// record and for a missing Author row.
		name := t
		if i := strings.LastIndex(t, " by "); i > 0 {
			name, authorFromTitleTag = t[:i], t[i+len(" by "):]
		}
		if title == "" {
			title = cleanText(name, maxListingTitle)
		}
	}
	if title == "" {
		return Listing{}, ListingNoPanel
	}
	l.Title = title

	if cell, ok := rows["author"]; ok {
		l.Author = cleanText(cell.Text(), maxListingAuthor)
	}
	if l.Author == "" {
		l.Author = cleanText(authorFromTitleTag, maxListingAuthor)
	}
	l.Author = SafeAuthor(l.Author, link)

	if d, ok := meta("name", "description"); ok {
		l.Description = cleanText(d, maxListingDescription)
	}

	thumb, ok := meta("property", "twitter:image")
	if !ok {
		thumb, _ = meta("name", "twitter:image")
	}
	l.Thumb = validThumb(thumb)

	seen := map[string]struct{}{}
	// The Content row holds tags too, such as the one for pages that say no
	// generative AI was used; itch.io's own data lists it with the tags.
	for _, label := range []string{"genre", "tags", "content"} {
		cell, ok := rows[label]
		if !ok {
			continue
		}
		cell.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
			href, _ := a.Attr("href")
			u, err := url.Parse(strings.TrimSpace(href))
			if err != nil || (u.Host != "" && !itchHost(u.Hostname())) {
				return
			}
			sm := listingSlugPattern.FindStringSubmatch(u.Path)
			if sm == nil || !models.ValidTagSlug(sm[2]) {
				return
			}
			if label == "genre" && l.Genre == "" {
				l.Genre = cleanText(a.Text(), maxListingGenre)
			}
			if _, dup := seen[sm[2]]; dup || len(l.Slugs) >= maxPageSlugs {
				return
			}
			seen[sm[2]] = struct{}{}
			l.Slugs = append(l.Slugs, sm[2])
		})
	}
	sort.Strings(l.Slugs)

	l.Price, l.PayWhatYouWant = readListingPrice(doc)
	readListingDetails(rows, product, &l)
	return l, ListingOK
}

var ratedOutOfFive = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s+out of\s+5`)

// readListingDetails fills the page details of l from the info panel's rows and
// the Product record. A row that is missing or odd leaves its field empty and
// never changes anything else about the page.
func readListingDetails(rows map[string]*goquery.Selection, product productLD, l *Listing) {
	text := func(label string) string {
		if cell, ok := rows[label]; ok {
			return cleanText(cell.Text(), maxListingDetail)
		}
		return ""
	}
	list := func(label string) string {
		if cell, ok := rows[label]; ok {
			return cellList(cell)
		}
		return ""
	}
	date := func(labels ...string) int64 {
		for _, label := range labels {
			if cell, ok := rows[label]; ok {
				if t := cellDate(cell); t > 0 {
					return t
				}
			}
		}
		return 0
	}

	if l.Ratings > 0 {
		l.Score = product.ratingScore()
		if l.Score == 0 {
			if cell, ok := rows["rating"]; ok {
				if m := ratedOutOfFive.FindStringSubmatch(cleanText(cell.Text(), 200)); m != nil {
					if f, err := strconv.ParseFloat(m[1], 64); err == nil {
						l.Score = scoreTenths(f)
					}
				}
			}
		}
	}
	l.Status = text("status")
	l.Platforms = list("platforms")
	l.Engine = list("made with")
	l.License = joinDistinct(text("asset license"), text("code license"))
	l.Session = text("average session")
	l.Languages = list("languages")
	l.Inputs = list("inputs")
	l.Accessibility = list("accessibility")
	l.Published = date("published")
	l.Updated = date("updated")
	l.Released = date("release date")
}

// joinDistinct joins the non-empty, different values with a semicolon.
func joinDistinct(values ...string) string {
	var out []string
	for _, v := range values {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return strings.Join(out, "; ")
}

// cellList is the names in a row's value as one comma separated text: the link
// texts when the cell has links, otherwise the text split at commas. Each name is
// cleaned and capped, repeats are dropped, and at most maxListingListItems stay.
func cellList(cell *goquery.Selection) string {
	var items []string
	add := func(raw string) bool {
		name := cleanText(strings.ReplaceAll(raw, ",", " "), maxListingDetail)
		if name != "" && !slices.Contains(items, name) {
			items = append(items, name)
		}
		return len(items) < maxListingListItems
	}
	if anchors := cell.Find("a"); anchors.Length() > 0 {
		anchors.EachWithBreak(func(_ int, a *goquery.Selection) bool { return add(a.Text()) })
	} else {
		for _, part := range strings.Split(cell.Text(), ",") {
			if !add(part) {
				break
			}
		}
	}
	return strings.Join(items, ",")
}

// cellDate is a row's date in unix seconds, from the title of its abbr element
// ("10 December 2026 @ 09:10 UTC") or else the cell's text, and zero when it is
// missing, odd, before 2010 or more than a year ahead.
func cellDate(cell *goquery.Selection) int64 {
	if title, ok := cell.Find("abbr[title]").First().Attr("title"); ok {
		if t := parseListingDate(title); t > 0 {
			return t
		}
	}
	return parseListingDate(cell.Text())
}

func parseListingDate(s string) int64 {
	if len(s) > 200 {
		return 0
	}
	s = cleanText(s, maxListingDetail)
	s = strings.TrimSpace(strings.TrimSuffix(s, "UTC"))
	var t time.Time
	var err error
	for _, layout := range []string{"2 January 2006 @ 15:04", "2 January 2006 @ 15:04:05", "2 January 2006"} {
		if t, err = time.ParseInLocation(layout, s, time.UTC); err == nil {
			break
		}
	}
	if err != nil {
		return 0
	}
	if u := t.Unix(); u >= listingMinDate && time.Unix(u, 0).Before(listingNow().Add(listingMaxDateAhead)) {
		return u
	}
	return 0
}

// findInfoPanel is the first info panel that a creator did not write, or nil.
func findInfoPanel(doc *goquery.Document) *goquery.Selection {
	var panel *goquery.Selection
	doc.Find(".game_info_panel_widget").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if s.ParentsFiltered(userContentSelector).Length() > 0 {
			return true
		}
		panel = s
		return false
	})
	return panel
}

// readListingPrice reads the buy box. A paid page has an element marked
// itemprop="price" (the price a buyer pays now, a sale price included); a page
// with no buy box is free. Only a buy box that is itch.io's own is read.
//
// A page is pay-what-you-want when its buy box says "or more" after a price or
// "Name your own price". That matches how itch.io's own browse data marks
// listings (every paid game it marks that way, almost no free one), which is
// what the scanned games must agree with.
func readListingPrice(doc *goquery.Document) (price string, payWhatYouWant bool) {
	notCreators := func(s *goquery.Selection) bool { return s.ParentsFiltered(userContentSelector).Length() == 0 }
	if box := doc.Find(".buy_message").FilterFunction(func(_ int, s *goquery.Selection) bool { return notCreators(s) }).First(); box.Length() > 0 {
		if p := box.Find(`[itemprop="price"]`).First(); p.Length() > 0 {
			price = normalizeListingPrice(p.Text())
		}
		text := strings.ToLower(box.Text())
		if strings.Contains(text, "name your own price") || strings.Contains(text, "or more") {
			payWhatYouWant = true
		}
	}
	return price, payWhatYouWant
}

// priceMarkers is the marker money.Parse reads for each currency code a page
// can name. A currency that shares its symbol with others (the krona and
// kroner) has none, so its price is kept as the page wrote it.
var priceMarkers = map[string]string{
	"USD": "$", "EUR": "€", "GBP": "£", "JPY": "¥", "INR": "₹", "RUB": "₽", "KRW": "₩", "THB": "฿", "TRY": "₺",
	"CAD": "CA$", "AUD": "A$", "NZD": "NZ$", "HKD": "HK$", "MXN": "MX$", "BRL": "R$", "SGD": "S$", "TWD": "NT$",
	"CHF": "CHF ", "PLN": "zł", "CZK": "Kč", "HUF": "Ft", "RON": "lei", "SEK": "kr", "ZAR": "R",
}

// normalizeListingPrice turns a page's price ("$7.50 USD", "9,97 EUR") into the
// form a browse cell shows ("$7.50", "9.97€"), so money.Parse reads the same
// amount and currency from it. The currency code that follows the amount is
// dropped when the symbol already says it. When the symbol is missing or names
// another currency than the code does (a dollar sign for Canadian dollars), the
// code's own marker is used. A text that cannot be read is kept as it is, which
// makes the price unknown rather than free.
func normalizeListingPrice(raw string) string {
	text := strings.Join(strings.Fields(raw), " ")
	if text == "" {
		return ""
	}
	code := ""
	if m := priceCodePattern.FindStringSubmatchIndex(text); m != nil {
		code = text[m[2]:m[3]]
		text = strings.TrimSpace(text[:m[0]])
	}
	text = cleanText(text, maxListingPrice)
	if code == "" {
		return text
	}
	marker, known := priceMarkers[code]
	if parsed, ok := money.Parse(text); ok {
		if parsed.Currency == code || !known {
			return text
		}
	}
	if !known {
		return text
	}
	amount := strings.Map(func(r rune) rune {
		if unicode.IsDigit(r) || r == '.' || r == ',' {
			return r
		}
		return -1
	}, text)
	if amount == "" {
		return text
	}
	rebuilt := marker + amount
	if m, ok := money.Parse(rebuilt); ok && m.Currency == code {
		return rebuilt
	}
	return text
}

// validThumb is the cover address when it is an https address on itch.io's
// image host, and empty otherwise.
func validThumb(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxListingThumb {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || !strings.EqualFold(u.Hostname(), thumbHost) {
		return ""
	}
	if p := u.Port(); p != "" && p != "443" {
		return ""
	}
	for _, r := range raw {
		if r <= ' ' || r == 0x7f {
			return ""
		}
	}
	return raw
}

// subdomainOf is the creator name in a link: https://NAME.itch.io/game gives
// NAME. It is empty for anything else.
func subdomainOf(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	name, ok := strings.CutSuffix(host, ".itch.io")
	if !ok || name == "" || strings.Contains(name, ".") {
		return ""
	}
	return name
}

// robotsValueDirectives are the directives that take a value after a colon. They
// are not bot names, and a value such as "none" in "max-image-preview:none" is
// no ban on indexing.
var robotsValueDirectives = []string{"max-snippet", "max-image-preview", "max-video-preview", "unavailable_after"}

// robotsForbidsIndex is true when a robots value (a meta tag's content or an
// X-Robots-Tag header) has the directive noindex or none. The value is split at
// commas and semicolons, and each part at white space, so "noindex; nofollow" and
// "noindex max-snippet:-1" both count. Only the value attached to max-snippet,
// max-image-preview, max-video-preview or unavailable_after is dropped (for
// unavailable_after that is the date, which has spaces and colons of its own);
// around any other colon, such as a bot name in "googlebot: noindex", the text on
// both sides is checked, since a page that asks one crawler to stay away is not
// one to list. Directives are compared whole: "max-image-preview:none" and
// "noindexing" are not noindex.
func robotsForbidsIndex(v string) bool {
	parts := strings.FieldsFunc(strings.ToLower(v), func(r rune) bool { return r == ',' || r == ';' })
	for _, part := range parts {
		fields := strings.Fields(part)
		for i := 0; i < len(fields); i++ {
			f := fields[i]
			left, right, hasColon := strings.Cut(f, ":")
			if hasColon && slices.Contains(robotsValueDirectives, left) {
				if left == "unavailable_after" {
					break // the date runs to the end of this part
				}
				if right == "" {
					i++ // "max-snippet: -1": the value is the next word
				}
				continue
			}
			if left == "noindex" || left == "none" || right == "noindex" || right == "none" {
				return true
			}
		}
	}
	return false
}

// SafeAuthor is an author's display name, or the creator's subdomain when the
// name holds an email address anywhere in it ("kid@school.net, Bob"), because a
// name like that is a person's address and does not belong in a public index.
func SafeAuthor(author, link string) string {
	if emailLikePattern.MatchString(author) {
		return subdomainOf(link)
	}
	return author
}

// cleanText is s on one line: control characters dropped, runs of white space
// made one space, invalid UTF-8 replaced, and at most max characters.
func cleanText(s string, max int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = strings.TrimSpace(string(r[:max]))
	}
	return s
}
