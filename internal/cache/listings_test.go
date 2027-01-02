package cache

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"itchgrep/internal/listings"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listingAssets is a list that uses every column listings.dat holds and the cases
// that tempt a second loader into disagreeing with the first: titles that differ
// only in case or spacing, authors written two ways, ties in popularity, tags
// that repeat across kinds, no tags at all, prices in two currencies, pay what
// you want, ranks in the newest view for some, arrival times in more than one
// zone, and text that JSON escapes.
func listingAssets(n int) []models.Asset {
	zone := time.FixedZone("west", -7*3600)
	out := make([]models.Asset, 0, n)
	for i := 0; i < n; i++ {
		a := models.Asset{
			GameId:        fmt.Sprint(3_000_000 + (i*7919)%100_003),
			Title:         fmt.Sprintf("Title %d", i%53),
			Author:        []string{"Ana", " ana ", "Bo Bo", "cy", ""}[i%5],
			Description:   fmt.Sprintf("<b>%d</b> & \"quoted\" \u2028 line", i),
			Link:          fmt.Sprintf("https://x.itch.io/%d", i),
			ThumbUrl:      fmt.Sprintf("https://img.itch.zone/%d.png", i),
			Tags:          []string{"2d", fmt.Sprintf("tag-%d", i%17), fmt.Sprintf("tag-b%d", i%5)}[:1+i%3],
			InvPopularity: int64(i/4 + 1),
		}
		switch i % 6 {
		case 0:
			a.Price = "$3.00"
		case 1:
			a.Price = "9.97€"
			a.PayWhatYouWant = true
		case 2:
			a.Price = "12 foo"
		}
		if i%2 == 0 {
			a.Kind, a.Genre = models.KindGames, []string{"Action", "Puzzle", "Visual Novel", "", "Unknown"}[i%5]
		}
		if i%9 == 0 {
			a.InvRecency = int64(i%40 + 1)
		}
		switch i % 4 {
		case 1:
			a.FirstSeen = time.Unix(int64(1_700_000_000+i*3600), 0).UTC()
		case 2:
			a.FirstSeen = time.Unix(int64(1_700_000_000+i*3600), 0).In(zone)
		}
		if i%11 == 0 {
			a.Tags = nil
		}
		out = append(out, a)
	}
	return out
}

// publishListings publishes assets the way the dataservice does (the index, then
// assets.json) into a fresh data directory.
func publishListings(t *testing.T, assets []models.Asset) {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	_, err := storage.BuildIndex(assets, storedRates)
	require.NoError(t, err)
	require.NoError(t, storage.PublishIndex())
	require.NoError(t, storage.PutAssets(assets))
}

func refreshed(t *testing.T) *Cache {
	t.Helper()
	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	return c
}

// bothLoads loads one published dataset twice: from listings.dat, and, with
// that file moved aside, from assets.json.
func bothLoads(t *testing.T, assets []models.Asset) (fromFile, fromJSON *Cache) {
	t.Helper()
	publishListings(t, assets)
	fromFile = refreshed(t)
	_, isFile := fromFile.current().src.(*listings.File)
	require.True(t, isFile, "the first load reads listings.dat")

	aside := filepath.Join(storage.IndexPath(), listings.FileName)
	require.NoError(t, os.Rename(aside, aside+".aside"))
	fromJSON = refreshed(t)
	_, isMem := fromJSON.current().src.(*memList)
	require.True(t, isMem, "the second load reads assets.json")
	return fromFile, fromJSON
}

