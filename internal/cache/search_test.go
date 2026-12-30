package cache

import (
	"cmp"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests run against a real bleve index built with the same mapping the
// dataservice publishes. Nothing here would catch the failure that matters most
// - a filter silently matching everything because the field was analyzed the
// wrong way - if the mapping were stubbed out.

func fixtures() []models.Asset {
	return []models.Asset{
		{GameId: "1", Title: "Pixel Art Tileset", Author: "ana", Description: "tiles",
			Tags: []string{"2d", "pixel-art", "tileset"}, InvPopularity: 1},
		{GameId: "2", Title: "Zebra Sprite Pack", Author: "bo", Description: "animals",
			Tags: []string{"2d", "sprites"}, Price: "$4.95", InvPopularity: 2, InvRecency: 7,
			FirstSeen: time.Unix(2000, 0)},
		{GameId: "3", Title: "Ambient Music Loops", Author: "cy", Description: "audio",
			Tags: []string{"music"}, Price: "9.97€", InvPopularity: 3},
		{GameId: "4", Title: "Pixel Art Icons", Author: "dee", Description: "icons",
			Tags: []string{"2d", "pixel-art", "icons"}, InvPopularity: 4, InvRecency: 2,
			FirstSeen: time.Unix(3000, 0)},
		{GameId: "5", Title: "Art Deco Fonts", Author: "el", Description: "typefaces",
			Tags: []string{"fonts"}, Price: "$1", InvPopularity: 5},
	}
}

// newLoadedCache builds an index over the fixtures in a temp directory and
// returns a cache serving it, in the same shape RefreshDataCache would leave.
func newLoadedCache(t *testing.T, pageSize int64) *Cache {
	t.Helper()
	c := newLoadedCacheFromAssets(t, pageSize, fixtures())
	// Through the real probe rather than hardcoded, so the fixture also asserts
	// that an index built the normal way is recognized as carrying PriceUSD.
	require.True(t, c.cur.hasPriceBands)
	return c
}

// newLoadedCacheFromAssets is newLoadedCache generalized over the asset list,
// for the handful of tests that need a fixture newLoadedCache's fixed set
// cannot express (e.g. an asset with no tags at all).
func newLoadedCacheFromAssets(t *testing.T, pageSize int64, assets []models.Asset) *Cache {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())

	// Written so the staleness check has a real timestamp to read rather than
	// logging a failed stat on every call.
	require.NoError(t, storage.PutAssets(assets))

	writer, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	batch := writer.NewBatch()
	for _, a := range assets {
		require.NoError(t, batch.Index(a.GameId, models.NewIndexedAsset(a, priceUSD(a))))
	}
	require.NoError(t, writer.Batch(batch))
	require.NoError(t, writer.Close())
	// Opened the way the cache opens it, read-only: the document numbers the
	// searches rely on hold only for an index nothing writes to.
	index, err := bleve.OpenUsing(storage.IndexPath(), map[string]interface{}{"read_only": true})
	require.NoError(t, err)
	t.Cleanup(func() { index.Close() })

	// The data is in popularity order, as doRefresh leaves it, and stably so: a
	// tie in InvPopularity keeps the order the list was given in.
	data := slices.Clone(assets)
	slices.SortStableFunc(data, func(a, b models.Asset) int { return cmp.Compare(a.InvPopularity, b.InvPopularity) })

	c := NewCache(pageSize)
	c.cur.index = index
	c.cur.data = data
	c.cur.dataMap = make(map[string]int, len(data))
	for i, a := range data {
		c.cur.dataMap[a.GameId] = i
	}
	c.cur.eng = buildEngine(data, storedRates)
	c.cur.vis = buildVisible(data, c.cur.eng)
	c.cur.docs, err = buildDocMap(index, data, c.cur.dataMap, c.cur.eng, true, true)
	require.NoError(t, err)
	c.cur.tagCatalog = tagHistogram(data)
	c.cur.tagCounts = topTags(c.cur.tagCatalog)
	c.loadTagStats(nil)
	c.cur.rates = storedRates
	c.cur.hasRecency = true
	c.cur.hasPriceBands = indexHasPriceUSD(index)
	// Ahead of what is on disk, so the cache is never judged stale and never
	// reloads itself mid-test - which would quietly undo the index a test
	// deliberately removed.
	c.cur.dataUpdatedTime = time.Now().Add(time.Hour)
	// And not looked at again for the length of any test: a refresh now runs in
	// the background, and one that failed (the index is open already) or landed
	// would change the hand-built dataset under the test.
	c.lastExpiryCheck = time.Now().Add(24 * time.Hour)
	return c
}

