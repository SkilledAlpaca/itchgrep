package templates

import (
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/metrics"
	"itchgrep/internal/web/static"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This file guards the FleeceForge design rules (the kit's DESIGN.md and the
// site style guide): Chicago headline case for headings and titles, curly
// quotation marks and apostrophes in visible text, no width caps on text, no
// forced line breaks, no forced capitals, hover effects only where hover
// exists and always with a keyboard twin, and nothing that moves at rest. The
// checkers are plain functions, and each has a test that feeds it a planted
// violation, so a guard that stops guarding fails here too.

// ------------------------------------------------------------ headline case

var (
	minorWords  = wordSet("a an the and but or nor for so yet as to of in on at with from by into over per via")
	phrasalWord = wordSet("In Up Out Off Down")
	keepWords   = wordSet("itchgrep itch.io FleeceForge WCAG GPLv3 GNU GPL")
)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

var tagRE = regexp.MustCompile(`<[^>]+>`)

func plainText(s string) string {
	s = tagRE.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(html.UnescapeString(s), "™", "")
	return strings.Join(strings.Fields(s), " ")
}

// chicagoProblem returns what is wrong with text as a Chicago headline (CMOS
// 18th ed. 8.160, the kit's tools/casing.mjs), or "". The first and last word
// are capitalized; articles, coordinating conjunctions, "to", "as", and
// prepositions of fewer than five letters stay lowercase; the rest are
// capitalized; hyphenated parts follow the same rule.
func chicagoProblem(text string) string {
	t := plainText(text)
	if t == "" {
		return ""
	}
	// "A to Z" names the range of letters, and the "A" is a letter, not an
	// article; it keeps its capital after a comma.
	t = strings.ReplaceAll(t, "A to Z", "Alphabetical")
	words := strings.Fields(t)
	var bad []string
	for i, raw := range words {
		w := strings.TrimFunc(raw, func(r rune) bool { return !isLetterOrDigit(r) })
		if w == "" || w == "—" || keepWords[w] || (w[0] >= '0' && w[0] <= '9') {
			continue
		}
		first := i == 0 || strings.ContainsAny(words[i-1][len(words[i-1])-1:], ":?!.")
		final := i == len(words)-1
		parts := strings.Split(w, "-")
		for j, p := range parts {
			if p == "" || keepWords[p] || regexp.MustCompile(`^[A-Z0-9]{2,}$`).MatchString(p) {
				continue
			}
			lead := (first && j == 0) || (final && j == len(parts)-1)
			up := p[0] >= 'A' && p[0] <= 'Z'
			minor := minorWords[strings.ToLower(p)]
			switch {
			case lead || !minor:
				if !up {
					bad = append(bad, "\""+p+"\" should be capitalized")
				}
			case up && !phrasalWord[p]:
				bad = append(bad, "\""+p+"\" should be lowercase")
			}
		}
	}
	return strings.Join(bad, "; ")
}

func isLetterOrDigit(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r > 127
}

var headingRE = regexp.MustCompile(`(?s)<(h[1-4])\b([^>]*)>(.*?)</h[1-4]>`)

// headingSkips are headings whose words are not ours: a creator's title, a
// tag's name, and the results line, which is a count and the reader's own
// query, repeated word for word as a status message in a live region.
var headingSkips = []string{"asset-title", "tag-title", "results-heading"}

// headingProblems checks the <title> and every h1 to h4 of one rendered page.
// A heading that ends in . ? or ! is a sentence and keeps sentence case.
func headingProblems(name, page string) []string {
	var out []string
	if m := regexp.MustCompile(`(?s)<title>(.*?)</title>`).FindStringSubmatch(page); m != nil {
		title := strings.TrimSuffix(plainText(m[1]), " — itchgrep")
		if p := chicagoProblem(title); p != "" {
			out = append(out, name+": title \""+title+"\": "+p)
		}
	}
	body := page
	if i := strings.Index(page, "<body"); i >= 0 {
		body = page[i:]
	}
nextHeading:
	for _, m := range headingRE.FindAllStringSubmatch(body, -1) {
		for _, skip := range headingSkips {
			if strings.Contains(m[2], skip) {
				continue nextHeading
			}
		}
		text := plainText(m[3])
		if text == "" || strings.ContainsAny(text[len(text)-1:], ".?!") {
			continue
		}
		if p := chicagoProblem(text); p != "" {
			out = append(out, name+": <"+m[1]+"> \""+text+"\": "+p)
		}
	}
	return out
}

func TestChicagoCheckerKnowsTheRules(t *testing.T) {
	for _, ok := range []string{
		"How to Search", "What’s Included", "Listings in the Index", "Searches per Day", "Recent Updates",
		"Index Not Ready Yet", "Too Many Requests", "Not Found", "Search itch.io", "About itchgrep", "Popular and New",
		"Searches Limited to Games", "Dec 27, 2026 Update", "Sign In", "Up-to-Date Prices", "Built-In Tools",
	} {
		assert.Empty(t, chicagoProblem(ok), ok)
	}
	for _, bad := range []string{"How to search", "Recent updates", "Too many requests", "What’s included", "Searches per day"} {
		assert.NotEmpty(t, chicagoProblem(bad), bad)
	}
}

func TestHeadingGuardFailsOnAPlantedHeading(t *testing.T) {
	page := `<html><head><title>Recent updates — itchgrep</title></head><body><h2 id="x">Recent updates</h2><h2>No games match “x”.</h2></body></html>`
	got := headingProblems("planted", page)
	require.Len(t, got, 2, "the title and the h2; the sentence heading is left alone")
	assert.Contains(t, got[0], "title")
	assert.Contains(t, got[1], "<h2>")
}

// ------------------------------------------------------------------- pages

func designShell(s Shell) Shell {
	s.Age = Freshness{Updated: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC), Age: time.Hour}
	s.Coverage = Coverage{Indexed: 162000, Catalog: 200000, GamesIndexed: 9000}
	return s
}

var designTagListings = []models.TagListing{
	{Slug: "2d", Total: 5200}, {Slug: "action", Total: 880}, {Slug: "action-rpg", Total: 41}, {Slug: "dungeons-and-dragons", Total: 120}, {Slug: "pixel-art", Total: 12500},
}

func designResults() Results {
	r := sampleResults()
	r.HasGames = true
	r.HasPriceBands = true
	r.HasRecency = true
	r.Rates = money.Rates{}
	r.Assets = append(r.Assets, models.Asset{GameId: "3", Title: "Knight Quest", Author: "cy", Link: "https://c.itch.io/k", Kind: models.KindGames, Genre: "Puzzle"})
	r.AllTags = r.Tags
	r.Notes = []string{"A note."}
	return r
}

// designPages renders every page and state the site has, each in the full
// frame, the way a handler serves it.
func designPages(t *testing.T) map[string]string {
	t.Helper()
	recs := []models.CrawlRecord{
		{When: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Indexed: 1000, Catalog: 400000, GamesIndexed: 900, GamesStatus: models.GamesStatusFresh, DurationSeconds: 3600, Pages: 40},
		{When: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), Indexed: 1100, Catalog: 400000, GamesIndexed: 950, GamesStatus: models.GamesStatusFresh, DurationSeconds: 3700, Pages: 41, Resumed: true},
	}
	snap := snapWith(models.DayBucket{EpochDay: dayOf(gridNow) - 3, Searches: 8, AssetSearches: 2, GameSearches: 1}, models.DayBucket{EpochDay: dayOf(gridNow), Searches: 4})
	stats := StatsPage(NewTraffic(snap, gridNow), NewHistory(recs), Coverage{Indexed: 162000, Catalog: 200000, GamesIndexed: 9}, Freshness{})
	statsEmpty := StatsPage(NewTraffic(metrics.Snapshot{}, gridNow), History{}, Coverage{}, Freshness{})
	arrivals := []models.Asset{{GameId: "1", Title: "A", Author: "ana", Link: "https://a.itch.io/a", FirstSeen: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}}
	filtered := Filters{Query: "knight", Tags: []string{"2d"}, NotTags: []string{"horror"}, Author: "ana", Min: "1", Max: "5", Like: "1", Kind: models.KindGames, AllTags: true}
	tagPage := designResults()
	tagPage.TagPage = "Pixel art"
	empty := Results{HasGames: true}
	pages := map[string]string{
		"home":          render(t, Layout("itchgrep", designShell(Shell{Search: true, Home: true, Heading: "Search itch.io"}), Index(Filters{}, designResults()))),
		"filtered":      render(t, Layout("itchgrep", designShell(Shell{Search: true, Heading: "Search Results", Current: PageSearch}), Index(filtered, designResults()))),
		"tag":           render(t, Layout("itchgrep", designShell(Shell{Search: true, Tag: "pixel-art"}), Index(Filters{Tags: []string{"pixel-art"}}, tagPage))),
		"no results":    render(t, Layout("itchgrep", designShell(Shell{Search: true, Heading: "Search Results"}), Index(Filters{Query: "zzz"}, empty))),
		"no filters":    render(t, Layout("itchgrep", designShell(Shell{Search: true, Heading: "Search Results"}), Index(Filters{Tags: []string{"2d"}}, empty))),
		"past the end":  render(t, Layout("itchgrep", designShell(Shell{}), PastTheEnd(Filters{}, "/"))),
		"not ready":     render(t, Layout("itchgrep", designShell(Shell{Search: true}), IndexProblem(Filters{}, true))),
		"failed":        render(t, Layout("itchgrep", designShell(Shell{Search: true}), IndexProblem(Filters{}, false))),
		"busy page":     render(t, Layout("itchgrep", designShell(Shell{Search: true}), IndexBusy(Filters{}))),
		"about":         render(t, Layout("About — itchgrep", designShell(Shell{Current: PageAbout}), About(designShell(Shell{}).Age, designShell(Shell{}).Coverage))),
		"about no data": render(t, Layout("About — itchgrep", Shell{Current: PageAbout}, About(Freshness{}, Coverage{}))),
		"privacy":       render(t, Layout("Privacy Policy — itchgrep", designShell(Shell{Current: PagePrivacy}), Privacy())),
		"stats":         render(t, Layout("Stats — itchgrep", designShell(Shell{Current: PageStats}), stats)),
		"stats empty":   render(t, Layout("Stats — itchgrep", Shell{Current: PageStats}, statsEmpty)),
		"new":           render(t, Layout("New — itchgrep", designShell(Shell{Current: PageNew}), ArrivalsPage(arrivals, designResults().Rates, NewExplicit{}, false))),
		"new empty":     render(t, Layout("New — itchgrep", designShell(Shell{Current: PageNew}), ArrivalsPage(nil, designResults().Rates, NewExplicit{}, false))),
		"saved":         render(t, Layout("Saved — itchgrep", designShell(Shell{Current: PageSaved}), SavedPage())),
		"shared":        render(t, Layout("Shared Collection — itchgrep", designShell(Shell{Current: PageShared}), SharedPage())),
		"all tags":      render(t, Layout(TagsTitle, designShell(Shell{Current: PageTags, Meta: PageMeta("/tags", TagsDescription())}), TagIndex(GroupTags(designTagListings), len(designTagListings)))),
		"all tags none": render(t, Layout(TagsTitle, designShell(Shell{Current: PageTags}), TagIndex(nil, 0))),
		"front page":    render(t, Layout(HomeTitle, designShell(Shell{Search: true, Home: true, Heading: "Search itch.io", Meta: Meta{Description: HomeDescription, Canonical: BaseURL + "/", JSONLD: HomeJSONLD()}}), Index(Filters{}, designResults()))),
		"404":           render(t, Layout("Not Found — itchgrep", Shell{NotFound: true}, Error404())),
		"bad page":      render(t, Layout("Invalid Page — itchgrep", Shell{}, BadPage("/"))),
		"429":           render(t, Layout("Too Many Requests — itchgrep", Shell{}, TooManyRequests())),
		"search failed": render(t, SearchFailed()),
		"busy":          render(t, Busy()),
	}
	return pages
}

