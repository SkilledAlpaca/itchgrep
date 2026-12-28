package templates

import "fmt"

// Figure is one number in the row under the Stats title.
type Figure struct{ Value, Label string }

// statsFigures lists the headline numbers. A figure that isn't known is left
// out rather than shown as zero.
func statsFigures(cov Coverage, s SearchSeries) []Figure {
	figs := []Figure{{humanizeCount(cov.Indexed), "assets"}}
	if cov.HasGames() {
		figs = append(figs, Figure{humanizeCount(cov.GamesIndexed), "games"})
	}
	if cov.Known() {
		figs = append(figs, Figure{fmt.Sprintf("%d%%", cov.Percent()), "of itch.io’s assets indexed"})
	}
	return append(figs, Figure{figureCount(s.Total), "searches in 90 days, bots included"})
}

// figureCount writes a big count short enough for a headline: 85,312,445 is
// 85.3M. The exact figure is in the chart's summary line.
func figureCount(n uint64) string {
	if n < 100000 {
		return humanizeCount(n)
	}
	for _, u := range []struct {
		at     float64
		suffix string
	}{{1e12, "T"}, {1e9, "B"}, {1e6, "M"}, {1e3, "K"}} {
		if float64(n) >= u.at {
			return trimFloat(float64(n)/u.at, 1) + u.suffix
		}
	}
	return humanizeCount(n)
}

func itoa(n int) string { return fmt.Sprintf("%d", n) }

// valueY is where the last value's label sits: just above the final marker.
// The plot leaves chartTop pixels above its top gridline for it.
func valueY(c LineChart) string { return endLabelY(c.LastY, c.LastBelow) }

// endLabelY is valueY for any line: under the marker when the other line's end
// label would otherwise sit on this one.
func endLabelY(y float64, below bool) string {
	if below {
		return chartPx(y + 20)
	}
	return chartPx(y - 12)
}
