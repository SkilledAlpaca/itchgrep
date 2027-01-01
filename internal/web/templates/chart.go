package templates

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// The charts on /stats are server-rendered SVG with no inline style and no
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

// The stacked charts of the "All" view are two small panels, one for assets and
// one for games, each with its own scale, in about the room of one full chart.
// The panels share an x range, and the dates sit under the lower one. app.css
// repeats panelTop and panelPlotH for the HTML axis labels beside each plot.
const (
	panelTop   = 24.0 // room for the title and the last value
	panelPlotH = 66.0
	panelFoot  = 8.0 // under the upper panel, which has no dates
	panelSteps = 2
	// denseGap is the least gap between two neighboring points, in percent of
	// the plot's width, before the markers are drawn small so they do not merge.
	denseGap = 4.0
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

// axisScale is a value axis from Lo to Hi in N equal steps. top and plotH place
// it inside its SVG; both zero means the single chart's geometry.
type axisScale struct {
	Lo, Hi, Step float64
	N            int
	top, plotH   float64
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
func zeroScale(max float64) axisScale { return zeroScaleN(max, chartSteps) }

func zeroScaleN(max float64, steps int) axisScale {
	if !(max > 0) {
		return axisScale{Lo: 0, Hi: float64(steps), Step: 1, N: steps}
	}
	step := niceStep(max / float64(steps))
	return finishScale(0, math.Ceil(max/step)*step, step, max)
}

// spanScale is an axis that may start above zero, wrapped round [min, max]
// with round steps. When the data has no spread it falls back to zeroScale,
// because a zoomed axis around a single value would only invent a trend.
func spanScale(min, max float64) axisScale { return spanScaleN(min, max, chartSteps) }

func spanScaleN(min, max float64, steps int) axisScale {
	if !(max > min) {
		return zeroScaleN(max, steps)
	}
	step := niceStep((max - min) / float64(steps))
	lo := math.Floor(min/step) * step
	if lo < 0 {
		lo = 0
	}
	return finishScale(lo, math.Ceil(max/step)*step, step, max)
}

// lineScale is the scale of a line of counts. It zooms in on the data unless the
// lowest value is under half of the highest, as when the games went from 92K to
// 839K: a zoomed axis would then draw the jump as small, or hide where it began.
func lineScale(min, max float64, steps int) axisScale {
	if min < max/2 {
		return zeroScaleN(max, steps)
	}
	return spanScaleN(min, max, steps)
}

// y is the pixel row of v, inside the whole SVG.
func (s axisScale) y(v float64) float64 {
	top, h := s.top, s.plotH
	if h == 0 {
		top, h = chartTop, chartPlotH
	}
	return top + h*(1-(v-s.Lo)/(s.Hi-s.Lo))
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
//
// A label of the index chart carries When and Fmt: app.js writes the date as it
// is where the reader is (data-local-date is "md" or "my"), and the text here is
// the UTC date for a page without scripting.
type XLabel struct {
	Text   string
	X      float64 // percent of the plot width
	Anchor string
	Wide   bool
	When   time.Time
	Fmt    string
}

func (l XLabel) Pos() string { return chartPct(l.X) }

// WhenAttr is the instant app.js localizes the label from.
func (l XLabel) WhenAttr() string { return rfc3339(l.When) }

func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// TableRow is one row of a chart's "Show the numbers" table. Value2 is the
// second number column, for the chart with a Games column; it is empty, and the
// column absent, otherwise. A dash in it (Missing) is a date with no games count.
// When is set for a date app.js may show in the reader's zone.
type TableRow struct {
	Label, Value, Value2 string
	Missing2             bool
	When                 time.Time
}

// DateTime is the machine-readable form of When.
func (r TableRow) DateTime() string { return rfc3339(r.When) }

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
