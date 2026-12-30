package storage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// olderCatalogRecord is CatalogRecord as the build before ADR 0020 declared it.
type olderCatalogRecord struct {
	Link           string `json:"-"`
	ID             string `json:"i"`
	Title          string `json:"t"`
	Author         string `json:"a,omitempty"`
	Description    string `json:"d,omitempty"`
	Thumb          string `json:"h,omitempty"`
	Price          string `json:"p,omitempty"`
	PayWhatYouWant bool   `json:"w,omitempty"`
	Category       string `json:"c,omitempty"`
	Genre          string `json:"g,omitempty"`
	Slugs          string `json:"s,omitempty"`
	Ratings        int    `json:"r,omitempty"`
	At             int64  `json:"u,omitempty"`
	Outcome        string `json:"o"`
	Fails          int    `json:"f,omitempty"`
	Source         string `json:"x,omitempty"`
	Recheck        bool   `json:"k,omitempty"`
	Found          int64  `json:"n,omitempty"`
	Sighted        int64  `json:"y,omitempty"`
}

func detailedRecord(id string) CatalogRecord {
	r := okRecord(id)
	r.Author, r.Slugs, r.Ratings, r.Source = "someone", "pixel-art puzzle", 120, CatalogSourcePage
	r.Details, r.Score, r.Status = CatalogDetailsVersion, 47, "Released"
	r.Platforms, r.Engine, r.License, r.Session = "Windows,macOS,Linux", "Godot", "CC0", "A few minutes"
	r.Languages, r.Inputs, r.Accessibility = "English,German", "Mouse,Keyboard", "One button"
	r.Published, r.Updated, r.Released = 1_700_000_000, 1_790_000_000, 1_699_000_000
	return r
}

func TestANewRecordIsReadByAnOlderBuildAndAnOlderRecordByTheNewOne(t *testing.T) {
	rec := detailedRecord("5")
	rec.Reread = true
	raw, err := json.Marshal(rec)
	require.NoError(t, err)

	var old olderCatalogRecord
	require.NoError(t, json.Unmarshal(raw, &old), "an older build decodes a record that holds details")
	assert.Equal(t, "5", old.ID)
	assert.Equal(t, "Game 5", old.Title)
	assert.Equal(t, CatalogOK, old.Outcome)
	assert.Equal(t, 120, old.Ratings)
	assert.Equal(t, "someone", old.Author)
	assert.Equal(t, "pixel-art puzzle", old.Slugs)
	assert.Equal(t, CatalogSourcePage, old.Source)

	oldRaw, err := json.Marshal(old)
	require.NoError(t, err)
	var back CatalogRecord
	require.NoError(t, json.Unmarshal(oldRaw, &back))
	assert.Zero(t, back.Details)
	assert.False(t, back.HasDetails())
	assert.False(t, back.Reread)

	older := olderCatalogRecord{ID: "9", Title: "Old", Outcome: CatalogOK, Found: 7, Sighted: 8, Recheck: true, Ratings: 3, Source: CatalogSourceBrowse}
	oldBytes, _ := json.Marshal(older)
	var fresh CatalogRecord
	require.NoError(t, json.Unmarshal(oldBytes, &fresh))
	assert.Equal(t, "Old", fresh.Title)
	assert.EqualValues(t, 7, fresh.Found)
	assert.True(t, fresh.Recheck)
	again, _ := json.Marshal(fresh)
	assert.Equal(t, string(oldBytes), string(again), "a record without details is written back byte for byte")
}

func TestTheNewKeysDoNotCollideWithTheOldOnesInAnyCase(t *testing.T) {
	keysOf := func(v any) map[string]string {
		out := map[string]string{}
		rt := reflect.TypeOf(v)
		for i := 0; i < rt.NumField(); i++ {
			tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
			if tag == "" || tag == "-" {
				continue
			}
			lower := strings.ToLower(tag)
			if prev, dup := out[lower]; dup {
				t.Fatalf("%s and %s share the key %q", prev, rt.Field(i).Name, tag)
			}
			out[lower] = rt.Field(i).Name
		}
		return out
	}
	oldKeys := keysOf(olderCatalogRecord{})
	newKeys := keysOf(CatalogRecord{})
	for key, name := range oldKeys {
		assert.Equal(t, name, newKeys[key], "the old key %q still names %s", key, name)
	}
	assert.Len(t, newKeys, len(oldKeys)+14)
}

