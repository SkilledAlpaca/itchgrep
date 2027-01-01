package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"

	"itchgrep/internal/spool"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	bolt "go.etcd.io/bbolt"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func scannedEntries(prefix string, n int) []models.Asset {
	out := make([]models.Asset, n)
	for i := range out {
		out[i] = models.Asset{GameId: fmt.Sprintf("%s%d", prefix, i), Title: "Scanned " + prefix, Kind: models.KindGames, InvPopularity: unrankedPopularityFor(0)}
	}
	return out
}

func seedBigCatalog(t *testing.T, n int) {
	t.Helper()
	seeds := make([]catSeed, n)
	for i := range seeds {
		seeds[i] = catSeed{id: fmt.Sprint(20000 + i), slugs: "action pixel-art"}
	}
	seedCatalog(t, seeds...)
}

// damage is a way a catalog file is ruined.
var damages = map[string]func(t *testing.T){
	"truncated": func(t *testing.T) {
		info, err := os.Stat(storage.CatalogPath())
		require.NoError(t, err)
		require.Greater(t, info.Size(), int64(10*4096))
		require.NoError(t, os.Truncate(storage.CatalogPath(), 5*4096))
	},
	"zeroed pages": func(t *testing.T) {
		raw, err := os.ReadFile(storage.CatalogPath())
		require.NoError(t, err)
		for i := 2 * 4096; i < len(raw); i++ {
			raw[i] = 0
		}
		require.NoError(t, os.WriteFile(storage.CatalogPath(), raw, 0o644))
	},
	// The file opens, its buckets and meta are read, and then a read of the records
	// fails: one page, found by trying each, is zeroed.
	"a page that cannot be read after the file opens": func(t *testing.T) {
		raw, err := os.ReadFile(storage.CatalogPath())
		require.NoError(t, err)
		for p := 3; (p+1)*4096 <= len(raw); p++ {
			broken := slices.Clone(raw)
			clear(broken[p*4096 : (p+1)*4096])
			require.NoError(t, os.WriteFile(storage.CatalogPath(), broken, 0o644))
			c, err := storage.OpenCatalogReadOnly()
			if err != nil {
				continue
			}
			err = c.EachRecord(func(storage.CatalogRecord, bool) error { return nil })
			c.Close()
			if err != nil {
				return
			}
		}
		t.Fatal("no page of the catalog can be damaged so that it opens and a read fails")
	},
	"a bbolt file with no buckets": func(t *testing.T) {
		require.NoError(t, os.Remove(storage.CatalogPath()))
		db, err := bolt.Open(storage.CatalogPath(), 0o644, nil)
		require.NoError(t, err)
		require.NoError(t, db.Update(func(tx *bolt.Tx) error { _, err := tx.CreateBucket([]byte("other")); return err }))
		require.NoError(t, db.Close())
	},
}

func TestADamagedCatalogKeepsThePreviousScannedGamesAndStillPublishesTheFreshSample(t *testing.T) {
	for name, damage := range damages {
		t.Run(name, func(t *testing.T) {
			fakePhases(t, nil, nil)
			seedPublished(t, assetEntries("a", 2), append(gameEntries("old", 4), scannedEntries("7", 6)...))
			seedBigCatalog(t, 800)
			damage(t)
			before, err := os.ReadFile(storage.CatalogPath())
			require.NoError(t, err)

			status, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2})
			require.NoError(t, err, "a damaged catalog never fails a publish")
			assert.Equal(t, models.GamesStatusFresh, status)

			_, games := publishedKinds(t)
			assert.Equal(t, []string{"n0", "n1", "n2", "n3", "70", "71", "72", "73", "74", "75"}, ids(games), "the fresh sample, and the six scanned games that were live")
			after, err := os.ReadFile(storage.CatalogPath())
			require.NoError(t, err)
			assert.Equal(t, before, after, "the damaged file is left as it was")
		})
	}
}

func TestADamagedCatalogWithNothingPublishedBeforeAddsNothing(t *testing.T) {
	for name, damage := range damages {
		t.Run(name, func(t *testing.T) {
			fakePhases(t, nil, nil)
			seedPublished(t, assetEntries("a", 2), gameEntries("old", 4))
			seedBigCatalog(t, 800)
			damage(t)
			status, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2})
			require.NoError(t, err)
			assert.Equal(t, models.GamesStatusFresh, status)
			_, games := publishedKinds(t)
			assert.Equal(t, []string{"n0", "n1", "n2", "n3"}, ids(games))
		})
	}
}

func TestACatalogThatYieldsUnderHalfOfThePublishedScannedGamesIsNotTrusted(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("a", 2), append(gameEntries("old", 4), scannedEntries("7", 10)...))
	seedCatalog(t, catSeed{id: "9001"}, catSeed{id: "9002"}, catSeed{id: "9003"}, catSeed{id: "9004"})

	status, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2})
	require.NoError(t, err)
	assert.Equal(t, models.GamesStatusFresh, status)
	_, games := publishedKinds(t)
	want := []string{"n0", "n1", "n2", "n3"}
	for i := 0; i < 10; i++ {
		want = append(want, fmt.Sprintf("7%d", i))
	}
	assert.Equal(t, want, ids(games), "four of ten is under half: the ten stay, the four are not published, the sample is fresh")

	seedCatalog(t, catSeed{id: "9001"}, catSeed{id: "9002"}, catSeed{id: "9003"}, catSeed{id: "9004"}, catSeed{id: "9005"})
	status, err = publishGames(gamesResult{games: gameEntries("m", 4), totalGames: 100, pages: 2})
	require.NoError(t, err)
	assert.Equal(t, models.GamesStatusFresh, status)
	_, games = publishedKinds(t)
	assert.Equal(t, []string{"m0", "m1", "m2", "m3", "9005", "9004", "9003", "9002", "9001"}, ids(games), "half is trusted")
}

