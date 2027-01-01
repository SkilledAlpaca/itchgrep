package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// catSeed is one listing of a test catalog.
type catSeed struct {
	id       string
	ratings  int
	slugs    string
	category string // empty means games
	outcome  string // empty means ok
	author   string
}

func catLink(id string) string { return "https://dev.itch.io/g" + id }

// seedCatalog writes a catalog whose sitemap has had one complete generation
// that lists every given link, with a saved record for each.
func seedCatalog(t *testing.T, seeds ...catSeed) {
	t.Helper()
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		var links []string
		var results []storage.CatalogResult
		for _, s := range seeds {
			links = append(links, catLink(s.id))
			rec := storage.CatalogRecord{
				ID: s.id, Title: "Scanned " + s.id, Author: s.author, Description: "About " + s.id, Thumb: "https://img.itch.zone/x/" + s.id + ".png",
				Category: s.category, Slugs: s.slugs, Ratings: s.ratings, At: 50, Outcome: s.outcome, Source: storage.CatalogSourcePage,
			}
			if rec.Category == "" {
				rec.Category = storage.CatalogCategoryGames
			}
			if rec.Outcome == "" {
				rec.Outcome = storage.CatalogOK
			}
			results = append(results, storage.CatalogResult{Link: catLink(s.id), Rec: rec})
		}
		if _, err := c.AddLinks(links, 1); err != nil {
			return err
		}
		if _, err := c.FinishSitemap(1, len(links), true, time.Now()); err != nil {
			return err
		}
		return c.SaveResults(results)
	}))
}

func scannedIDs(games []models.Asset) []string { return ids(games) }

func TestScannedGamesSortAfterEveryRankedGameTheMostRatedFirstAndTheNewestIDOnTies(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedCatalog(t,
		catSeed{id: "100", ratings: 5}, catSeed{id: "200", ratings: 50}, catSeed{id: "300", ratings: 5},
		catSeed{id: "400"}, catSeed{id: "500"}, catSeed{id: "99", ratings: 5_000_000})

	games, err := catalogGamesFor(nil, mergePolicy{})
	require.NoError(t, err)
	assert.Equal(t, []string{"99", "200", "300", "100", "500", "400"}, scannedIDs(games))
	assert.EqualValues(t, models.UnrankedPopularity+1_000_000-999_999, games[0].InvPopularity, "the ratings count is capped")
	assert.EqualValues(t, models.UnrankedPopularity+1_000_000-50, games[1].InvPopularity)
	assert.EqualValues(t, models.UnrankedPopularity+1_000_000, games[5].InvPopularity)
	for _, g := range games {
		assert.True(t, g.Unranked(), g.GameId)
		assert.Equal(t, models.KindGames, g.Kind)
		assert.Equal(t, catLink(g.GameId), g.Link)
	}
	assert.Greater(t, games[0].InvPopularity, int64(100_000), "above anything a browse page number reaches")
}

func TestARankedGameOrAnAssetWithTheSameIDWins(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedCatalog(t, catSeed{id: "1"}, catSeed{id: "2"}, catSeed{id: "3"}, catSeed{id: "4"})
	games, err := catalogGamesFor(map[string]struct{}{"2": {}, "4": {}}, mergePolicy{})
	require.NoError(t, err)
	assert.Equal(t, []string{"3", "1"}, scannedIDs(games))
}

func TestOnlyGamesReadInFullAndStillInTheSitemapAreMerged(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedCatalog(t,
		catSeed{id: "1"},
		catSeed{id: "2", outcome: storage.CatalogGone},
		catSeed{id: "3", outcome: storage.CatalogRestricted},
		catSeed{id: "4", outcome: storage.CatalogNoIndex},
		catSeed{id: "5", outcome: storage.CatalogFailed},
		catSeed{id: "6", category: "books"},
		catSeed{id: "7", category: "game-assets"},
		catSeed{id: "8", category: "physical-games"},
		catSeed{id: "9"},
	)
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, err := c.PutBrowse([]storage.CatalogRecord{{Link: "https://dev.itch.io/not-listed", ID: "50", Title: "Copy of a published game", Category: "games"}}, time.Now())
		return err
	}))

	games, err := catalogGamesFor(nil, mergePolicy{})
	require.NoError(t, err)
	assert.Equal(t, []string{"9", "1"}, scannedIDs(games), "the browse copy has no link in the sitemap, so it is not merged")
}