func TestARecordWithoutDetailsStoresNothingExtra(t *testing.T) {
	raw, err := json.Marshal(okRecord("1"))
	require.NoError(t, err)
	for _, key := range []string{`"v"`, `"q"`, `"e"`, `"l"`, `"m"`, `"z"`, `"j"`, `"lg"`, `"in"`, `"ac"`, `"dp"`, `"du"`, `"dr"`, `"rd"`} {
		assert.NotContains(t, string(raw), key)
	}
}

func TestWhatTheDetailsAddToARecord(t *testing.T) {
	withDetails, withoutDetails := 0, 0
	const n = 50
	for i := 0; i < n; i++ {
		full := detailedRecord(fmt.Sprint(i))
		plain := full
		plain.Details, plain.Score, plain.Status, plain.Platforms, plain.Engine, plain.License = 0, 0, "", "", "", ""
		plain.Session, plain.Languages, plain.Inputs, plain.Accessibility = "", "", "", ""
		plain.Published, plain.Updated, plain.Released = 0, 0, 0
		a, _ := json.Marshal(full)
		b, _ := json.Marshal(plain)
		withDetails += len(a)
		withoutDetails += len(b)
	}
	t.Logf("a record with every detail: %d bytes more on average (%d against %d)", (withDetails-withoutDetails)/n, withDetails/n, withoutDetails/n)
	assert.Less(t, (withDetails-withoutDetails)/n, 220)

	minimal := okRecord("1")
	minimal.Details = CatalogDetailsVersion
	a, _ := json.Marshal(minimal)
	b, _ := json.Marshal(okRecord("1"))
	t.Logf("a page with no detail rows: %d bytes more", len(a)-len(b))
	assert.Equal(t, len(`,"v":1`), len(a)-len(b))
}

func TestTheDetailsKeyQueuesBehindEveryKeyOfAPageNeverRead(t *testing.T) {
	for _, seq := range []uint64{0, 1, 2, 1 << 32, 1<<63 - 1, 1<<64 - 1} {
		for _, other := range []uint64{0, 1, 2, 1 << 32, 1<<64 - 1} {
			assert.Positive(t, bytes.Compare(todoDetailsKey(seq), todoKey(other)), "details key of %d after the key of %d", seq, other)
		}
	}
	assert.Negative(t, bytes.Compare(todoDetailsKey(5), todoDetailsKey(4)), "the newest link still comes first")
	assert.Len(t, todoDetailsKey(1), 16)
}

type detailsWorld struct {
	c          *Catalog
	all        []string
	rated      []string // links "-details rated" takes
	unrated    []string // links only "-details all" takes
	untouchedr map[string][]byte
}

func rawRecords(t *testing.T, c *Catalog) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	require.NoError(t, c.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketPages).ForEach(func(k, v []byte) error {
			out[string(k)] = append([]byte(nil), v...)
			return nil
		})
	}))
	return out
}

func rawTodo(t *testing.T, c *Catalog) [][2]string {
	t.Helper()
	var out [][2]string
	require.NoError(t, c.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketTodo).ForEach(func(k, v []byte) error {
			out = append(out, [2]string{string(k), string(v)})
			return nil
		})
	}))
	return out
}