// priceUSD mirrors what the dataservice bakes into a document, so the fixtures
// filter and sort by price exactly as published data does.
func priceUSD(a models.Asset) float64 {
	usd, _ := a.PriceUSD(storedRates)
	return usd
}

var storedRates = money.Fallback()

func ids(r Results) []string {
	out := make([]string, 0, len(r.Assets))
	for _, a := range r.Assets {
		out = append(out, a.GameId)
	}
	return out
}

func TestTagFilterIsExactNotAnalyzed(t *testing.T) {
	// The failure this guards against is silent: with the default analyzer
	// "pixel-art" indexes as the two terms "pixel" and "art", so filtering by
	// the pixel-art tag would also return the asset tagged only "fonts" whose
	// title happens to be "Art Deco Fonts".
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Tags: []string{"pixel-art"}, Page: 1})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"1", "4"}, ids(got))
}

func TestMultipleTagsNarrowRatherThanWiden(t *testing.T) {
	// AND, not OR. A filter that grows the result set as you add to it reads as
	// broken, and it is the reason to pick a second tag in the first place.
	c := newLoadedCache(t, 36)

	one, err := c.Find(SearchOptions{Tags: []string{"2d"}, Page: 1})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"1", "2", "4"}, ids(one))

	two, err := c.Find(SearchOptions{Tags: []string{"2d", "icons"}, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"4"}, ids(two))

	// An intersection nothing satisfies is empty, not everything.
	none, err := c.Find(SearchOptions{Tags: []string{"fonts", "music"}, Page: 1})
	require.NoError(t, err)
	assert.Empty(t, ids(none))
}

func TestPriceFilterSplitsTheCatalog(t *testing.T) {
	c := newLoadedCache(t, 36)

	free, err := c.Find(SearchOptions{Price: models.PricingFree, Page: 1})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"1", "4"}, ids(free))

	paid, err := c.Find(SearchOptions{Price: models.PricingPaid, Page: 1})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"2", "3", "5"}, ids(paid))

	// The two halves must account for everything: an asset in neither would be
	// unreachable through the toggle in either position.
	assert.Equal(t, int64(len(fixtures())), free.Total+paid.Total)
}

func TestFiltersCombineWithASearch(t *testing.T) {
	// A price filter must decide membership, not merely boost. Both fixtures
	// match "pixel art"; only one of them is also tagged icons.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Query: "pixel art", Tags: []string{"icons"}, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"4"}, ids(got))
}

