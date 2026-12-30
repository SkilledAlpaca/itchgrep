package storage

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func catalogDir(t *testing.T) {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	prev := CatalogOpenTimeout
	CatalogOpenTimeout = 300 * time.Millisecond
	prevMin := CatalogMinFirstGenLinks
	CatalogMinFirstGenLinks = 1
	t.Cleanup(func() { CatalogOpenTimeout, CatalogMinFirstGenLinks = prev, prevMin })
}

func openCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := OpenCatalog()
	require.NoError(t, err)
	t.Cleanup(func() { c.Close() })
	return c
}

func links(prefix string, from, to int) []string {
	var out []string
	for i := from; i < to; i++ {
		out = append(out, fmt.Sprintf("https://%s.itch.io/g%d", prefix, i))
	}
	return out
}

func planAll(t *testing.T, c *Catalog) []string {
	t.Helper()
	var out []string
	var after []byte
	for {
		items, next, err := c.NextTodo(after, 2)
		require.NoError(t, err)
		for _, it := range items {
			out = append(out, it.Link)
		}
		if next == nil {
			return out
		}
		after = next
	}
}

func saveOK(t *testing.T, c *Catalog, ls ...string) {
	t.Helper()
	var rs []CatalogResult
	for i, l := range ls {
		rs = append(rs, CatalogResult{Link: l, Rec: okRecord(fmt.Sprint(100 + i))})
	}
	require.NoError(t, c.SaveResults(rs))
}

func okRecord(id string) CatalogRecord {
	return CatalogRecord{ID: id, Title: "Game " + id, Category: CatalogCategoryGames, Outcome: CatalogOK, At: 100}
}