// newDetailsWorld builds a catalog with one page of each kind. Gen stays zero, so
// every link counts as listed.
func newDetailsWorld(t *testing.T) *detailsWorld {
	t.Helper()
	catalogDir(t)
	c := openCatalog(t)
	w := &detailsWorld{c: c}
	names := []string{"rated1", "rated2", "unrated", "hasdetails", "gone", "published", "never", "noindex"}
	var ls []string
	for _, n := range names {
		ls = append(ls, "https://a.itch.io/"+n)
	}
	_, err := c.AddLinks(ls, 1)
	require.NoError(t, err)

	rated1, rated2, unrated, done := okRecord("1"), okRecord("2"), okRecord("3"), detailedRecord("4")
	rated1.Ratings, rated2.Ratings = 7, 900
	require.NoError(t, c.SaveResults([]CatalogResult{
		{Link: ls[0], Rec: rated1}, {Link: ls[1], Rec: rated2}, {Link: ls[2], Rec: unrated}, {Link: ls[3], Rec: done},
		{Link: ls[4], Rec: CatalogRecord{Outcome: CatalogGone, At: 5}},
		{Link: ls[7], Rec: CatalogRecord{Outcome: CatalogNoIndex, At: 5}},
	}))
	_, err = c.PutBrowse([]CatalogRecord{
		{Link: ls[5], ID: "6", Title: "Published", Category: CatalogCategoryGames},
		{Link: "https://z.itch.io/elsewhere", ID: "7", Title: "No link entry", Category: CatalogCategoryGames},
	}, time.Unix(1000, 0))
	require.NoError(t, err)

	w.all = []string{ls[0], ls[1], ls[2], ls[5]}
	w.rated = []string{ls[0], ls[1], ls[5]}
	w.unrated = []string{ls[2]}
	w.untouchedr = rawRecords(t, c)
	return w
}

func TestDetailsAreCountedBeforeAnythingIsQueued(t *testing.T) {
	w := newDetailsWorld(t)
	counts, err := w.c.CountDetails()
	require.NoError(t, err)
	assert.Equal(t, DetailsCounts{WithDetails: 1, WithScore: 1, Rated: 3, All: 4}, counts)
	assert.Equal(t, w.untouchedr, rawRecords(t, w.c), "counting changes nothing")
}

func TestRatedQueuesPagesWithRatingsAndCopiesBehindThePagesNeverRead(t *testing.T) {
	w := newDetailsWorld(t)
	before := rawTodo(t, w.c)
	require.Equal(t, [][2]string{{string(todoKey(6)), "https://a.itch.io/never"}}, before, "one page was never read")

	n, err := w.c.RequeueDetails(DetailsRated)
	require.NoError(t, err)
	assert.Equal(t, 3, n)

	assert.Equal(t, []string{
		"https://a.itch.io/never",
		"https://a.itch.io/published", "https://a.itch.io/rated2", "https://a.itch.io/rated1",
	}, planAll(t, w.c), "never read first, then the pages put back, newest first")
	meta, _ := w.c.Meta()
	assert.Equal(t, 4, meta.Todo)

	after := rawRecords(t, w.c)
	for link, raw := range w.untouchedr {
		if !contains(w.rated, link) {
			assert.Equal(t, string(raw), string(after[link]), "%s is untouched byte for byte", link)
			continue
		}
		var rec CatalogRecord
		require.NoError(t, json.Unmarshal(after[link], &rec))
		var was CatalogRecord
		require.NoError(t, json.Unmarshal(raw, &was))
		assert.True(t, rec.Reread, link)
		rec.Reread = false
		assert.Equal(t, was, rec, "%s keeps its old answer apart from the mark", link)
		assert.Equal(t, CatalogOK, rec.Outcome)
	}
	assert.Equal(t, rawTodo(t, w.c)[0], before[0], "the page never read keeps its entry")
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestAllQueuesEveryPageThatHoldsNoDetails(t *testing.T) {
	w := newDetailsWorld(t)
	n, err := w.c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	assert.Equal(t, 4, n)
	meta, _ := w.c.Meta()
	assert.Equal(t, 5, meta.Todo)
	plan := planAll(t, w.c)
	assert.Equal(t, "https://a.itch.io/never", plan[0])
	assert.ElementsMatch(t, w.all, plan[1:])
}

func TestRequeueingDetailsIsSafeToRepeat(t *testing.T) {
	w := newDetailsWorld(t)
	n, err := w.c.RequeueDetails(DetailsRated)
	require.NoError(t, err)
	require.Equal(t, 3, n)
	snapshot, todo := rawRecords(t, w.c), rawTodo(t, w.c)
	metaBefore, _ := w.c.Meta()

	n, err = w.c.RequeueDetails(DetailsRated)
	require.NoError(t, err)
	assert.Zero(t, n, "a second run has nothing left to queue")
	assert.Equal(t, snapshot, rawRecords(t, w.c))
	assert.Equal(t, todo, rawTodo(t, w.c))

	counts, err := w.c.CountDetails()
	require.NoError(t, err)
	assert.Equal(t, 1, counts.All, "only the page with no ratings is still to queue")
	assert.Zero(t, counts.Rated)

	n, err = w.c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "all after rated queues the rest, and no page twice")
	metaAfter, _ := w.c.Meta()
	assert.Equal(t, metaBefore.Todo+1, metaAfter.Todo)
	assert.Len(t, rawTodo(t, w.c), metaAfter.Todo, "the count in the meta record matches the queue")
}