func TestSortOrders(t *testing.T) {
	c := newLoadedCache(t, 36)

	popular, err := c.Find(SearchOptions{Price: models.PricingPaid, Sort: models.SortPopular, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2", "3", "5"}, ids(popular), "popularity is InvPopularity ascending")

	byTitle, err := c.Find(SearchOptions{Price: models.PricingPaid, Sort: models.SortTitle, Page: 1})
	require.NoError(t, err)
	// Ambient, Art Deco, Zebra. Sorted on the analyzed Title field instead,
	// "Art Deco Fonts" would lead on the term "art".
	assert.Equal(t, []string{"3", "5", "2"}, ids(byTitle),
		"A-Z must order by the whole title, not by its first analyzed term")
}

func TestRelevanceWithoutAQueryFallsBackToPopularity(t *testing.T) {
	// Every document scores identically against no query, so "best match" would
	// otherwise present index order as a ranking.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Sort: models.SortRelevance, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"1", "2", "3", "4", "5"}, ids(got))
}

func TestUnfilteredBrowseSkipsTheIndexEntirely(t *testing.T) {
	// The front page is the most-requested view there is, and it is already
	// sitting sorted in memory. Proven by removing the index: if the browse
	// path touched it, this would fail rather than serve.
	c := newLoadedCache(t, 2)
	c.cur.index = nil

	got, err := c.Find(SearchOptions{Page: 2})
	require.NoError(t, err)
	assert.Equal(t, []string{"3", "4"}, ids(got))
	assert.Equal(t, int64(5), got.Total)
	assert.NotEmpty(t, got.Tags, "the sidebar still needs its counts")
}

func TestFacetsCountTheWholeMatchSetNotThePage(t *testing.T) {
	// One asset per page, but the sidebar has to describe all three matches or
	// it is a description of what is on screen rather than a map of what is not.
	c := newLoadedCache(t, 1)

	got, err := c.Find(SearchOptions{Tags: []string{"2d"}, Page: 1})
	require.NoError(t, err)
	require.Len(t, got.Assets, 1)

	counts := map[string]int64{}
	for _, tag := range got.Tags {
		counts[tag.Slug] = tag.Count
	}
	assert.Equal(t, int64(2), counts["pixel-art"])
	assert.NotContains(t, counts, "2d", "an applied tag is shown as a chip, not offered again")
}

func TestNoFacetsSkipsTheSidebarButNotTheMatches(t *testing.T) {
	// /new and /feed have no sidebar to fill in, so the facet bleve would
	// otherwise compute over the whole match set is a pass with no reader -
	// this must not affect which assets come back, only whether the tag
	// counts do.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Tags: []string{"2d"}, NoFacets: true, Page: 1})
	require.NoError(t, err)
	assert.Empty(t, got.Tags, "no facet was requested, so there is nothing to report")
	assert.Equal(t, []string{"1", "2", "4"}, ids(got), "the match set itself is unaffected")
}

func TestGlobalTagCountsAreOrderedAndStable(t *testing.T) {
	got := topTags(tagHistogram(fixtures()))
	require.NotEmpty(t, got)
	assert.Equal(t, models.Tag{Slug: "2d", Count: 3}, got[0])
	for i := 1; i < len(got); i++ {
		assert.LessOrEqual(t, got[i].Count, got[i-1].Count, "counts must descend")
	}
}

func TestPagingIsBounded(t *testing.T) {
	c := newLoadedCache(t, 2)

	_, err := c.Find(SearchOptions{Page: 0})
	assert.Error(t, err, "page numbering starts at 1")

	// Past the end is an empty page rather than an error: that is how infinite
	// scroll knows to stop.
	past, err := c.Find(SearchOptions{Page: 99})
	require.NoError(t, err)
	assert.Empty(t, past.Assets)
}

func TestBrowseSurvivesAPageNumberThatOverflowsTheOffsetMath(t *testing.T) {
	// internal/web's pageParam rejects a page this large before it can reach
	// the cache, but this is the belt-and-braces guard for any other caller:
	// (page-1)*pageSize overflows int64 and wraps negative, which must not
	// reach the slice expression as a negative start.
	c := newLoadedCache(t, 2)

	got, err := c.Find(SearchOptions{Page: math.MaxInt64})
	require.NoError(t, err)
	assert.Empty(t, got.Assets, "an overflowed page has nothing to show")
}

func TestSearchSurvivesAPageNumberThatOverflowsTheOffsetMath(t *testing.T) {
	// Same overflow as browse, on the filtered path that goes through bleve
	// instead of a plain slice.
	c := newLoadedCache(t, 2)

	got, err := c.Find(SearchOptions{Tags: []string{"2d"}, Page: math.MaxInt64})
	require.NoError(t, err)
	assert.Empty(t, got.Assets, "an overflowed page has nothing to show")
}

func TestExcludedTagsRemoveRatherThanNarrow(t *testing.T) {
	// The point of an exclusion is to say what you do not want without having
	// to name what you do: "2d, but not pixel-art" has no positive phrasing.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Tags: []string{"2d"}, ExcludeTags: []string{"pixel-art"}, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ids(got))
}

func TestAnExclusionAloneStillMatchesEverythingElse(t *testing.T) {
	// A boolean query with only negative clauses matches nothing unless
	// something positive is asserted first. Without the explicit match-all,
	// excluding one tag would empty the catalog instead of trimming it.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{ExcludeTags: []string{"2d"}, Page: 1})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"3", "5"}, ids(got))
}

func TestAuthorIsMatchedExactlyNotSearched(t *testing.T) {
	// AuthorKey is a keyword field for the same reason TagSlugs is: analyzed,
	// an author called "el" would also be found by every description mentioning
	// the word, and a two-word name would match either half.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Author: "ana", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"1"}, ids(got))

	// Case and surrounding whitespace are folded, so a name copied out of a
	// card still matches the document it came from.
	loose, err := c.Find(SearchOptions{Author: "  ANA ", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"1"}, ids(loose))
}

func TestPriceCeilingsCompareAcrossCurrencies(t *testing.T) {
	// The fixtures are priced in dollars and euros. A ceiling that compared the
	// raw numbers would call 9.97 EUR cheaper than it is.
	c := newLoadedCache(t, 36)

	under5, err := c.Find(SearchOptions{Price: models.PricingUnder5, Page: 1})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"2", "5"}, ids(under5), "$4.95 and $1, but not 9.97€")

	under20, err := c.Find(SearchOptions{Price: models.PricingUnder20, Page: 1})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"2", "3", "5"}, ids(under20))
}

func TestACeilingDoesNotQuietlyIncludeTheFreeAssets(t *testing.T) {
	// "Under $5" sits beside a "Free" button. If it contained everything free
	// as well, the two controls would overlap and the cheaper-looking one would
	// be the larger set, which reads as broken.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Price: models.PricingUnder5, Page: 1})
	require.NoError(t, err)
	assert.NotContains(t, ids(got), "1")
	assert.NotContains(t, ids(got), "4")
}

