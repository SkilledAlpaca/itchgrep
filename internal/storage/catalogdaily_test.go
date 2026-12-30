package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sightedRec(link, id, slugs string) CatalogRecord {
	return CatalogRecord{Link: link, ID: id, Title: "T" + id, Category: CatalogCategoryGames, Slugs: slugs}
}

func readRecord(t *testing.T, c *Catalog, link string) CatalogRecord {
	t.Helper()
	var got CatalogRecord
	found := false
	require.NoError(t, c.EachRecord(func(rec CatalogRecord, _ bool) error {
		if rec.Link == link {
			got, found = rec, true
		}
		return nil
	}))
	require.True(t, found, "no record for %s", link)
	return got
}

func TestPutSightedMarksANewListingAsFoundByABrowseRead(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	now := time.Unix(5000, 0)

	added, written, err := c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "")}, now)

	require.NoError(t, err)
	assert.Equal(t, 1, added)
	assert.Equal(t, 1, written)
	rec := readRecord(t, c, "https://a.itch.io/g")
	assert.Equal(t, CatalogSourceBrowse, rec.Source)
	assert.EqualValues(t, 5000, rec.Found)
	assert.True(t, rec.IsFound())
}

func TestPutBrowseLeavesTheFoundMarkOff(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)

	_, err := c.PutBrowse([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "")}, time.Unix(5000, 0))

	require.NoError(t, err)
	assert.False(t, readRecord(t, c, "https://a.itch.io/g").IsFound(), "a copy of the published dataset is not a find")
}

func TestPutSightedKeepsTheFirstFoundTimeAndWritesNothingTwice(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	rec := sightedRec("https://a.itch.io/g", "10", "tag-a")
	_, _, err := c.PutSighted([]CatalogRecord{rec}, time.Unix(5000, 0))
	require.NoError(t, err)

	added, written, err := c.PutSighted([]CatalogRecord{rec}, time.Unix(9000, 0))

	require.NoError(t, err)
	assert.Zero(t, added)
	assert.Zero(t, written, "the same listing again changes nothing")
	assert.EqualValues(t, 5000, readRecord(t, c, "https://a.itch.io/g").Found)
}

func TestPutSightedDoesNotMarkACopyOfAPublishedListing(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.PutBrowse([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "x")}, time.Unix(1, 0))
	require.NoError(t, err)

	_, _, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "x")}, time.Unix(9000, 0))

	require.NoError(t, err)
	assert.False(t, readRecord(t, c, "https://a.itch.io/g").IsFound(), "a listing the published data already holds is not new")
}

func TestPutSightedKeepsStoredTagsWhenTheTagListIsEmpty(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _, err := c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "pixel-art rpg")}, time.Unix(5000, 0))
	require.NoError(t, err)

	_, _, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "")}, time.Unix(6000, 0))

	require.NoError(t, err)
	assert.Equal(t, "pixel-art rpg", readRecord(t, c, "https://a.itch.io/g").Slugs, "a root newest view gives no tags and must not erase them")
}

func TestPutSightedUnitesTheTagsOfTwoViews(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _, err := c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "rpg")}, time.Unix(5000, 0))
	require.NoError(t, err)

	_, _, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "pixel-art")}, time.Unix(6000, 0))

	require.NoError(t, err)
	assert.Equal(t, "pixel-art rpg", readRecord(t, c, "https://a.itch.io/g").Slugs)
}

func TestPutSightedNeverReplacesAPageReading(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	page := CatalogRecord{ID: "10", Title: "From the page", Category: CatalogCategoryGames, Outcome: CatalogOK, Ratings: 40, Slugs: "full"}
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/g", Rec: page}}))

	added, written, err := c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "other")}, time.Unix(5000, 0))

	require.NoError(t, err)
	assert.Zero(t, added)
	assert.Equal(t, 1, written, "only the mark is written")
	got := readRecord(t, c, "https://a.itch.io/g")
	assert.Equal(t, "From the page", got.Title)
	assert.Equal(t, 40, got.Ratings)
	assert.Equal(t, "full", got.Slugs)
	assert.Equal(t, CatalogSourcePage, got.Source)
	assert.True(t, got.IsFound(), "a browse read did show it")
}