func TestNormalizeLink(t *testing.T) {
	cases := map[string]string{
		"https://Studio.ITCH.io/My-Game":       "https://studio.itch.io/My-Game",
		"https://studio.itch.io/game/":         "https://studio.itch.io/game",
		"https://studio.itch.io/game?x=1&y=2":  "https://studio.itch.io/game",
		"https://studio.itch.io/game#comments": "https://studio.itch.io/game",
		"https://studio.itch.io/game/?a=1#b":   "https://studio.itch.io/game",
		"  https://studio.itch.io/game  ":      "https://studio.itch.io/game",
		"https://user:pw@studio.itch.io/game":  "https://studio.itch.io/game",
		"https://studio.itch.io":               "https://studio.itch.io",
	}
	for in, want := range cases {
		got, ok := NormalizeLink(in)
		assert.True(t, ok, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{"", "not a url", "ftp://a.itch.io/x", "/relative", "https:///nohost"} {
		_, ok := NormalizeLink(bad)
		assert.False(t, ok, bad)
	}
}

func TestTheNewestLinksAreQueuedFirst(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	added, err := c.AddLinks(links("a", 0, 3), 1)
	require.NoError(t, err)
	assert.Equal(t, 3, added)
	added, err = c.AddLinks(links("b", 0, 2), 1)
	require.NoError(t, err)
	assert.Equal(t, 2, added)

	assert.Equal(t, []string{
		"https://b.itch.io/g1", "https://b.itch.io/g0",
		"https://a.itch.io/g2", "https://a.itch.io/g1", "https://a.itch.io/g0",
	}, planAll(t, c), "the last link listed has the highest sequence number and comes first")

	meta, err := c.Meta()
	require.NoError(t, err)
	assert.Equal(t, 5, meta.Links)
	assert.Equal(t, 5, meta.Todo)
	assert.EqualValues(t, 5, meta.NextSeq)
}

func TestAddingLinksAgainRestampsThemWithoutQueueingThemTwice(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/g", "https://A.itch.io/g/?x=1", "https://a.itch.io/g#top"}, 1)
	require.NoError(t, err)
	added, err := c.AddLinks([]string{"https://a.itch.io/g", "https://a.itch.io/h", "junk"}, 2)
	require.NoError(t, err)
	assert.Equal(t, 1, added)
	assert.Len(t, planAll(t, c), 2)
	meta, _ := c.Meta()
	assert.Equal(t, 2, meta.Links, "three spellings of one address are one link")
	assert.Equal(t, 2, meta.Todo)
}

func TestAGenerationStartsOnlyWhenTheReadIsCompleteAndNotMuchSmaller(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	now := time.Unix(1_000_000, 0)

	started, err := c.FinishSitemap(1, 100, false, now)
	require.NoError(t, err)
	assert.False(t, started, "an incomplete first read does not start a generation")

	started, err = c.FinishSitemap(1, 100, true, now)
	require.NoError(t, err)
	assert.True(t, started)
	meta, _ := c.Meta()
	assert.Equal(t, 1, meta.Gen)
	assert.Equal(t, 100, meta.GenLinks)
	assert.EqualValues(t, now.Unix(), meta.SitemapAt)
	assert.Equal(t, 2, meta.SitemapGeneration())

	later := now.Add(time.Hour)
	started, _ = c.FinishSitemap(2, 89, true, later)
	assert.False(t, started, "89 of 100 is under 90%")
	meta, _ = c.Meta()
	assert.Equal(t, 1, meta.Gen)
	assert.EqualValues(t, now.Unix(), meta.SitemapAt, "the time of the last full read stays, so the sitemap is read again soon")

	started, _ = c.FinishSitemap(2, 90, true, later)
	assert.True(t, started, "90 of 100 is enough")
	meta, _ = c.Meta()
	assert.Equal(t, 2, meta.Gen)
	assert.Equal(t, 90, meta.GenLinks)

	started, _ = c.FinishSitemap(2, 90, true, later)
	assert.False(t, started, "a read of a generation that already started is not a new one")
	started, _ = c.FinishSitemap(9, 90, true, later)
	assert.False(t, started, "nor is one that skips ahead")
}

func TestAListingMissingFromTwoCompleteGenerationsInARowIsNotListed(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	now := time.Now()

	_, err := c.AddLinks([]string{"https://a.itch.io/stays", "https://a.itch.io/leaves"}, 1)
	require.NoError(t, err)
	_, err = c.FinishSitemap(1, 2, true, now)
	require.NoError(t, err)
	saveOK(t, c, "https://a.itch.io/stays", "https://a.itch.io/leaves")

	listed := func() map[string]bool {
		out := map[string]bool{}
		require.NoError(t, c.EachRecord(func(rec CatalogRecord, in bool) error {
			out[rec.Link] = in
			return nil
		}))
		return out
	}
	assert.Equal(t, map[string]bool{"https://a.itch.io/stays": true, "https://a.itch.io/leaves": true}, listed())

	_, _ = c.AddLinks([]string{"https://a.itch.io/stays", "https://a.itch.io/new"}, 2)
	_, _ = c.FinishSitemap(2, 2, true, now)
	assert.True(t, listed()["https://a.itch.io/leaves"], "missing from one generation is not enough")

	_, _ = c.AddLinks([]string{"https://a.itch.io/stays", "https://a.itch.io/new"}, 3)
	_, _ = c.FinishSitemap(3, 2, true, now)
	got := listed()
	assert.True(t, got["https://a.itch.io/stays"])
	assert.False(t, got["https://a.itch.io/leaves"], "missing from two complete generations in a row")
}

func TestAPartialReadKeepsTheNewLinksButDoesNotAgeTheOthers(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	now := time.Now()
	_, _ = c.AddLinks([]string{"https://a.itch.io/old"}, 1)
	_, _ = c.FinishSitemap(1, 1, true, now)
	saveOK(t, c, "https://a.itch.io/old")

	added, err := c.AddLinks([]string{"https://a.itch.io/fresh"}, 2)
	require.NoError(t, err)
	assert.Equal(t, 1, added)
	started, _ := c.FinishSitemap(2, 1, false, now)
	assert.False(t, started)
	meta, _ := c.Meta()
	assert.Equal(t, 1, meta.Gen, "the generation stays")
	assert.Equal(t, 2, meta.Links)
	assert.Equal(t, []string{"https://a.itch.io/fresh"}, planAll(t, c), "the new link is queued")
}

func TestNothingIsListedBeforeTheFirstCompleteGeneration(t *testing.T) {
	assert.False(t, CatalogMeta{}.InSitemap(0))
	assert.False(t, CatalogMeta{}.InSitemap(1))
	assert.True(t, CatalogMeta{Gen: 1}.InSitemap(1))
	assert.True(t, CatalogMeta{Gen: 3}.InSitemap(2))
	assert.False(t, CatalogMeta{Gen: 3}.InSitemap(1))
}

// TestMain lets the kill test run its child: the test binary started again with
// CATALOG_KILL_CHILD set saves a batch into the catalog it is given and then
// hangs, to be killed with SIGKILL.
func TestMain(m *testing.M) {
	if dir := os.Getenv("CATALOG_KILL_CHILD"); dir != "" {
		os.Setenv("DATA_DIR", dir)
		CatalogMinFirstGenLinks = 1
		c, err := OpenCatalog()
		if err != nil {
			os.Exit(2)
		}
		order, _, _ := c.NextTodo(nil, 100)
		if err := c.SaveResults([]CatalogResult{
			{Link: order[0].Link, Rec: okRecord("1")},
			{Link: order[1].Link, Rec: okRecord("2")},
			{Link: order[2].Link, Rec: CatalogRecord{Outcome: CatalogGone}},
		}); err != nil {
			os.Exit(3)
		}
		// The file stays open, with the second batch never written: the process
		// is killed here, with no Close and no final save.
		os.WriteFile(dir+"/child-ready", []byte("x"), 0o644)
		time.Sleep(time.Hour)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestASavedBatchSurvivesAKillAndTheScanContinuesWhereItStopped(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks(links("a", 0, 6), 1)
	require.NoError(t, err)
	order := planAll(t, c)
	require.Len(t, order, 6)
	require.NoError(t, c.Close())

	cmd := exec.Command(os.Args[0], "-test.run=NoSuchTest")
	cmd.Env = append(os.Environ(), "CATALOG_KILL_CHILD="+Dir())
	require.NoError(t, cmd.Start())
	killed := false
	defer func() {
		if !killed {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(Dir() + "/child-ready"); err == nil {
			break
		}
		require.True(t, time.Now().Before(deadline), "the child never saved its batch")
		time.Sleep(20 * time.Millisecond)
	}
	require.NoError(t, cmd.Process.Kill())
	cmd.Wait()
	killed = true

	again, err := OpenCatalog()
	require.NoError(t, err, "a file left open by a killed process opens again")
	defer again.Close()
	assert.Equal(t, order[3:], planAll(t, again), "the three saved pages are not read again, the rest are, in the same order")
	meta, _ := again.Meta()
	assert.Equal(t, 3, meta.Pages)
	assert.Equal(t, 3, meta.Todo)
}

func TestFailedAttemptsAreCountedAndEndAfterThree(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _ = c.AddLinks([]string{"https://a.itch.io/flaky"}, 1)
	failed := CatalogResult{Link: "https://a.itch.io/flaky", Rec: CatalogRecord{Outcome: CatalogFailed}}

	for attempt := 1; attempt <= 2; attempt++ {
		require.NoError(t, c.SaveResults([]CatalogResult{failed}))
		items, _, _ := c.NextTodo(nil, 10)
		require.Len(t, items, 1, "attempt %d leaves the page queued", attempt)
		assert.Equal(t, attempt, items[0].Fails)
	}
	require.NoError(t, c.SaveResults([]CatalogResult{failed}))
	assert.Empty(t, planAll(t, c), "the third failure ends the retries")
	meta, _ := c.Meta()
	assert.Equal(t, 0, meta.Todo)
	assert.Equal(t, 1, meta.Pages)

	var rec CatalogRecord
	require.NoError(t, c.EachRecord(func(r CatalogRecord, _ bool) error { rec = r; return nil }))
	assert.Equal(t, CatalogFailed, rec.Outcome)
	assert.Equal(t, 3, rec.Fails)
}

func TestAnAnswerWithoutAnIDIsRetriedLikeAFailure(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _ = c.AddLinks([]string{"https://a.itch.io/x"}, 1)
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/x", Rec: CatalogRecord{Outcome: CatalogNoPanel}}}))
	assert.Len(t, planAll(t, c), 1)
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/x", Rec: okRecord("7")}}))
	assert.Empty(t, planAll(t, c))
}

func TestAFailedAttemptNeverReplacesAPageThatWasRead(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _ = c.AddLinks([]string{"https://a.itch.io/x"}, 1)
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/x", Rec: okRecord("7")}}))
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/x", Rec: CatalogRecord{Outcome: CatalogFailed}}}))
	var rec CatalogRecord
	require.NoError(t, c.EachRecord(func(r CatalogRecord, _ bool) error { rec = r; return nil }))
	assert.Equal(t, CatalogOK, rec.Outcome)
	assert.Equal(t, "7", rec.ID)
}

func TestACopyOfThePublishedDatasetNeedsNoPageReadAndNeverReplacesOne(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _ = c.AddLinks([]string{"https://a.itch.io/pub", "https://a.itch.io/read", "https://a.itch.io/other"}, 1)
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/read", Rec: okRecord("9")}}))

	now := time.Unix(5_000, 0)
	browse := []CatalogRecord{
		{Link: "https://a.itch.io/pub", ID: "1", Title: "Published", Category: CatalogCategoryGames},
		{Link: "https://A.itch.io/read/", ID: "9", Title: "Published copy", Category: CatalogCategoryGames},
		{Link: "https://z.itch.io/not-in-sitemap", ID: "3", Title: "Elsewhere", Category: "game-assets"},
	}
	written, err := c.PutBrowse(browse, now)
	require.NoError(t, err)
	assert.Equal(t, 2, written, "the page that was read is left alone")
	assert.Equal(t, []string{"https://a.itch.io/other"}, planAll(t, c), "only the page nobody has is still queued")

	written, err = c.PutBrowse(browse, now.Add(time.Hour))
	require.NoError(t, err)
	assert.Zero(t, written, "a second copy of the same data writes nothing")

	byLink := map[string]CatalogRecord{}
	require.NoError(t, c.EachRecord(func(r CatalogRecord, _ bool) error { byLink[r.Link] = r; return nil }))
	assert.Equal(t, CatalogSourceBrowse, byLink["https://a.itch.io/pub"].Source)
	assert.Equal(t, now.Unix(), byLink["https://a.itch.io/pub"].At, "the time of the first copy stays")
	assert.Equal(t, "Game 9", byLink["https://a.itch.io/read"].Title)
	assert.Equal(t, CatalogSourcePage, byLink["https://a.itch.io/read"].Source)
	assert.Equal(t, "game-assets", byLink["https://z.itch.io/not-in-sitemap"].Category)

	browse[0].Title = "Renamed"
	written, _ = c.PutBrowse(browse, now.Add(2*time.Hour))
	assert.Equal(t, 1, written, "a changed listing is written again")

	_, err = c.AddLinks([]string{"https://z.itch.io/not-in-sitemap"}, 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.itch.io/other"}, planAll(t, c), "a link that arrives later and already has a record is not queued")
}

func TestASecondScanIsRefusedWhileTheFirstHoldsTheLock(t *testing.T) {
	catalogDir(t)
	unlock, ok, err := LockCatalogScan()
	require.NoError(t, err)
	require.True(t, ok)

	_, ok, err = LockCatalogScan()
	require.NoError(t, err)
	assert.False(t, ok)

	unlock()
	unlock2, ok, err := LockCatalogScan()
	require.NoError(t, err)
	assert.True(t, ok)
	unlock2()
}

func TestAPublishCanReadTheCatalogBetweenTheScansSaves(t *testing.T) {
	catalogDir(t)
	scan := openCatalog(t)
	_, _ = scan.AddLinks(links("a", 0, 3), 1)
	_, _ = scan.FinishSitemap(1, 3, true, time.Now())
	require.NoError(t, scan.SaveResults([]CatalogResult{{Link: "https://a.itch.io/g0", Rec: okRecord("1")}}))

	_, err := OpenCatalogReadOnly()
	assert.Error(t, err, "while the scan has the file open, a reader waits for the lock and gives up at the timeout instead of hanging")

	require.NoError(t, scan.Close())
	reader, err := OpenCatalogReadOnly()
	require.NoError(t, err, "between the scan's saves the file is free")
	n := 0
	require.NoError(t, reader.EachRecord(func(CatalogRecord, bool) error { n++; return nil }))
	assert.Equal(t, 1, n)
	reader2, err := OpenCatalogReadOnly()
	require.NoError(t, err, "readers share the file")
	reader2.Close()
	require.NoError(t, reader.Close())

	again, err := OpenCatalog()
	require.NoError(t, err, "the scan opens it again for its next save")
	again.Close()
}

func TestWithCatalogOpensAndClosesTheFile(t *testing.T) {
	catalogDir(t)
	require.NoError(t, WithCatalog(func(c *Catalog) error {
		_, err := c.AddLinks(links("a", 0, 2), 1)
		return err
	}))
	require.NoError(t, WithCatalog(func(c *Catalog) error {
		assert.Len(t, planAll(t, c), 2)
		return nil
	}), "the file was released after the first call")
}

func TestAMissingCatalogIsNoCatalogAndIsNotCreatedByAReader(t *testing.T) {
	catalogDir(t)
	assert.False(t, CatalogExists())
	_, err := OpenCatalogReadOnly()
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.False(t, CatalogExists(), "a read does not create the file")
}

func TestACorruptCatalogFileIsAnErrorAndIsLeftAlone(t *testing.T) {
	catalogDir(t)
	require.NoError(t, os.WriteFile(CatalogPath(), []byte("this is not a bbolt file, not even close, "+string(make([]byte, 8192))), 0o644))

	_, err := OpenCatalog()
	assert.Error(t, err)
	_, err = OpenCatalogReadOnly()
	assert.Error(t, err)
	raw, readErr := os.ReadFile(CatalogPath())
	require.NoError(t, readErr)
	assert.Contains(t, string(raw), "this is not a bbolt file", "the scan never deletes or rewrites a file it cannot read")
}

func TestACatalogOfANewerFormatIsNotTouched(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	require.NoError(t, c.db.Update(func(tx *bolt.Tx) error {
		m, _ := readMeta(tx)
		m.Format = catalogFormat + 1
		return writeMeta(tx, m)
	}))
	require.NoError(t, c.Close())

	_, err := OpenCatalog()
	assert.ErrorContains(t, err, "newer")
	_, err = OpenCatalogReadOnly()
	assert.ErrorContains(t, err, "newer")
}

func TestEachRecordStopsOnAnErrorAndCarriesTheLinkAndTheListing(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _ = c.AddLinks(links("a", 0, 3), 1)
	_, _ = c.FinishSitemap(1, 3, true, time.Now())
	require.NoError(t, c.SaveResults([]CatalogResult{
		{Link: "https://a.itch.io/g0", Rec: okRecord("1")},
		{Link: "https://a.itch.io/g1", Rec: okRecord("2")},
		{Link: "https://a.itch.io/g2", Rec: okRecord("3")},
	}))
	var seen []string
	err := c.EachRecord(func(r CatalogRecord, listed bool) error {
		assert.True(t, listed)
		seen = append(seen, r.Link)
		if len(seen) == 2 {
			return ErrCatalogStop
		}
		return nil
	})
	assert.ErrorIs(t, err, ErrCatalogStop)
	assert.Equal(t, []string{"https://a.itch.io/g0", "https://a.itch.io/g1"}, seen)
}

func TestARecordDoesNotRepeatItsLinkInTheStoredValue(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _ = c.AddLinks([]string{"https://a.itch.io/g0"}, 1)
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/g0", Rec: CatalogRecord{ID: "5", Title: "T", Link: "https://a.itch.io/g0", Outcome: CatalogOK}}}))
	require.NoError(t, c.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketPages).Get([]byte("https://a.itch.io/g0"))
		assert.NotContains(t, string(v), "itch.io")
		return nil
	}))
}