func TestRequeueDetailsRefusesAnUnknownMode(t *testing.T) {
	w := newDetailsWorld(t)
	for _, mode := range []string{"", "ok", "every", "RATED"} {
		_, err := w.c.RequeueDetails(mode)
		assert.Error(t, err, mode)
	}
	assert.Equal(t, w.untouchedr, rawRecords(t, w.c))
}

func TestRequeueDetailsLeavesPagesItCannotOrShouldNotQueue(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/dropped", "https://a.itch.io/kept", "https://a.itch.io/find", "https://a.itch.io/recheck"}, 1)
	require.NoError(t, err)
	dropped := okRecord("1")
	dropped.Ratings = 5
	kept := okRecord("2")
	kept.Ratings = 5
	recheck := okRecord("4")
	recheck.Ratings, recheck.Recheck = 5, true
	require.NoError(t, c.SaveResults([]CatalogResult{
		{Link: "https://a.itch.io/dropped", Rec: dropped}, {Link: "https://a.itch.io/kept", Rec: kept}, {Link: "https://a.itch.io/recheck", Rec: recheck},
	}))
	_, _, err = c.PutSighted([]CatalogRecord{{Link: "https://a.itch.io/find", ID: "3", Title: "Found", Category: CatalogCategoryGames}}, time.Unix(1000, 0))
	require.NoError(t, err)

	// Two complete generations without "dropped" make the sitemap treat it as removed.
	for gen := 1; gen <= 3; gen++ {
		current := append(links("filler", 0, 10), "https://a.itch.io/kept", "https://a.itch.io/find", "https://a.itch.io/recheck")
		if gen == 1 {
			current = append(current, "https://a.itch.io/dropped")
		}
		_, err = c.AddLinks(current, gen)
		require.NoError(t, err)
		started, err := c.FinishSitemap(gen, len(current), true, time.Unix(int64(gen), 0))
		require.NoError(t, err)
		require.True(t, started)
	}
	meta, _ := c.Meta()
	require.False(t, meta.InSitemap(1), "the sitemap no longer lists the dropped link (generation %d)", meta.Gen)

	before := rawRecords(t, c)
	counts, err := c.CountDetails()
	require.NoError(t, err)
	assert.Equal(t, 1, counts.All, "only the kept page qualifies")
	n, err := c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	after := rawRecords(t, c)
	for _, link := range []string{"https://a.itch.io/dropped", "https://a.itch.io/find", "https://a.itch.io/recheck"} {
		assert.Equal(t, string(before[link]), string(after[link]), link)
	}
	assert.NotEqual(t, string(before["https://a.itch.io/kept"]), string(after["https://a.itch.io/kept"]))
}