func todoEntries(t *testing.T, c *Catalog) int {
	t.Helper()
	n := 0
	require.NoError(t, c.view(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketTodo).ForEach(func(_, _ []byte) error { n++; return nil })
	}))
	return n
}

func TestAFoundBrowseRecordStaysQueuedForALaterPageRead(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/g"}, 1)
	require.NoError(t, err)
	require.Len(t, planAll(t, c), 1)

	_, _, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "")}, time.Unix(5000, 0))

	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.itch.io/g"}, planAll(t, c), "a find has no page reading, so a scan still reads it")
	meta, err := c.Meta()
	require.NoError(t, err)
	assert.Equal(t, 1, meta.Todo)
	assert.Equal(t, 1, todoEntries(t, c))
}

func TestACopyOfThePublishedDataLeavesTheQueueAsBefore(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/g"}, 1)
	require.NoError(t, err)

	_, err = c.PutBrowse([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "")}, time.Unix(5000, 0))

	require.NoError(t, err)
	assert.Empty(t, planAll(t, c))
	assert.Zero(t, todoEntries(t, c))
}

func TestAFoundRecordEntersTheQueueWhenItsLinkAppears(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _, err := c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "")}, time.Unix(5000, 0))
	require.NoError(t, err)
	assert.Empty(t, planAll(t, c))

	_, err = c.AddLinks([]string{"https://a.itch.io/g"}, 1)

	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.itch.io/g"}, planAll(t, c))
	meta, err := c.Meta()
	require.NoError(t, err)
	assert.Equal(t, 1, meta.Todo)
}

func TestAScanReadOfAFoundRecordKeepsTheFoundMarkAndLeavesTheQueue(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/g"}, 1)
	require.NoError(t, err)
	_, _, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "rpg")}, time.Unix(5000, 0))
	require.NoError(t, err)

	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/g", Rec: CatalogRecord{ID: "10", Title: "From the page", Category: CatalogCategoryGames, Outcome: CatalogOK, Ratings: 3}}}))

	rec := readRecord(t, c, "https://a.itch.io/g")
	assert.Equal(t, CatalogSourcePage, rec.Source)
	assert.Equal(t, "From the page", rec.Title)
	assert.EqualValues(t, 5000, rec.Found, "the page reading carries the mark over")
	assert.EqualValues(t, 5000, rec.Sighted)
	assert.Empty(t, planAll(t, c))
	meta, err := c.Meta()
	require.NoError(t, err)
	assert.Zero(t, meta.Todo)
	assert.Zero(t, todoEntries(t, c))
}

func TestAFailedPageReadOfAFoundRecordCountsAndKeepsWhatWasFound(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/g"}, 1)
	require.NoError(t, err)
	_, _, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "rpg")}, time.Unix(5000, 0))
	require.NoError(t, err)
	failed := CatalogResult{Link: "https://a.itch.io/g", Rec: CatalogRecord{Outcome: CatalogFailed}}

	require.NoError(t, c.SaveResults([]CatalogResult{failed}))
	rec := readRecord(t, c, "https://a.itch.io/g")
	assert.Equal(t, "T10", rec.Title, "a failed attempt never replaces what a browse read found")
	assert.Equal(t, CatalogSourceBrowse, rec.Source)
	assert.Equal(t, 1, rec.Fails)
	assert.Len(t, planAll(t, c), 1)

	require.NoError(t, c.SaveResults([]CatalogResult{failed}))
	require.NoError(t, c.SaveResults([]CatalogResult{failed}))

	assert.Equal(t, CatalogMaxFails, readRecord(t, c, "https://a.itch.io/g").Fails)
	assert.Empty(t, planAll(t, c), "after the failures a page gets it leaves the queue")
	meta, err := c.Meta()
	require.NoError(t, err)
	assert.Zero(t, meta.Todo)
	assert.Zero(t, todoEntries(t, c))
}

