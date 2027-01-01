package templates

import (
	"math"
	"testing"
	"time"

	"itchgrep/internal/metrics"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNiceStepIsOneTwoOrFiveTimesAPowerOfTen(t *testing.T) {
	for in, want := range map[float64]float64{0: 1, -3: 1, 0.3: 1, 1: 1, 1.43e6: 2e6, 2.5: 5, 7: 10, 12: 20, 13958: 20000, math.NaN(): 1, math.Inf(1): 1} {
		assert.Equal(t, want, niceStep(in), "niceStep(%v)", in)
	}
}

func TestZeroScaleStartsAtZeroAndEndsOnARoundNumberAtOrAboveTheMax(t *testing.T) {
	s := zeroScale(5730497)
	assert.Equal(t, axisScale{Lo: 0, Hi: 6e6, Step: 2e6, N: 3}, s)
	assert.Equal(t, axisScale{Lo: 0, Hi: 4, Step: 1, N: 4}, zeroScale(0), "all zeros still draws a readable axis")
	assert.Equal(t, axisScale{Lo: 0, Hi: 3, Step: 1, N: 3}, zeroScale(3))
	assert.Equal(t, axisScale{Lo: 0, Hi: 1, Step: 1, N: 1}, zeroScale(1))
}

func TestScalesSurviveVeryLargeCounts(t *testing.T) {
	for _, max := range []float64{1e9, 1e15, float64(math.MaxUint64)} {
		s := zeroScale(max)
		assert.GreaterOrEqual(t, s.Hi, max)
		assert.False(t, math.IsNaN(s.Hi) || math.IsInf(s.Hi, 0))
		assert.GreaterOrEqual(t, s.N, 1)
		assert.LessOrEqual(t, s.N, 6)
		for _, tk := range s.Ticks() {
			assert.NotEmpty(t, tk.Label)
			assert.False(t, math.IsNaN(tk.Y))
		}
	}
}

func TestSpanScaleMayStartAboveZero(t *testing.T) {
	s := spanScale(120000, 175834)
	assert.Equal(t, axisScale{Lo: 120000, Hi: 180000, Step: 20000, N: 3}, s)
	assert.Equal(t, axisScale{Lo: 0, Hi: 200, Step: 50, N: 4}, spanScale(40, 200), "snaps to zero when zero is the nearest tick")
	assert.Equal(t, zeroScale(500), spanScale(500, 500), "no spread, no zoom")
}

func TestTicksRunBottomUpFromTheBaselineAndUseShortLabels(t *testing.T) {
	ticks := zeroScale(5730497).Ticks()
	require.Len(t, ticks, 4)
	assert.Equal(t, []string{"0", "2M", "4M", "6M"}, []string{ticks[0].Label, ticks[1].Label, ticks[2].Label, ticks[3].Label})
	assert.Equal(t, chartTop+chartPlotH, ticks[0].Y)
	assert.Equal(t, chartTop, ticks[3].Y)
	top := zeroScale(5730497).TopDown()
	assert.Equal(t, "6M", top[0].Label)
}

func TestCompactCount(t *testing.T) {
	for in, want := range map[float64]string{0: "0", 999: "999", 1000: "1K", 1500: "1.5K", 80000: "80K", 2e6: "2M", 1.25e6: "1.25M", 3e9: "3B", 4e12: "4T"} {
		assert.Equal(t, want, compactCount(in))
	}
}

func seriesOf(counts ...uint64) SearchSeries {
	today := dayOf(gridNow)
	var days []models.DayBucket
	for i, c := range counts {
		days = append(days, models.DayBucket{EpochDay: today - int64(len(counts)-1-i), Searches: c})
	}
	return NewTraffic(snapWith(days...), gridNow).Series()
}

func TestColumnChartHasOneColumnPerDayIncludingGaps(t *testing.T) {
	s := NewTraffic(snapWith(models.DayBucket{EpochDay: dayOf(gridNow) - 3, Searches: 8}, models.DayBucket{EpochDay: dayOf(gridNow), Searches: 4}), gridNow).Series()
	c := NewColumnChart(s)
	require.Len(t, c.Cols, 4)
	assert.True(t, c.Cols[0].HasBar)
	assert.False(t, c.Cols[1].HasBar, "a gap day has no bar")
	assert.Equal(t, "Oct 29, 2026: 0 searches", c.Cols[1].Tip)
	assert.InDelta(t, 100, c.Cols[3].X+c.Cols[3].W, 1e-9, "the columns fill the plot")
	assert.InDelta(t, chartPlotH, c.Cols[0].BarY+c.Cols[0].BarH-4, 1e-9, "bars stand on the baseline")
	assert.Less(t, c.Cols[3].BarH, c.Cols[0].BarH)
	assert.Equal(t, "Oct 31, 2026", c.Rows[0].Label, "the table lists the newest day first")
	assert.Equal(t, "8", c.Rows[3].Value)
}

func TestColumnChartAllZeroSingleAndEmpty(t *testing.T) {
	zero := NewColumnChart(seriesOf(0, 0, 0))
	assert.True(t, zero.Zero)
	assert.Len(t, zero.Cols, 3)
	assert.Equal(t, "4", zero.Ticks[0].Label)
	for _, col := range zero.Cols {
		assert.False(t, col.HasBar)
	}

	one := NewColumnChart(seriesOf(42))
	require.Len(t, one.Cols, 1)
	assert.Len(t, one.XL, 1)
	assert.Equal(t, "middle", one.XL[0].Anchor)
	assert.Equal(t, 50.0, one.XL[0].X)

	assert.Empty(t, NewColumnChart(SearchSeries{}).Cols)
}

func TestColumnChartLabelsAreFewAndStayInsideThePlot(t *testing.T) {
	counts := make([]uint64, 90)
	for i := range counts {
		counts[i] = uint64(i + 1)
	}
	c := NewColumnChart(seriesOf(counts...))
	var base, wide int
	for _, l := range c.XL {
		if l.Wide {
			wide++
		} else {
			base++
		}
		assert.GreaterOrEqual(t, l.X, 0.0)
		assert.LessOrEqual(t, l.X, 100.0)
	}
	assert.Equal(t, 3, base)
	assert.Equal(t, 2, wide)
	assert.Equal(t, "start", c.XL[0].Anchor)
	assert.Equal(t, "end", c.XL[2].Anchor)
	assert.Len(t, NewColumnChart(seriesOf(1, 2)).XL, 2)
}

func TestColumnChartHugeCountsStayInsideThePlot(t *testing.T) {
	c := NewColumnChart(seriesOf(uint64(math.MaxUint64), 1, 0))
	for _, col := range c.Cols {
		assert.False(t, math.IsNaN(col.BarH) || math.IsInf(col.BarH, 0))
		assert.GreaterOrEqual(t, col.BarY, -1e-6)
	}
}

func hp(day int, v int64) HistoryPoint {
	return HistoryPoint{When: time.Date(2026, 10, day, 0, 0, 0, 0, time.UTC), Indexed: v}
}

func TestLineChartStartsAboveZeroAndSaysSo(t *testing.T) {
	c := NewLinesChart("assets", []HistoryPoint{hp(4, 120000), hp(11, 150000), hp(18, 175834)}, nil)
	assert.Equal(t, "120K", c.Floor)
	assert.Equal(t, "The scale starts at 120K, not at zero.", c.FloorNote())
	require.Len(t, c.Dots, 3)
	require.Len(t, c.Segs, 2)
	assert.Equal(t, 0.0, c.Dots[0].X)
	assert.Equal(t, 100.0, c.Dots[2].X)
	assert.Less(t, c.Dots[2].Y, c.Dots[0].Y, "growth rises on the page")
	assert.Equal(t, "Assets 175,834", c.LastLabel)
	assert.Equal(t, "Oct 18, 2026: 175,834 assets", c.Dots[2].Tip)
	assert.Equal(t, "Oct 18, 2026", c.Rows[0].Label)
	assert.Equal(t, []string{"Oct 4", "Oct 11", "Oct 18"}, []string{c.XL[0].Text, c.XL[1].Text, c.XL[2].Text})
}

func TestLineChartSinglePointAndFlatDataStartAtZeroWithoutAClaim(t *testing.T) {
	one := NewLinesChart("assets", []HistoryPoint{hp(4, 5000)}, nil)
	assert.Equal(t, "", one.Floor)
	assert.Equal(t, "", one.FloorNote())
	require.Len(t, one.Dots, 1)
	assert.Empty(t, one.Segs)
	assert.Equal(t, 50.0, one.Dots[0].X)
	assert.Equal(t, "middle", one.LastAnchor)
	assert.Len(t, one.XL, 1)

	flat := NewLinesChart("assets", []HistoryPoint{hp(4, 100), hp(11, 100)}, nil)
	assert.Equal(t, "", flat.Floor)
	assert.Len(t, flat.Segs, 1)
	assert.Equal(t, "end", flat.LastAnchor)
}

func TestLineChartZerosAndHugeValues(t *testing.T) {
	zero := NewLinesChart("assets", []HistoryPoint{hp(4, 0), hp(11, 0)}, nil)
	assert.Equal(t, "", zero.Floor)
	assert.Equal(t, "0", zero.Ticks[len(zero.Ticks)-1].Label)
	huge := NewLinesChart("assets", []HistoryPoint{hp(4, 1), hp(11, math.MaxInt64)}, nil)
	for _, d := range huge.Dots {
		assert.False(t, math.IsNaN(d.Y) || math.IsInf(d.Y, 0))
	}
}

func TestLineChartNamesTheYearOnlyWhenTheSpanNeedsIt(t *testing.T) {
	long := NewLinesChart("assets", []HistoryPoint{{When: time.Date(2025, 1, 5, 0, 0, 0, 0, time.UTC), Indexed: 1}, {When: time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC), Indexed: 9}}, nil)
	assert.Equal(t, "Jan 2025", long.XL[0].Text)
	assert.Equal(t, "Oct 2026", long.XL[len(long.XL)-1].Text)
}

func TestLineScaleStartsAtZeroWhenTheLowestIsUnderHalfTheHighest(t *testing.T) {
	assert.Equal(t, 0.0, lineScale(92282, 838665, 2).Lo)
	assert.Equal(t, 0.0, lineScale(0, 10, 2).Lo)
	assert.Equal(t, 120000.0, lineScale(120000, 175834, 4).Lo, "a modest rise is zoomed, as before")
	assert.Equal(t, 0.0, lineScale(5, 5, 2).Lo)
}

func TestHistoryPointsRunOldestFirst(t *testing.T) {
	h := NewHistory([]models.CrawlRecord{{When: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Indexed: 1}, {When: time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC), Indexed: 2}})
	pts := h.Points()
	assert.EqualValues(t, []int64{1, 2}, []int64{pts[0].Indexed, pts[1].Indexed})
}

var _ = metrics.Snapshot{}