func TestCheapestFirstPutsFreeAheadAndUnpricedLast(t *testing.T) {
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Sort: models.SortPrice, Page: 1})
	require.NoError(t, err)
	// Free (1, 4 by popularity), then $1, $4.95, 9.97€.
	assert.Equal(t, []string{"1", "4", "5", "2", "3"}, ids(got))
}

func TestRecencyOrdersTheRankedAndParksTheRest(t *testing.T) {
	// Only assets seen in itch.io's newest view carry a rank - it stops at 200
	// pages - so everything else has to sort after them rather than mingle.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Sort: models.SortRecent, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"4", "2"}, ids(got)[:2], "ranked assets lead, newest first")
	assert.ElementsMatch(t, []string{"1", "3", "5"}, ids(got)[2:], "the unranked follow, by popularity")
}

func TestRecencyFallsBackWhenTheDataCannotSupportIt(t *testing.T) {
	// An index published before the crawl collected ranks has none at all.
	// Ordering by "no rank" would present arbitrary order as a recency listing.
	c := newLoadedCache(t, 36)
	c.cur.hasRecency = false

	got, err := c.Find(SearchOptions{Sort: models.SortRecent, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"1", "2", "3", "4", "5"}, ids(got), "popularity order")
}

func TestBoundedPriceFiltersFallBackWhenTheIndexCannotSupportThem(t *testing.T) {
	// Against an index with no PriceUSD the range matches nothing, so a stale
	// bookmark carrying ?price=under-5 would return an empty page. Dropping the
	// clause answers the rest of the URL instead, which is the reading a visitor
	// would recognize. Free and paid are unaffected - they need no conversion.
	c := newLoadedCache(t, 36)
	c.cur.hasPriceBands = false

	for _, price := range []string{models.PricingUnder5, models.PricingUnder20} {
		got, err := c.Find(SearchOptions{Price: price, Page: 1})
		require.NoError(t, err)
		assert.Equal(t, []string{"1", "2", "3", "4", "5"}, ids(got),
			"%s degrades to no price filter rather than to nothing", price)
	}

	free, err := c.Find(SearchOptions{Price: models.PricingFree, Page: 1})
	require.NoError(t, err)
	assert.NotEmpty(t, ids(free), "free is read off the listing, not converted")
	assert.NotEqual(t, 5, len(ids(free)), "and it still actually filters")
}

func TestAnIndexWithoutConvertedPricesIsDetected(t *testing.T) {
	// The probe is what decides whether the two bounded controls render at all,
	// so it has to answer no for an index whose documents never carried the
	// field - the shape every index published before PriceUSD existed has.
	t.Setenv("DATA_DIR", t.TempDir())

	index, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	t.Cleanup(func() { index.Close() })

	batch := index.NewBatch()
	for _, a := range fixtures() {
		// Deliberately not NewIndexedAsset: this is the old document shape.
		require.NoError(t, batch.Index(a.GameId, struct {
			GameId string
			Title  string
		}{a.GameId, a.Title}))
	}
	require.NoError(t, index.Batch(batch))

	assert.False(t, indexHasPriceUSD(index))
}

func TestQuotedTermsAreMatchedAsAPhrase(t *testing.T) {
	// Unquoted, the words match in any order. Quoted, they must be adjacent
	// and in that order: "icons art" matches the asset loosely but not as a phrase.
	c := newLoadedCache(t, 36)

	loose, err := c.Find(SearchOptions{Query: "icons art", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"4"}, ids(loose))

	reversed, err := c.Find(SearchOptions{Query: `"icons art"`, Page: 1})
	require.NoError(t, err)
	assert.Empty(t, ids(reversed))

	phrase, err := c.Find(SearchOptions{Query: `"art icons"`, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"4"}, ids(phrase))
}

func TestAnUnclosedQuoteIsOrdinaryText(t *testing.T) {
	// Half-typed queries arrive constantly. Treating one open quote as a phrase
	// running to the end of the input empties the results mid-keystroke.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Query: `"pixel art`, Page: 1})
	require.NoError(t, err)
	assert.NotEmpty(t, ids(got))
}

func TestFirstSeenFilterExcludesUnstamped(t *testing.T) {
	// Only 2 and 4 carry a FirstSeen in the fixtures; everything else is old
	// stock (or predates the feature) and must not show up as an arrival.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{MinFirstSeen: 1, Page: 1})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"2", "4"}, ids(got))
}

func TestFirstSeenSortIsNewestFirst(t *testing.T) {
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{MinFirstSeen: 1, Sort: models.SortNew, Page: 1})
	require.NoError(t, err)
	// 4 was stamped later (3000) than 2 (2000).
	assert.Equal(t, []string{"4", "2"}, ids(got))
}