func TestCatalogPublishRefusesAShrunkCatalogUnlessAllowFewerSaysItIsMeant(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 2), append(gameEntries("g", 3), scannedEntries("7", 10)...))
	seedCatalog(t, catSeed{id: "9001"}, catSeed{id: "9002"})

	err := catalogPublishCommand(nil, context.Background())
	assert.ErrorContains(t, err, "under half")
	assert.ErrorContains(t, err, "-allow-fewer")
	_, games := publishedKinds(t)
	assert.Len(t, games, 13, "nothing was changed")

	require.NoError(t, catalogPublishCommand([]string{"-allow-fewer"}, context.Background()))
	_, games = publishedKinds(t)
	assert.Equal(t, []string{"g0", "g1", "g2", "9002", "9001"}, ids(games))
}

func TestAMissingCatalogKeepsTheScannedGamesAlreadyPublishedAndOnlyThen(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("a", 2), append(gameEntries("old", 4), scannedEntries("7", 3)...))
	status, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2})
	require.NoError(t, err)
	assert.Equal(t, models.GamesStatusFresh, status)
	_, games := publishedKinds(t)
	assert.Equal(t, []string{"n0", "n1", "n2", "n3", "70", "71", "72"}, ids(games))
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 7, stats.GamesIndexed)
}

func TestThePreviousScannedGamesAreLetGoOnlyWhenTheCatalogIsGoingToBeUsed(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedCatalog(t, catSeed{id: "1"}, catSeed{id: "2"}, catSeed{id: "3"}, catSeed{id: "4"})

	released := 0
	_, err := catalogGamesFor(nil, mergePolicy{previous: 10, release: func() { released++ }})
	var fewer *fewerError
	assert.ErrorAs(t, err, &fewer)
	assert.Zero(t, released, "a catalog that is not trusted needs the previous list")

	games, err := catalogGamesFor(nil, mergePolicy{previous: 8, release: func() { released++ }})
	require.NoError(t, err)
	assert.Len(t, games, 4)
	assert.Equal(t, 1, released)

	_, err = catalogGamesFor(nil, mergePolicy{previous: 100, allowFewer: true})
	assert.NoError(t, err)
}

func TestScannedGamesWithTheSameRatingsComeNewestIDFirstWhateverTheLengthOfTheID(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedCatalog(t, catSeed{id: "9"}, catSeed{id: "10"}, catSeed{id: "100"}, catSeed{id: "99"}, catSeed{id: "007"}, catSeed{id: "1000000000"})
	games, err := catalogGamesFor(nil, mergePolicy{})
	require.NoError(t, err)
	assert.Equal(t, []string{"1000000000", "100", "99", "10", "9"}, ids(games), "an id with a leading zero is no id of itch.io's and is left out")
}

func TestThePublishedGamesAreSplitIntoKindsInOneStreamedPassKeepingEachKindsOrder(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	ranked := gameEntries("r", 3)
	scanned := scannedEntries("s", 3)
	assets := assetEntries("a", 2)
	// Out of the usual order on purpose: nothing may depend on it.
	require.NoError(t, storage.PutAssets([]models.Asset{scanned[0], ranked[0], assets[0], scanned[1], ranked[1], assets[1], scanned[2], ranked[2]}))

	run, err := storage.NewSpoolRun()
	require.NoError(t, err)
	defer run.Close()
	assetList, err := newListWriter(run, "assets")
	require.NoError(t, err)
	rankedList, err := newListWriter(run, "ranked")
	require.NoError(t, err)
	sum, err := copyPublishedAssets(assetList, rankedList)
	require.NoError(t, err)
	assert.Equal(t, 2, sum.nAssets)
	assert.Equal(t, 3, sum.nRanked)
	assert.Equal(t, 3, sum.nScanned)
	assert.Equal(t, map[string]struct{}{"a0": {}, "a1": {}}, sum.assetIDs)
	assert.Contains(t, sum.rankedIDs, "r1")

	for name, w := range map[string]*listWriter{"assets": assetList, "ranked": rankedList} {
		f, err := w.finish()
		require.NoError(t, err)
		var got []string
		require.NoError(t, f.Each(func(_ int, a *models.Asset) error { got = append(got, a.GameId); return nil }))
		f.Close()
		if name == "assets" {
			assert.Equal(t, []string{"a0", "a1"}, got)
		} else {
			assert.Equal(t, []string{"r0", "r1", "r2"}, got)
		}
	}

	// Without a ranked writer the ranked games are only counted.
	again, err := copyPublishedAssets(mustListWriter(t, run, "again"), nil)
	require.NoError(t, err)
	assert.Equal(t, 3, again.nRanked)
	assert.Nil(t, again.rankedIDs)
}

func mustListWriter(t *testing.T, run *spool.Run, name string) *listWriter {
	t.Helper()
	w, err := newListWriter(run, name)
	require.NoError(t, err)
	return w
}

func TestThePreviousScannedGamesAreReadFromAssetsJSONMinusTheTakenOnes(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.PutAssets(append(append(assetEntries("a", 1), gameEntries("r", 2)...), scannedEntries("s", 5)...)))
	feed := previousScannedFeed(map[string]struct{}{"s1": {}, "s3": {}})
	var got []string
	require.NoError(t, feed.run(func(a *models.Asset) error { got = append(got, a.GameId); return nil }))
	assert.Equal(t, []string{"s0", "s2", "s4"}, got)
	assert.Equal(t, 3, feed.n)
}