func TestQueueCountsStayEqualToTheQueueWithFoundRecordsAboutBoth(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	all := links("q", 0, 8)
	_, err := c.AddLinks(all[:4], 1)
	require.NoError(t, err)
	var recs []CatalogRecord
	for i, l := range all {
		recs = append(recs, sightedRec(l, fmt.Sprint(i+1), ""))
	}
	_, _, err = c.PutSighted(recs, time.Unix(5000, 0))
	require.NoError(t, err)
	_, err = c.AddLinks(all[4:], 2)
	require.NoError(t, err)
	require.NoError(t, c.SaveResults([]CatalogResult{
		{Link: all[0], Rec: okRecord("1")},
		{Link: all[5], Rec: okRecord("6")},
	}))
	_, err = c.PutBrowse([]CatalogRecord{sightedRec(all[1], "2", "")}, time.Unix(6000, 0))
	require.NoError(t, err)
	_, _, err = c.PutSighted(recs, time.Unix(7000, 0))
	require.NoError(t, err)

	meta, err := c.Meta()
	require.NoError(t, err)
	assert.Equal(t, todoEntries(t, c), meta.Todo, "the count the report prints is the queue's length")
	assert.Len(t, planAll(t, c), meta.Todo, "and every entry is a page a scan would read: the found ones that no page read has replaced")
	assert.Equal(t, 6, meta.Todo)
	assert.Equal(t, 8, meta.Pages)
}

func TestPutSightedSetsOnlyTheFoundMarkOfAnOkPageRecord(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	page := CatalogRecord{ID: "10", Title: "From the page", Category: CatalogCategoryGames, Outcome: CatalogOK, Ratings: 40, Slugs: "full", At: 321}
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/g", Rec: page}}))

	added, written, err := c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "other")}, time.Unix(5000, 0))

	require.NoError(t, err)
	assert.Zero(t, added, "the catalog already held it")
	assert.Equal(t, 1, written)
	got := readRecord(t, c, "https://a.itch.io/g")
	want := page
	want.Link, want.Source, want.Found, want.Sighted = "https://a.itch.io/g", CatalogSourcePage, 5000, 5000
	assert.Equal(t, want, got, "everything else of the page reading stays")

	_, written, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "other")}, time.Unix(5100, 0))
	require.NoError(t, err)
	assert.Zero(t, written, "a second sighting soon after writes nothing")
	assert.Empty(t, planAll(t, c))
}

func TestPutSightedLeavesGoneAndNoIndexRecordsAlone(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	for i, outcome := range []string{CatalogGone, CatalogNoIndex, CatalogRestricted, CatalogRejected} {
		link := fmt.Sprintf("https://a.itch.io/g%d", i)
		require.NoError(t, c.SaveResults([]CatalogResult{{Link: link, Rec: CatalogRecord{ID: fmt.Sprint(i + 1), Title: "x", Category: CatalogCategoryGames, Outcome: outcome}}}))
		before := readRecord(t, c, link)

		_, written, err := c.PutSighted([]CatalogRecord{sightedRec(link, fmt.Sprint(i+1), "")}, time.Unix(5000, 0))

		require.NoError(t, err)
		assert.Zero(t, written, outcome)
		assert.Equal(t, before, readRecord(t, c, link), outcome)
	}
}

