package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/search/query"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func recordFor(t *testing.T, link string) storage.CatalogRecord {
	t.Helper()
	var found storage.CatalogRecord
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		return c.EachRecord(func(r storage.CatalogRecord, _ bool) error {
			if r.Link == link {
				found = r
			}
			return nil
		})
	}))
	return found
}

func queuedLinks(t *testing.T) []string {
	t.Helper()
	var out []string
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		items, _, err := c.NextTodo(nil, 100000)
		for _, it := range items {
			out = append(out, it.Link)
		}
		return err
	}))
	return out
}

// ------------------------------------------------ the canary list is loaded once

func TestTheCheckPagesComeFromTheListLoadedAtTheStartAndThePublishedDatasetIsNotReadAgain(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 10)
	require.NoError(t, storage.PutAssets([]models.Asset{{GameId: "900", Title: "Pub", Kind: models.KindGames, Link: "https://pub.itch.io/pubgame"}}))

	var mu sync.Mutex
	asks := map[string]int{}
	var sleeps []time.Duration
	withScanEnv(t, commandEnv(func(link string) fetcher.ListingOutcome {
		mu.Lock()
		defer mu.Unlock()
		if len(asks) == 0 {
			os.Remove(filepath.Join(storage.Dir(), storage.DataFileName))
		}
		asks[link]++
		if asks[link] == 1 && pageNumberOrNeg(link) >= 5 {
			return fetcher.ListingRefused
		}
		return fetcher.ListingOK
	}, &sleeps))

	require.NoError(t, catalogScanCommand(nil, context.Background()))
	assert.Empty(t, sleeps, "the check read the published game from the list kept in memory; with no list the scan would have paused")
	assert.Equal(t, 1, asks["https://pub.itch.io/pubgame"])
}

func pageNumberOrNeg(link string) int {
	if len(link) <= len("https://dev.itch.io/g") || link[:len("https://dev.itch.io/g")] != "https://dev.itch.io/g" {
		return -1
	}
	return pageNumber(link)
}

// ------------------------------------------------------------------ -sample

func TestSampleReadsPagesPickedAtRandomFromTheWholeQueue(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 500)
	var mu sync.Mutex
	var read []string
	withScanEnv(t, commandEnv(func(link string) fetcher.ListingOutcome {
		mu.Lock()
		read = append(read, link)
		mu.Unlock()
		return fetcher.ListingOK
	}, nil))

	require.NoError(t, catalogScanCommand([]string{"-limit", "10", "-sample"}, context.Background()))
	require.Len(t, read, 10)
	seen := map[string]bool{}
	newest := 0
	for _, l := range read {
		assert.False(t, seen[l], "no page twice")
		seen[l] = true
		if pageNumber(l) >= 400 {
			newest++
		}
	}
	assert.Less(t, newest, 10, "the pages are not the newest ones")
	assert.Len(t, queuedLinks(t), 490, "the ten leave the queue like any other page, the rest stay")
}

func TestSampleNeedsALimit(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 5)
	err := catalogScanCommand([]string{"-sample"}, context.Background())
	assert.ErrorContains(t, err, "-sample needs -limit")
}

// ---------------------------------------------------- -retry keeps opt-outs