func TestRequeueDetailsWorksInBatches(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	total := 2*detailsRequeueBatch + 777
	ls := links("big", 0, total)
	_, err := c.AddLinks(ls, 1)
	require.NoError(t, err)
	var rs []CatalogResult
	for i, l := range ls {
		rec := okRecord(fmt.Sprint(i))
		if i%3 != 0 {
			rec.Ratings = 1
		}
		rs = append(rs, CatalogResult{Link: l, Rec: rec})
	}
	require.NoError(t, c.SaveResults(rs))

	n, err := c.RequeueDetails(DetailsRated)
	require.NoError(t, err)
	want := 0
	for i := range ls {
		if i%3 != 0 {
			want++
		}
	}
	assert.Equal(t, want, n)
	meta, _ := c.Meta()
	assert.Equal(t, want, meta.Todo)

	n, err = c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	assert.Equal(t, total-want, n)
	meta, _ = c.Meta()
	assert.Equal(t, total, meta.Todo)
	assert.Len(t, rawTodo(t, c), total)

	reread := 0
	require.NoError(t, c.EachRecord(func(r CatalogRecord, _ bool) error {
		if r.Reread {
			reread++
		}
		assert.Equal(t, CatalogOK, r.Outcome)
		return nil
	}))
	assert.Equal(t, total, reread)
}