func TestPutSightedStoresAFailedOrRefusedPageAsFoundAndKeepsItQueued(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	both := []string{"https://a.itch.io/failed", "https://a.itch.io/refused"}
	_, err := c.AddLinks(both, 1)
	require.NoError(t, err)
	for range CatalogMaxFails {
		require.NoError(t, c.SaveResults([]CatalogResult{{Link: both[0], Rec: CatalogRecord{Outcome: CatalogFailed}}}))
	}
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: both[1], Rec: CatalogRecord{ID: "2", Outcome: CatalogRefused}}}))
	require.Empty(t, planAll(t, c), "both are final: no scan reads them again")

	added, _, err := c.PutSighted([]CatalogRecord{sightedRec(both[0], "1", ""), sightedRec(both[1], "2", "")}, time.Unix(5000, 0))

	require.NoError(t, err)
	assert.Zero(t, added)
	for i, l := range both {
		rec := readRecord(t, c, l)
		assert.Equal(t, CatalogSourceBrowse, rec.Source, l)
		assert.Equal(t, CatalogOK, rec.Outcome, l)
		assert.EqualValues(t, 5000, rec.Found, l)
		assert.Equal(t, "T"+fmt.Sprint(i+1), rec.Title, l)
		assert.Zero(t, rec.Fails, l)
	}
	assert.ElementsMatch(t, both, planAll(t, c), "the links wait for a page read")
	meta, err := c.Meta()
	require.NoError(t, err)
	assert.Equal(t, 2, meta.Todo)
	assert.Equal(t, 2, todoEntries(t, c))
}

func TestPutBrowseUnitesTheTagsOfAFoundRecordAndReplacesThoseOfAnotherCopy(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _, err := c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/found", "1", "rpg")}, time.Unix(5000, 0))
	require.NoError(t, err)
	_, err = c.PutBrowse([]CatalogRecord{sightedRec("https://a.itch.io/plain", "2", "old-tag")}, time.Unix(5000, 0))
	require.NoError(t, err)

	_, err = c.PutBrowse([]CatalogRecord{sightedRec("https://a.itch.io/found", "1", "pixel-art"), sightedRec("https://a.itch.io/plain", "2", "new-tag")}, time.Unix(6000, 0))
	require.NoError(t, err)
	assert.Equal(t, "pixel-art rpg", readRecord(t, c, "https://a.itch.io/found").Slugs)
	assert.Equal(t, "new-tag", readRecord(t, c, "https://a.itch.io/plain").Slugs, "a copy that was never found is replaced as before")

	_, err = c.PutBrowse([]CatalogRecord{sightedRec("https://a.itch.io/found", "1", "")}, time.Unix(7000, 0))
	require.NoError(t, err)
	assert.Equal(t, "pixel-art rpg", readRecord(t, c, "https://a.itch.io/found").Slugs, "a copy with no tags does not blank a found record")
	assert.EqualValues(t, 5000, readRecord(t, c, "https://a.itch.io/found").Found)
}

func TestPutBrowseKeepsAFoundRecordQueued(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/found"}, 1)
	require.NoError(t, err)
	_, _, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/found", "1", "")}, time.Unix(5000, 0))
	require.NoError(t, err)

	_, err = c.PutBrowse([]CatalogRecord{sightedRec("https://a.itch.io/found", "1", "x")}, time.Unix(6000, 0))

	require.NoError(t, err)
	assert.Len(t, planAll(t, c), 1, "a manual catalog scan's copy of the published data does not take a find out of the queue")
}

func TestPutSightedRecordsWhenAFoundListingWasLastSighted(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	day := int64(24 * 60 * 60)
	rec := sightedRec("https://a.itch.io/g", "1", "")
	_, _, err := c.PutSighted([]CatalogRecord{rec}, time.Unix(5000, 0))
	require.NoError(t, err)
	assert.EqualValues(t, 5000, readRecord(t, c, rec.Link).Sighted)

	_, written, err := c.PutSighted([]CatalogRecord{rec}, time.Unix(5000+day/2, 0))
	require.NoError(t, err)
	assert.Zero(t, written, "a sighting within a day of the last one writes nothing")

	_, written, err = c.PutSighted([]CatalogRecord{rec}, time.Unix(5000+2*day, 0))
	require.NoError(t, err)
	assert.Equal(t, 1, written)
	assert.EqualValues(t, 5000+2*day, readRecord(t, c, rec.Link).Sighted)
}