func TestFirstSeenCutoffExcludesEarlierArrivals(t *testing.T) {
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{MinFirstSeen: 2500, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"4"}, ids(got))
}

func TestLimitOverridesPageSizeForASinglePass(t *testing.T) {
	// /new asks for a fixed-size page independent of the configured page size,
	// since it has no "next" to request.
	c := newLoadedCache(t, 1)

	got, err := c.Find(SearchOptions{MinFirstSeen: 1, Limit: 36, Page: 1})
	require.NoError(t, err)
	assert.Len(t, got.Assets, 2, "both stamped assets fit within Limit despite a page size of 1")
}

func TestAHitWithNoAssetBehindItIsDroppedNotRendered(t *testing.T) {
	// The index and the asset list are published together but loaded
	// independently, so a crawl publishing between the two reads leaves them
	// describing slightly different datasets. A zero-value Asset renders as a
	// card with no title, no link and no thumbnail; one fewer result is better.
	//
	// The index has all five fixtures and the asset list four of them: the
	// dataset the cache loads (the mapping is built from the opened index, so it
	// is what knows the document has no asset).
	t.Setenv("DATA_DIR", t.TempDir())
	assets := fixtures()
	replaceIndexDir(t, assets)
	require.NoError(t, storage.PutAssets(assets[1:]))
	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())

	got, err := c.Find(SearchOptions{Query: "art", Page: 1})

	require.NoError(t, err)
	assert.NotContains(t, ids(got), "1")
	for _, a := range got.Assets {
		assert.NotEmpty(t, a.GameId, "no placeholder card may reach the page")
	}
	assert.EqualValues(t, 3, got.Total, "the count still reflects what the index matched")
	assert.Len(t, got.Assets, 2, "one hit had nothing behind it")
	tags, err := c.TagCounts(SearchOptions{Query: "art"})
	require.NoError(t, err)
	counts := map[string]int64{}
	for _, tag := range tags {
		counts[tag.Slug] = tag.Count
	}
	assert.EqualValues(t, 1, counts["pixel-art"], "the dropped hit's tags are not counted: only asset 4 carries this one now")
	assert.NotContains(t, counts, "tileset", "only the dropped hit carried this one")
}

func TestAMatchTheMappingCannotPlaceFailsTheSearchInsteadOfShowingAnotherAsset(t *testing.T) {
	// A mapping that does not cover the index (a document number past its end)
	// would, read carelessly, show whatever sits at the wrong place. The load-time
	// check refuses such a dataset; this is the guard behind it.
	c := newLoadedCache(t, 36)
	c.cur.docs.pos = c.cur.docs.pos[:1]

	_, err := c.Find(SearchOptions{Query: "art", Page: 1})
	assert.ErrorIs(t, err, errNoDocument)
}

func TestLikeFindsTwoSharedTagsAndExcludesTheSource(t *testing.T) {
	// Asset 1 is tagged {2d, pixel-art, tileset}. 4 shares two of those and is
	// close enough; 2 shares only one, which is not enough for a source with
	// three tags; 3 and 5 share none. The source itself must never appear, even
	// though it necessarily overlaps its own tags completely.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Like: "1", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"4"}, ids(got))
	assert.NotContains(t, ids(got), "1", "the source asset must exclude itself")
}

func TestLikeCarriesTheSourceTitleForTheChip(t *testing.T) {
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Like: "1", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, "Pixel Art Tileset", got.LikeTitle)
}

func TestLikeDefaultsToTheLikenessNotPopularity(t *testing.T) {
	// 6 is less popular than 4, but it shares the same two tags and carries
	// nothing else, so it is closer to 1 than 4, which also carries "icons".
	assets := append(fixtures(), models.Asset{GameId: "6", Title: "Pixel Art Set", Tags: []string{"2d", "pixel-art"}, InvPopularity: 9})
	c := newLoadedCacheFromAssets(t, 36, assets)

	got, err := c.Find(SearchOptions{Like: "1", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"6", "4"}, ids(got))
	got, err = c.Find(SearchOptions{Like: "1", Sort: models.SortPopular, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"4", "6"}, ids(got), "asked for popularity, 4 is the more popular")
}

func TestLikeOnAnUnknownIdIsEmptyNotAnError(t *testing.T) {
	// A stale or hand-edited link must degrade the same way an unknown tag
	// does: nothing matches, nothing fails.
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Like: "does-not-exist", Page: 1})
	require.NoError(t, err)
	assert.Empty(t, got.Assets)
	assert.Empty(t, got.LikeTitle)
}

