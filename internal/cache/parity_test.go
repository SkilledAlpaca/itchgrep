package cache

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests hold the in-memory engine to the search index it replaces for
// requests with no text query. The index is the reference: built from the same
// assets with models.NewIndexedAsset and storage.IndexMapping, the code the
// dataservice indexes with, and queried through the same buildQuery. Any
// difference in the ids, their order, the total or the sidebar is a bug in the
// engine, not a difference of opinion.

// parityAssets generates a catalog shaped like the real one where it matters
// for ordering: many ties in InvPopularity (a page number, 36 to a page), a
// recency rank on a minority, first-seen stamps shared by whole publishes,
// titles that collide once folded, authors that collide once folded, prices in
// several currencies and at the band edges, some unreadable, and assets with no
// tags. The file order is shuffled, because the order assets.json lists them in
// is what breaks a tie.
//
// uniquePopularity gives every asset its own InvPopularity, which makes the
// whole ordering deterministic. Without it the order inside a tie is up to the
// index: bleve numbers documents in the order it analyzed a batch, which is a
// map iteration, so no two builds of the same index agree on it and there is
// nothing for the engine to match. Real data has the ties (a page of 36 shares
// one number), so the tie tests compare sort keys rather than ids.
func parityAssets(seed int64, n int, uniquePopularity bool) []models.Asset {
	return parityAssetsVocab(seed, n, uniquePopularity, 70)
}

// parityAssetsVocab is parityAssets over a vocabulary of the given size. A
// vocabulary larger than the sidebar's facet size (maxFacetTags) exercises the
// cut at the top 200 on the unfiltered-but-sorted path, where the index and the
// engine each decide which tied tags make it.
func parityAssetsVocab(seed int64, n int, uniquePopularity bool, vocabSize int) []models.Asset {
	rng := rand.New(rand.NewSource(seed))

	vocab := make([]string, vocabSize)
	for i := range vocab {
		vocab[i] = fmt.Sprintf("tag-%02d", i)
	}
	words := []string{"Pixel", "Sword", "Forest", "Tile", "ui", "Icons", "Robot", "Castle", "Zebra", "alpha", "Music", "Loop"}
	authors := make([]string, 90)
	for i := range authors {
		authors[i] = fmt.Sprintf("Maker %d", i)
	}
	prices := []string{"$0.99", "$4.99", "$5", "$5.00", "$5.01", "$19.99", "$20", "$20.00", "$49.00", "4.50€", "17.99€", "£3.00", "¥500", "$0", "weird", "CHF 5"}
	stamps := []time.Time{time.Unix(1_700_000_000, 0), time.Unix(1_710_000_000, 0), time.Unix(1_720_000_000, 0), time.Unix(1_730_000_000, 0)}

	assets := make([]models.Asset, n)
	for i := range assets {
		a := &assets[i]
		a.GameId = fmt.Sprint(100000 + i)
		a.Title = words[rng.Intn(len(words))] + " " + words[rng.Intn(len(words))]
		switch rng.Intn(4) {
		case 0:
			a.Title = "  " + a.Title
		case 1:
			a.Title = " " + a.Title + " "
		}
		a.Author = authors[rng.Intn(len(authors))]
		if rng.Intn(5) == 0 {
			// Folds to the same AuthorKey as the plain form.
			a.Author = "  " + a.Author[:3] + "  " + a.Author[4:] + " "
		}
		a.Description = "d"
		// Skewed toward the head of the vocabulary, like real tags.
		seen := map[string]bool{}
		for k := rng.Intn(9); k > 0; k-- {
			t := vocab[int(rng.ExpFloat64()*float64(len(vocab))/5)%len(vocab)]
			if !seen[t] {
				seen[t] = true
				a.Tags = append(a.Tags, t)
			}
		}
		slices.Sort(a.Tags)
		if rng.Intn(10) >= 6 {
			a.Price = prices[rng.Intn(len(prices))]
		}
		a.InvPopularity = int64(i/36 + 1)
		if uniquePopularity {
			a.InvPopularity = int64(i + 1)
		}
		if rng.Intn(10) < 3 {
			a.InvRecency = int64(1 + rng.Intn(400))
		}
		if rng.Intn(10) < 5 {
			a.FirstSeen = stamps[rng.Intn(len(stamps))]
		}
	}
	rng.Shuffle(len(assets), func(i, j int) { assets[i], assets[j] = assets[j], assets[i] })
	return assets
}

