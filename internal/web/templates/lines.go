package templates

import (
	"context"
	"fmt"
	"html"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// Segment is one stretch of the line between two updates.
type Segment struct {
	X1, X2, Y1, Y2 float64
}

// Dot is one update on the line. When is the instant app.js writes the date of
// the tip from, in the reader's zone. Link is set on the dots of a stacked
// chart: the index of the same update in the upper panel, which holds every
// update, so a hover on either panel finds the one tip.
type Dot struct {
	Tip  string
	X, Y float64
	When time.Time
	Link int
}

func (d Dot) XPos() string { return chartPct(d.X) }

// WhenAttr is the instant app.js localizes the tip from.
func (d Dot) WhenAttr() string { return rfc3339(d.When) }

// LinkAttr is Link as an attribute value.
func (d Dot) LinkAttr() string { return strconv.Itoa(d.Link) }

// SumPart is a stretch of a chart's summary sentence: plain text, or a date
// (When set) that app.js writes in the reader's zone.
type SumPart struct {
	Text string
	When time.Time
}

// Sum is a summary sentence. The dates stay UTC text in it for a page without
// scripting.
type Sum []SumPart

// String is the sentence as plain text.
func (s Sum) String() string {
	var b strings.Builder
	for _, p := range s {
		b.WriteString(p.Text)
	}
	return b.String()
}

// sum builds a sentence from strings and times; a time becomes a UTC date.
func sum(parts ...any) Sum {
	var s Sum
	for _, p := range parts {
		switch v := p.(type) {
		case time.Time:
			s = append(s, SumPart{Text: shortDate(v), When: v})
		case string:
			s = append(s, SumPart{Text: v})
		}
	}
	return s
}

func shortDate(t time.Time) string { return t.UTC().Format("Jan 2, 2006") }

// Line is the chart's summary paragraph: the sentence, with its dates in <time>
// elements that app.js writes in the reader's zone, then the note on the dates
// and the note on a scale that does not start at zero. The note on the dates is
// "Dates are UTC." until app.js has localized them, and then no longer says so.
// It is written here rather than in the template so that the spacing is exact.
func (c LineChart) Line() templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		var b strings.Builder
		for _, p := range c.Summary {
			if p.When.IsZero() {
				b.WriteString(html.EscapeString(p.Text))
				continue
			}
			b.WriteString(`<time datetime="` + rfc3339(p.When) + `" data-local-date>` + html.EscapeString(p.Text) + `</time>`)
		}
		if note := c.FloorNote(); note != "" {
			b.WriteString(" " + html.EscapeString(note))
		}
		b.WriteString(` <span data-local-note="Dates are in your time zone.">Dates are UTC.</span>`)
		_, err := io.WriteString(w, b.String())
		return err
	})
}

// LineChart is the assets-at-each-update chart. The "All" view holds two panels
// in Panels, each a chart of its own line, and the fields they share (the dates
// under them, the table and the summary) on itself; the other views draw their
// one line from the fields on LineChart itself.
type LineChart struct {
	Dots       []Dot
	Segs       []Segment
	Ticks      []YTick
	XL         []XLabel
	Rows       []TableRow
	LastLabel  string
	LastX      float64
	LastY      float64
	LastAnchor string
	Summary    Sum
	// Floor is the label of the lowest tick when the axis does not start at
	// zero, and empty when it does. The page says so in words.
	Floor string

	// Class is the CSS class of the line ("" for assets, "games" for games),
	// and Name is what it is called.
	Class string
	Name  string
	// Headers are the table's column titles after the date.
	Headers []string

	// Panels are the stacked charts of the "All" view, upper first.
	Panels []LineChart
	// Title, Height and Dense belong to a panel (or to a single chart, for
	// Dense): the panel's title, the height of its SVG, and whether its
	// neighboring points are so close that the markers are drawn small.
	Title  string
	Height float64
	Dense  bool
}

// HistoryPoint is one published update for the chart.
type HistoryPoint struct {
	When    time.Time
	Indexed int64
}