func TestLikeCombinesWithOtherFiltersAsAConjunct(t *testing.T) {
	// The one asset similar to 1 is 4, which carries "icons" and not "sprites".
	c := newLoadedCache(t, 36)

	got, err := c.Find(SearchOptions{Like: "1", Tags: []string{"icons"}, Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"4"}, ids(got))
	got, err = c.Find(SearchOptions{Like: "1", Tags: []string{"sprites"}, Page: 1})
	require.NoError(t, err)
	assert.Empty(t, got.Assets)
}

func TestLikeOnASourceWithNoTagsMatchesNothing(t *testing.T) {
	// Nothing to be "similar" by. This must not silently fall back to an
	// unfiltered browse - that would show the whole catalog under a control
	// promising a narrowed one.
	assets := []models.Asset{
		{GameId: "bare", Title: "No Tags At All", InvPopularity: 1},
		{GameId: "other", Title: "Has Tags", Tags: []string{"2d"}, InvPopularity: 2},
	}
	c := newLoadedCacheFromAssets(t, 36, assets)

	got, err := c.Find(SearchOptions{Like: "bare", Page: 1})
	require.NoError(t, err)
	assert.Empty(t, got.Assets)
	assert.Equal(t, "No Tags At All", got.LikeTitle, "the title is still known even though nothing matched")
	assert.True(t, got.LikeNoTags, "and the page can say why")
}

func TestDescribeNeverIncludesTheQueryText(t *testing.T) {
	// The log line must be traceable to what shaped a search, never to what a
	// visitor typed - see internal/web/logmiddleware.go for the same rule
	// applied to the access log.
	got := describe(SearchOptions{Query: "some secret search phrase", Page: 1})
	assert.NotContains(t, got, "some secret search phrase")
	assert.Contains(t, got, "query present")
}

func TestDescribeNeverIncludesTheAuthorValue(t *testing.T) {
	got := describe(SearchOptions{Author: "a real person's itch.io handle", Page: 1})
	assert.NotContains(t, got, "a real person's itch.io handle")
	assert.Contains(t, got, "author filter present")
}

func TestDescribeReportsShapeWhenNothingIsSet(t *testing.T) {
	got := describe(SearchOptions{Page: 1})
	assert.NotContains(t, got, "query present")
	assert.NotContains(t, got, "author filter present")
	assert.Contains(t, got, "page 1")
	assert.Contains(t, got, "sorted by")
}

func TestDescribeReportsTagsPriceAndPage(t *testing.T) {
	// Tags and price come from a fixed vocabulary the site itself offers as
	// buttons and chips, not free text a visitor typed - unlike the query and
	// the author, they are fine to log as-is.
	got := describe(SearchOptions{
		Tags: []string{"2d", "pixel-art"}, Price: models.PricingFree, Page: 3,
	})
	assert.Contains(t, got, "tags 2d+pixel-art")
	assert.Contains(t, got, models.PricingFree)
	assert.Contains(t, got, "page 3")
}

// facetFixtures is a catalog where 2d and pixel-art are everywhere and rpg is
// rare, plus twelve "valkyrie" assets that over-represent rpg.
func facetFixtures() []models.Asset {
	var assets []models.Asset
	n := 0
	add := func(title string, tags ...string) {
		n++
		assets = append(assets, models.Asset{
			GameId: fmt.Sprint(n), Title: title, Author: "a", Tags: tags, InvPopularity: int64(n),
		})
	}
	for i := 0; i < 100; i++ {
		add(fmt.Sprintf("Generic %d", i), "2d", "pixel-art")
	}
	for i := 0; i < 12; i++ {
		tags := []string{"everything"}
		if i < 8 {
			tags = append(tags, "2d")
		}
		if i < 6 {
			tags = append(tags, "pixel-art", "rpg")
		}
		if i < 2 {
			tags = append(tags, "rare")
		}
		add(fmt.Sprintf("Valkyrie %d", i), tags...)
	}
	return assets
}

func TestNarrowedSearchRanksTagsByLiftNotRawCount(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, facetFixtures())

	got, err := c.Find(SearchOptions{Query: "valkyrie", Page: 1})
	require.NoError(t, err)
	require.Equal(t, int64(12), got.Total)

	var slugs []string
	for _, tag := range got.Tags {
		slugs = append(slugs, tag.Slug)
	}
	assert.Equal(t, []string{"rpg", "2d", "pixel-art"}, slugs,
		"the niche tag leads; the catalog-wide ones follow; 'rare' is below the floor and 'everything' narrows nothing")
}