func TestEveryHeadingAndTitleFollowsChicagoHeadlineCase(t *testing.T) {
	for name, page := range designPages(t) {
		assert.Empty(t, headingProblems(name, page), name)
	}
}

// ------------------------------------------------------- forced line breaks

var forcedBreakRE = regexp.MustCompile(`(?i)<br[\s/>]|&nbsp;|&#160;|&#xa0;|\x{a0}`)

// forcedBreaks lists the markup that places a break by hand: <br> and the
// non-breaking space, in the page's text (script and style left out).
func forcedBreaks(name, page string) []string {
	text := regexp.MustCompile(`(?s)<script\b.*?</script>|<style\b.*?</style>|<!--.*?-->`).ReplaceAllString(page, "")
	if forcedBreakRE.MatchString(text) {
		return []string{name + ": a <br> or a non-breaking space"}
	}
	return nil
}

func TestNoPageForcesALineBreak(t *testing.T) {
	for name, page := range designPages(t) {
		assert.Empty(t, forcedBreaks(name, page), name)
	}
	assert.NotEmpty(t, forcedBreaks("planted", "<p>one<br>two</p>"))
	assert.NotEmpty(t, forcedBreaks("planted", "<p>10&nbsp;MB</p>"))
	assert.NotEmpty(t, forcedBreaks("planted", "<p>10\u00a0MB</p>"))
}