func TestAListingMissingFromTwoCompleteGenerationsInARowIsNotPublished(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	var seeds []catSeed
	var kept []string
	for i := 1; i <= 10; i++ {
		seeds = append(seeds, catSeed{id: fmt.Sprint(i)})
		if i != 2 {
			kept = append(kept, fmt.Sprint(i))
		}
	}
	seedCatalog(t, seeds...)
	read := func(gen int) {
		require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
			var links []string
			for _, id := range kept {
				links = append(links, catLink(id))
			}
			if _, err := c.AddLinks(links, gen); err != nil {
				return err
			}
			started, err := c.FinishSitemap(gen, len(links), true, time.Now())
			require.True(t, started)
			return err
		}))
	}
	has := func(games []models.Asset, id string) bool { return slices.Contains(scannedIDs(games), id) }

	read(2)
	games, err := catalogGamesFor(nil, mergePolicy{})
	require.NoError(t, err)
	assert.True(t, has(games, "2"), "missing from one generation, so far still published")

	read(3)
	games, err = catalogGamesFor(nil, mergePolicy{})
	require.NoError(t, err)
	assert.False(t, has(games, "2"), "missing from two complete generations in a row")
	assert.Len(t, games, 9)
}

func TestTheSameIDUnderTwoLinksIsPublishedOnce(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedCatalog(t, catSeed{id: "7"})
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, err := c.AddLinks([]string{"https://other.itch.io/renamed"}, 1); err != nil {
			return err
		}
		return c.SaveResults([]storage.CatalogResult{{Link: "https://other.itch.io/renamed", Rec: storage.CatalogRecord{ID: "7", Title: "Renamed", Category: "games", Outcome: storage.CatalogOK}}})
	}))
	games, err := catalogGamesFor(nil, mergePolicy{})
	require.NoError(t, err)
	assert.Len(t, games, 1)
}

func TestTagsStayWhenTheyAreInTheVocabularyOrSharedByEnoughScannedGames(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.PutTags([]models.Tag{
		{Slug: "vocab-tag", Catalog: models.KindGames},
		{Slug: "asset-only-tag", Catalog: models.KindAssets},
	}))
	var seeds []catSeed
	for i := 0; i < 6; i++ {
		slugs := "common-tag one-off-" + fmt.Sprint(i)
		if i < 4 {
			slugs += " four-games-tag"
		}
		if i == 0 {
			slugs += " vocab-tag asset-only-tag Not-Valid"
		}
		seeds = append(seeds, catSeed{id: fmt.Sprint(100 + i), slugs: slugs})
	}
	seedCatalog(t, seeds...)

	games, err := catalogGamesFor(nil, mergePolicy{})
	require.NoError(t, err)
	byID := map[string]models.Asset{}
	for _, g := range games {
		byID[g.GameId] = g
	}
	assert.Equal(t, []string{"common-tag", "vocab-tag"}, byID["100"].Tags, "a vocabulary tag with one game, and a tag six games share; not the one-off, the four-game tag, the asset tag or the malformed one")
	assert.Equal(t, []string{"common-tag"}, byID["105"].Tags)
}

func TestATagMustBeSharedByOneInTwentyThousandScannedGamesWhenThatIsMoreThanFive(t *testing.T) {
	assert.Equal(t, 5, catalogTagThreshold(0))
	assert.Equal(t, 5, catalogTagThreshold(99_999))
	assert.Equal(t, 5, catalogTagThreshold(100_000))
	assert.Equal(t, 6, catalogTagThreshold(120_000))
	assert.Equal(t, 100, catalogTagThreshold(2_000_000))
}