func TestAPageReadAgainKeepsItsOldAnswerUntilTheNewOneIsSaved(t *testing.T) {
	w := newDetailsWorld(t)
	_, err := w.c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	link := "https://a.itch.io/rated1"

	for _, failure := range []CatalogRecord{
		{Outcome: CatalogRefused}, {Outcome: CatalogFailed}, {Outcome: CatalogNoPanel}, {Outcome: CatalogFailed},
	} {
		require.NoError(t, w.c.SaveResults([]CatalogResult{{Link: link, Rec: failure}}))
		var rec CatalogRecord
		require.NoError(t, w.c.EachRecord(func(r CatalogRecord, _ bool) error {
			if r.Link == link {
				rec = r
			}
			return nil
		}))
		assert.Equal(t, CatalogOK, rec.Outcome, "a failed or refused attempt never replaces the old answer")
		assert.Equal(t, "Game 1", rec.Title)
	}
	var rec CatalogRecord
	require.NoError(t, w.c.EachRecord(func(r CatalogRecord, _ bool) error {
		if r.Link == link {
			rec = r
		}
		return nil
	}))
	assert.False(t, rec.Reread, "after CatalogMaxFails failed attempts (the refusal does not count) the page stops waiting")
	assert.Zero(t, rec.Fails)
	assert.NotContains(t, planAll(t, w.c), link)
	meta, _ := w.c.Meta()
	assert.Len(t, rawTodo(t, w.c), meta.Todo)

	// A requeue after that queues it again.
	n, err := w.c.RequeueDetails(DetailsRated)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

func TestRefusalsNeverCountAgainAPageReadAgain(t *testing.T) {
	w := newDetailsWorld(t)
	_, err := w.c.RequeueDetails(DetailsRated)
	require.NoError(t, err)
	link := "https://a.itch.io/rated2"
	for i := 0; i < 10; i++ {
		require.NoError(t, w.c.SaveResults([]CatalogResult{{Link: link, Rec: CatalogRecord{Outcome: CatalogRefused}}}))
	}
	assert.Contains(t, planAll(t, w.c), link)
	var rec CatalogRecord
	require.NoError(t, json.Unmarshal(rawRecordFor(t, w.c, link), &rec))
	assert.True(t, rec.Reread)
	assert.Zero(t, rec.Fails)
}

func rawRecordFor(t *testing.T, c *Catalog, link string) []byte {
	t.Helper()
	return rawRecords(t, c)[link]
}

func TestACompletedReadSavesTheDetailsAndLeavesTheQueue(t *testing.T) {
	w := newDetailsWorld(t)
	_, err := w.c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	meta, _ := w.c.Meta()
	require.Equal(t, 5, meta.Todo)

	fresh := detailedRecord("1")
	fresh.Title = "Game 1 renamed"
	require.NoError(t, w.c.SaveResults([]CatalogResult{
		{Link: "https://a.itch.io/rated1", Rec: fresh},
		{Link: "https://a.itch.io/published", Rec: detailedRecord("6")},
		{Link: "https://a.itch.io/rated2", Rec: CatalogRecord{Outcome: CatalogGone, At: 9}},
	}))
	meta, _ = w.c.Meta()
	assert.Equal(t, 2, meta.Todo, "three pages left the queue")
	assert.Len(t, rawTodo(t, w.c), 2)

	byLink := map[string]CatalogRecord{}
	require.NoError(t, w.c.EachRecord(func(r CatalogRecord, _ bool) error { byLink[r.Link] = r; return nil }))
	assert.Equal(t, "Game 1 renamed", byLink["https://a.itch.io/rated1"].Title)
	assert.True(t, byLink["https://a.itch.io/rated1"].HasDetails())
	assert.False(t, byLink["https://a.itch.io/rated1"].Reread)
	assert.Equal(t, CatalogSourcePage, byLink["https://a.itch.io/published"].Source)
	assert.Equal(t, CatalogGone, byLink["https://a.itch.io/rated2"].Outcome, "a page that now says gone is gone, as for any other read")
	assert.Equal(t, int64(0), byLink["https://a.itch.io/published"].Found)
}

func TestARereadKeepsWhatABrowseReadFound(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/f"}, 1)
	require.NoError(t, err)
	rec := okRecord("1")
	rec.Found, rec.Sighted, rec.Ratings = 50, 60, 3
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/f", Rec: rec}}))
	n, err := c.RequeueDetails(DetailsRated)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/f", Rec: detailedRecord("1")}}))
	var got CatalogRecord
	require.NoError(t, c.EachRecord(func(r CatalogRecord, _ bool) error { got = r; return nil }))
	assert.EqualValues(t, 50, got.Found)
	assert.EqualValues(t, 60, got.Sighted)
	assert.True(t, got.HasDetails())
	assert.Empty(t, planAll(t, c))
}

func TestAFoundListingThatIsQueuedToBeReadAgainStaysQueuedThroughSightingsAndClearing(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	link := "https://a.itch.io/f"
	_, err := c.AddLinks([]string{link}, 1)
	require.NoError(t, err)
	copyOf := []CatalogRecord{{Link: link, ID: "1", Title: "Found", Category: CatalogCategoryGames}}
	_, _, err = c.PutSighted(copyOf, time.Unix(1000, 0))
	require.NoError(t, err)
	cleared, err := c.ClearFound([]string{link})
	require.NoError(t, err)
	require.Equal(t, 1, cleared)
	require.Empty(t, planAll(t, c))

	n, err := c.RequeueDetails(DetailsRated)
	require.NoError(t, err)
	require.Equal(t, 1, n, "a copy that is no longer a find is queued")
	todo := rawTodo(t, c)
	require.Len(t, todo, 1)

	_, _, err = c.PutSighted(copyOf, time.Unix(2000, 0))
	require.NoError(t, err)
	assert.Equal(t, todo, rawTodo(t, c), "found again, still in the same place in the queue")
	cleared, err = c.ClearFound([]string{link})
	require.NoError(t, err)
	assert.Equal(t, 1, cleared)
	assert.Equal(t, todo, rawTodo(t, c), "clearing the find does not take it out of the queue")
	meta, _ := c.Meta()
	assert.Equal(t, 1, meta.Todo)

	for i := 0; i < CatalogMaxFails; i++ {
		require.NoError(t, c.SaveResults([]CatalogResult{{Link: link, Rec: CatalogRecord{Outcome: CatalogFailed}}}))
	}
	assert.Empty(t, rawTodo(t, c), "after the failed attempts the page stops waiting")
	meta, _ = c.Meta()
	assert.Zero(t, meta.Todo)
}

func TestRequeueDetailsWalksInSmallBatches(t *testing.T) {
	prevBatch, prevExamine := detailsRequeueBatch, detailsExamineBatch
	detailsRequeueBatch, detailsExamineBatch = 7, 10
	t.Cleanup(func() { detailsRequeueBatch, detailsExamineBatch = prevBatch, prevExamine })
	catalogDir(t)
	c := openCatalog(t)
	ls := links("s", 0, 103)
	_, err := c.AddLinks(ls, 1)
	require.NoError(t, err)
	var rs []CatalogResult
	for i, l := range ls {
		rec := okRecord(fmt.Sprint(i))
		switch {
		case i%5 == 0:
			rec = detailedRecord(fmt.Sprint(i))
		case i%7 == 0:
			rec.Outcome = CatalogGone
		}
		rs = append(rs, CatalogResult{Link: l, Rec: rec})
	}
	require.NoError(t, c.SaveResults(rs))
	counts, err := c.CountDetails()
	require.NoError(t, err)
	n, err := c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	assert.Equal(t, counts.All, n)
	assert.Positive(t, n)
	assert.Len(t, rawTodo(t, c), n)
	again, err := c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	assert.Zero(t, again)
}

func TestABrowseReadNeverWipesTheDetailsOrTheQueueMark(t *testing.T) {
	w := newDetailsWorld(t)
	_, err := w.c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	snapshot, todo := rawRecords(t, w.c), rawTodo(t, w.c)

	now := time.Unix(10_000, 0)
	copies := []CatalogRecord{
		{Link: "https://a.itch.io/published", ID: "6", Title: "Published", Category: CatalogCategoryGames},
		{Link: "https://a.itch.io/rated1", ID: "1", Title: "Copy", Category: CatalogCategoryGames},
		{Link: "https://a.itch.io/hasdetails", ID: "4", Title: "Copy", Category: CatalogCategoryGames},
	}
	written, err := w.c.PutBrowse(copies, now)
	require.NoError(t, err)
	assert.Zero(t, written, "the copy changes nothing: a page that was read is kept, and the marked copy is the same")
	assert.Equal(t, snapshot, rawRecords(t, w.c))
	assert.Equal(t, todo, rawTodo(t, w.c), "the queue is as it was")

	_, written, err = w.c.PutSighted(copies, now)
	require.NoError(t, err)
	assert.Positive(t, written)
	after := rawRecords(t, w.c)
	var read, waiting CatalogRecord
	require.NoError(t, json.Unmarshal(after["https://a.itch.io/hasdetails"], &read))
	assert.Equal(t, detailedRecord("4").Platforms, read.Platforms, "a sighting of a page that was read keeps its details")
	assert.Equal(t, detailedRecord("4").Updated, read.Updated)
	assert.EqualValues(t, now.Unix(), read.Sighted)
	require.NoError(t, json.Unmarshal(after["https://a.itch.io/published"], &waiting))
	assert.True(t, waiting.Reread, "a sighting of a listing waiting to be read again keeps the mark")
	assert.Equal(t, CatalogSourceBrowse, waiting.Source)
	assert.Equal(t, todo, rawTodo(t, w.c), "and keeps its place in the queue")
	meta, _ := w.c.Meta()
	assert.Len(t, rawTodo(t, w.c), meta.Todo)

}

func TestAnOlderBuildCanContinueFromACatalogWithPagesReadAgain(t *testing.T) {
	w := newDetailsWorld(t)
	_, err := w.c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	require.NoError(t, w.c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/rated1", Rec: detailedRecord("1")}}))

	// What an older build does with the queue: it reads each value as a link and
	// decodes the page record into its own struct.
	var queued []string
	require.NoError(t, w.c.db.View(func(tx *bolt.Tx) error {
		cur := tx.Bucket(bucketTodo).Cursor()
		for k, v := cur.First(); k != nil; k, v = cur.Next() {
			queued = append(queued, string(v))
			var old olderCatalogRecord
			if raw := tx.Bucket(bucketPages).Get(v); raw != nil {
				require.NoError(t, json.Unmarshal(raw, &old), "the older build reads %s", v)
				assert.NotEmpty(t, old.Outcome)
			}
			assert.NotNil(t, tx.Bucket(bucketLinks).Get(v), "every queued link has its link entry")
		}
		return nil
	}))
	assert.Equal(t, "https://a.itch.io/never", queued[0], "the older build reaches the pages never read first as well")
	assert.Len(t, queued, 4)
}

func TestSampleTodoAndTheQueueCountSurviveEntriesBehindTheQueue(t *testing.T) {
	w := newDetailsWorld(t)
	_, err := w.c.RequeueDetails(DetailsAll)
	require.NoError(t, err)
	got, err := w.c.SampleTodo(10)
	require.NoError(t, err)
	assert.Len(t, got, 5)
	got, err = w.c.SampleTodo(2)
	require.NoError(t, err)
	assert.Len(t, got, 2)
}
