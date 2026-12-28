package cache

import (
	"os"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadedCacheWithTags builds a cache the way RefreshDataCache actually would -
// unlike newLoadedCache in search_test.go, which constructs the Cache by hand
// and never exercises doRefresh's storage.GetTags read at all.
func loadedCacheWithTags(t *testing.T, tags []models.Tag) *Cache {
	t.Helper()
	return loadedCacheWith(t, fixtures(), tags)
}

// loadedCacheWith is loadedCacheWithTags over a given asset list.
func loadedCacheWith(t *testing.T, assets []models.Asset, tags []models.Tag) *Cache {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())

	require.NoError(t, storage.PutAssets(assets))
	if tags != nil {
		require.NoError(t, storage.PutTags(tags))
	}

	index, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	batch := index.NewBatch()
	for _, a := range assets {
		require.NoError(t, batch.Index(a.GameId, models.NewIndexedAsset(a, priceUSD(a))))
	}
	require.NoError(t, index.Batch(batch))
	require.NoError(t, index.Close())

	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	return c
}

func TestTagUniverseIsLoadedFromDiscoveryNotFromThisPublishsAssets(t *testing.T) {
	// tags.json is the crawl's own discovered vocabulary, independent of
	// whether the current publish happens to carry a matching asset - unlike
	// tagCounts (the sidebar histogram), which only ever lists tags this
	// publish's assets actually carry. "unreleased" proves the distinction:
	// no fixture asset carries it, yet it must still be a known tag.
	c := loadedCacheWithTags(t, []models.Tag{
		{Slug: "pixel-art", Count: 900},
		{Slug: "unreleased", Count: 0},
	})

	assert.Equal(t, []string{"pixel-art", "unreleased"}, c.TagSlugs(), "sorted, not tags.json's own order")
	assert.True(t, c.HasTag("pixel-art"))
	assert.True(t, c.HasTag("unreleased"))
	assert.False(t, c.HasTag("no-such-tag"))
}

func TestTagUniverseIsEmptyRatherThanErrorWhenNeverDiscovered(t *testing.T) {
	// An index published before tag discovery ever ran has no tags.json at
	// all. That must degrade to "no known tags" - /tag/{slug} all 404 and the
	// sitemap lists only the fixed pages - rather than failing the refresh
	// the same way a missing rates file does not.
	t.Setenv("DATA_DIR", t.TempDir())
	assets := fixtures()
	require.NoError(t, storage.PutAssets(assets))

	index, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	require.NoError(t, index.Close())

	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())

	assert.Empty(t, c.TagSlugs())
	assert.True(t, c.HasTag("pixel-art"), "the listings carry it, so the site's own link to it works")
	assert.False(t, c.HasTag("no-such-tag"))
}

func TestHasTagAcceptsEveryTagTheIndexedListingsCarry(t *testing.T) {
	// A game's own page can list a tag the bounded discovery never reached. The
	// site links every tag a listing shows, so that link must not 404, while a
	// made-up one still does.
	c := loadedCacheWithTags(t, []models.Tag{{Slug: "pixel-art", Count: 900}})

	assert.False(t, containsSlug(c.TagSlugs(), "tileset"), "not in the discovered universe")
	assert.True(t, c.HasTag("tileset"), "but a listing carries it")
	assert.True(t, c.HasTag("fonts"))
	assert.False(t, c.HasTag("made-up-tag"))
}

func containsSlug(slugs []string, s string) bool {
	for _, x := range slugs {
		if x == s {
			return true
		}
	}
	return false
}

func TestAFailedRefreshDoesNotBlockTheNextRefreshOrSearches(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	good := os.Getenv("DATA_DIR")

	t.Setenv("DATA_DIR", t.TempDir()) // nothing published here
	require.Error(t, c.RefreshDataCache())
	assert.True(t, c.Ready(), "the previously loaded data keeps serving")

	got, err := c.Find(SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ids(got))

	// The single-flight flag must have cleared, so this runs rather than waits.
	t.Setenv("DATA_DIR", good)
	done := make(chan error, 1)
	go func() { done <- c.RefreshDataCache() }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("refresh after a failed one did not return")
	}
}

func TestRefreshingTheDirectoryAlreadyOpenKeepsItInsteadOfFightingForTheLock(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	first := c.cur.index

	start := time.Now()
	require.NoError(t, c.RefreshDataCache())
	assert.Same(t, first, c.cur.index, "same directory, same index")
	assert.Less(t, time.Since(start), 4*time.Second, "no wait on the bolt lock timeout")

	got, err := c.Find(SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ids(got))
}

func TestACacheThatNeverLoadedIsNotReady(t *testing.T) {
	assert.False(t, NewCache(36).Ready())
}

