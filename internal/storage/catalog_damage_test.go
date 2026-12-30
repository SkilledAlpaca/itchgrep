package storage

import (
	"fmt"
	"os"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bigCatalog writes a catalog with enough records to span many pages and closes
// it, so a test can damage the file.
func bigCatalog(t *testing.T) {
	t.Helper()
	catalogDir(t)
	c := openCatalog(t)
	ls := links("big", 0, 1500)
	_, err := c.AddLinks(ls, 1)
	require.NoError(t, err)
	_, err = c.FinishSitemap(1, len(ls), true, time.Now())
	require.NoError(t, err)
	var results []CatalogResult
	for i, l := range ls {
		rec := okRecord(string(rune('1'+i%9)) + "00")
		rec.Description = "A description long enough to fill pages of the file quickly, again and again and again."
		results = append(results, CatalogResult{Link: l, Rec: rec})
	}
	require.NoError(t, c.SaveResults(results))
	require.NoError(t, c.Close())
}

// useCatalogEverywhere runs every way the catalog is read or written and
// returns the first error, so a test can say that damage is an error and never a
// crash.
func useCatalogEverywhere(read bool) error {
	open := OpenCatalog
	if read {
		open = OpenCatalogReadOnly
	}
	c, err := open()
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.Meta(); err != nil {
		return err
	}
	if err := c.EachRecord(func(CatalogRecord, bool) error { return nil }); err != nil {
		return err
	}
	if _, _, err := c.NextTodo(nil, 10); err != nil {
		return err
	}
	if read {
		return nil
	}
	if _, err := c.AddLinks(links("more", 0, 50), 2); err != nil {
		return err
	}
	if err := c.SaveResults([]CatalogResult{{Link: links("big", 0, 1)[0], Rec: okRecord("5")}}); err != nil {
		return err
	}
	if _, err := c.PutBrowse([]CatalogRecord{{Link: "https://x.itch.io/y", ID: "9", Title: "T"}}, time.Now()); err != nil {
		return err
	}
	_, err = c.FinishSitemap(2, 10, true, time.Now())
	return err
}

func TestATruncatedCatalogIsAnErrorForEveryReaderAndWriterAndNeverACrash(t *testing.T) {
	for _, read := range []bool{true, false} {
		bigCatalog(t)
		info, err := os.Stat(CatalogPath())
		require.NoError(t, err)
		require.Greater(t, info.Size(), int64(64*1024))
		require.NoError(t, os.Truncate(CatalogPath(), info.Size()/2))
		assert.Error(t, useCatalogEverywhere(read), "read-only %v", read)
	}
}

func TestACatalogWithZeroedPagesIsAnErrorAndNeverACrash(t *testing.T) {
	for _, read := range []bool{true, false} {
		bigCatalog(t)
		raw, err := os.ReadFile(CatalogPath())
		require.NoError(t, err)
		for i := 2 * 4096; i < len(raw); i++ {
			raw[i] = 0
		}
		require.NoError(t, os.WriteFile(CatalogPath(), raw, 0o644))
		assert.Error(t, useCatalogEverywhere(read), "read-only %v", read)
	}
}

func TestAValidBboltFileWithNoCatalogBucketsIsNotACatalogToRead(t *testing.T) {
	catalogDir(t)
	db, err := bolt.Open(CatalogPath(), 0o644, nil)
	require.NoError(t, err)
	require.NoError(t, db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucket([]byte("something-else"))
		return err
	}))
	require.NoError(t, db.Close())

	_, err = OpenCatalogReadOnly()
	assert.ErrorContains(t, err, "missing its buckets")
}

func TestTheFirstGenerationNeedsTheMinimumNumberOfLinks(t *testing.T) {
	catalogDir(t)
	CatalogMinFirstGenLinks = 1000
	c := openCatalog(t)
	now := time.Unix(2_000_000, 0)

	started, err := c.FinishSitemap(1, 999, true, now)
	require.NoError(t, err)
	assert.False(t, started, "a complete read under the minimum does not become the baseline")
	meta, _ := c.Meta()
	assert.Zero(t, meta.Gen)
	assert.EqualValues(t, now.Unix(), meta.SitemapTriedAt, "but the attempt is recorded")

	started, err = c.FinishSitemap(1, 1000, true, now.Add(time.Hour))
	require.NoError(t, err)
	assert.True(t, started)

	started, _ = c.FinishSitemap(2, 950, true, now.Add(2*time.Hour))
	assert.True(t, started, "after the first generation the 90% rule is what counts, not the minimum")
}