// SVGHeight is the height of the chart's SVG in pixels.
func (c LineChart) SVGHeight() float64 {
	if c.Height > 0 {
		return c.Height
	}
	return chartHeight
}

// DotR is the radius of the markers.
func (c LineChart) DotR() string {
	if c.Dense {
		return "3"
	}
	return "5"
}

// Stacked reports whether the chart is the two panels of the "All" view.
func (c LineChart) Stacked() bool { return len(c.Panels) > 0 }

// FloorNote is the sentence that says the line chart's axis starts above
// zero. Empty when it starts at zero. A stacked chart names each panel whose
// scale does.
func (c LineChart) FloorNote() string {
	if c.Stacked() {
		var notes []string
		for _, p := range c.Panels {
			if p.Floor != "" {
				notes = append(notes, "The "+strings.ToLower(p.Title)+" scale starts at "+p.Floor+".")
			}
		}
		return strings.Join(notes, " ")
	}
	if c.Floor == "" {
		return ""
	}
	return "The scale starts at " + c.Floor + "."
}

// kindSum is the sentence on one line of the chart: how it moved from its first
// point to its last. A series whose growth is mostly one step, and a big one
// (the games import), is said as a jump to the new count on the date of the
// step; a steady one as growing, or falling, from its first count.
func kindSum(name string, pts []HistoryPoint) Sum {
	first, last := pts[0], pts[len(pts)-1]
	net := last.Indexed - first.Indexed
	var step int64
	var at int
	for i := 1; i < len(pts); i++ {
		if d := pts[i].Indexed - pts[i-1].Indexed; d > step {
			step, at = d, i
		}
	}
	switch {
	case net > 0 && step*2 > net && step*2 > pts[at-1].Indexed:
		return sum(name, " jumped to ", humanizeCount(pts[at].Indexed), " on ", pts[at].When, ".")
	case net > 0:
		return sum(name, " grew from ", humanizeCount(first.Indexed), " on ", first.When, ", to ", humanizeCount(last.Indexed), ".")
	case net < 0:
		return sum(name, " fell from ", humanizeCount(first.Indexed), " on ", first.When, ", to ", humanizeCount(last.Indexed), ".")
	}
	return sum(name, " stayed at ", humanizeCount(first.Indexed), " since ", first.When, ".")
}

func joinSums(parts ...Sum) Sum {
	var out Sum
	for i, p := range parts {
		if i > 0 {
			out = append(out, SumPart{Text: " "})
		}
		out = append(out, p...)
	}
	return out
}

// Points turns the history into chart input, oldest first.
func (h History) Points() []HistoryPoint {
	pts := make([]HistoryPoint, 0, len(h.rows))
	for i := len(h.rows) - 1; i >= 0; i-- {
		pts = append(pts, HistoryPoint{When: h.rows[i].When, Indexed: h.rows[i].Indexed})
	}
	return pts
}

// NewLinesChart scales the updates, oldest first, for the Stats chart of
// listings. The axis may start above zero so that growth is readable, and
// Floor says so when it does. show is "all" (assets and games, as two panels
// with a scale each), "assets" or "games" (one line, with the axis fitted to
// it). assets is every update, oldest first; games only the updates that
// published a games count. A line starts at its own first point, so games are
// never drawn as zero before they were indexed.
func NewLinesChart(show string, assets, games []HistoryPoint) LineChart {
	switch show {
	case "games":
		c := buildSingle(games, "Games", "games")
		c.Class = "games"
		return c
	case "all":
		if len(games) > 0 && len(assets) > 0 {
			return buildStack(assets, games)
		}
	}
	return buildSingle(assets, "Assets", "assets")
}

// timeXs places points along the time axis, in percent of the plot's width. One
// point is in the middle, and points all at one instant are spread evenly.
func timeXs(pts []HistoryPoint) []float64 {
	n := len(pts)
	xs := make([]float64, n)
	if n == 0 {
		return xs
	}
	span := pts[n-1].When.Sub(pts[0].When).Seconds()
	for i, p := range pts {
		switch {
		case n == 1:
			xs[i] = 50
		case span > 0:
			xs[i] = 100 * p.When.Sub(pts[0].When).Seconds() / span
		default:
			xs[i] = 100 * float64(i) / float64(n-1)
		}
	}
	return xs
}