func TestAGamesTagsAreCappedAtThirtyTheMostSharedFirst(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	// Ten tags every game has, forty that half of them have (both over the
	// threshold of five), and one that two games have (under it).
	var big, small []string
	for i := 0; i < 10; i++ {
		big = append(big, fmt.Sprintf("big%d", i))
	}
	for i := 0; i < 40; i++ {
		small = append(small, fmt.Sprintf("small%02d", i))
	}
	var seeds []catSeed
	for i := 0; i < 12; i++ {
		s := big
		if i < 6 {
			s = append(slices.Clone(big), small...)
		}
		if i < 2 {
			s = append(slices.Clone(s), "rare")
		}
		seeds = append(seeds, catSeed{id: fmt.Sprint(10 + i), slugs: strings.Join(s, " ")})
	}
	seedCatalog(t, seeds...)
	games, err := catalogGamesFor(nil, mergePolicy{})
	require.NoError(t, err)
	require.Len(t, games, 12)

	withSmall := append(slices.Clone(big), small[:20]...)
	slices.Sort(withSmall)
	for _, g := range games {
		n, _ := strconv.Atoi(g.GameId)
		if n-10 < 6 {
			assert.Equal(t, withSmall, g.Tags, "thirty tags: the ten shared by every game first, then the twenty first by name of the forty shared by six; not the one shared by two")
		} else {
			assert.Equal(t, big, g.Tags, g.GameId)
		}
	}
}

// An explicit tag is what keeps a listing out of the results of a visitor who hides
// explicit content, so neither the shared-by-enough rule nor the cap of thirty may
// drop it, for the games or for any category.
func TestAnExplicitTagIsKeptWhateverFewListingsShareItAndWhateverTheCap(t *testing.T) {
	for _, kind := range append([]string{models.KindGames}, models.MoreKinds...) {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("DATA_DIR", t.TempDir())
			category := ""
			if kind != models.KindGames {
				category = models.CategoryOfKind(kind)
			}
			var big []string
			for i := 0; i < 35; i++ {
				big = append(big, fmt.Sprintf("big%02d", i))
			}
			var seeds []catSeed
			for i := 0; i < 12; i++ {
				s := slices.Clone(big)
				switch i {
				case 0:
					s = append(s, "futanari") // only this listing has it: under the five
				case 1, 2, 3, 4, 5, 6:
					s = append(s, "nsfw") // six listings, over the five, but after thirty others
				}
				seeds = append(seeds, catSeed{id: fmt.Sprint(10 + i), slugs: strings.Join(s, " "), category: category})
			}
			seedCatalog(t, seeds...)
			games, err := catalogGamesFor(nil, mergePolicy{kind: kind})
			require.NoError(t, err)
			require.Len(t, games, 12)
			for _, g := range games {
				n, _ := strconv.Atoi(g.GameId)
				switch {
				case n == 10:
					assert.True(t, slices.Contains(g.Tags, "futanari"), "a tag one listing has is kept when it is explicit")
				case n >= 11 && n <= 16:
					assert.True(t, slices.Contains(g.Tags, "nsfw"), "an explicit tag is not cut by the cap: %s", g.GameId)
				default:
					assert.False(t, g.Explicit(), g.GameId)
				}
				assert.LessOrEqual(t, len(g.Tags), models.MaxTagsPerGame, g.GameId)
				assert.True(t, slices.IsSorted(g.Tags), g.GameId)
			}
		})
	}
}

func TestTheScannedGamesKeepThePriceAuthorAndGenreOfTheirPage(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		if _, err := c.AddLinks([]string{catLink("5")}, 1); err != nil {
			return err
		}
		if _, err := c.FinishSitemap(1, 1, true, time.Now()); err != nil {
			return err
		}
		return c.SaveResults([]storage.CatalogResult{{Link: catLink("5"), Rec: storage.CatalogRecord{
			ID: "5", Title: "Priced", Author: "Maker", Price: "$7.50", PayWhatYouWant: true, Genre: "Puzzle", Category: "games", Outcome: storage.CatalogOK,
		}}})
	}))
	games, err := catalogGamesFor(nil, mergePolicy{})
	require.NoError(t, err)
	require.Len(t, games, 1)
	a := games[0]
	assert.Equal(t, "Priced", a.Title)
	assert.Equal(t, "Maker", a.Author)
	assert.Equal(t, "$7.50", a.Price)
	assert.True(t, a.PayWhatYouWant)
	assert.Equal(t, "Puzzle", a.Genre)
	assert.False(t, a.Free())
	assert.Zero(t, a.InvRecency)
	assert.True(t, a.FirstSeen.IsZero())
}