// ------------------------------------------------------------ curly quotes

var (
	dropRE      = regexp.MustCompile(`(?s)<script\b.*?</script>|<style\b.*?</style>|<code\b.*?</code>|<pre\b.*?</pre>|<kbd\b.*?</kbd>|<samp\b.*?</samp>|<textarea\b.*?</textarea>|<!--.*?-->`)
	visibleAttr = regexp.MustCompile(`\s(?:title|aria-label|placeholder|alt|data-limit-text|data-hint|data-hint-short|content)="([^"]*)"`)
)

// straightMarks lists the straight quotation marks and apostrophes in the
// text a reader sees: text nodes (code, pre, kbd, and script left out, like the
// kit's typography.mjs) and the attributes a browser shows or speaks.
func straightMarks(name, page string) []string {
	var out []string
	if i := strings.Index(page, "<body"); i >= 0 {
		page = page[strings.Index(page, "</title>"):]
	}
	for _, m := range visibleAttr.FindAllStringSubmatch(page, -1) {
		if v := html.UnescapeString(m[1]); strings.ContainsAny(v, `"'`) {
			out = append(out, name+": attribute text "+v)
		}
	}
	text := plainText(dropRE.ReplaceAllString(page, " "))
	if strings.ContainsAny(text, `"'`) {
		out = append(out, name+": text has a straight quotation mark or apostrophe: "+excerptAround(text, strings.IndexAny(text, `"'`)))
	}
	return out
}