// sameJSON fails with the place two encodings first differ, not the two whole
// pages.
func sameJSON(t *testing.T, want, got string, msg string, args ...any) {
	t.Helper()
	if want == got {
		return
	}
	i := 0
	for i < len(want) && i < len(got) && want[i] == got[i] {
		i++
	}
	window := func(s string) string { return s[max(0, i-120):min(len(s), i+120)] }
	require.Failf(t, "the two answers differ", "%s\nfirst difference at byte %d\nwant ...%s...\ngot  ...%s...", fmt.Sprintf(msg, args...), i, window(want), window(got))
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func TestTheEngineAndTheDocumentMapAreTheSameWhicheverFileTheListingsComeFrom(t *testing.T) {
	file, mem := bothLoads(t, listingAssets(900))
	a, b := file.current(), mem.current()

	assert.Equal(t, a.src.Len(), b.src.Len())
	for p := 0; p < a.src.Len(); p++ {
		require.Equal(t, a.src.ID(p), b.src.ID(p), "position %d", p)
	}
	ea, eb := a.eng, b.eng
	assert.Equal(t, eb.n, ea.n)
	assert.Equal(t, eb.firstSeen, ea.firstSeen)
	assert.Equal(t, eb.usd, ea.usd)
	assert.Equal(t, eb.free, ea.free)
	assert.Equal(t, eb.kindNo, ea.kindNo)
	assert.Equal(t, eb.games, ea.games)
	assert.Equal(t, eb.assets, ea.assets)
	assert.Equal(t, eb.ranked, ea.ranked)
	assert.Equal(t, eb.tagSlugs, ea.tagSlugs)
	assert.Equal(t, eb.tagIDs, ea.tagIDs)
	assert.Equal(t, eb.tagOff, ea.tagOff)
	assert.Equal(t, eb.tagList, ea.tagList)
	for p := 0; p < a.src.Len(); p++ {
		name := models.AuthorKey(mustAt(t, a, p).Author)
		assert.Equal(t, eb.authorID(name), eb.authorOf[p])
		assert.Equal(t, ea.authorID(name), ea.authorOf[p], "each engine knows an author by its own key")
	}
	for _, name := range []string{"ana", "bo bo", "cy", "nobody"} {
		assert.Equal(t, eb.authorOf[0] == eb.authorID(name), ea.authorOf[0] == ea.authorID(name))
	}
	assert.Equal(t, eb.tagWeight, ea.tagWeight)
	assert.Equal(t, eb.norm, ea.norm)
	assert.Equal(t, eb.orders, ea.orders, "every ordering")
	assert.Equal(t, eb.groups, ea.groups, "and its ties")
	assert.Equal(t, b.docs.pos, a.docs.pos)
	assert.Equal(t, b.docs.rank, a.docs.rank)
	assert.Equal(t, b.tagCatalog, a.tagCatalog)
	assert.Equal(t, b.kindCatalog, a.kindCatalog)
	assert.Equal(t, b.tagCounts, a.tagCounts)
	assert.Equal(t, b.hasRecency, a.hasRecency)
	assert.Equal(t, b.hasGames, a.hasGames)
}

func TestEveryListingReadsBackTheSameFromTheFileAndFromAssetsJSON(t *testing.T) {
	file, mem := bothLoads(t, listingAssets(900))
	a, b := file.current(), mem.current()
	all := make([]int32, a.src.Len())
	for i := range all {
		all[i] = int32(i)
	}

	got, err := a.src.Get(all)
	require.NoError(t, err)
	want, err := b.src.Get(all)
	require.NoError(t, err)

	for i := range want {
		require.Equal(t, asJSON(t, want[i]), asJSON(t, got[i]), "listing %d, every field", i)
		assert.Equal(t, want[i].Tags == nil, got[i].Tags == nil, "listing %d: no tags is not an empty list", i)
		assert.True(t, want[i].FirstSeen.Equal(got[i].FirstSeen), "listing %d", i)
	}
	for _, id := range []string{got[0].GameId, got[len(got)-1].GameId, "0", "nope", "03000001", " 3000001", ""} {
		pa, oka := a.src.Pos(id)
		pb, okb := b.src.Pos(id)
		assert.Equal(t, okb, oka, "id %q", id)
		assert.Equal(t, pb, pa, "id %q", id)
	}
}

func TestEveryKindOfRequestAnswersTheSameFromTheFileAndFromAssetsJSON(t *testing.T) {
	file, mem := bothLoads(t, listingAssets(900))
	likeID := file.current().src.ID(40)

	var requests []SearchOptions
	for _, sort := range []string{"", models.SortPopular, models.SortTitle, models.SortPrice, models.SortRecent, models.SortNew} {
		for _, kind := range []string{"", models.KindGames, models.KindAssets} {
			for _, price := range []string{"", models.PricingFree, models.PricingPaid, models.PricingUnder5, models.PricingUnder20} {
				for _, page := range []int64{1, 2, 25, 26} {
					requests = append(requests, SearchOptions{Sort: sort, Kind: kind, Price: price, Page: page, WantCatalogs: page == 1})
				}
			}
		}
	}
	requests = append(requests,
		SearchOptions{Tags: []string{"2d"}, Page: 1},
		SearchOptions{Tags: []string{"2d", "tag-3"}, Page: 1, Sort: models.SortTitle},
		SearchOptions{Tags: []string{"tag-4"}, ExcludeTags: []string{"2d"}, Page: 2, Sort: models.SortPrice},
		SearchOptions{Tags: []string{"no-such-tag"}, Page: 1},
		SearchOptions{Author: "ana", Page: 1},
		SearchOptions{Author: "  ANA ", Page: 1, Sort: models.SortNew},
		SearchOptions{Author: "bo bo", Kind: models.KindGames, Page: 1},
		SearchOptions{Author: "nobody", Page: 1},
		SearchOptions{MinFirstSeen: 1_700_100_000, Page: 1, Sort: models.SortNew},
		SearchOptions{MinFirstSeen: 1_700_100_000, Tags: []string{"2d"}, Page: 1, WantCatalogs: true},
		SearchOptions{Like: likeID, Page: 1},
		SearchOptions{Like: likeID, Page: 1, Sort: models.SortSimilar, Kind: models.KindGames},
		SearchOptions{Like: likeID, Page: 2, Sort: models.SortTitle, WantCatalogs: true},
		SearchOptions{Like: "nope", Page: 1},
		SearchOptions{Query: "title", Page: 1},
		SearchOptions{Query: "title 7", Page: 1, Sort: models.SortTitle, WantCatalogs: true},
		SearchOptions{Query: "title", Page: 2, Sort: models.SortPrice, Kind: models.KindGames},
		SearchOptions{Query: "title", Like: likeID, Page: 1},
		SearchOptions{Query: "quoted", Tags: []string{"2d"}, Page: 1, Sort: models.SortNew},
		SearchOptions{Query: "nothing matches this", Page: 1},
	)

	for _, opts := range requests {
		want, werr := mem.Find(opts)
		got, gerr := file.Find(opts)
		require.Equal(t, werr, gerr, "%+v", opts)
		sameJSON(t, asJSON(t, want), asJSON(t, got), "%+v", opts)
	}
	for _, kind := range []string{"", models.KindGames, models.KindAssets} {
		opts := SearchOptions{Kind: kind, Page: 1}
		want, werr := mem.TagCounts(opts)
		got, gerr := file.TagCounts(opts)
		require.Equal(t, werr, gerr)
		assert.Equal(t, want, got, "the sidebar for kind %q", kind)
	}
}

func TestAHitOnTheLastPageAndOnePastItAnswerTheSame(t *testing.T) {
	file, mem := bothLoads(t, listingAssets(100))
	for _, page := range []int64{3, 4, 5, 1000000} {
		want, _ := mem.Find(SearchOptions{Page: page})
		got, _ := file.Find(SearchOptions{Page: page})
		sameJSON(t, asJSON(t, want), asJSON(t, got), "page %d", page)
	}
}

// damage overwrites the byte at offset of the published listings.dat with its
// complement, once published, before any cache has opened it.
func damageListings(t *testing.T, offset int64) {
	t.Helper()
	path := filepath.Join(storage.IndexPath(), listings.FileName)
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	b[offset] ^= 0xff
	require.NoError(t, os.WriteFile(path, b, 0o644))
}

func TestADamagedListingsFileIsLoggedAndTheDatasetLoadsFromAssetsJSON(t *testing.T) {
	assets := listingAssets(300)
	publishListings(t, assets)
	want, err := refreshed(t).Find(SearchOptions{Page: 2, Sort: models.SortTitle})
	require.NoError(t, err)
	path := filepath.Join(storage.IndexPath(), listings.FileName)
	info, err := os.Stat(path)
	require.NoError(t, err)

	for name, damageIt := range map[string]func(){
		"a byte in the header":  func() { damageListings(t, 20) },
		"a byte in the columns": func() { damageListings(t, 400) },
		"truncated":             func() { require.NoError(t, os.Truncate(path, info.Size()/2)) },
		"empty":                 func() { require.NoError(t, os.Truncate(path, 0)) },
		"not a listings file":   func() { require.NoError(t, os.WriteFile(path, []byte("hello"), 0o644)) },
		"a newer format": func() {
			b, _ := os.ReadFile(path)
			b[8] = listings.Version + 1
			require.NoError(t, os.WriteFile(path, b, 0o644))
		},
		"missing":                  func() { require.NoError(t, os.Remove(path)) },
		"a directory in its place": func() { require.NoError(t, os.Remove(path)); require.NoError(t, os.Mkdir(path, 0o755)) },
	} {
		t.Run(name, func(t *testing.T) {
			publishListings(t, assets)
			path = filepath.Join(storage.IndexPath(), listings.FileName)
			damageIt()

			c := refreshed(t)

			_, isMem := c.current().src.(*memList)
			assert.True(t, isMem, "assets.json is read instead")
			got, err := c.Find(SearchOptions{Page: 2, Sort: models.SortTitle})
			require.NoError(t, err)
			// Each publish stamps assets.json with its own time.
			want.Dataset, got.Dataset = DatasetInfo{}, DatasetInfo{}
			sameJSON(t, asJSON(t, want), asJSON(t, got), "after %s", name)
		})
	}
}

func TestAListingsFileWithAnotherCountThanTheIndexIsNotUsed(t *testing.T) {
	assets := listingAssets(300)
	publishListings(t, assets)
	// A listings.dat of other data, as if the files had been mixed up by hand.
	other := filepath.Join(t.TempDir(), listings.FileName)
	short := listingAssets(299)
	sorted := make([]models.Asset, len(short))
	copy(sorted, short)
	build, _, err := storage.ReadListingsBuild(storage.IndexPath())
	require.NoError(t, err)
	require.NoError(t, listings.Write(other, len(sorted), func(i int) *models.Asset { return &sorted[i] }, storedRates, build))
	b, err := os.ReadFile(other)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(storage.IndexPath(), listings.FileName), b, 0o644))

	c := refreshed(t)

	_, isMem := c.current().src.(*memList)
	assert.True(t, isMem, "the 299 listings are not the index's 300 documents, though the build id is the index's")
	assert.EqualValues(t, 300, c.current().src.Len())
}

