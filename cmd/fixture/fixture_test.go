package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"itchgrep/internal/cache"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runInto(t *testing.T, o options) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	o.Dir = dir
	require.NoError(t, run(o))
	return dir
}

func small() options { return options{Assets: 300, Games: 120, Seed: 1, History: 6, Now: defaultNow} }

func TestTheSameFlagsWriteTheSameDataset(t *testing.T) {
	a := runInto(t, small())
	b := runInto(t, small())

	for _, name := range []string{
		storage.DataFileName, storage.FirstSeenFileName, storage.TagsFileName, storage.StatsFileName,
		storage.HistoryFileName, storage.TrafficFileName, storage.RatesFileName,
	} {
		wantBytes, err := os.ReadFile(filepath.Join(a, name))
		require.NoError(t, err, name)
		gotBytes, err := os.ReadFile(filepath.Join(b, name))
		require.NoError(t, err, name)
		assert.Equal(t, string(wantBytes), string(gotBytes), "%s differs between two runs with the same flags", name)
	}
}

func TestADifferentSeedChangesTheOrdinaryEntriesOnly(t *testing.T) {
	o := small()
	one := generate(o)
	o.Seed = 2
	two := generate(o)

	require.Equal(t, len(one), len(two))
	assert.Equal(t, one[0], two[0], "the worst cases do not depend on the seed")
	differ := 0
	for i := range one {
		if one[i].Title != two[i].Title {
			differ++
		}
	}
	assert.Greater(t, differ, 100, "the filler does")
}

func TestItWritesTheRequestedCountsThroughTheRealIndex(t *testing.T) {
	dir := runInto(t, small())

	all, err := storage.GetAssets()
	require.NoError(t, err)
	assets, games := 0, 0
	seen := map[string]bool{}
	for _, a := range all {
		require.False(t, seen[a.GameId], "duplicate id %s", a.GameId)
		seen[a.GameId] = true
		if a.KindOrAsset() == models.KindGames {
			games++
			assert.True(t, a.FirstSeen.IsZero(), "games never carry a FirstSeen")
		} else {
			assets++
		}
	}
	assert.Equal(t, 300, assets)
	assert.Equal(t, 120, games)

	idx, err := bleve.Open(filepath.Join(dir, storage.IndexDirName))
	require.NoError(t, err)
	defer idx.Close()
	count, err := idx.DocCount()
	require.NoError(t, err)
	assert.EqualValues(t, 420, count)
}

func TestTheWebserversCacheLoadsTheFixtureAndSearchesIt(t *testing.T) {
	runInto(t, small())
	c := cache.NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())

	res, err := c.Find(cache.SearchOptions{Query: "dungeon", Page: 1})
	require.NoError(t, err)
	assert.NotZero(t, res.Total)

	games, err := c.Find(cache.SearchOptions{Kind: models.KindGames, Page: 1})
	require.NoError(t, err)
	assert.EqualValues(t, 120, games.Total)

	arrivals, err := c.Find(cache.SearchOptions{MinFirstSeen: 1, Kind: models.KindAssets, Sort: models.SortNew, Limit: 50, Page: 1})
	require.NoError(t, err)
	assert.NotZero(t, arrivals.Total, "/new has arrivals to show")
}

func TestItWritesStatsHistoryAndTrafficSoStatsHasData(t *testing.T) {
	runInto(t, small())

	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.EqualValues(t, 300, stats.Indexed)
	assert.Greater(t, stats.Catalog, stats.Indexed)
	assert.EqualValues(t, 120, stats.GamesIndexed)
	assert.EqualValues(t, 1_900_000, stats.GamesCatalog)

	hist, err := storage.GetHistory()
	require.NoError(t, err)
	require.Len(t, hist, 6)
	for i := 1; i < len(hist); i++ {
		assert.True(t, hist[i].When.After(hist[i-1].When), "history is oldest first")
	}
	assert.Empty(t, hist[0].GamesStatus, "the early records predate games")
	assert.Equal(t, models.GamesStatusFresh, hist[len(hist)-1].GamesStatus)

	tr, err := storage.GetTraffic()
	require.NoError(t, err)
	assert.NotZero(t, tr.Total)
	busy := 0
	for _, d := range tr.Days {
		if d.Searches > 0 {
			busy++
		}
	}
	assert.Greater(t, busy, 60, "the searches chart has most of its 90 days filled")
}

func TestRunningTwiceIntoOneDirectoryDoesNotDoubleTheHistory(t *testing.T) {
	dir := runInto(t, small())
	t.Setenv("DATA_DIR", dir)
	require.NoError(t, run(small()))

	hist, err := storage.GetHistory()
	require.NoError(t, err)
	assert.Len(t, hist, 6)
}