func excerptAround(s string, i int) string {
	lo, hi := max(0, i-30), min(len(s), i+30)
	return "…" + s[lo:hi] + "…"
}

func TestVisibleTextUsesCurlyQuotesAndApostrophes(t *testing.T) {
	for name, page := range designPages(t) {
		assert.Empty(t, straightMarks(name, page), name)
	}
}

func TestQuoteGuardFailsOnAPlantedMark(t *testing.T) {
	page := `<html><head><title>x</title></head><body><p>It isn't here, say "hi".</p><a title="Don't" href="/">x</a><code>"ok"</code></body></html>`
	assert.Len(t, straightMarks("planted", page), 2, "one for the text, one for the attribute; code is left alone")
}

var goLiteralRE = regexp.MustCompile("(?s)`[^`]*`|\"(?:[^\"\\\\\\n]|\\\\.)*\"")

func TestGoStringsAndFeedsUseCurlyMarks(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	more, err := filepath.Glob("../*.go")
	require.NoError(t, err)
	for _, f := range append(files, more...) {
		if strings.HasSuffix(f, "_test.go") || strings.HasSuffix(f, "_templ.go") {
			continue
		}
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, lit := range goLiteralRE.FindAllString(stripGoComments(string(src)), -1) {
			assert.NotRegexp(t, `[A-Za-z]'[A-Za-z]`, lit, f+": a straight apostrophe in a word")
		}
	}

	f := Filters{Query: "knight", Tags: []string{"2d"}}
	for _, title := range []string{feedTitle(f, "", nil), feedTitle(Filters{}, "", nil), NewOpenSearch().Description, NewOpenSearch().ShortName} {
		assert.False(t, strings.ContainsAny(title, `"'`), title)
	}
}

func stripGoComments(src string) string {
	return regexp.MustCompile(`(?m)//.*$|(?s)/\*.*?\*/`).ReplaceAllStringFunc(src, func(m string) string {
		if strings.HasPrefix(m, "//") || strings.HasPrefix(m, "/*") {
			return ""
		}
		return m
	})
}

// jsStrings returns every string literal of a script, comments left out.
func jsStrings(src string) []string {
	var out []string
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return out
			}
			i += end + 3
		case c == '\'' || c == '"' || c == '`':
			var b strings.Builder
			for i++; i < len(src) && src[i] != c && src[i] != '\n'; i++ {
				if src[i] == '\\' && i+1 < len(src) {
					i++
					switch src[i] {
					case '\'', '"':
						b.WriteByte(src[i])
					case 'u':
						b.WriteString("\\u")
					default:
						b.WriteByte(' ')
					}
					continue
				}
				b.WriteByte(src[i])
			}
			out = append(out, b.String())
		}
	}
	return out
}