func TestAListingThatFailsItsChecksumIsLeftOutOfTheOnePageThatShowsIt(t *testing.T) {
	assets := listingAssets(300)
	publishListings(t, assets)
	c := refreshed(t)
	d := c.current()
	f := d.src.(*listings.File)
	_, err := f.Get([]int32{0, 1, 2})
	require.NoError(t, err)

	// A byte of listing 100's text, in the records at the end of the file.
	path := filepath.Join(storage.IndexPath(), listings.FileName)
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	b[f.RecordOffset(100)+12] ^= 0xff
	require.NoError(t, os.WriteFile(path, b, 0o644))

	got, err := f.Get([]int32{99, 100, 101})
	require.NoError(t, err)
	assert.Len(t, got, 2, "the damaged listing is left out")
	for p := 0; p < 300; p++ {
		got, err := f.Get([]int32{int32(p)})
		require.NoError(t, err)
		assert.Equal(t, p != 100, len(got) == 1, "only the damaged listing is missing")
	}

	// The page with the damaged listing is answered without it, and the count
	// still says what the index holds.
	page, err := c.Find(SearchOptions{Page: 3})
	require.NoError(t, err)
	assert.EqualValues(t, 300, page.Total)
	assert.Len(t, page.Assets, 35, "the 36th is left out")
}