func TestTheWorstCasesAreAllThere(t *testing.T) {
	all := generate(options{Assets: 200, Games: 50, Seed: 1, Now: defaultNow})
	byTitle := map[string]models.Asset{}
	for _, a := range all {
		byTitle[a.Title] = a
	}

	assert.Equal(t, 84, utf8.RuneCountInString(unbroken84))
	assert.NotContains(t, unbroken84, " ")
	assert.Contains(t, byTitle, unbroken84, "an 84-character unbroken title")
	assert.Equal(t, 64, len(tag64))
	assert.Contains(t, byTitle["Tag stress"].Tags, tag64, "a 64-character tag")

	for _, title := range []string{
		"حزمة أيقونات بكسل للألعاب", "אוסף אריחים לפיקסל ארט", "像素艺术地牢图块合集",
		"ピクセルアート ダンジョン タイルセット", "🎮🔥 Mega Pack 🚀✨ 👾", `<script>alert("xss")</script>`,
		"Cafe Tileset", "Café Tileset", "Cafè Tileset", "No description", "No thumbnail", "Zero tags", "Forty tags",
	} {
		assert.Contains(t, byTitle, title)
	}
	assert.Empty(t, byTitle["No description"].Description)
	assert.Empty(t, byTitle["No thumbnail"].ThumbUrl)
	assert.Empty(t, byTitle["Zero tags"].Tags)
	assert.Len(t, byTitle["Forty tags"].Tags, 40)

	huge := byTitle["Huge price"]
	m, ok := money.Parse(huge.Price)
	require.True(t, ok)
	assert.Greater(t, m.Amount(), 9e7, "a huge price")
	pwyw := byTitle["Pay what you want, minimum $0"]
	assert.True(t, pwyw.Free() && pwyw.PayWhatYouWant, "a $0 pay-what-you-want entry is free and tippable")

	authors := map[string]bool{}
	for _, title := range []string{"Cafe Tileset", "Café Tileset", "Cafè Tileset"} {
		authors[models.AuthorKey(byTitle[title].Author)] = true
	}
	assert.Len(t, authors, 3, "names that differ only by accents stay distinct author keys")

	hasGameWorst := false
	for _, a := range all {
		if a.KindOrAsset() == models.KindGames && strings.Contains(a.Title, "onerror") {
			hasGameWorst = true
		}
	}
	assert.True(t, hasGameWorst, "games get worst cases too")
}

func TestEveryCurrencyParsesAndOneDoesNot(t *testing.T) {
	all := generate(options{Assets: 200, Games: 0, Seed: 1, Now: defaultNow})
	currencies := map[string]bool{}
	for _, a := range all {
		if !strings.HasPrefix(a.Title, "Priced in ") {
			continue
		}
		m, ok := money.Parse(a.Price)
		require.True(t, ok, "%q should parse", a.Price)
		currencies[m.Currency] = true
	}
	for _, want := range []string{"USD", "EUR", "GBP", "JPY", "INR", "RUB", "KRW", "THB", "TRY", "ZAR", "CAD", "AUD", "NZD", "HKD", "TWD", "MXN", "BRL", "SGD", "CHF", "PLN", "CZK", "HUF", "RON", "SEK"} {
		assert.True(t, currencies[want], "no price in %s", want)
	}
	_, ok := money.Parse("¤12.00")
	assert.False(t, ok, "the unreadable price really is unreadable")
}

func TestThumbnailsStayInsideTheContentSecurityPolicy(t *testing.T) {
	all := generate(options{Assets: 2000, Games: 1000, Seed: 1, Now: defaultNow})
	remote, inline, none := 0, 0, 0
	for _, a := range all {
		switch {
		case a.ThumbUrl == "":
			none++
		case strings.HasPrefix(a.ThumbUrl, "https://img.itch.zone/"):
			remote++
		case strings.HasPrefix(a.ThumbUrl, "data:image/svg+xml,"):
			inline++
			assert.NotContains(t, a.ThumbUrl, "#", "a raw # would end the data URI")
		default:
			t.Fatalf("thumbnail %q is outside img-src 'self' https://img.itch.zone data:", a.ThumbUrl)
		}
	}
	assert.Greater(t, remote, inline, "most are real-shaped URLs that will fail to load, to exercise the placeholder")
	assert.NotZero(t, inline)
	assert.NotZero(t, none)
}

func TestTheDefaultsAreFiveThousandAssetsAndTwoThousandGames(t *testing.T) {
	all := generate(options{Assets: 5000, Games: 2000, Seed: 1, Now: defaultNow})
	assert.Len(t, all, 7000)
}