// queryExamples are search syntax that the typing hint types into the box. The
// server reads only straight quotation marks in a query, so these keep them.
var queryExamples = map[string]bool{`"dark fantasy"`: true}

// jsQuoteProblems flags a script string that would show a straight mark: an
// apostrophe inside a word, or a quotation mark wrapped around words. Strings
// that are selectors or markup (a [ or = or < in them) are not text.
func jsQuoteProblems(src string) []string {
	var out []string
	for _, s := range jsStrings(src) {
		if strings.ContainsAny(s, "[=<>") || queryExamples[s] {
			continue
		}
		if strings.ContainsAny(s, `"'`) && regexp.MustCompile(`[A-Za-z]`).MatchString(s) {
			out = append(out, s)
		}
	}
	return out
}

// titleCallRE finds the literal titles and headings the handlers pass to the
// page frame.
var titleCallRE = regexp.MustCompile(`Layout\("([^"]*)"|Heading = "([^"]*)"`)

func TestHandlerTitlesAndHeadingsFollowHeadlineCase(t *testing.T) {
	files, err := filepath.Glob("../*.go")
	require.NoError(t, err)
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, m := range titleCallRE.FindAllStringSubmatch(string(src), -1) {
			title := strings.TrimSuffix(m[1]+m[2], " — itchgrep")
			seen++
			assert.Empty(t, chicagoProblem(title), f+": "+title)
		}
	}
	assert.Greater(t, seen, 8, "the scan found the handlers' titles")
}

func TestScriptMadeTextUsesCurlyMarks(t *testing.T) {
	js, err := static.FS.ReadFile("app.js")
	require.NoError(t, err)
	assert.Empty(t, jsQuoteProblems(string(js)))
	assert.NotEmpty(t, jsQuoteProblems(`say("It isn't here")`), "the guard sees a planted apostrophe")
	assert.NotEmpty(t, jsQuoteProblems(`say('Say "hi"')`), "the guard sees a planted quotation mark")
}

// ---------------------------------------------------------------- stylesheet

type cssRule struct{ at, sel, body string }

// parseCSS flattens a stylesheet into rules, each with the at-rule prelude it
// sits in. Keyframes are skipped.
func parseCSS(src string) []cssRule {
	src = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(src, "")
	var out []cssRule
	var walk func(s, at string)
	walk = func(s, at string) {
		for {
			open := strings.Index(s, "{")
			if open < 0 {
				return
			}
			prelude := strings.TrimSpace(s[:open])
			if semi := strings.LastIndex(prelude, ";"); semi >= 0 {
				prelude = strings.TrimSpace(prelude[semi+1:])
			}
			depth, end := 1, open+1
			for ; end < len(s) && depth > 0; end++ {
				switch s[end] {
				case '{':
					depth++
				case '}':
					depth--
				}
			}
			body := s[open+1 : end-1]
			switch {
			case strings.HasPrefix(prelude, "@keyframes"):
			case strings.HasPrefix(prelude, "@"):
				walk(body, strings.TrimSpace(at+" "+prelude))
			default:
				out = append(out, cssRule{at: at, sel: strings.Join(strings.Fields(prelude), " "), body: body})
			}
			s = s[end:]
		}
	}
	walk(src, "")
	return out
}

func selectors(sel string) []string {
	var out []string
	depth, start := 0, 0
	for i, c := range sel {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(sel[start:i]))
				start = i + 1
			}
		}
	}
	return append(out, strings.TrimSpace(sel[start:]))
}

// widthCapOK names the selectors that may keep a rem, em, ch, or px max-width,
// each with the reason. Text never appears here: reading columns are grid
// columns on a container (minmax(0, 46rem)), never a cap on the text.
var widthCapOK = map[string]string{}

// nowrapOK names the selectors that may keep white-space: nowrap besides
// single-line ellipsis truncation, which is recognized by its text-overflow.
// The kit allows nowrap on numbers and units (.num, .unit) and on screen-reader
// text only; every other entry needs its reason here.
var nowrapOK = map[string]string{
	`.num`:                    "numbers and units may not split (kit rule)",
	`.chart-y span`:           "axis tick values are numbers",
	`.trend-val`:              "a count and its percent are numbers",
	`.history-table tbody th`: "a date is a value; each reads on one line like a number",
}