func TestTheTimeOfAFailedSitemapAttemptIsKeptWithoutTouchingTheGeneration(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.FinishSitemap(1, 100, true, time.Unix(5_000, 0))
	require.NoError(t, err)
	require.NoError(t, c.MarkSitemapAttempt(time.Unix(9_000, 0)))
	meta, _ := c.Meta()
	assert.EqualValues(t, 9_000, meta.SitemapTriedAt)
	assert.EqualValues(t, 5_000, meta.SitemapAt)
	assert.Equal(t, 1, meta.Gen)
}

func TestRequeueingBringsBackOnlyPagesWithTheNamedOutcomesAndResetsTheirFailures(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	ls := links("rq", 0, 6)
	_, err := c.AddLinks(ls, 1)
	require.NoError(t, err)
	order := planAll(t, c)
	require.NoError(t, c.SaveResults([]CatalogResult{
		{Link: order[0], Rec: okRecord("1")},
		{Link: order[1], Rec: CatalogRecord{Outcome: CatalogRejected}},
		{Link: order[2], Rec: CatalogRecord{Outcome: CatalogGone}},
	}))
	for i := 0; i < CatalogMaxFails; i++ {
		require.NoError(t, c.SaveResults([]CatalogResult{{Link: order[3], Rec: CatalogRecord{Outcome: CatalogFailed}}}))
	}
	_, err = c.PutBrowse([]CatalogRecord{{Link: order[4], ID: "55", Title: "Copied"}}, time.Now())
	require.NoError(t, err)
	assert.Equal(t, []string{order[5]}, planAll(t, c), "one page is left to read: the others were answered or copied")

	n, err := c.RequeueOutcomes([]string{"rejected", "failed"})
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	want := map[string]bool{order[1]: true, order[3]: true, order[5]: true}
	got := planAll(t, c)
	assert.Len(t, got, 3)
	for _, l := range got {
		assert.True(t, want[l], l)
	}
	items, _, err := c.NextTodo(nil, 10)
	require.NoError(t, err)
	for _, it := range items {
		assert.Zero(t, it.Fails, "the failure count starts over: %s", it.Link)
	}
	meta, _ := c.Meta()
	assert.Equal(t, 3, meta.Todo)
	assert.Equal(t, 5, meta.Pages, "no record is dropped: the retried pages keep their old answer until they are read again")

	n, err = c.RequeueOutcomes([]string{"rejected"})
	require.NoError(t, err)
	assert.Zero(t, n, "a second call finds none")
	_, err = c.RequeueOutcomes([]string{"ok"})
	assert.Error(t, err, "an ok page is never dropped for a retry")
}

func recordOf(t *testing.T, c *Catalog, link string) CatalogRecord {
	t.Helper()
	var found CatalogRecord
	require.NoError(t, c.EachRecord(func(r CatalogRecord, _ bool) error {
		if r.Link == link {
			found = r
		}
		return nil
	}))
	return found
}