type parityRequest struct {
	opts SearchOptions
}

// randomRequest is one filter combination. Tags and exclusions come from the
// head of the vocabulary mostly (so combinations still match something), with
// the occasional unknown tag, an overlap between the two lists, and the edge
// cases the handlers can send: an unknown author, an unknown or tagless
// ?like=, a first-seen floor, a Limit, and later pages.
func randomRequest(rng *rand.Rand, assets []models.Asset) SearchOptions {
	pick := func() string {
		if rng.Intn(40) == 0 {
			return "no-such-tag"
		}
		return fmt.Sprintf("tag-%02d", int(rng.ExpFloat64()*6)%70)
	}
	var o SearchOptions
	for k := rng.Intn(4); k > 0; k-- {
		o.Tags = append(o.Tags, pick())
	}
	for k := rng.Intn(3); k > 0; k-- {
		o.ExcludeTags = append(o.ExcludeTags, pick())
	}
	if rng.Intn(5) == 0 {
		switch rng.Intn(4) {
		case 0:
			o.Author = "Nobody Atall"
		case 1:
			o.Author = "MAKER   7"
		default:
			o.Author = assets[rng.Intn(len(assets))].Author
		}
	}
	if rng.Intn(2) == 0 {
		o.Price = []string{models.PricingFree, models.PricingPaid, models.PricingUnder5, models.PricingUnder20}[rng.Intn(4)]
	}
	if rng.Intn(4) == 0 {
		amounts := []string{"", "", "0", "0.5", "1", "4.5", "4.99", "5", "5.01", "10", "17.99", "19.99", "20", "49", "500", "1000", "abc"}
		o.MinPrice = amounts[rng.Intn(len(amounts))]
		o.MaxPrice = amounts[rng.Intn(len(amounts))]
		o.Currency = []string{"", "", "EUR", "GBP", "JPY", "USD", "CHF"}[rng.Intn(7)]
	}
	o.Sort = []string{"", models.SortPopular, models.SortTitle, models.SortPrice, models.SortRecent, models.SortNew}[rng.Intn(6)]
	if rng.Intn(6) == 0 {
		o.MinFirstSeen = []int64{1, 1_710_000_000, 1_720_000_000, 1_730_000_000, 1_740_000_000}[rng.Intn(5)]
	}
	if rng.Intn(10) == 0 {
		switch rng.Intn(3) {
		case 0:
			o.Like = "999999999"
		default:
			o.Like = assets[rng.Intn(len(assets))].GameId
		}
	}
	o.Page = int64(1 + rng.Intn(3))
	if o.MinFirstSeen > 0 && rng.Intn(2) == 0 {
		// Only /new and /feed cap a page, and both are first-seen listings.
		o.Page = 1
		o.Limit = int64(1 + rng.Intn(80))
	}
	o.NoFacets = rng.Intn(4) == 0
	return o
}

func tagList(r Results) []models.Tag {
	if len(r.Tags) == 0 {
		return nil
	}
	return r.Tags
}