func isNum(sel string) bool { return regexp.MustCompile(`\.(num|unit)\b`).MatchString(sel) }

// cssProblems applies the stylesheet rules to one stylesheet.
func cssProblems(name, src string) []string {
	var out []string
	rules := parseCSS(src)
	all := map[string]bool{}
	for _, r := range rules {
		for _, s := range selectors(r.sel) {
			all[s] = true
		}
	}
	capRE := regexp.MustCompile(`(?:^|;)\s*max-width:\s*([\d.]+)(rem|em|ch|px)\b`)
	for _, r := range rules {
		if m := capRE.FindStringSubmatch(r.body); m != nil {
			for _, s := range selectors(r.sel) {
				if _, ok := widthCapOK[s]; !ok {
					out = append(out, name+": max-width "+m[1]+m[2]+" on \""+s+"\" (use a grid column on the container)")
				}
			}
		}
		if regexp.MustCompile(`white-space:\s*nowrap`).MatchString(r.body) && !regexp.MustCompile(`text-overflow:\s*ellipsis`).MatchString(r.body) {
			for _, s := range selectors(r.sel) {
				_, ok := nowrapOK[s]
				if !ok && !isNum(s) {
					out = append(out, name+": white-space: nowrap on \""+s+"\"")
				}
			}
		}
		if regexp.MustCompile(`text-transform:\s*(uppercase|capitalize)|font-variant(-caps)?:\s*(small-caps|all-small-caps)`).MatchString(r.body) {
			out = append(out, name+": forced capitals in \""+r.sel+"\"")
		}
		if strings.Contains(r.sel, ":hover") {
			if !strings.Contains(r.at, "hover: hover") {
				out = append(out, name+": :hover outside @media (hover: hover) in \""+r.sel+"\"")
				continue
			}
			for _, s := range selectors(r.sel) {
				if !strings.Contains(s, ":hover") {
					continue
				}
				twin := false
				for _, repl := range []string{":focus-visible", ":focus-within", ":focus", ":has(input:focus-visible)"} {
					if all[strings.ReplaceAll(s, ":hover", repl)] {
						twin = true
					}
				}
				if !twin {
					out = append(out, name+": hover without a keyboard twin: \""+s+"\"")
				}
			}
		}
	}
	return out
}

func TestStylesheetKeepsTheDesignRules(t *testing.T) {
	css, err := static.FS.ReadFile("app.css")
	require.NoError(t, err)
	assert.Empty(t, cssProblems("app.css", string(css)))
}

func TestNothingMovesAtRest(t *testing.T) {
	css, err := static.FS.ReadFile("app.css")
	require.NoError(t, err)
	allowed := wordSet("spin undo-in help-in help-fade tags-reveal itch-roll itch-hop itch-squash itch-spin")
	for _, m := range regexp.MustCompile(`animation:\s*([a-z-]+)`).FindAllStringSubmatch(string(css), -1) {
		if m[1] != "none" {
			assert.True(t, allowed[m[1]], "animation "+m[1]+" runs on its own; add it here only if it answers an action")
		}
	}
	assert.NotContains(t, string(css), "caret-blink", "the wordmark caret does not blink")
}

func TestStylesheetGuardFailsOnPlantedViolations(t *testing.T) {
	for _, tc := range []struct{ name, css, want string }{
		{"width cap", `.about-lede { max-width: 46rem; }`, "max-width 46rem"},
		{"width cap in a media query", `@media (min-width: 40em) { html .note p { max-width: 60rem; } }`, "max-width 60rem"},
		{"nowrap", `.tag-letter { white-space: nowrap; }`, "white-space: nowrap"},
		{"forced capitals", `.kicker { text-transform: uppercase; }`, "forced capitals"},
		{"bare hover", `a:hover { text-decoration: underline; }`, ":hover outside"},
		{"hover without focus", "@media (hover: hover) {\n .x:hover { color: red; }\n}", "keyboard twin"},
	} {
		got := cssProblems("planted", tc.css)
		require.NotEmpty(t, got, tc.name)
		assert.Contains(t, got[0], tc.want, tc.name)
	}
	assert.Empty(t, cssProblems("ok", "@media (hover: hover) { .x:hover { color: red; } }\n.x:focus-visible { color: red; }\n.n { white-space: nowrap; text-overflow: ellipsis; }\n.price .num { white-space: nowrap; }\n.box { max-width: 100%; }"))
}
