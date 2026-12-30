package main

import (
	"bytes"
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func detailedListing(link string) fetcher.Listing {
	l := goodListing(link)
	l.Ratings, l.Score, l.Status, l.Platforms, l.Engine = 12, 43, "Released", "Windows,Linux", "Godot"
	l.License, l.Session, l.Languages, l.Inputs, l.Accessibility = "CC0", "A few minutes", "English", "Mouse", "One button"
	l.Published, l.Updated, l.Released = 1_700_000_000, 1_790_000_000, 1_699_000_000
	return l
}

func detailsEnv(mu *sync.Mutex, read *[]string) func(int, int64) scanEnv {
	return func(workers int, left int64) scanEnv {
		e := realScanEnv(1, left)
		e.flushPages = 1
		e.fetch = func(_ context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
			mu.Lock()
			*read = append(*read, link)
			mu.Unlock()
			return detailedListing(link), fetcher.ListingOK
		}
		e.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
		e.saveBackoff = time.Millisecond
		return e
	}
}

func seedReadPages(t *testing.T, ratings map[int]int) {
	t.Helper()
	var results []storage.CatalogResult
	for i, r := range ratings {
		results = append(results, storage.CatalogResult{Link: linkOf(i), Rec: storage.CatalogRecord{
			ID: "id", Title: "Old title", Category: "games", Outcome: storage.CatalogOK, Source: storage.CatalogSourcePage, Ratings: r, At: 5,
		}})
	}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error { return c.SaveResults(results) }))
}

func TestAScanSavesTheDetailsOfEveryPageItReads(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 2)
	var mu sync.Mutex
	var read []string
	withScanEnv(t, detailsEnv(&mu, &read))
	require.NoError(t, catalogScanCommand(nil, context.Background()))

	rec := recordFor(t, linkOf(1))
	assert.Equal(t, storage.CatalogOK, rec.Outcome)
	assert.True(t, rec.HasDetails())
	assert.Equal(t, 43, rec.Score)
	assert.Equal(t, 12, rec.Ratings)
	assert.Equal(t, "Released", rec.Status)
	assert.Equal(t, "Windows,Linux", rec.Platforms)
	assert.Equal(t, "Godot", rec.Engine)
	assert.Equal(t, "CC0", rec.License)
	assert.Equal(t, "A few minutes", rec.Session)
	assert.Equal(t, "English", rec.Languages)
	assert.Equal(t, "Mouse", rec.Inputs)
	assert.Equal(t, "One button", rec.Accessibility)
	assert.EqualValues(t, 1_700_000_000, rec.Published)
	assert.EqualValues(t, 1_790_000_000, rec.Updated)
	assert.EqualValues(t, 1_699_000_000, rec.Released)
}

func TestDetailsQueuesThePagesBehindThePagesNeverReadAndTheScanReadsThemAfterwards(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 6)
	seedReadPages(t, map[int]int{0: 4, 1: 0, 2: 9})
	require.Equal(t, []string{linkOf(5), linkOf(4), linkOf(3)}, queuedLinks(t))

	var mu sync.Mutex
	var read []string
	withScanEnv(t, detailsEnv(&mu, &read))
	require.NoError(t, catalogScanCommand([]string{"-details", "rated"}, context.Background()))

	assert.Equal(t, []string{linkOf(5), linkOf(4), linkOf(3), linkOf(2), linkOf(0)}, read, "the pages never read come first, then the rated ones, newest first")
	assert.True(t, recordFor(t, linkOf(2)).HasDetails())
	assert.True(t, recordFor(t, linkOf(0)).HasDetails())
	assert.False(t, recordFor(t, linkOf(1)).HasDetails(), "a page with no ratings is not read for its details by rated")
	assert.Equal(t, "Old title", recordFor(t, linkOf(1)).Title)
	assert.Empty(t, queuedLinks(t))
}