func TestARetriedNoindexPageStaysOptedOutUntilItsPageIsReadEvenWhenItIsPublished(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 3)
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		return c.SaveResults([]storage.CatalogResult{{Link: linkOf(1), Rec: storage.CatalogRecord{Outcome: storage.CatalogNoIndex, Source: storage.CatalogSourcePage}}})
	}))
	require.NoError(t, storage.PutAssets([]models.Asset{
		{GameId: "77", Title: "Optout", Kind: models.KindGames, Link: linkOf(1)},
		{GameId: "78", Title: "Other", Kind: models.KindGames, Link: linkOf(2)},
	}))

	answer := fetcher.ListingRefused
	var mu sync.Mutex
	withScanEnv(t, commandEnv(func(link string) fetcher.ListingOutcome {
		mu.Lock()
		defer mu.Unlock()
		if link == linkOf(1) {
			return answer
		}
		return fetcher.ListingOK
	}, nil))
	// The page is refused, so the retried read does not complete.
	require.NoError(t, catalogScanCommand([]string{"-retry", "noindex", "-limit", "1"}, context.Background()))
	// A second scan starts before the page is read: copying the published listings
	// must not replace the record or take the page out of the queue.
	require.NoError(t, catalogScanCommand([]string{"-limit", "1"}, context.Background()))
	require.NoError(t, catalogScanCommand([]string{"-limit", "0"}, context.Background()))

	rec := recordFor(t, linkOf(1))
	assert.Equal(t, storage.CatalogNoIndex, rec.Outcome, "the old answer is still there")
	assert.False(t, rec.IsBrowse(), "the published copy did not replace it")
	assert.True(t, rec.Recheck, "and it is marked as waiting for another read")
	assert.Contains(t, queuedLinks(t), linkOf(1))

	// The mark survives a restart: a new scan, with no -retry, reads the page.
	mu.Lock()
	answer = fetcher.ListingNoIndex
	mu.Unlock()
	require.NoError(t, catalogScanCommand(nil, context.Background()))
	rec = recordFor(t, linkOf(1))
	assert.Equal(t, storage.CatalogNoIndex, rec.Outcome)
	assert.False(t, rec.Recheck, "a completed read clears the mark")
	assert.NotContains(t, queuedLinks(t), linkOf(1))
}

// ------------------------------------------------------- -remove-scanned

func TestRemoveScannedRepublishesWithoutScannedGamesAndKeepsGamesPublishesFromAddingThemBack(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("7", 2), append(gameEntries("old", 3), scannedEntries("8", 4)...))
	seedCatalog(t, catSeed{id: "1000", ratings: 5}, catSeed{id: "1001"})

	require.NoError(t, catalogPublishCommand([]string{"-remove-scanned"}, context.Background()))
	_, games := publishedKinds(t)
	assert.Equal(t, []string{"old0", "old1", "old2"}, ids(games), "no scanned game is published")
	assert.True(t, scannedGamesRemoved(), "the choice is kept in a small file in the data directory")
	_, err := os.Stat(filepath.Join(storage.Dir(), "scanned-games-removed"))
	assert.NoError(t, err)

	status, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2})
	require.NoError(t, err)
	assert.Equal(t, models.GamesStatusFresh, status)
	_, games = publishedKinds(t)
	assert.Equal(t, []string{"n0", "n1", "n2", "n3"}, ids(games), "a games publish does not add them back, though the catalog holds two")

	require.NoError(t, catalogPublishCommand(nil, context.Background()))
	_, games = publishedKinds(t)
	assert.Equal(t, []string{"n0", "n1", "n2", "n3", "1000", "1001"}, ids(games), "catalog-publish without the flag brings them back")
	assert.False(t, scannedGamesRemoved())
}

func TestRemoveScannedWorksWithNoCatalogFile(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("7", 2), append(gameEntries("old", 3), scannedEntries("8", 4)...))
	require.False(t, storage.CatalogExists())

	require.NoError(t, catalogPublishCommand([]string{"-remove-scanned"}, context.Background()))
	_, games := publishedKinds(t)
	assert.Equal(t, []string{"old0", "old1", "old2"}, ids(games))
	assert.True(t, scannedGamesRemoved())

	err := catalogPublishCommand(nil, context.Background())
	assert.ErrorContains(t, err, "no catalog", "without the flag a missing catalog is still an error")
	assert.True(t, scannedGamesRemoved(), "and the choice is not cleared by a publish that did nothing")
}

// ------------------------------------------------------ email authors

func TestCleanAuthorsReplacesAddressesAndLeavesOtherNamesAlone(t *testing.T) {
	as := []models.Asset{
		{Author: "kid@school.net", Link: "https://mossmaker.itch.io/x"},
		{Author: "Bob, bob@mail.com", Link: "https://bobby.itch.io/x"},
		{Author: "@studio", Link: "https://studio.itch.io/x"},
		{Author: "a@b.cc", Link: "https://itch.io/x"},
		{Author: "Plain", Link: "https://plain.itch.io/x"},
	}
	cleanAuthors(as)
	got := []string{as[0].Author, as[1].Author, as[2].Author, as[3].Author, as[4].Author}
	assert.Equal(t, []string{"mossmaker", "bobby", "@studio", "", "Plain"}, got, "a name that only holds @ is unchanged, and a listing with no usable subdomain gets no author rather than the address")
}