func TestNoCatalogFileIsNoCatalog(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	games, err := catalogGamesFor(nil, mergePolicy{})
	assert.ErrorIs(t, err, errNoCatalog)
	assert.Empty(t, games)
	assert.False(t, storage.CatalogExists(), "reading never creates the file")
}

func TestWithNoCatalogFileTheGamesPublishIsWhatItWasBeforeTheScan(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("a", 3), gameEntries("old", 4))

	status, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2})
	require.NoError(t, err)
	assert.Equal(t, models.GamesStatusFresh, status)

	assets, games := publishedKinds(t)
	assert.Equal(t, []string{"a0", "a1", "a2"}, ids(assets))
	assert.Equal(t, []string{"n0", "n1", "n2", "n3"}, ids(games))
	assert.False(t, storage.CatalogExists())
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 4, stats.GamesIndexed)
}

func TestTheGamesPublishAddsTheScannedGamesAfterTheSampledOnesAndTheAssetWins(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("7", 2), gameEntries("old", 4))
	seedCatalog(t,
		catSeed{id: "1000", ratings: 10}, catSeed{id: "1001"}, catSeed{id: "1002"},
		catSeed{id: "51"}, catSeed{id: "71"})

	status, err := publishGames(gamesResult{games: gameEntries("5", 4), totalGames: 100, pages: 2})
	require.NoError(t, err)
	assert.Equal(t, models.GamesStatusFresh, status)

	assets, games := publishedKinds(t)
	assert.Equal(t, []string{"70", "71"}, ids(assets))
	assert.Equal(t, []string{"50", "51", "52", "53", "1000", "1002", "1001"}, ids(games), "ranked games, then the scanned ones: most rated first, newest first on ties; the sampled game 51 and the asset 71 are not taken again")
	idx, err := bleve.Open(storage.IndexPath())
	require.NoError(t, err)
	defer idx.Close()
	count, err := idx.DocCount()
	require.NoError(t, err)
	assert.EqualValues(t, 2+4+3, count)
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 7, stats.GamesIndexed)

	// A second publish replaces the scanned games with what the catalog holds
	// now, and carries nothing stale.
	status, err = publishGames(gamesResult{games: gameEntries("6", 5), totalGames: 100, pages: 2})
	require.NoError(t, err)
	assert.Equal(t, models.GamesStatusFresh, status)
	_, games = publishedKinds(t)
	assert.Equal(t, []string{"60", "61", "62", "63", "64", "1000", "1002", "1001", "51"}, ids(games), "51 is no longer a sampled game, so the scanned one shows")
}

func TestTheThinnessCheckComparesRankedGamesOnly(t *testing.T) {
	fakePhases(t, nil, nil)
	previous := gameEntries("old", 4)
	for i := 0; i < 100; i++ {
		previous = append(previous, models.Asset{GameId: fmt.Sprint(5000 + i), Title: "Scanned", Kind: models.KindGames, InvPopularity: unrankedPopularityFor(0)})
	}
	seedPublished(t, assetEntries("a", 1), previous)

	status, err := publishGames(gamesResult{games: gameEntries("n", 3), totalGames: 100, pages: 1})
	require.NoError(t, err)
	assert.Equal(t, models.GamesStatusFresh, status, "three fresh games against four ranked ones is not thin; against 104 it would be")

	status, err = publishGames(gamesResult{games: gameEntries("z", 1), totalGames: 100, pages: 1})
	require.NoError(t, err)
	assert.Equal(t, models.GamesStatusKept, status, "one against three is thin")
}

func TestACatalogThatCannotBeReadKeepsTheScannedGamesAlreadyPublished(t *testing.T) {
	fakePhases(t, nil, nil)
	previous := append(gameEntries("old", 4),
		models.Asset{GameId: "7001", Title: "Scanned one", Kind: models.KindGames, InvPopularity: unrankedPopularityFor(3)},
		models.Asset{GameId: "7002", Title: "Scanned two", Kind: models.KindGames, InvPopularity: unrankedPopularityFor(0)},
		models.Asset{GameId: "a0", Title: "Clashes with an asset", Kind: models.KindGames, InvPopularity: unrankedPopularityFor(0)})
	seedPublished(t, assetEntries("a", 2), previous)
	garbage := append([]byte("not a bbolt file "), make([]byte, 9000)...)
	require.NoError(t, os.WriteFile(storage.CatalogPath(), garbage, 0o644))

	status, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2})
	require.NoError(t, err, "an unreadable catalog never fails a publish")
	assert.Equal(t, models.GamesStatusFresh, status)

	_, games := publishedKinds(t)
	assert.Equal(t, []string{"n0", "n1", "n2", "n3", "7001", "7002"}, ids(games))
	raw, err := os.ReadFile(storage.CatalogPath())
	require.NoError(t, err)
	assert.Equal(t, garbage, raw, "the file is left as it was")
}