func TestDetailsAllReadsThePagesWithNoRatingsToo(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 4)
	seedReadPages(t, map[int]int{0: 4, 1: 0, 2: 9, 3: 0})
	var mu sync.Mutex
	var read []string
	withScanEnv(t, detailsEnv(&mu, &read))
	require.NoError(t, catalogScanCommand([]string{"-details", "all"}, context.Background()))
	assert.Equal(t, []string{linkOf(3), linkOf(2), linkOf(1), linkOf(0)}, read)
	for i := 0; i < 4; i++ {
		assert.True(t, recordFor(t, linkOf(i)).HasDetails(), linkOf(i))
	}
}

func TestAScanThatStopsMidwayLosesNoOldAnswerAndANewRunContinues(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 4)
	seedReadPages(t, map[int]int{0: 4, 1: 3, 2: 9, 3: 1})
	var mu sync.Mutex
	var read []string
	withScanEnv(t, detailsEnv(&mu, &read))
	require.NoError(t, catalogScanCommand([]string{"-details", "rated", "-limit", "1"}, context.Background()))
	assert.Equal(t, []string{linkOf(3)}, read)
	assert.True(t, recordFor(t, linkOf(3)).HasDetails())
	for i := 0; i < 3; i++ {
		rec := recordFor(t, linkOf(i))
		assert.Equal(t, "Old title", rec.Title, "the old answer is still there")
		assert.Equal(t, storage.CatalogOK, rec.Outcome)
		assert.True(t, rec.Reread)
	}
	assert.Equal(t, []string{linkOf(2), linkOf(1), linkOf(0)}, queuedLinks(t))

	read = nil
	require.NoError(t, catalogScanCommand([]string{"-details", "rated", "-limit", "1"}, context.Background()))
	assert.Equal(t, []string{linkOf(2)}, read, "the same flag again queues nothing twice and continues where the queue stands")
	assert.Equal(t, []string{linkOf(1), linkOf(0)}, queuedLinks(t))

	read = nil
	require.NoError(t, catalogScanCommand(nil, context.Background()))
	assert.Equal(t, []string{linkOf(1), linkOf(0)}, read)
	assert.Empty(t, queuedLinks(t))
}

func TestDetailsCannotBeUsedWithAConflictingFlagOrAnUnknownValue(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 3)
	seedReadPages(t, map[int]int{0: 4})
	before := recordFor(t, linkOf(0))
	queued := queuedLinks(t)

	for _, args := range [][]string{
		{"-details", "rated", "-retry", "failed"},
		{"-details", "all", "-sample", "-limit", "1"},
		{"-details", "everything"},
		{"-details", "ok"},
	} {
		assert.Error(t, catalogScanCommand(args, context.Background()), args)
	}
	assert.Equal(t, before, recordFor(t, linkOf(0)), "nothing was marked")
	assert.Equal(t, queued, queuedLinks(t))
}

func TestTheCatalogReportCountsPagesWithDetailsAndWhatDetailsWouldQueue(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 5)
	seedReadPages(t, map[int]int{0: 4, 1: 0, 2: 9})
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		return c.SaveResults([]storage.CatalogResult{{Link: linkOf(3), Rec: storage.CatalogRecord{
			ID: "d", Title: "Detailed", Category: "games", Outcome: storage.CatalogOK, Ratings: 5, Details: storage.CatalogDetailsVersion, Score: 40,
		}}})
	}))
	var out bytes.Buffer
	reportOut = &out
	t.Cleanup(func() { reportOut = os.Stdout })

	require.NoError(t, catalogReportCommand(nil, context.Background()))
	assert.Contains(t, out.String(), "\ndetails 1, scores 1, -details rated would queue 2, all 3\n")
}

func TestARecordWithoutAnyDetailRowsStillSaysItWasReadWithDetails(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 1)
	var mu sync.Mutex
	var read []string
	env := detailsEnv(&mu, &read)
	withScanEnv(t, func(workers int, left int64) scanEnv {
		e := env(workers, left)
		e.fetch = func(_ context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
			return goodListing(link), fetcher.ListingOK
		}
		return e
	})
	require.NoError(t, catalogScanCommand(nil, context.Background()))
	rec := recordFor(t, linkOf(0))
	assert.True(t, rec.HasDetails(), "the version says the page was read with this build, whatever it held")
	assert.Zero(t, rec.Score)
	assert.Empty(t, rec.Platforms)
}
