package templates

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// The two charts on /stats are server-rendered SVG with no inline style and no
// viewBox. Without a viewBox one user unit is one CSS pixel, so text, strokes
// and markers keep their size at every width, and only the horizontal
// positions are percentages of the plot's width. Heights are fixed pixels.
// app.css repeats chartPlotH, chartTop and chartAxisH for the HTML axis
// labels beside the plot; change them together.
const (
	chartPlotH  = 160.0
	chartTop    = 26.0
	chartAxisH  = 28.0
	chartHeight = chartTop + chartPlotH + chartAxisH
	chartSteps  = 4 // the number of tick intervals a scale aims for
)

// niceStep rounds raw up to 1, 2 or 5 times a power of ten, never below 1
// because the charts count whole things.
func niceStep(raw float64) float64 {
	if !(raw > 0) || math.IsInf(raw, 0) {
		return 1
	}
	base := math.Pow(10, math.Floor(math.Log10(raw)))
	f := raw / base
	var m float64
	switch {
	case f <= 1:
		m = 1
	case f <= 2:
		m = 2
	case f <= 5:
		m = 5
	default:
		m = 10
	}
	return math.Max(1, m*base)
}

// axisScale is a value axis from Lo to Hi in N equal steps.
type axisScale struct {
	Lo, Hi, Step float64
	N            int
}

func finishScale(lo, hi, step, max float64) axisScale {
	if hi < max {
		hi += step
	}
	n := int(math.Round((hi - lo) / step))
	if n < 1 {
		n = 1
	}
	return axisScale{Lo: lo, Hi: lo + float64(n)*step, Step: step, N: n}
}

// zeroScale is an axis from zero to a round maximum at or above max.
func zeroScale(max float64) axisScale {
	if !(max > 0) {
		return axisScale{Lo: 0, Hi: chartSteps, Step: 1, N: chartSteps}
	}
	step := niceStep(max / chartSteps)
	return finishScale(0, math.Ceil(max/step)*step, step, max)
}

// spanScale is an axis that may start above zero, wrapped round [min, max]
// with round steps. When the data has no spread it falls back to zeroScale,
// because a zoomed axis around a single value would only invent a trend.
func spanScale(min, max float64) axisScale {
	if !(max > min) {
		return zeroScale(max)
	}
	step := niceStep((max - min) / chartSteps)
	lo := math.Floor(min/step) * step
	if lo < 0 {
		lo = 0
	}
	return finishScale(lo, math.Ceil(max/step)*step, step, max)
}

// y is the pixel row of v, inside the whole SVG.
func (s axisScale) y(v float64) float64 {
	return chartTop + chartPlotH*(1-(v-s.Lo)/(s.Hi-s.Lo))
}

// YTick is one labeled gridline.
type YTick struct {
	Label string
	Y     float64
}

// Ticks lists the gridlines from the bottom up.
func (s axisScale) Ticks() []YTick {
	ticks := make([]YTick, 0, s.N+1)
	for i := 0; i <= s.N; i++ {
		v := s.Lo + float64(i)*s.Step
		ticks = append(ticks, YTick{Label: compactCount(v), Y: s.y(v)})
	}
	return ticks
}

// TopDown is Ticks in reading order, the order the HTML axis lists them in.
func (s axisScale) TopDown() []YTick {
	t := s.Ticks()
	for i, j := 0, len(t)-1; i < j; i, j = i+1, j-1 {
		t[i], t[j] = t[j], t[i]
	}
	return t
}

// compactCount writes an axis value short: 0, 999, 1K, 1.5K, 80K, 2M, 1.25M.
func compactCount(v float64) string {
	units := []struct {
		at     float64
		suffix string
	}{{1e12, "T"}, {1e9, "B"}, {1e6, "M"}, {1e3, "K"}}
	for _, u := range units {
		if v >= u.at {
			return trimFloat(v/u.at, 2) + u.suffix
		}
	}
	return trimFloat(v, 0)
}