func TestARetriedPageKeepsItsOptOutUntilAReadCompletes(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	ls := links("oo", 0, 2)
	_, err := c.AddLinks(ls, 1)
	require.NoError(t, err)
	_, err = c.FinishSitemap(1, 2, true, time.Now())
	require.NoError(t, err)
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: ls[0], Rec: CatalogRecord{Outcome: CatalogNoIndex}}}))
	assert.NotContains(t, planAll(t, c), ls[0])

	n, err := c.RequeueOutcomes([]string{"noindex"})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	rec := recordOf(t, c, ls[0])
	assert.Equal(t, CatalogNoIndex, rec.Outcome, "the old answer stays")
	assert.True(t, rec.Recheck)
	assert.Contains(t, planAll(t, c), ls[0], "and the page is queued")

	// The published dataset holds the same listing: copying it must not replace
	// the opt-out or take the page out of the queue.
	_, err = c.PutBrowse([]CatalogRecord{{Link: ls[0], ID: "9", Title: "Copied"}}, time.Now())
	require.NoError(t, err)
	rec = recordOf(t, c, ls[0])
	assert.Equal(t, CatalogNoIndex, rec.Outcome)
	assert.False(t, rec.IsBrowse())
	assert.Contains(t, planAll(t, c), ls[0])

	// A refusal is not a completed read.
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: ls[0], Rec: CatalogRecord{Outcome: CatalogRefused}}}))
	rec = recordOf(t, c, ls[0])
	assert.Equal(t, CatalogNoIndex, rec.Outcome)
	assert.True(t, rec.Recheck)

	// A completed read replaces it and clears the mark.
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: ls[0], Rec: okRecord("77")}}))
	rec = recordOf(t, c, ls[0])
	assert.Equal(t, CatalogOK, rec.Outcome)
	assert.False(t, rec.Recheck)
	assert.NotContains(t, planAll(t, c), ls[0])
}

func TestARefusedPageIsFinalAndNeverReplacesContent(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	ls := links("rf", 0, 2)
	_, err := c.AddLinks(ls, 1)
	require.NoError(t, err)
	require.NoError(t, c.SaveResults([]CatalogResult{
		{Link: ls[0], Rec: CatalogRecord{Outcome: CatalogRefused}},
		{Link: ls[1], Rec: okRecord("5")},
	}))
	assert.Empty(t, planAll(t, c), "a refused page leaves the queue like any answer")
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: ls[1], Rec: CatalogRecord{Outcome: CatalogRefused}}}))
	assert.Equal(t, CatalogOK, recordOf(t, c, ls[1]).Outcome)
	n, err := c.RequeueOutcomes([]string{"refused"})
	require.NoError(t, err)
	assert.Equal(t, 1, n, "-retry takes refused pages")
}

func TestTheFirstGenerationAcceptsTwoFailedFilesButLaterOnesNeedEveryFile(t *testing.T) {
	catalogDir(t)
	CatalogMinFirstGenLinks = 1000
	c := openCatalog(t)
	now := time.Unix(3_000_000, 0)
	started, _ := c.FinishSitemapFailed(1, 1000, false, 3, now)
	assert.False(t, started, "three failed files are too many")
	started, _ = c.FinishSitemapFailed(1, 999, false, 2, now)
	assert.False(t, started, "under the minimum")
	started, err := c.FinishSitemapFailed(1, 1000, false, 2, now)
	require.NoError(t, err)
	assert.True(t, started, "two failed files with the minimum met")
	started, _ = c.FinishSitemapFailed(2, 1000, false, 1, now)
	assert.False(t, started, "later generations need every file")
	started, _ = c.FinishSitemapFailed(2, 1000, true, 0, now)
	assert.True(t, started)
}

func TestSampleTodoPicksThroughTheWholeQueueWithoutDuplicates(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	ls := links("sm", 0, 2000)
	_, err := c.AddLinks(ls, 1)
	require.NoError(t, err)
	got, err := c.SampleTodo(50)
	require.NoError(t, err)
	require.Len(t, got, 50)
	seen := map[string]bool{}
	older := 0
	for _, it := range got {
		assert.False(t, seen[it.Link], "no page twice")
		seen[it.Link] = true
		n := 0
		_, _ = fmt.Sscanf(it.Link, "https://sm.itch.io/g%d", &n)
		if n < 1000 {
			older++
		}
	}
	assert.Greater(t, older, 5, "the sample reaches the older half of the queue, not only the newest links")
	assert.Less(t, older, 45, "and the newer half too")

	all, err := c.SampleTodo(5000)
	require.NoError(t, err)
	assert.Len(t, all, 2000, "a sample larger than the queue is the queue")

	require.NoError(t, c.SaveResults([]CatalogResult{{Link: got[0].Link, Rec: okRecord("1")}}))
	again, _ := c.SampleTodo(5000)
	assert.Len(t, again, 1999, "a page that was read has left the queue")
}