func TestArrivalsAreRecentAndMostOldStockIsUnstamped(t *testing.T) {
	all := generate(options{Assets: 2000, Games: 0, Seed: 1, Now: defaultNow})
	stamped := 0
	for _, a := range all {
		if a.FirstSeen.IsZero() {
			continue
		}
		stamped++
		assert.False(t, a.FirstSeen.After(defaultNow))
		assert.True(t, a.FirstSeen.After(defaultNow.Add(-61*24*time.Hour)))
	}
	assert.InDelta(t, 800, stamped, 120, "about 40% are recent arrivals")
}

func TestTagTailWidensTheVocabularyAndLeavesTheDefaultAlone(t *testing.T) {
	base := generate(options{Assets: 400, Games: 50, Seed: 3, Now: defaultNow})
	same := generate(options{Assets: 400, Games: 50, Seed: 3, Now: defaultNow, TagTail: 0})
	require.Equal(t, base, same)

	tail := generate(options{Assets: 400, Games: 50, Seed: 3, Now: defaultNow, TagTail: 500})
	again := generate(options{Assets: 400, Games: 50, Seed: 3, Now: defaultNow, TagTail: 500})
	require.Equal(t, tail, again, "deterministic")

	vocab := func(all []models.Asset) int {
		seen := map[string]bool{}
		for _, a := range all {
			for _, tag := range a.Tags {
				seen[tag] = true
			}
		}
		return len(seen)
	}
	assert.Greater(t, vocab(tail), 500)
	assert.Less(t, vocab(base), 200)
	for i := range base {
		assert.Equal(t, base[i].Title, tail[i].Title, "only the tags change")
	}
}

func TestGamesHaveTheRealDatasetsShape(t *testing.T) {
	all := generate(options{Assets: 50, Games: 4000, Seed: 5, Now: defaultNow})
	var games []models.Asset
	for _, a := range all {
		if a.Kind == models.KindGames {
			games = append(games, a)
		}
	}
	require.Len(t, games, 4000)

	one, none, genred := 0, 0, 0
	counts := map[string]int{}
	for _, g := range games[len(gameWorstCases()):] {
		switch len(g.Tags) {
		case 0:
			none++
		case 1:
			one++
		}
		if g.Genre != "" {
			genred++
		}
		for _, tag := range g.Tags {
			counts[tag]++
		}
	}
	ordinary := len(games) - len(gameWorstCases())
	assert.Greater(t, one*100/ordinary, 60, "most games carry a single tag, as 65,727 of 92,387 do")
	assert.Less(t, none*100/ordinary, 6)
	assert.InDelta(t, 88, genred*100/ordinary, 4, "about 88% of games carry a genre")

	cap := tagCap(4000)
	for tag, n := range counts {
		assert.LessOrEqual(t, n, cap, "%s is read for no more games than the cap", tag)
		assert.Less(t, n*100/ordinary, 3, "no game tag comes near one percent of the games: the shape that hid the empty Games block")
	}
	assert.Greater(t, len(counts), 300, "the long tail is in use too")
}

func TestTheFixtureWritesGenresAsTagsAndItchsTotalsAsCounts(t *testing.T) {
	dir := runInto(t, options{Assets: 40, Games: 3000, Seed: 5, History: 4, Now: defaultNow})
	t.Setenv("DATA_DIR", dir)

	assets, err := storage.GetAssets()
	require.NoError(t, err)
	for _, a := range assets {
		if slug, ok := models.GenreSlug(a.Genre); ok && a.Kind == models.KindGames {
			assert.Contains(t, a.Tags, slug, a.Title)
		}
	}
	tags, _, err := storage.GetTags()
	require.NoError(t, err)
	totals := map[string]int64{}
	for _, tag := range tags {
		if tag.Catalog == models.KindGames {
			totals[tag.Slug] = tag.Count
		}
	}
	assert.EqualValues(t, 480811, totals["no-ai"], "a game tag's count in tags.json is itch.io's total, as in the real file")
}

func TestLegacyWritesTheDataOfASiteThatNeverHadAGamesPhase(t *testing.T) {
	o := small()
	o.Legacy = true
	dir := runInto(t, o)
	t.Setenv("DATA_DIR", dir)

	all, err := storage.GetAssets()
	require.NoError(t, err)
	assert.Len(t, all, 300)
	for _, a := range all {
		assert.Empty(t, a.Kind)
		assert.Empty(t, a.Genre)
	}
	hist, err := storage.GetHistory()
	require.NoError(t, err)
	for _, h := range hist {
		assert.Empty(t, h.GamesStatus)
	}
	stats, err := storage.GetStats()
	require.NoError(t, err)
	assert.Zero(t, stats.GamesIndexed)

	c := cache.NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.RefreshDataCache())
	assert.False(t, c.HasKind(), "an index from before games has no Kind field")
	assert.False(t, c.HasGames())
}