func TestATagOnEveryResultIsDropped(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, facetFixtures())

	got, err := c.Find(SearchOptions{Query: "valkyrie", Page: 1})
	require.NoError(t, err)
	for _, tag := range got.Tags {
		assert.NotEqual(t, "everything", tag.Slug)
	}
}

func TestFrontPageTagOrderIsRawCount(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, facetFixtures())

	got, err := c.Find(SearchOptions{Page: 1})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(got.Tags), 3)
	assert.Equal(t, "2d", got.Tags[0].Slug)
	assert.Equal(t, "pixel-art", got.Tags[1].Slug)
	assert.Equal(t, int64(108), got.Tags[0].Count)
}

func TestMinFacetCount(t *testing.T) {
	assert.Equal(t, int64(3), minFacetCount(50))
	assert.Equal(t, int64(10), minFacetCount(1000))
	assert.Equal(t, int64(2), minFacetCount(3), "never so high a small result set gets no tags")
	assert.Equal(t, int64(1), minFacetCount(1))
}

func TestTextQueryRequiresEveryWord(t *testing.T) {
	c := newLoadedCache(t, 100)
	find := func(q string) []string {
		t.Helper()
		r, err := c.Find(SearchOptions{Query: q, Page: 1})
		require.NoError(t, err)
		return ids(r)
	}

	assert.ElementsMatch(t, []string{"1", "4", "5"}, find("art"))
	assert.ElementsMatch(t, []string{"1", "4"}, find("pixel art"))
	assert.ElementsMatch(t, []string{"1"}, find("pixel art tileset"))
	// No asset has both, so the strict rule matches nothing and the any-word
	// fallback (flagged) answers instead.
	r, err := c.Find(SearchOptions{Query: "pixel music", Page: 1})
	require.NoError(t, err)
	assert.True(t, r.AnyWordFallback)

	// A typo in one of two words still matches; the other word is still required.
	assert.ElementsMatch(t, []string{"1"}, find("pixel tilset"))
	assert.ElementsMatch(t, []string{"1", "4"}, find("pixle art"))
	r, err = c.Find(SearchOptions{Query: "pixle music", Page: 1})
	require.NoError(t, err)
	assert.True(t, r.AnyWordFallback)
}

func TestTextQueryStopAndShortWords(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 100, []models.Asset{
		{GameId: "1", Title: "Sword of Fire", Author: "ana", Tags: []string{"2d"}, InvPopularity: 1},
		{GameId: "2", Title: "Ice Sword", Author: "bo", Tags: []string{"3d"}, InvPopularity: 2},
		{GameId: "3", Title: "Fire Staff", Author: "cy", Tags: []string{"2d"}, InvPopularity: 3},
	})
	find := func(q string) []string {
		t.Helper()
		r, err := c.Find(SearchOptions{Query: q, Page: 1})
		require.NoError(t, err)
		return ids(r)
	}
	assert.ElementsMatch(t, []string{"1"}, find("sword of fire"))
	assert.ElementsMatch(t, []string{"1", "2"}, find("sword of"))
	assert.ElementsMatch(t, []string{"1"}, find("2d sword"))
	assert.ElementsMatch(t, []string{"1", "3"}, find("2d"))
	assert.Empty(t, find("of"), "a lone stop word matches nothing, as before")
}

// Adding a word to a query must never add results.
func TestTextQueryMonotonic(t *testing.T) {
	vocab := []string{"pixel", "art", "sword", "fire", "ice", "forest", "music", "loop", "tile", "icon"}
	rng := rand.New(rand.NewSource(7))
	pick := func(n int) string {
		w := make([]string, n)
		for i := range w {
			w[i] = vocab[rng.Intn(len(vocab))]
		}
		return strings.Join(w, " ")
	}
	assets := make([]models.Asset, 300)
	for i := range assets {
		assets[i] = models.Asset{
			GameId: fmt.Sprint(i + 1), Title: pick(3), Description: pick(6), Author: pick(1),
			Tags: []string{strings.ReplaceAll(pick(2), " ", "-")}, InvPopularity: int64(i + 1),
		}
	}
	c := newLoadedCacheFromAssets(t, 10, assets)
	find := func(q string) Results {
		r, err := c.Find(SearchOptions{Query: q, Page: 1})
		require.NoError(t, err)
		return r
	}
	// Monotonicity holds while the strict query has hits. A pair where either
	// side fell back to any-word matching is a different rule, covered by
	// TestAnyWordFallback and the explicit case below.
	checked := 0
	for i := 0; i < 60; i++ {
		q := pick(1 + rng.Intn(3))
		base := find(q)
		for _, extra := range vocab {
			more := find(q + " " + extra)
			if base.AnyWordFallback || more.AnyWordFallback {
				continue
			}
			checked++
			assert.LessOrEqual(t, more.Total, base.Total, "%q + %q", q, extra)
		}
	}
	assert.Greater(t, checked, 100, "the property must be exercised, not skipped")

	// A word no asset shares with the rest turns a strict query into the
	// fallback, which may return more: this is the one allowed exception.
	solo := append(slices.Clone(assets), models.Asset{GameId: "9999", Title: "zebra", InvPopularity: 9999})
	c = newLoadedCacheFromAssets(t, 10, solo)
	strict := find("pixel")
	fb := find("pixel zebra")
	assert.False(t, strict.AnyWordFallback)
	assert.True(t, fb.AnyWordFallback)
	assert.Greater(t, fb.Total, strict.Total)
}