func TestFoundRecordsCountAsListedWhateverTheirAge(t *testing.T) {
	now := time.Unix(100_000_000, 0)
	old := now.Add(-400 * 24 * time.Hour).Unix()
	recent := now.Add(-time.Hour).Unix()
	found := func(sighted int64) CatalogRecord {
		return CatalogRecord{Found: sighted, Sighted: sighted}
	}
	meta := func(gen int) CatalogMeta { return CatalogMeta{Gen: gen} }

	cases := []struct {
		name    string
		m       CatalogMeta
		rec     CatalogRecord
		hasLink bool
		want    bool
	}{
		{"never found", meta(3), CatalogRecord{}, false, false},
		{"found, no link, recent", meta(3), found(recent), false, true},
		{"found, no link, a year old and many generations since", meta(9), found(old), false, true},
		{"found, no link, no generation yet", meta(0), found(old), false, true},
		{"found with a link before generation 1", meta(0), found(old), true, true},
		{"found with a link, generation 1 read", meta(1), found(recent), true, false},
		{"found with a link the sitemap dropped", meta(3), found(recent), true, false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, tc.m.FoundCountsAsListed(tc.rec, tc.hasLink), tc.name)
	}
}

func TestARefusedPageReadOfAFoundRecordCountsAndKeepsWhatWasFound(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/g"}, 1)
	require.NoError(t, err)
	_, _, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "rpg")}, time.Unix(5000, 0))
	require.NoError(t, err)
	refused := CatalogResult{Link: "https://a.itch.io/g", Rec: CatalogRecord{ID: "10", Outcome: CatalogRefused}}

	for i := 1; i <= CatalogMaxFails; i++ {
		require.NoError(t, c.SaveResults([]CatalogResult{refused}))
		rec := readRecord(t, c, "https://a.itch.io/g")
		assert.Equal(t, i, rec.Fails, "each refusal is a failed attempt")
		assert.Equal(t, "T10", rec.Title, "and the find data stays")
		assert.EqualValues(t, 5000, rec.Found)
	}

	assert.Empty(t, planAll(t, c), "at the normal limit the find leaves the queue")
	meta, err := c.Meta()
	require.NoError(t, err)
	assert.Zero(t, meta.Todo)
	assert.Zero(t, todoEntries(t, c))
}

func TestARefusedPageReadOfAPageThatWasReadStillCountsForNothing(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	page := CatalogRecord{ID: "10", Title: "From the page", Category: CatalogCategoryGames, Outcome: CatalogOK, Ratings: 40}
	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/g", Rec: page}}))
	before := readRecord(t, c, "https://a.itch.io/g")

	require.NoError(t, c.SaveResults([]CatalogResult{{Link: "https://a.itch.io/g", Rec: CatalogRecord{ID: "10", Outcome: CatalogRefused}}}))

	assert.Equal(t, before, readRecord(t, c, "https://a.itch.io/g"))
}

func TestClearFoundLeavesTheRecordAndASightingBringsTheMarkBack(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _, err := c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/a", "1", "rpg"), sightedRec("https://a.itch.io/b", "2", "")}, time.Unix(5000, 0))
	require.NoError(t, err)

	n, err := c.ClearFound([]string{"https://a.itch.io/a/", "https://a.itch.io/missing", "https://a.itch.io/b?x=1"})

	require.NoError(t, err)
	assert.Equal(t, 2, n)
	got := readRecord(t, c, "https://a.itch.io/a")
	assert.False(t, got.IsFound())
	assert.Equal(t, "rpg", got.Slugs)
	assert.EqualValues(t, 5000, got.Sighted, "it remembers it was found once")

	n, err = c.ClearFound([]string{"https://a.itch.io/a"})
	require.NoError(t, err)
	assert.Zero(t, n)

	_, _, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/a", "1", "rpg")}, time.Unix(9000, 0))
	require.NoError(t, err)
	assert.EqualValues(t, 9000, readRecord(t, c, "https://a.itch.io/a").Found, "a browse read that sights it again finds it again")

	_, err = c.PutBrowse([]CatalogRecord{sightedRec("https://a.itch.io/b", "2", "")}, time.Unix(9500, 0))
	require.NoError(t, err)
	assert.False(t, readRecord(t, c, "https://a.itch.io/b").IsFound(), "a copy of the published data does not")
}

