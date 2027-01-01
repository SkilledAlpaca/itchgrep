package templates

import (
	"testing"
	"time"

	"itchgrep/internal/metrics"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var now = time.Date(2026, 8, 10, 15, 0, 0, 0, time.UTC)

var gridNow = time.Date(2026, 10, 31, 15, 0, 0, 0, time.UTC)

func dayOf(t time.Time) int64 { return t.UTC().Unix() / 86400 }

func snapWith(days ...models.DayBucket) metrics.Snapshot {
	var s metrics.Snapshot
	copy(s.Days[:], days)
	return s
}

func TestHeadlineNamesTheRealWindowOfTheCounts(t *testing.T) {
	today := dayOf(gridNow)
	short := NewTraffic(snapWith(models.DayBucket{EpochDay: today - 62, Searches: 3}, models.DayBucket{EpochDay: today, Searches: 4}), gridNow).Series()
	assert.Len(t, short.Days, 63)
	assert.Equal(t, "since Aug 30, 2026", short.Window())
	assert.Equal(t, Figure{"7", "searches since Aug 30, 2026"}, statsFigures(Coverage{}, short)[1])

	var days []models.DayBucket
	for i := 0; i < models.DaysKept; i++ {
		days = append(days, models.DayBucket{EpochDay: today - int64(i), Searches: 1})
	}
	full := NewTraffic(snapWith(days...), gridNow).Series()
	assert.Equal(t, "in the last 90 days", full.Window())
	figs := statsFigures(Coverage{}, full)
	assert.Equal(t, "searches in the last 90 days", figs[len(figs)-1].Label)
	assert.Contains(t, full.Summary(), "90 searches in the last 90 days.")

	assert.Equal(t, "searches so far", statsFigures(Coverage{}, SearchSeries{})[1].Label)
}

func TestSearchNotesAreShortSentencesAndSayBotsAreCounted(t *testing.T) {
	today := dayOf(gridNow)
	s := NewTraffic(snapWith(models.DayBucket{EpochDay: today - 4, Searches: 10}), gridNow).Series()
	assert.Equal(t, "Days are in UTC; today is still counting. Counts include bots.", s.Notes())
	assert.Equal(t, s.Notes(), NewTraffic(snapWith(), gridNow).Series().Notes())
}

func TestSeriesIsEmptyWithNoRecords(t *testing.T) {
	s := NewTraffic(metrics.Snapshot{}, gridNow).Series()
	assert.True(t, s.Empty())
	assert.Equal(t, "No searches recorded yet.", s.Summary())
}

func TestSeriesRunsFromTheFirstRecordedDayToTodayAndFillsGapsWithZero(t *testing.T) {
	today := dayOf(gridNow)
	s := NewTraffic(snapWith(
		models.DayBucket{EpochDay: today - 4, Searches: 10},
		models.DayBucket{EpochDay: today - 1, Searches: 30},
		models.DayBucket{EpochDay: today, Searches: 5},
	), gridNow).Series()
	require.Len(t, s.Days, 5)
	assert.Equal(t, []uint64{10, 0, 0, 30, 5}, []uint64{s.Days[0].Count, s.Days[1].Count, s.Days[2].Count, s.Days[3].Count, s.Days[4].Count})
	assert.EqualValues(t, 45, s.Total)
	assert.EqualValues(t, 30, s.Peak)
	assert.Equal(t, "Oct 30, 2026", s.PeakDay.Format("Jan 2, 2006"))
	assert.Equal(t, "45 searches since Oct 27, 2026. Busiest day: Oct 30, with 30.", s.Summary())
	assert.Equal(t, "Oct 27, 2026: 10 searches", s.Days[0].Label())
	assert.Equal(t, "Oct 31, 2026: 5 searches", s.Days[4].Label())
	assert.Equal(t, "Oct 29, 2026: 1 search", SearchDay{Day: s.Days[2].Day, Count: 1}.Label())
}

func TestSeriesIsCappedAtNinetyDaysAndIgnoresOldAndFutureBuckets(t *testing.T) {
	today := dayOf(gridNow)
	s := NewTraffic(snapWith(
		models.DayBucket{EpochDay: today - 200, Searches: 99},
		models.DayBucket{EpochDay: today - 89, Searches: 1},
		models.DayBucket{EpochDay: today + 3, Searches: 77},
	), gridNow).Series()
	assert.Len(t, s.Days, models.DaysKept)
	assert.EqualValues(t, 1, s.Total)
}

func TestSeriesTieGoesToTheMostRecentDay(t *testing.T) {
	today := dayOf(gridNow)
	s := NewTraffic(snapWith(models.DayBucket{EpochDay: today - 2, Searches: 7}, models.DayBucket{EpochDay: today, Searches: 7}), gridNow).Series()
	assert.Equal(t, "Oct 31, 2026", s.PeakDay.Format("Jan 2, 2006"))
}

func TestSeriesOfZeroDaysIsNotEmptyButSaysNothingWasSearched(t *testing.T) {
	s := NewTraffic(snapWith(models.DayBucket{EpochDay: dayOf(gridNow), Searches: 0}), gridNow).Series()
	assert.False(t, s.Empty())
	assert.Equal(t, "No searches were recorded on any of these days.", s.Summary())
}

func TestSeriesCountsUTCDaysWhateverTheServerZone(t *testing.T) {
	zone := time.FixedZone("far east", 14*3600)
	late := time.Date(2026, 10, 31, 23, 0, 0, 0, time.UTC).In(zone) // already Nov 1 locally
	s := NewTraffic(snapWith(models.DayBucket{EpochDay: dayOf(late), Searches: 1}), late).Series()
	assert.Equal(t, "Oct 31, 2026", s.Days[len(s.Days)-1].Day.Format("Jan 2, 2006"))
}