func TestCloseIsIdempotentAndWorksOnACacheThatNeverLoaded(t *testing.T) {
	never := NewCache(36)
	require.NoError(t, never.Close())
	require.NoError(t, never.Close())
	assert.False(t, never.Ready())

	c := loadedCacheWithTags(t, nil)
	require.True(t, c.Ready())
	require.NoError(t, c.Close())
	require.NoError(t, c.Close(), "a second Close does nothing")
	assert.False(t, c.Ready())

	_, err := c.Find(SearchOptions{Query: "zebra", Page: 1})
	assert.ErrorIs(t, err, ErrNotReady)
}

func TestCloseReleasesTheIndexDirectoryForRemoval(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	dir := storage.IndexPath()
	require.NoError(t, c.Close())

	require.NoError(t, os.RemoveAll(dir))
	_, err := os.Stat(dir)
	assert.True(t, os.IsNotExist(err))
}

func TestRefreshAfterCloseFailsInsteadOfReopeningTheIndex(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	require.NoError(t, c.Close())

	assert.ErrorIs(t, c.RefreshDataCache(), ErrClosed)
	assert.False(t, c.Ready(), "Close must not be undone by a late refresh")
}

func TestCloseWaitsForARefreshInFlight(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() { errs <- c.RefreshDataCache() }()
	}
	require.NoError(t, c.Close())
	for i := 0; i < 8; i++ {
		if err := <-errs; err != nil {
			assert.ErrorIs(t, err, ErrClosed)
		}
	}
	assert.False(t, c.Ready(), "no refresh may reopen the index after Close returns")
}

func TestTagSlugsListsASlugOnceWhenBothCatalogsHaveIt(t *testing.T) {
	// "horror" is a tag of assets and of games, so tags.json holds it twice, and
	// the sitemap built from this list would repeat the URL.
	c := loadedCacheWithTags(t, []models.Tag{
		{Slug: "horror", Count: 900, Catalog: models.KindAssets},
		{Slug: "horror", Count: 40000, Catalog: models.KindGames},
		{Slug: "pixel-art", Count: 500, Catalog: models.KindAssets},
	})

	assert.Equal(t, []string{"horror", "pixel-art"}, c.TagSlugs())
}

func TestFindReadsTheDatasetAndItsKindFlagTogetherUnderRace(t *testing.T) {
	// Run under -race: a refresh swaps hasKind inside the write lock, and Find
	// must not read it outside the read lock while that happens.
	c := loadedCacheWithTags(t, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			_ = c.RefreshDataCache()
		}
	}()
	for i := 0; i < 3000; i++ {
		_, err := c.Find(SearchOptions{Kind: models.KindAssets, Page: 1, Sort: models.SortNew, MinFirstSeen: 1})
		require.NoError(t, err)
	}
	<-done
}

func TestGamesCarryNoRecencyAndSortAfterDatedAssets(t *testing.T) {
	// A game's page number in itch.io's newest view is not comparable with an
	// asset's, so games get no recency rank. Over everything they sort after
	// the assets that have one, and a games-only view cannot be sorted by it.
	c := loadedCacheWith(t, []models.Asset{
		{GameId: "popular-game", Title: "popular game", Kind: models.KindGames, InvPopularity: 1},
		{GameId: "old-asset", Title: "old asset", InvPopularity: 300, InvRecency: 9},
		{GameId: "new-asset", Title: "new asset", InvPopularity: 400, InvRecency: 2},
		{GameId: "other-game", Title: "other game", Kind: models.KindGames, InvPopularity: 2},
	}, nil)

	assert.True(t, c.HasRecency())
	assert.True(t, c.HasRecencyFor(""))
	assert.True(t, c.HasRecencyFor(models.KindAssets))
	assert.False(t, c.HasRecencyFor(models.KindGames), "a games-only view has nothing to order by recency")

	all, err := c.Find(SearchOptions{Page: 1, Sort: models.SortRecent})
	require.NoError(t, err)
	assert.Equal(t, []string{"new-asset", "old-asset", "popular-game", "other-game"}, assetIDs(all.Assets),
		"dated assets first, then the games in popularity order")

	games, err := c.Find(SearchOptions{Page: 1, Kind: models.KindGames, Sort: models.SortRecent})
	require.NoError(t, err)
	popular, err := c.Find(SearchOptions{Page: 1, Kind: models.KindGames, Sort: models.SortPopular})
	require.NoError(t, err)
	assert.Equal(t, assetIDs(popular.Assets), assetIDs(games.Assets), "the unavailable sort falls back to popularity")
}

func assetIDs(assets []models.Asset) []string {
	out := make([]string, len(assets))
	for i, a := range assets {
		out[i] = a.GameId
	}
	return out
}

func TestCrawledTimeIsNotMovedByARepublish(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	crawled := time.Now().Add(-3 * 24 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, storage.PutStats(models.Stats{CrawledAt: crawled}))
	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(storage.Dir()+"/"+storage.DataFileName, later, later))
	require.NoError(t, c.RefreshDataCache())

	assert.True(t, c.CrawledTime().Equal(crawled))
	assert.True(t, c.DataUpdatedTime().After(c.CrawledTime()), "the data time is the file's")
}