func TestTheFormatNumberIsUnchangedAndAnOlderBuildReadsWhatWasAdded(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/g"}, 1)
	require.NoError(t, err)
	_, _, err = c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "x")}, time.Unix(5000, 0))
	require.NoError(t, err)
	meta, err := c.Meta()
	require.NoError(t, err)
	assert.Equal(t, 1, meta.Format, "no format change: a build that predates the marks opens the file")

	var raw []byte
	require.NoError(t, c.view(func(tx *bolt.Tx) error {
		raw = append([]byte(nil), tx.Bucket(bucketPages).Get([]byte("https://a.itch.io/g"))...)
		return nil
	}))
	var generic map[string]any
	require.NoError(t, json.Unmarshal(raw, &generic))
	assert.Equal(t, "10", generic["i"])
	assert.Equal(t, "ok", generic["o"])
	assert.Equal(t, "browse", generic["x"])
	for key := range generic {
		assert.Contains(t, []string{"i", "t", "c", "s", "u", "o", "x", "n", "y"}, key, "only fields an older build skips are new")
	}
	old := CatalogRecord{Source: CatalogSourceBrowse, Outcome: CatalogOK}
	assert.True(t, old.final(), "a copy with no mark is final, as it was")
}

func TestAnOlderBuildReadsAFoundRecord(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, _, err := c.PutSighted([]CatalogRecord{sightedRec("https://a.itch.io/g", "10", "x")}, time.Unix(5000, 0))
	require.NoError(t, err)
	var raw []byte
	require.NoError(t, c.view(func(tx *bolt.Tx) error {
		raw = append([]byte(nil), tx.Bucket(bucketPages).Get([]byte("https://a.itch.io/g"))...)
		return nil
	}))

	var older struct {
		ID      string `json:"i"`
		Title   string `json:"t"`
		Slugs   string `json:"s"`
		Outcome string `json:"o"`
		Source  string `json:"x"`
	}
	require.NoError(t, json.Unmarshal(raw, &older), "a build without the field reads the record and ignores it")
	assert.Equal(t, "10", older.ID)
	assert.Equal(t, CatalogOK, older.Outcome)

	var oldRecord CatalogRecord
	require.NoError(t, json.Unmarshal([]byte(`{"i":"7","t":"Old","o":"ok","x":"browse"}`), &oldRecord))
	assert.False(t, oldRecord.IsFound(), "a record written before the field existed is not a find")
	out, err := json.Marshal(oldRecord)
	require.NoError(t, err)
	assert.NotContains(t, string(out), `"n"`, "the field is left out when empty")
}

func TestEachRecordLinkedSaysWhetherTheSitemapEverListedTheLink(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	_, err := c.AddLinks([]string{"https://a.itch.io/listed"}, 1)
	require.NoError(t, err)
	_, err = c.FinishSitemap(1, 1, true, time.Unix(100, 0))
	require.NoError(t, err)
	_, _, err = c.PutSighted([]CatalogRecord{
		sightedRec("https://a.itch.io/listed", "1", ""),
		sightedRec("https://b.itch.io/new", "2", ""),
	}, time.Unix(5000, 0))
	require.NoError(t, err)

	got := map[string][2]bool{}
	require.NoError(t, c.EachRecordLinked(func(rec CatalogRecord, inSitemap, hasLink bool) error {
		got[rec.Link] = [2]bool{inSitemap, hasLink}
		return nil
	}))

	assert.Equal(t, [2]bool{true, true}, got["https://a.itch.io/listed"])
	assert.Equal(t, [2]bool{false, false}, got["https://b.itch.io/new"])
}