func TestCatalogPublishReplacesTheScannedGamesAndLeavesTheRest(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	ranked := gameEntries("5", 3)
	stale := models.Asset{GameId: "6001", Title: "Stale scanned game", Kind: models.KindGames, InvPopularity: unrankedPopularityFor(0)}
	seedPublished(t, assetEntries("a", 2), append(ranked, stale))
	seedCatalog(t, catSeed{id: "8001", ratings: 4}, catSeed{id: "8002"}, catSeed{id: "51"}, catSeed{id: "9000", category: "books"})

	require.NoError(t, catalogPublishCommand(nil, context.Background()))

	assets, games := publishedKinds(t)
	assert.Equal(t, []string{"a0", "a1"}, ids(assets))
	assert.Equal(t, []string{"50", "51", "52", "8001", "8002"}, ids(games), "the sampled game 51 wins over the catalog's, the stale scanned game is gone, the book is not published")
	idx, err := bleve.Open(storage.IndexPath())
	require.NoError(t, err)
	count, err := idx.DocCount()
	require.NoError(t, err)
	idx.Close()
	assert.EqualValues(t, 2+3+2, count)
	assert.False(t, storage.IndexMarkedStale(), "the stale marker is cleared once both writes are done")
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 5, stats.GamesIndexed)

	require.NoError(t, catalogPublishCommand(nil, context.Background()), "a second run changes nothing")
	_, again := publishedKinds(t)
	assert.Equal(t, ids(games), ids(again))
}

func TestCatalogPublishRefusesWhenThereIsNothingToMerge(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 1), gameEntries("g", 2))
	assert.ErrorContains(t, catalogPublishCommand(nil, context.Background()), "no catalog")

	seedCatalog(t, catSeed{id: "1", outcome: storage.CatalogGone})
	assert.ErrorContains(t, catalogPublishCommand(nil, context.Background()), "no game that can be published")
	_, games := publishedKinds(t)
	assert.Equal(t, []string{"g0", "g1"}, ids(games), "nothing was changed")
}

func TestCatalogPublishRefusesWhenNothingIsPublishedYet(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedCatalog(t, catSeed{id: "1"})
	assert.ErrorContains(t, catalogPublishCommand(nil, context.Background()), "nothing is published")
}

func TestCatalogPublishFailsCleanlyOnAnUnreadableCatalog(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	seedPublished(t, assetEntries("a", 1), gameEntries("g", 2))
	require.NoError(t, os.WriteFile(storage.CatalogPath(), append([]byte("junk"), make([]byte, 9000)...), 0o644))
	assert.ErrorContains(t, catalogPublishCommand(nil, context.Background()), "nothing was changed")
	_, games := publishedKinds(t)
	assert.Equal(t, []string{"g0", "g1"}, ids(games))
}

func TestTheGameDetailsStagePlansReadsForRankedGamesOnly(t *testing.T) {
	games := []models.Asset{
		{GameId: "1", Link: "https://a.itch.io/one", Kind: models.KindGames, InvPopularity: 5},
		{GameId: "2", Link: "https://a.itch.io/two", Kind: models.KindGames, InvPopularity: unrankedPopularityFor(10)},
		{GameId: "3", Link: "https://a.itch.io/three", Kind: models.KindGames, InvPopularity: models.UnrankedPopularity - 1},
	}
	plan := planGameReads(games, models.NewGameTagFile(), time.Now(), 0)
	assert.Equal(t, []string{"1", "3"}, planIDs(plan), "the scanned game already has its page read, and the scanner refreshes it")
}