// minGap is the least distance between neighboring xs.
func minGap(xs []float64) float64 {
	gap := 100.0
	for i := 1; i < len(xs); i++ {
		gap = math.Min(gap, xs[i]-xs[i-1])
	}
	return gap
}

// panelIn is what one drawn line needs.
type panelIn struct {
	pts   []HistoryPoint
	xs    []float64
	name  string
	title string // set for a panel of the stack, which names itself
	steps int
	// top, plotH and height place a panel of the stack; zero for a single chart.
	top, plotH, height float64
	tip                func(i int) string
	link               func(i int) int
}

// buildPanel scales one line and places its markers.
func buildPanel(in panelIn) LineChart {
	var c LineChart
	n := len(in.pts)
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, p := range in.pts {
		v := float64(p.Indexed)
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	sc := lineScale(lo, hi, in.steps)
	sc.top, sc.plotH = in.top, in.plotH
	if sc.Lo > 0 {
		c.Floor = compactCount(sc.Lo)
	}
	c.Ticks = sc.TopDown()
	c.Title, c.Height = in.title, in.height
	for i, p := range in.pts {
		d := Dot{Tip: in.tip(i), X: in.xs[i], Y: sc.y(float64(p.Indexed)), When: p.When, Link: -1}
		if in.link != nil {
			d.Link = in.link(i)
		}
		c.Dots = append(c.Dots, d)
		if i > 0 {
			prev := c.Dots[i-1]
			c.Segs = append(c.Segs, Segment{X1: prev.X, Y1: prev.Y, X2: d.X, Y2: d.Y})
		}
	}
	last := c.Dots[n-1]
	c.LastLabel = humanizeCount(in.pts[n-1].Indexed)
	if in.title == "" {
		c.LastLabel = in.name + " " + c.LastLabel
	}
	c.LastX, c.LastY = last.X, last.Y
	switch {
	case last.X == 50:
		c.LastAnchor = "middle"
	case last.X < 50:
		c.LastAnchor = "start"
	default:
		c.LastAnchor = "end"
	}
	return c
}

// xLabels are the dates under the plot, from the first update to the last.
func xLabels(t0, t1 time.Time, n int) []XLabel {
	span := t1.Sub(t0).Seconds()
	format, key := "Jan 2", "md"
	if span > 300*24*3600 {
		format, key = "Jan 2006", "my"
	}
	var xl []XLabel
	label := func(t time.Time, at float64, anchor string, wide bool) {
		xl = append(xl, XLabel{Text: t.UTC().Format(format), X: at, Anchor: anchor, Wide: wide, When: t, Fmt: key})
	}
	switch {
	case n == 1:
		label(t0, 50, "middle", false)
	default:
		label(t0, 0, "start", false)
		if n > 2 && span > 0 {
			label(t0.Add(t1.Sub(t0)/2), 50, "middle", false)
		}
		label(t1, 100, "end", false)
		if n > 8 && span > 0 {
			label(t0.Add(t1.Sub(t0)/4), 25, "middle", true)
			label(t0.Add(t1.Sub(t0)*3/4), 75, "middle", true)
		}
	}
	return xl
}

// buildSingle is the chart of one line: the Assets or the Games view.
func buildSingle(pts []HistoryPoint, name, noun string) LineChart {
	n := len(pts)
	if n == 0 {
		return LineChart{}
	}
	xs := timeXs(pts)
	c := buildPanel(panelIn{pts: pts, xs: xs, name: name, steps: chartSteps, tip: func(i int) string {
		return fmt.Sprintf("%s: %s %s", shortDate(pts[i].When), humanizeCount(pts[i].Indexed), noun)
	}})
	c.Name = name
	c.Dense = minGap(xs) < denseGap
	c.Headers = []string{name}
	first, last := pts[0], pts[n-1]
	switch {
	case n == 1 && noun == "assets":
		c.Summary = sum("One update so far: ", humanizeCount(first.Indexed), " assets on ", first.When, ".")
	case n == 1:
		c.Summary = sum(name, " were first indexed on ", first.When, ": ", humanizeCount(first.Indexed), " ", noun, ".")
	default:
		c.Summary = kindSum(name, pts)
	}
	for i := n - 1; i >= 0; i-- {
		c.Rows = append(c.Rows, TableRow{Label: shortDate(pts[i].When), Value: humanizeCount(pts[i].Indexed), When: pts[i].When})
	}
	c.XL = xLabels(first.When, last.When, n)
	return c
}

// buildStack is the "All" view: assets above, games below, one scale each and
// one x range, taken from the updates.
func buildStack(assets, games []HistoryPoint) LineChart {
	n, gn := len(assets), len(games)
	axs := timeXs(assets)

	// The games are some of the updates, in the same order, so each is found by
	// walking both lists once. A game point that no update matches is placed by
	// its own time.
	gi := make([]int, n)
	ga := make([]int, gn)
	for i := range gi {
		gi[i] = -1
	}
	for j := range ga {
		ga[j] = -1
	}
	j := 0
	for i := range assets {
		if j < gn && games[j].When.Equal(assets[i].When) {
			gi[i], ga[j] = j, i
			j++
		}
	}
	gxs := make([]float64, gn)
	t0, t1 := assets[0].When, assets[n-1].When
	for j := range games {
		switch {
		case ga[j] >= 0:
			gxs[j] = axs[ga[j]]
		case t1.After(t0):
			gxs[j] = math.Max(0, math.Min(100, 100*games[j].When.Sub(t0).Seconds()/t1.Sub(t0).Seconds()))
		default:
			gxs[j] = 50
		}
	}

	assetTip := func(i int) string {
		tip := fmt.Sprintf("%s: %s assets", shortDate(assets[i].When), humanizeCount(assets[i].Indexed))
		if gi[i] >= 0 {
			tip += fmt.Sprintf(", %s games", humanizeCount(games[gi[i]].Indexed))
		}
		return tip
	}
	gamesTip := func(j int) string {
		if ga[j] >= 0 {
			return assetTip(ga[j])
		}
		return fmt.Sprintf("%s: %s games", shortDate(games[j].When), humanizeCount(games[j].Indexed))
	}

	dense := math.Min(minGap(axs), minGap(gxs)) < denseGap
	top := buildPanel(panelIn{
		pts: assets, xs: axs, name: "Assets", title: "Assets", steps: panelSteps,
		top: panelTop, plotH: panelPlotH, height: panelTop + panelPlotH + panelFoot,
		tip: assetTip, link: func(i int) int { return i },
	})
	bottom := buildPanel(panelIn{
		pts: games, xs: gxs, name: "Games", title: "Games", steps: panelSteps,
		top: panelTop, plotH: panelPlotH, height: panelTop + panelPlotH + chartAxisH,
		tip: gamesTip, link: func(j int) int { return ga[j] },
	})
	bottom.Class = "games"
	top.Dense, bottom.Dense = dense, dense

	c := LineChart{Panels: []LineChart{top, bottom}, Name: "Assets", Dense: dense, Headers: []string{"Assets", "Games"}}
	assetSum := sum("Assets were first indexed on ", assets[0].When, ": ", humanizeCount(assets[0].Indexed), ".")
	if n > 1 {
		assetSum = kindSum("Assets", assets)
	}
	gameSum := sum("Games were first indexed on ", games[0].When, ".")
	if gn > 1 {
		gameSum = kindSum("Games", games)
	}
	c.Summary = joinSums(assetSum, gameSum)
	for i := n - 1; i >= 0; i-- {
		row := TableRow{Label: shortDate(assets[i].When), Value: humanizeCount(assets[i].Indexed), When: assets[i].When}
		if gi[i] >= 0 {
			row.Value2 = humanizeCount(games[gi[i]].Indexed)
		} else {
			row.Missing2 = true
		}
		c.Rows = append(c.Rows, row)
	}
	c.XL = xLabels(t0, t1, n)
	return c
}