func trimFloat(v float64, places int) string {
	s := strconv.FormatFloat(v, 'f', places, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// chartPct and chartPx write coordinates for SVG attributes.
func chartPct(v float64) string { return trimFloat(v, 2) + "%" }
func chartPx(v float64) string  { return trimFloat(v, 1) }

// XLabel is a date under the plot. Anchor is the SVG text-anchor; the first
// label starts at the left edge and the last ends at the right edge so that
// neither leaves the plot. Wide labels are shown only when the chart is wide
// enough to hold them (see app.css).
type XLabel struct {
	Text   string
	X      float64 // percent of the plot width
	Anchor string
	Wide   bool
}

func (l XLabel) Pos() string { return chartPct(l.X) }

// TableRow is one row of a chart's "Show the numbers" table. Value2 is the
// second number column, for the chart with a Games column; it is empty, and the
// column absent, otherwise. A dash in it (Missing) is a date with no games count.
type TableRow struct {
	Label, Value, Value2 string
	Missing2             bool
}

// Column is one day of the searches chart.
type Column struct {
	Tip    string
	X, W   float64 // percent of the plot width
	BarY   float64 // pixel row of the bar's top, inside its own slot
	BarH   float64 // pixel height of the bar, with the 4px of rounding that the baseline clips
	HasBar bool
}

func (c Column) XPos() string { return chartPct(c.X) }
func (c Column) WPos() string { return chartPct(c.W) }

// ColumnChart is the searches-per-day chart.
type ColumnChart struct {
	Cols  []Column
	Ticks []YTick
	XL    []XLabel
	Rows  []TableRow
	Zero  bool // every day counted zero
}

// NewColumnChart scales a series. Columns always start at zero.
func NewColumnChart(s SearchSeries) ColumnChart {
	var c ColumnChart
	if s.Empty() {
		return c
	}
	var max float64
	for _, d := range s.Days {
		max = math.Max(max, float64(d.Count))
	}
	sc := zeroScale(max)
	c.Zero = max == 0
	c.Ticks = sc.TopDown()
	n := len(s.Days)
	w := 100 / float64(n)
	for i, d := range s.Days {
		col := Column{Tip: d.Label(), X: float64(i) * w, W: w}
		if d.Count > 0 {
			h := chartPlotH * float64(d.Count) / sc.Hi
			if h < 1 {
				h = 1
			}
			col.HasBar = true
			col.BarH = h + 4
			col.BarY = chartPlotH - h
		}
		c.Cols = append(c.Cols, col)
	}
	for i := n - 1; i >= 0; i-- {
		d := s.Days[i]
		c.Rows = append(c.Rows, TableRow{Label: d.Day.Format("Jan 2, 2006"), Value: humanizeCount(d.Count)})
	}
	for _, i := range spread(n, false) {
		c.XL = append(c.XL, xLabel(s.Days[i].Day.Format("Jan 2"), (float64(i)+0.5)*w, i, n, false))
	}
	for _, i := range spread(n, true) {
		c.XL = append(c.XL, xLabel(s.Days[i].Day.Format("Jan 2"), (float64(i)+0.5)*w, i, n, true))
	}
	return c
}

func xLabel(text string, x float64, i, n int, wide bool) XLabel {
	l := XLabel{Text: text, X: x, Anchor: "middle", Wide: wide}
	switch {
	case n == 1:
		l.X = 50
	case i == 0:
		l.X, l.Anchor = 0, "start"
	case i == n-1:
		l.X, l.Anchor = 100, "end"
	}
	return l
}

// spread picks which of n positions get a label. The base set is the first,
// the middle and the last; the wide set adds the quarter points. Neither
// repeats a position, and the wide set waits until there are enough points
// to keep the labels apart.
func spread(n int, wide bool) []int {
	if n <= 0 {
		return nil
	}
	last := n - 1
	if !wide {
		out := []int{0}
		if last >= 2 {
			out = append(out, last/2)
		}
		if last >= 1 {
			out = append(out, last)
		}
		return out
	}
	if n < 9 {
		return nil
	}
	return []int{int(math.Round(float64(last) / 4)), int(math.Round(float64(last) * 3 / 4))}
}

// Segment is one stretch of the line between two updates.
type Segment struct {
	X1, X2, Y1, Y2 float64
}

// Dot is one update on the line.
type Dot struct {
	Tip  string
	X, Y float64
}

func (d Dot) XPos() string { return chartPct(d.X) }

// LineChart is the assets-at-each-update chart.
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
	Summary    string
	// Floor is the label of the lowest tick when the axis does not start at
	// zero, and empty when it does. The page says so in words.
	Floor string

	// Class is the CSS class of the first line ("" for assets, "games" for a
	// chart of games alone), and Name is what it is called.
	Class string
	Name  string
	// Games is the second line, drawn with the first when both are shown.
	Games *LineSeries
	// LastBelow puts the first line's end label under its marker, not over it,
	// when the second line ends higher.
	LastBelow bool
	// Legend names the lines for a chart with more than one, or any chart of
	// the new kind.
	Legend []LegendItem
	// Headers are the table's column titles after the date.
	Headers []string
}

// LegendItem is one entry of the legend: a line's color and name.
type LegendItem struct{ Class, Name string }

// LineSeries is one more line on a LineChart.
type LineSeries struct {
	Dots       []Dot
	Segs       []Segment
	LastLabel  string
	LastX      float64
	LastY      float64
	LastAnchor string
	LastBelow  bool
}

// HistoryPoint is one published update for the chart.
type HistoryPoint struct {
	When    time.Time
	Indexed int64
}

// FloorNote is the sentence that says the line chart's axis starts above
// zero. Empty when it starts at zero.
func (c LineChart) FloorNote() string {
	if c.Floor == "" {
		return ""
	}
	return "The scale starts at " + c.Floor + ", not at zero."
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
// Floor says so when it does. show is "all"
// (assets and games on one axis), "assets" or "games" (one line, with the axis
// fitted to it). assets is every update, oldest first; games only the updates
// that published a games count. A line starts at its own first point, so games
// are never drawn as zero before they were indexed.
func NewLinesChart(show string, assets, games []HistoryPoint) LineChart {
	switch show {
	case "games":
		c := buildLines(games, nil, "Games", "games", "games")
		c.Class = "games"
		return c
	case "all":
		if len(games) > 0 && len(assets) > 0 {
			return buildLines(assets, games, "Assets", "assets", "")
		}
	}
	return buildLines(assets, nil, "Assets", "assets", "")
}

func buildLines(pts, games []HistoryPoint, name, noun, class string) LineChart {
	var c LineChart
	n := len(pts)
	if n == 0 {
		return c
	}
	c.Name, c.Class = name, class
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, p := range append(append([]HistoryPoint{}, pts...), games...) {
		v := float64(p.Indexed)
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	sc := spanScale(lo, hi)
	if sc.Lo > 0 {
		c.Floor = compactCount(sc.Lo)
	}
	c.Ticks = sc.TopDown()

	t0, t1 := pts[0].When, pts[n-1].When
	span := t1.Sub(t0).Seconds()
	xAt := func(when time.Time, i, total int) float64 {
		switch {
		case total == 1 && len(games) == 0:
			return 50
		case span > 0:
			return 100 * when.Sub(t0).Seconds() / span
		}
		if total == 1 {
			return 50
		}
		return 100 * float64(i) / float64(total-1)
	}
	date := func(t time.Time) string { return t.UTC().Format("Jan 2, 2006") }
	gamesAt := map[int64]int64{}
	for _, g := range games {
		gamesAt[g.When.Unix()] = g.Indexed
	}

	build := func(src []HistoryPoint, what string, withGames bool) ([]Dot, []Segment) {
		var dots []Dot
		var segs []Segment
		for i, p := range src {
			tip := fmt.Sprintf("%s: %s %s", date(p.When), humanizeCount(p.Indexed), what)
			if withGames {
				if g, ok := gamesAt[p.When.Unix()]; ok {
					tip += fmt.Sprintf(", %s games", humanizeCount(g))
				}
			}
			d := Dot{Tip: tip, X: xAt(p.When, i, len(src)), Y: sc.y(float64(p.Indexed))}
			dots = append(dots, d)
			if i > 0 {
				prev := dots[i-1]
				segs = append(segs, Segment{X1: prev.X, Y1: prev.Y, X2: d.X, Y2: d.Y})
			}
		}
		return dots, segs
	}
	c.Dots, c.Segs = build(pts, noun, len(games) > 0)
	last := c.Dots[n-1]
	c.LastLabel, c.LastX, c.LastY = name+" "+humanizeCount(pts[n-1].Indexed), last.X, last.Y
	c.LastAnchor = "end"
	if n == 1 && len(games) == 0 {
		c.LastAnchor = "middle"
	}
	c.Headers = []string{name}
	c.Legend = []LegendItem{{class, name}}

	switch {
	case len(games) == 0 && n == 1:
		c.Summary = fmt.Sprintf("%s were first indexed on %s: %s %s.", name, date(pts[0].When), humanizeCount(pts[0].Indexed), noun)
		if noun == "assets" {
			c.Summary = fmt.Sprintf("One update so far: %s assets on %s.", humanizeCount(pts[0].Indexed), date(pts[0].When))
		}
	case len(games) == 0:
		c.Summary = fmt.Sprintf("Counted at each update, from %s %s on %s, to %s on %s.",
			humanizeCount(pts[0].Indexed), noun, date(pts[0].When), humanizeCount(pts[n-1].Indexed), date(pts[n-1].When))
	default:
		g := &LineSeries{}
		g.Dots, g.Segs = build(games, "games", false)
		for i := range g.Dots {
			g.Dots[i].Tip = ""
		}
		gl := g.Dots[len(g.Dots)-1]
		gn := len(games)
		g.LastLabel, g.LastX, g.LastY = "Games "+humanizeCount(games[gn-1].Indexed), gl.X, gl.Y
		g.LastAnchor = "end"
		if gl.X < 50 {
			g.LastAnchor = "start"
		}
		if math.Abs(c.LastY-g.LastY) < 18 {
			if c.LastY > g.LastY {
				c.LastBelow = true
			} else {
				g.LastBelow = true
			}
		}
		c.Games = g
		c.Headers = []string{"Assets", "Games"}
		c.Legend = []LegendItem{{"", "Assets"}, {"games", "Games"}}
		if gn == 1 {
			c.Summary = fmt.Sprintf("Assets: counted at each update, from %s on %s, to %s on %s. Games were first indexed on %s.",
				humanizeCount(pts[0].Indexed), date(pts[0].When), humanizeCount(pts[n-1].Indexed), date(pts[n-1].When), date(games[0].When))
		} else {
			c.Summary = fmt.Sprintf("Assets: from %s on %s, to %s on %s. Games: from %s on %s, to %s on %s.",
				humanizeCount(pts[0].Indexed), date(pts[0].When), humanizeCount(pts[n-1].Indexed), date(pts[n-1].When),
				humanizeCount(games[0].Indexed), date(games[0].When), humanizeCount(games[gn-1].Indexed), date(games[gn-1].When))
		}
	}

	for i := n - 1; i >= 0; i-- {
		row := TableRow{Label: date(pts[i].When), Value: humanizeCount(pts[i].Indexed)}
		if len(games) > 0 {
			if g, ok := gamesAt[pts[i].When.Unix()]; ok {
				row.Value2 = humanizeCount(g)
			} else {
				row.Missing2 = true
			}
		}
		c.Rows = append(c.Rows, row)
	}

	format := "Jan 2"
	if span > 300*24*3600 {
		format = "Jan 2006"
	}
	label := func(t time.Time, at float64, anchor string, wide bool) {
		c.XL = append(c.XL, XLabel{Text: t.UTC().Format(format), X: at, Anchor: anchor, Wide: wide})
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
	return c
}