func indexHits(t *testing.T, field, term string) uint64 {
	t.Helper()
	idx, err := bleve.Open(storage.IndexPath())
	require.NoError(t, err)
	defer idx.Close()
	q := query.NewTermQuery(term)
	q.SetField(field)
	res, err := idx.Search(bleve.NewSearchRequest(q))
	require.NoError(t, err)
	return res.Total
}

func withAddress(a models.Asset) models.Asset {
	a.Author, a.Link = "kid@school.net", "https://mossmaker.itch.io/"+a.GameId
	return a
}

func assertNoAddressPublished(t *testing.T, wantAuthor string) {
	t.Helper()
	all, err := storage.GetAssets()
	require.NoError(t, err)
	require.NotEmpty(t, all)
	for _, a := range all {
		assert.NotContains(t, a.Author, "@", "assets.json holds no address: %s", a.GameId)
	}
	assert.Zero(t, indexHits(t, "AuthorKey", models.AuthorKey("kid@school.net")), "the index holds no address")
	assert.NotZero(t, indexHits(t, "AuthorKey", models.AuthorKey(wantAuthor)), "the subdomain stands in")
}

func TestAGamesPublishWritesNoAddressAsAnAuthor(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, []models.Asset{withAddress(assetEntries("a", 1)[0])}, nil)
	_, err := publishGames(gamesResult{games: []models.Asset{withAddress(gameEntries("g", 1)[0])}, totalGames: 100, pages: 1})
	require.NoError(t, err)
	assertNoAddressPublished(t, "mossmaker")
}

func TestACatalogPublishWritesNoAddressAsAnAuthor(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, []models.Asset{withAddress(assetEntries("a", 1)[0])}, []models.Asset{withAddress(gameEntries("g", 1)[0])})
	seedCatalog(t, catSeed{id: "1000", author: "scan@mail.org"})
	require.NoError(t, catalogPublishCommand(nil, context.Background()))
	assertNoAddressPublished(t, "mossmaker")
	assert.NotZero(t, indexHits(t, "AuthorKey", models.AuthorKey("dev")), "the scanned game's address became the subdomain of its link")
}

func TestACrawlPublishWritesNoAddressAsAnAuthor(t *testing.T) {
	fakePhases(t, []models.Asset{withAddress(assetEntries("n", 2)[0]), assetEntries("n", 2)[1]}, nil)
	seedPublished(t, assetEntries("old", 1), nil)
	require.NoError(t, fetchAndStoreAssets())
	assertNoAddressPublished(t, "mossmaker")
}

func TestARebuildFromThePublishedDataWritesNoAddressAsAnAuthor(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, []models.Asset{withAddress(assetEntries("a", 1)[0])}, []models.Asset{withAddress(gameEntries("g", 1)[0])})
	require.NoError(t, rebuildIndexOffline())
	assertNoAddressPublished(t, "mossmaker")
}

func TestRetryAcceptsTheRefusedOutcomeAndRefusesOk(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedLinks(t, 2)
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		return c.SaveResults([]storage.CatalogResult{{Link: linkOf(0), Rec: storage.CatalogRecord{Outcome: storage.CatalogRefused}}})
	}))
	withScanEnv(t, commandEnv(func(string) fetcher.ListingOutcome { return fetcher.ListingOK }, nil))
	require.NoError(t, catalogScanCommand([]string{"-retry", "refused"}, context.Background()))
	assert.Equal(t, storage.CatalogOK, recordFor(t, linkOf(0)).Outcome, "the refused page was asked for again and read")
	assert.Error(t, catalogScanCommand([]string{"-retry", "ok"}, context.Background()))
}