func TestARequestStillReadingTheOldFileKeepsReadingItAcrossASwap(t *testing.T) {
	assets := listingAssets(300)
	publishListings(t, assets)
	c := refreshed(t)

	v, done := c.view()
	before, err := v.src.Range(0, 36)
	require.NoError(t, err)

	renamed := listingAssets(300)
	for i := range renamed {
		renamed[i].Title = "Renamed " + renamed[i].Title
	}
	_, err = storage.BuildIndex(renamed, storedRates)
	require.NoError(t, err)
	require.NoError(t, storage.PublishIndex())
	require.NoError(t, storage.PutAssets(renamed))
	touchAssets(t, time.Now().Add(time.Minute))
	require.NoError(t, c.RefreshDataCache())

	after, err := c.Find(SearchOptions{Page: 1})
	require.NoError(t, err)
	assert.Contains(t, after.Assets[0].Title, "Renamed", "new requests see the new data")
	again, err := v.src.Range(0, 36)
	require.NoError(t, err, "the file the old view holds is still open and still the old one")
	assert.Equal(t, asJSON(t, before), asJSON(t, again))
	assert.NotContains(t, again[0].Title, "Renamed")

	done()
	require.NoError(t, c.Close())
}

func TestARepublishOfTheSameIndexKeepsTheOpenListings(t *testing.T) {
	assets := listingAssets(300)
	publishListings(t, assets)
	c := refreshed(t)
	before := c.current()

	require.NoError(t, storage.PutAssets(assets))
	touchAssets(t, time.Now().Add(time.Minute))
	require.NoError(t, c.RefreshDataCache())

	after := c.current()
	assert.NotSame(t, before, after)
	assert.Same(t, before.src, after.src, "the index is the same directory, and listings.dat is part of it")
	got, err := c.Find(SearchOptions{Page: 1})
	require.NoError(t, err)
	assert.Len(t, got.Assets, 36)
}

func mustAt(t *testing.T, d *dataset, p int) models.Asset {
	t.Helper()
	a, err := d.at(p)
	require.NoError(t, err)
	return a
}