func TestSitemapGapsCountsListedLinksThatAreNeitherPublishedNorQueued(t *testing.T) {
	catalogDir(t)
	c := openCatalog(t)
	all := []string{"https://a.itch.io/queued", "https://b.itch.io/published", "https://c.itch.io/gap", "https://d.itch.io/assetgap", "https://e.itch.io/gone"}
	_, err := c.AddLinks(all, 1)
	require.NoError(t, err)
	_, err = c.FinishSitemap(1, len(all), true, time.Unix(100, 0))
	require.NoError(t, err)
	asset := CatalogRecord{ID: "4", Title: "A", Category: "game-assets", Outcome: CatalogOK}
	gone := CatalogRecord{ID: "5", Title: "G", Category: CatalogCategoryGames, Outcome: CatalogGone}
	require.NoError(t, c.SaveResults([]CatalogResult{
		{Link: "https://b.itch.io/published", Rec: okRecord("2")},
		{Link: "https://c.itch.io/gap", Rec: okRecord("3")},
		{Link: "https://d.itch.io/assetgap", Rec: asset},
		{Link: "https://e.itch.io/gone", Rec: gone},
	}))

	gaps, err := c.SitemapGaps(func(id uint64) bool { return id == 2 })

	require.NoError(t, err)
	assert.Equal(t, map[string]int{CatalogCategoryGames: 1, "game-assets": 1}, gaps, "a read page that is ok and not published is a gap; a gone page and a queued link are not")
}

func TestDailyStateOfAMissingOrOlderFileLoads(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())

	s, err := GetDaily()
	require.NoError(t, err)
	assert.Equal(t, DailyState{}, s)

	require.NoError(t, os.WriteFile(filepath.Join(Dir(), DailyFileName), []byte(`{"Views":{"games":{"Mark":55}},"SomethingNewer":1}`), 0o644))
	s, err = GetDaily()
	require.NoError(t, err)
	assert.EqualValues(t, 55, s.Views["games"].Mark)
	assert.True(t, s.LastComplete("games", "game-assets").IsZero(), "a view that was never read makes the read incomplete")
}

func TestDailyStateRoundTripsAndLeavesEmptyFieldsOut(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	at := time.Unix(1_700_000_000, 0).UTC()
	s := DailyState{Views: map[string]DailyView{"games": {Mark: 9, At: at}, "game-assets": {Mark: 8, At: at.Add(time.Hour)}}}

	require.NoError(t, PutDaily(s))
	got, err := GetDaily()
	require.NoError(t, err)

	assert.Equal(t, at, got.LastComplete("games", "game-assets"), "the oldest view's time")
	raw, err := os.ReadFile(filepath.Join(Dir(), DailyFileName))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "TriedAt")
}

func TestDailyStateKeepsAMarkPerGameTagAndLoadsAFileWithoutThem(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	at := time.Unix(1_700_000_000, 0).UTC()
	require.NoError(t, PutDaily(DailyState{Tags: map[string]DailyView{"rpg": {Mark: 5, At: at}, "puzzle": {Mark: 9, At: at.Add(time.Hour)}}}))

	got, err := GetDaily()

	require.NoError(t, err)
	assert.EqualValues(t, 5, got.Tags["rpg"].Mark)
	assert.True(t, at.Add(time.Hour).Equal(got.Tags["puzzle"].At))

	require.NoError(t, os.WriteFile(filepath.Join(Dir(), DailyFileName), []byte(`{"Views":{"games":{"Mark":55}},"GameTags":{"Mark":7}}`), 0o644))
	got, err = GetDaily()
	require.NoError(t, err)
	assert.Empty(t, got.Tags, "the single mark an earlier build wrote is ignored: every tag then reads from the start")
	assert.EqualValues(t, 55, got.Views["games"].Mark)
}

func TestACorruptDailyFileIsTreatedAsEmpty(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, os.WriteFile(filepath.Join(Dir(), DailyFileName), []byte(`{nope`), 0o644))

	s, err := GetDaily()

	require.NoError(t, err)
	assert.Equal(t, DailyState{}, s)
}