// sortKeys is the tuple an ordering sorts by, for comparing two orderings of
// assets that tie.
func sortKeys(r Results, sortKey string) []string {
	out := make([]string, len(r.Assets))
	for i, a := range r.Assets {
		usd, _ := a.PriceUSD(storedRates)
		switch sortKey {
		case models.SortTitle:
			out[i] = fmt.Sprintf("%s|%d", strings.ToLower(strings.TrimSpace(a.Title)), a.InvPopularity)
		case models.SortPrice:
			out[i] = fmt.Sprintf("%v|%d", usd, a.InvPopularity)
		case models.SortRecent:
			out[i] = fmt.Sprintf("%d|%d", a.RecencyRank(), a.InvPopularity)
		case models.SortNew:
			out[i] = fmt.Sprintf("%d|%d", a.FirstSeenUnix(), a.InvPopularity)
		default:
			out[i] = fmt.Sprint(a.InvPopularity)
		}
	}
	return out
}

// compareWithSearchIndex runs combinations random requests through Find (the
// engine, or browse) and through the search index directly, and compares what a
// visitor sees. With exact set the ids must match in order; otherwise the sort
// keys must (see parityAssets for why).
//
// normalize, when given, is applied to the options on the index side only: it
// stands for the adjustments Find makes before choosing a path, for a cache
// whose capabilities the generated one does not have.
func compareWithSearchIndex(t *testing.T, c *Cache, assets []models.Asset, seed int64, combinations int, exact bool, normalize ...func(*SearchOptions)) {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	var nonEmpty, withTags, sorted int
	for n := 0; n < combinations; n++ {
		opts := randomRequest(rng, assets)
		desc := fmt.Sprintf("#%d %+v", n, opts)

		// Find applies the normalization the handlers rely on (a recency sort
		// without ranks, a price band without converted prices); this cache has
		// both, so opts reach both sides unchanged.
		got, err := c.Find(opts)
		require.NoError(t, err, desc)
		indexOpts := c.resolvePriceRange(opts, c.cur.hasPriceBands)
		for _, n := range normalize {
			n(&indexOpts)
		}
		want, err := c.referenceSearch(indexOpts)
		require.NoError(t, err, desc)

		if exact {
			assert.Equal(t, ids(want), ids(got), desc)
		} else {
			assert.Equal(t, sortKeys(want, opts.resolvedSort()), sortKeys(got, opts.resolvedSort()), desc)
			assert.Len(t, got.Assets, len(want.Assets), desc)
		}
		assert.Equal(t, want.Total, got.Total, desc)
		assert.Equal(t, want.LikeTitle, got.LikeTitle, desc)
		if !opts.NoFacets {
			assert.Equal(t, tagList(want), tagList(got), "sidebar: "+desc)
			if len(got.Tags) > 0 {
				withTags++
			}
		}
		if len(got.Assets) > 0 {
			nonEmpty++
		}
		if opts.resolvedSort() != models.SortPopular {
			sorted++
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	// A parity test that mostly compared empty answers would prove nothing.
	assert.Greater(t, nonEmpty, combinations/3, "a good share of combinations must return assets")
	assert.Greater(t, withTags, combinations/4, "many combinations must compare a non-empty sidebar")
	assert.Greater(t, sorted, combinations/2, "most combinations must use a non-default sort")
	t.Logf("%d combinations, %d with assets, %d with a sidebar, %d sorted", combinations, nonEmpty, withTags, sorted)
}

// TestEngineMatchesSearchIndex is the parity test: 800 random filter
// combinations on a generated catalog, ids in order, totals, sidebar and all.
func TestEngineMatchesSearchIndex(t *testing.T) {
	assets := parityAssets(20261031, 3000, true)
	c := newLoadedCacheFromAssets(t, 36, assets)
	require.NotNil(t, c.cur.eng)
	compareWithSearchIndex(t, c, assets, 7, 800, true)
}

// TestEngineMatchesSearchIndexWithTies is the same on a catalog where
// popularity ties, as it does in real data: the order inside a tie is the
// index's own accident, so what must agree is the keys, the totals and the
// sidebar.
func TestEngineMatchesSearchIndexWithTies(t *testing.T) {
	assets := parityAssets(99, 3000, false)
	c := newLoadedCacheFromAssets(t, 36, assets)
	compareWithSearchIndex(t, c, assets, 13, 500, false)
}

// TestEngineMatchesSearchIndexUnfiltered walks every sort with no filter at all
// and several pages, the shapes served from the precomputed orderings.
func TestEngineMatchesSearchIndexUnfiltered(t *testing.T) {
	assets := parityAssets(11, 1500, true)
	c := newLoadedCacheFromAssets(t, 36, assets)
	for _, sortKey := range []string{"", models.SortPopular, models.SortTitle, models.SortPrice, models.SortRecent, models.SortNew} {
		for _, page := range []int64{1, 2, 7, 42, 43, 44} {
			for _, nofacets := range []bool{false, true} {
				opts := SearchOptions{Sort: sortKey, Page: page, NoFacets: nofacets}
				got, err := c.Find(opts)
				require.NoError(t, err)
				want, err := c.referenceSearch(opts)
				require.NoError(t, err)
				desc := fmt.Sprintf("%+v", opts)
				assert.Equal(t, ids(want), ids(got), desc)
				assert.Equal(t, want.Total, got.Total, desc)
				if !nofacets {
					assert.Equal(t, tagList(want), tagList(got), desc)
				}
			}
		}
	}
}

// TestEngineNewMatchesSearchIndex is /new as the handler asks for it.
func TestEngineNewMatchesSearchIndex(t *testing.T) {
	assets := parityAssets(5, 2000, true)
	c := newLoadedCacheFromAssets(t, 36, assets)
	opts := SearchOptions{MinFirstSeen: 1, Sort: models.SortNew, Limit: 72, Page: 1, NoFacets: true}
	got, err := c.Find(opts)
	require.NoError(t, err)
	want, err := c.referenceSearch(opts)
	require.NoError(t, err)
	assert.Len(t, got.Assets, 72)
	assert.Equal(t, ids(want), ids(got))
	assert.Equal(t, want.Total, got.Total)
}

func TestEngineHandlesPageNumberOverflow(t *testing.T) {
	c := newLoadedCache(t, 36)
	got, err := c.Find(SearchOptions{Tags: []string{"2d"}, Page: 1 << 62})
	require.NoError(t, err)
	assert.Empty(t, got.Assets)
	assert.EqualValues(t, 0, got.Total, "an out-of-range page is the empty page, as the index path gives")
}

// TestEngineMatchesSearchIndexWithoutPriceBands covers an index that carries no
// converted prices: Find drops the bounded bands rather than returning empty
// pages, and the engine must agree with the index asked the same question.
func TestEngineMatchesSearchIndexWithoutPriceBands(t *testing.T) {
	assets := parityAssets(41, 2000, true)
	c := newLoadedCacheFromAssets(t, 36, assets)
	c.cur.hasPriceBands = false
	compareWithSearchIndex(t, c, assets, 17, 400, true, func(o *SearchOptions) {
		if o.Price == models.PricingUnder5 || o.Price == models.PricingUnder20 {
			o.Price = ""
		}
	})
}

// TestEngineMatchesSearchIndexWithoutRecency covers a dataset with no recency
// ranks: a recency sort falls back to popularity on both paths.
func TestEngineMatchesSearchIndexWithoutRecency(t *testing.T) {
	assets := parityAssets(43, 2000, true)
	c := newLoadedCacheFromAssets(t, 36, assets)
	c.cur.hasRecency = false
	compareWithSearchIndex(t, c, assets, 19, 400, true, func(o *SearchOptions) {
		if o.Sort == models.SortRecent {
			o.Sort = models.SortPopular
		}
	})
}

// TestEngineMatchesSearchIndexWithAVocabularyLargerThanTheFacet checks the
// sidebar when more tags exist than the 200 the unfiltered facet keeps: which of
// the tied low-count tags make the cut, and the lift ranking over all of them.
func TestEngineMatchesSearchIndexWithAVocabularyLargerThanTheFacet(t *testing.T) {
	assets := parityAssetsVocab(47, 4000, true, 320)
	c := newLoadedCacheFromAssets(t, 36, assets)
	require.Greater(t, len(c.cur.tagCatalog), maxFacetTags, "the fixture must exceed the facet size")
	compareWithSearchIndex(t, c, assets, 23, 400, true)

	for _, sortKey := range []string{models.SortTitle, models.SortPrice, models.SortRecent} {
		opts := SearchOptions{Sort: sortKey, Page: 1}
		got, err := c.Find(opts)
		require.NoError(t, err)
		want, err := c.referenceSearch(opts)
		require.NoError(t, err)
		assert.Len(t, got.Tags, maxFacetTags)
		assert.Equal(t, want.Tags, got.Tags, "unfiltered "+sortKey)
	}
}

// TestEngineMatchesSearchIndexForLikeWithALimit is a similar-to request that is
// also capped, which no handler sends today but Find accepts.
func TestEngineMatchesSearchIndexForLikeWithALimit(t *testing.T) {
	assets := parityAssets(53, 2000, true)
	c := newLoadedCacheFromAssets(t, 36, assets)
	rng := rand.New(rand.NewSource(29))
	checked := 0
	for n := 0; n < 120; n++ {
		src := assets[rng.Intn(len(assets))]
		opts := SearchOptions{
			Like:     src.GameId,
			Limit:    int64(1 + rng.Intn(80)),
			Page:     1,
			NoFacets: rng.Intn(2) == 0,
			Sort:     []string{"", models.SortTitle, models.SortPrice, models.SortNew}[rng.Intn(4)],
		}
		if rng.Intn(3) == 0 {
			opts.Tags = []string{fmt.Sprintf("tag-%02d", rng.Intn(6))}
		}
		if rng.Intn(4) == 0 {
			opts.MinFirstSeen = 1
		}
		got, err := c.Find(opts)
		require.NoError(t, err)
		want, err := c.referenceSearch(opts)
		require.NoError(t, err)
		desc := fmt.Sprintf("%+v", opts)
		assert.Equal(t, ids(want), ids(got), desc)
		assert.Equal(t, want.Total, got.Total, desc)
		assert.Equal(t, want.LikeTitle, got.LikeTitle, desc)
		if !opts.NoFacets {
			assert.Equal(t, tagList(want), tagList(got), desc)
		}
		if len(got.Assets) > 0 {
			checked++
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	assert.Greater(t, checked, 60)
}

// TestPriceRangesMatchOnBothPaths holds a table of ranges to the in-memory
// engine and to the search index, with the answer each must give: free items,
// unreadable prices, exact boundaries in dollars and in other currencies, an
// open end on either side, swapped ends, and hostile text.
func TestPriceRangesMatchOnBothPaths(t *testing.T) {
	assets := []models.Asset{
		{GameId: "free", Title: "Free", InvPopularity: 1},
		{GameId: "p099", Title: "A", Price: "$0.99", InvPopularity: 2},
		{GameId: "p5", Title: "B", Price: "$5", InvPopularity: 3},
		{GameId: "p501", Title: "C", Price: "$5.01", InvPopularity: 4},
		{GameId: "p20", Title: "D", Price: "$20", InvPopularity: 5},
		{GameId: "e450", Title: "E", Price: "4.50€", InvPopularity: 6},
		{GameId: "g3", Title: "F", Price: "£3.00", InvPopularity: 7},
		{GameId: "y500", Title: "G", Price: "¥500", InvPopularity: 8},
		{GameId: "weird", Title: "H", Price: "weird", InvPopularity: 9},
		{GameId: "pwyw0", Title: "I", Price: "$0", PayWhatYouWant: true, InvPopularity: 10},
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	require.True(t, c.cur.hasPriceBands)

	cases := []struct {
		name          string
		min, max, cur string
		want          []string
	}{
		{"both ends, boundaries inclusive", "5", "20", "", []string{"p5", "p501", "p20"}},
		{"min only is and up, and excludes the unreadable", "5", "", "", []string{"p5", "p501", "p20"}},
		{"max only is up to, free included", "", "5", "", []string{"free", "p099", "p5", "e450", "g3", "y500", "pwyw0"}},
		{"max zero is only the free", "", "0", "", []string{"free", "pwyw0"}},
		{"min zero is no minimum", "0", "5", "", []string{"free", "p099", "p5", "e450", "g3", "y500", "pwyw0"}},
		{"min above zero leaves the free out", "0.5", "1", "", []string{"p099"}},
		{"swapped ends", "20", "5", "", []string{"p5", "p501", "p20"}},
		{"non-canonical spelling is the same range", "5.00", "20.0", "", []string{"p5", "p501", "p20"}},
		{"hostile ends are ignored", "-5", "1e3", "", []string{"free", "p099", "p5", "p501", "p20", "e450", "g3", "y500", "weird", "pwyw0"}},
		{"one hostile end leaves the other", "NaN", "5", "", []string{"free", "p099", "p5", "e450", "g3", "y500", "pwyw0"}},
		{"euros: an item at exactly the typed amount", "4.5", "4.5", "EUR", []string{"e450"}},
		{"pounds: an item at exactly the typed amount", "3", "3", "GBP", []string{"g3"}},
		{"yen has no cents", "500", "500", "JPY", []string{"y500"}},
		{"above everything", "1000", "", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := SearchOptions{MinPrice: tc.min, MaxPrice: tc.max, Currency: tc.cur, Page: 1}
			viaEngine, err := c.Find(opts)
			require.NoError(t, err)
			resolved := c.resolvePriceRange(opts, true)
			viaIndex, err := c.referenceSearch(resolved)
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.want, ids(viaEngine), "engine")
			assert.ElementsMatch(t, tc.want, ids(viaIndex), "index")
			assert.Equal(t, viaIndex.Total, viaEngine.Total)
		})
	}
}

func TestAPriceRangeReplacesAPresetAndDropsWithoutDollarPrices(t *testing.T) {
	assets := []models.Asset{
		{GameId: "a", Title: "A", Price: "$3", InvPopularity: 1},
		{GameId: "b", Title: "B", Price: "$30", InvPopularity: 2},
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	got, err := c.Find(SearchOptions{Price: models.PricingUnder5, MinPrice: "10", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, ids(got), "the range wins over the preset")

	c.cur.hasPriceBands = false
	got, err = c.Find(SearchOptions{MinPrice: "10", Page: 1})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"a", "b"}, ids(got), "an index with no dollar prices ignores the range, as it does the bands")
}

func TestPriceRangesAreSeparateEntriesInTheHitCache(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, []models.Asset{{GameId: "a", Title: "A", Price: "$3", InvPopularity: 1}})
	key := func(o SearchOptions) string { return hitKey(c.resolvePriceRange(o, true)) }

	assert.NotEqual(t, key(SearchOptions{}), key(SearchOptions{MinPrice: "5"}))
	assert.NotEqual(t, key(SearchOptions{MinPrice: "5"}), key(SearchOptions{MaxPrice: "5"}))
	assert.NotEqual(t, key(SearchOptions{MinPrice: "5"}), key(SearchOptions{MinPrice: "5", Currency: "EUR"}), "5 euros is not 5 dollars")
	assert.Equal(t, key(SearchOptions{MinPrice: "5"}), key(SearchOptions{MinPrice: "5.00", Currency: "bogus"}), "equal ranges share an entry")
	assert.Equal(t, key(SearchOptions{MinPrice: "5", MaxPrice: "20"}), key(SearchOptions{MinPrice: "20", MaxPrice: "5"}))
	assert.Equal(t, key(SearchOptions{}), key(SearchOptions{Currency: "EUR"}), "a currency alone changes nothing about the matches")
}