func TestTextQueryUsesAnalyzedTerms(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 100, []models.Asset{
		{GameId: "1", Title: "Pixel Art Pack", Author: "ana", InvPopularity: 1},
		{GameId: "2", Title: "Pixel Sword", Author: "bo", InvPopularity: 2},
		{GameId: "3", Title: "Art Sword", Author: "cy", InvPopularity: 3},
		{GameId: "4", Title: "魔法剣", Author: "dee", InvPopularity: 4},
		{GameId: "5", Title: "魔法盾", Author: "el", InvPopularity: 5},
	})
	find := func(q string) Results {
		t.Helper()
		r, err := c.Find(SearchOptions{Query: q, Page: 1})
		require.NoError(t, err)
		return r
	}
	assert.ElementsMatch(t, ids(find("pixel art")), ids(find("pixel-art")))
	assert.ElementsMatch(t, []string{"1"}, ids(find("pixel-art")))

	both := find("pixel-sword")
	assert.ElementsMatch(t, []string{"2"}, ids(both))
	assert.False(t, both.AnyWordFallback)

	assert.ElementsMatch(t, ids(find("pixel")), ids(find("pixel pixel PIXEL")))
	assert.ElementsMatch(t, ids(find("pixel art")), ids(find("pixel art art pixel")))

	// Without spaces, each character is its own token, and all are required.
	cjk := find("魔法剣")
	assert.Equal(t, []string{"4"}, ids(cjk))
	assert.False(t, cjk.AnyWordFallback)
}

func TestAnyWordFallback(t *testing.T) {
	assets := []models.Asset{
		{GameId: "1", Title: "Sword Pack", Author: "ana", Tags: []string{"2d"}, InvPopularity: 1},
		{GameId: "2", Title: "Sword Icons", Author: "bo", Tags: []string{"2d"}, InvPopularity: 2},
		{GameId: "3", Title: "Fire Loops", Author: "cy", Tags: []string{"music"}, InvPopularity: 3},
		{GameId: "4", Title: "Fire Sword", Author: "dee", Tags: []string{"2d"}, InvPopularity: 4},
	}
	c := newLoadedCacheFromAssets(t, 1, assets)
	find := func(o SearchOptions) Results {
		t.Helper()
		o.Page = max(o.Page, 1)
		r, err := c.Find(o)
		require.NoError(t, err)
		return r
	}

	// Words that co-occur: strict result, no flag.
	r := find(SearchOptions{Query: "fire sword"})
	assert.Equal(t, int64(1), r.Total)
	assert.False(t, r.AnyWordFallback)

	// Each word exists but never together: any-word set, flagged.
	r = find(SearchOptions{Query: "pack loops"})
	assert.Equal(t, int64(2), r.Total)
	assert.True(t, r.AnyWordFallback)
	assert.NotEmpty(t, r.Tags, "sidebar comes from the fallback set")

	// Page 2 of the same search keeps the flag (served from the hit cache).
	r2 := find(SearchOptions{Query: "pack loops", Page: 2, NoFacets: true})
	assert.True(t, r2.AnyWordFallback)
	assert.Len(t, r2.Assets, 1)
	assert.NotEqual(t, ids(r)[0], ids(r2)[0])

	// Filters apply in the fallback pass.
	r = find(SearchOptions{Query: "pack loops", Tags: []string{"music"}})
	assert.Equal(t, []string{"3"}, ids(r))
	assert.True(t, r.AnyWordFallback)

	// No word matches: empty, no flag.
	r = find(SearchOptions{Query: "zzqxv qqwwzz"})
	assert.Zero(t, r.Total)
	assert.False(t, r.AnyWordFallback)

	// Single words, stop-word-reduced queries, and phrases never fall back.
	for _, q := range []string{"zzqxv", "zzqxv of", `"pack loops"`, `"sword pack" loops`} {
		r = find(SearchOptions{Query: q})
		assert.Zero(t, r.Total, q)
		assert.False(t, r.AnyWordFallback, q)
	}
}
