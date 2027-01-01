package web

import (
	"encoding/xml"
	"net/http"
	"testing"
	"time"

	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func scopeFeedRouter(t *testing.T, assets []models.Asset) *chi.Mux {
	t.Helper()
	h := NewHandler(loadedCacheOf(t, assets), 0, nil)
	r := chi.NewRouter()
	r.Get("/feed", h.HandleFeed)
	return r
}

func scopeFeed(t *testing.T, r *chi.Mux, target string) atomFeedXML {
	t.Helper()
	w := get(t, r, target)
	require.Equal(t, http.StatusOK, w.Code, target)
	var feed atomFeedXML
	require.NoError(t, xml.Unmarshal(w.Body.Bytes(), &feed), target)
	return feed
}

func entryIDs(f atomFeedXML) []string {
	var ids []string
	for _, e := range f.Entries {
		ids = append(ids, e.ID)
	}
	return ids
}

func mixedAssets() []models.Asset {
	return []models.Asset{
		{GameId: "a1", Title: "Fresh Tileset", Author: "ana", Link: "https://ana.itch.io/a", Tags: []string{"pixel-art"}, InvPopularity: 1, FirstSeen: time.Unix(1_700_000_100, 0)},
		{GameId: "g1", Title: "Stamped Game", Author: "bo", Link: "https://bo.itch.io/g", Kind: models.KindGames, Tags: []string{"pixel-art"}, InvPopularity: 2, FirstSeen: time.Unix(1_700_000_200, 0)},
		{GameId: "g2", Title: "Plain Game", Author: "cy", Link: "https://cy.itch.io/g", Kind: models.KindGames, Tags: []string{"pixel-art"}, InvPopularity: 3},
		{GameId: "g3", Title: "Other Game", Author: "di", Link: "https://di.itch.io/g", Kind: models.KindGames, Tags: []string{"music"}, InvPopularity: 4},
		{GameId: "g4", Title: "Lewd Game", Author: "ed", Link: "https://ed.itch.io/g", Kind: models.KindGames, Tags: []string{"pixel-art", "hentai"}, InvPopularity: 5},
	}
}

// datedAssets is mixedAssets with a known date on most listings, one of them in
// a more category, and platforms on two of them. g3 has no date.
func datedAssets() []models.Asset {
	all := mixedAssets()
	days := map[string]int{"a1": 20000, "g1": 20100, "g2": 19000, "g4": 19500}
	for i := range all {
		all[i].Dated = days[all[i].GameId]
	}
	all[0].Platforms = []string{"linux"}
	all[2].Platforms = []string{"linux", "windows"}
	all[1].Platforms = []string{"windows"}
	return append(all, models.Asset{GameId: "t1", Title: "A Tool", Author: "fy", Link: "https://fy.itch.io/t", Kind: models.KindTools, Tags: []string{"pixel-art"}, InvPopularity: 6, Dated: 20200, Platforms: []string{"linux"}})
}

// dayTime is how a feed dates a listing that has a day and is not a game asset:
// the end of that day, the key the cache orders the feed by.
func dayTime(day int) string {
	return time.Unix(int64(day)*86400+23*3600+59*60, 0).UTC().Format(time.RFC3339)
}

func TestFeedCoversAllListsEveryKindNewestFirstByTheirOwnDate(t *testing.T) {
	r := scopeFeedRouter(t, datedAssets())
	feed := scopeFeed(t, r, "/feed?covers=all")

	assert.Equal(t, []string{"https://fy.itch.io/t", "https://bo.itch.io/g", "https://ana.itch.io/a", "https://cy.itch.io/g"}, entryIDs(feed),
		"only listings with a known date, newest first; the undated and the explicit are left out")
	assert.Equal(t, "https://itchgrep.com/feed?covers=all", feed.ID)
	assert.Equal(t, dayTime(20200), feed.Updated)
	for i, day := range []int{20200, 20100, 0, 19000} {
		if day == 0 {
			assert.Equal(t, time.Unix(1_700_000_100, 0).UTC().Format(time.RFC3339), feed.Entries[i].Updated, "a game asset is dated by when it was first seen, whatever its Dated")
			continue
		}
		assert.Equal(t, dayTime(day), feed.Entries[i].Updated, "each entry has its own listing's date, not its first-seen date or a fixed one")
	}
}

func TestAScopedFeedNeverHoldsAnUndatedListing(t *testing.T) {
	assets := datedAssets()
	dated := map[string]bool{}
	for _, a := range assets {
		if a.Dated > 0 {
			dated[a.Link] = true
		}
	}
	r := scopeFeedRouter(t, assets)
	for _, s := range models.FeedScopes {
		for _, extra := range []string{"", "&tags=pixel-art", "&q=game"} {
			feed := scopeFeed(t, r, "/feed?covers="+s.Value+extra)
			for _, e := range feed.Entries {
				assert.True(t, dated[e.ID], "%s%s holds %s, which has no date", s.Value, extra, e.ID)
				assert.NotContains(t, e.Updated, "1970")
			}
		}
	}
	assert.NotContains(t, entryIDs(scopeFeed(t, r, "/feed?covers=all")), "https://di.itch.io/g")
}

func TestFeedCoversEachKindListsOnlyItsOwn(t *testing.T) {
	r := scopeFeedRouter(t, datedAssets())

	games := scopeFeed(t, r, "/feed?covers=games")
	assert.Equal(t, []string{"https://bo.itch.io/g", "https://cy.itch.io/g"}, entryIDs(games))

	assets := scopeFeed(t, r, "/feed?covers=assets")
	assert.Equal(t, []string{"https://ana.itch.io/a"}, entryIDs(assets))
	assert.Equal(t, time.Unix(1_700_000_100, 0).UTC().Format(time.RFC3339), assets.Entries[0].Updated, "an asset is dated by when it was first seen, not by a day")

	tools := scopeFeed(t, r, "/feed?covers=tools")
	assert.Equal(t, []string{"https://fy.itch.io/t"}, entryIDs(tools))

	books := scopeFeed(t, r, "/feed?covers=books")
	assert.Empty(t, books.Entries, "a category with no listing is an empty feed, and a valid one")
}

func TestFeedFollowsTheSearchAndHidesExplicitUnlessSearchedFor(t *testing.T) {
	r := scopeFeedRouter(t, datedAssets())

	tagged := scopeFeed(t, r, "/feed?covers=all&tags=pixel-art")
	assert.Equal(t, []string{"https://fy.itch.io/t", "https://bo.itch.io/g", "https://ana.itch.io/a", "https://cy.itch.io/g"}, entryIDs(tagged))

	hidden := scopeFeed(t, r, "/feed?covers=games&not=music")
	assert.Equal(t, []string{"https://bo.itch.io/g", "https://cy.itch.io/g"}, entryIDs(hidden))

	explicit := scopeFeed(t, r, "/feed?covers=all&tags=hentai")
	assert.Equal(t, []string{"https://ed.itch.io/g"}, entryIDs(explicit), "a search for an explicit tag shows them, as the site does")
}

func TestADetailFilterInAFeedAddressNarrowsIt(t *testing.T) {
	r := scopeFeedRouter(t, datedAssets())

	all := scopeFeed(t, r, "/feed?covers=all")
	linux := scopeFeed(t, r, "/feed?covers=all&platform=linux")
	assert.Equal(t, []string{"https://fy.itch.io/t", "https://ana.itch.io/a", "https://cy.itch.io/g"}, entryIDs(linux))
	assert.Less(t, len(linux.Entries), len(all.Entries))
	assert.Equal(t, "https://itchgrep.com/feed?covers=all&platform=linux", linux.ID)
	assert.Contains(t, linux.Title, "inux", "the title names the choice")

	windows := scopeFeed(t, r, "/feed?covers=games&platform=windows")
	assert.Equal(t, []string{"https://bo.itch.io/g", "https://cy.itch.io/g"}, entryIDs(windows))

	none := scopeFeed(t, r, "/feed?covers=all&platform=linux&engine=nope")
	assert.Empty(t, none.Entries, "a choice the data does not have matches nothing")

	original := scopeFeed(t, r, "/feed?platform=windows")
	assert.Empty(t, original.Entries, "an original address takes the filter too, over assets: the one asset has linux only")
}

func TestAScopedFeedWithAnEngineOrLicenseNothingHasIsAValidEmptyFeed(t *testing.T) {
	r := scopeFeedRouter(t, datedAssets())
	for _, target := range []string{
		"/feed?covers=all&engine=no-such-engine",
		"/feed?covers=games&license=no-such-license",
		"/feed?covers=all&engine=no-such-engine&license=no-such-license",
		"/feed?covers=all&q=pixel&license=no-such-license",
		"/feed?covers=tools&q=pixel&engine=no-such-engine",
	} {
		feed := scopeFeed(t, r, target)
		assert.Empty(t, feed.Entries, target)
		assert.NotEmpty(t, feed.Title, target)
		assert.NotEmpty(t, feed.Updated, target)
		assert.NotContains(t, feed.Updated, "1970", target)
	}
	assert.NotEmpty(t, scopeFeed(t, r, "/feed?covers=all&q=pixel").Entries, "the same search without the choice still lists")
}

func TestFeedAddressesWithoutCoversKeepReturningAssetsOnly(t *testing.T) {
	for name, data := range map[string][]models.Asset{"mixed": mixedAssets(), "dated": datedAssets()} {
		r := scopeFeedRouter(t, data)
		want := []string{"https://ana.itch.io/a"}

		for _, target := range []string{"/feed", "/feed?kind=games", "/feed?kind=assets", "/feed?covers=nonsense", "/feed?covers="} {
			feed := scopeFeed(t, r, target)
			assert.Equal(t, want, entryIDs(feed), name+" "+target)
			assert.Equal(t, time.Unix(1_700_000_100, 0).UTC().Format(time.RFC3339), feed.Entries[0].Updated, "an original feed is dated by first-seen, as before")
			assert.Equal(t, "itchgrep — New Assets", scopeFeed(t, r, "/feed").Title)
		}
		assert.Equal(t, "https://itchgrep.com/feed?kind=games", scopeFeed(t, r, "/feed?kind=games").ID,
			"an old address keeps the id it always had, so readers do not see a new feed")
	}
}

func TestAScopedFeedWithNoDatesAnywhereIsStillValid(t *testing.T) {
	r := scopeFeedRouter(t, mixedAssets())

	all := scopeFeed(t, r, "/feed?covers=all")
	assert.Equal(t, []string{"https://ana.itch.io/a"}, entryIDs(all), "falls back to what the original feed gives for assets")
	assert.Equal(t, time.Unix(1_700_000_100, 0).UTC().Format(time.RFC3339), all.Entries[0].Updated)
	assert.Equal(t, "https://itchgrep.com/feed?covers=all", all.ID)

	assert.Equal(t, []string{"https://ana.itch.io/a"}, entryIDs(scopeFeed(t, r, "/feed?covers=assets")))

	for _, scope := range []string{"games", "tools", "books"} {
		feed := scopeFeed(t, r, "/feed?covers="+scope)
		assert.Empty(t, feed.Entries, scope)
		assert.NotEmpty(t, feed.Updated, scope)
		assert.NotContains(t, feed.Updated, "1970", scope)
	}
}

// firstSeenAssets is data where the games have a date and the game assets have
// none, which is what a publish gives: a date comes only from a scanned page.
// a4 is explicit and a3 has never been seen.
func firstSeenAssets() []models.Asset {
	return []models.Asset{
		{GameId: "a1", Title: "Older Tileset", Author: "ana", Link: "https://ana.itch.io/a1", Tags: []string{"pixel-art"}, InvPopularity: 1, FirstSeen: time.Unix(1_700_000_100, 0)},
		{GameId: "a2", Title: "Newer Tileset", Author: "bo", Link: "https://bo.itch.io/a2", Tags: []string{"pixel-art"}, InvPopularity: 2, FirstSeen: time.Unix(1_700_100_000, 0)},
		{GameId: "a3", Title: "Unseen Tileset", Author: "cy", Link: "https://cy.itch.io/a3", Tags: []string{"pixel-art"}, InvPopularity: 3},
		{GameId: "a4", Title: "Lewd Tileset", Author: "di", Link: "https://di.itch.io/a4", Tags: []string{"hentai"}, InvPopularity: 4, FirstSeen: time.Unix(1_700_200_000, 0)},
		{GameId: "g1", Title: "New Game", Author: "ed", Link: "https://ed.itch.io/g1", Kind: models.KindGames, InvPopularity: 5, Dated: 20100, FirstSeen: time.Unix(1_600_000_000, 0)},
		{GameId: "g2", Title: "Old Game", Author: "fy", Link: "https://fy.itch.io/g2", Kind: models.KindGames, InvPopularity: 6, Dated: 19000},
		{GameId: "g3", Title: "Undated Game", Author: "gu", Link: "https://gu.itch.io/g3", Kind: models.KindGames, InvPopularity: 7, FirstSeen: time.Unix(1_700_300_000, 0)},
	}
}

func TestFeedCoversAssetsDatesAssetsByWhenTheyWereFirstSeen(t *testing.T) {
	r := scopeFeedRouter(t, firstSeenAssets())

	feed := scopeFeed(t, r, "/feed?covers=assets")
	assert.Equal(t, []string{"https://bo.itch.io/a2", "https://ana.itch.io/a1"}, entryIDs(feed),
		"newest first by first seen; never seen and explicit are left out")
	assert.Equal(t, time.Unix(1_700_100_000, 0).UTC().Format(time.RFC3339), feed.Entries[0].Updated)
	assert.Equal(t, time.Unix(1_700_000_100, 0).UTC().Format(time.RFC3339), feed.Entries[1].Updated)
	assert.Equal(t, feed.Entries[0].Updated, feed.Updated)
}

func TestFeedCoversAllMixesDatedGamesAndFirstSeenAssetsInDateOrder(t *testing.T) {
	r := scopeFeedRouter(t, firstSeenAssets())

	feed := scopeFeed(t, r, "/feed?covers=all")
	assert.Equal(t, []string{"https://ed.itch.io/g1", "https://bo.itch.io/a2", "https://ana.itch.io/a1", "https://fy.itch.io/g2"}, entryIDs(feed))
	assert.Equal(t, dayTime(20100), feed.Entries[0].Updated, "a game is dated by its own date")
	assert.Equal(t, dayTime(19000), feed.Entries[3].Updated)
	assert.NotContains(t, entryIDs(feed), "https://gu.itch.io/g3", "a game is never dated by when it was first seen")

	games := scopeFeed(t, r, "/feed?covers=games")
	assert.Equal(t, []string{"https://ed.itch.io/g1", "https://fy.itch.io/g2"}, entryIDs(games))
}

func TestFirstSeenAssetsStillFollowTheSearchAndHideExplicit(t *testing.T) {
	r := scopeFeedRouter(t, firstSeenAssets())

	assert.NotContains(t, entryIDs(scopeFeed(t, r, "/feed?covers=all")), "https://di.itch.io/a4", "explicit stays hidden")
	assert.NotContains(t, entryIDs(scopeFeed(t, r, "/feed?covers=assets")), "https://di.itch.io/a4")

	shown := scopeFeed(t, r, "/feed?covers=assets&tags=hentai")
	assert.Equal(t, []string{"https://di.itch.io/a4"}, entryIDs(shown), "searching for an explicit tag shows it, dated by first seen")
	assert.Equal(t, time.Unix(1_700_200_000, 0).UTC().Format(time.RFC3339), shown.Entries[0].Updated)

	assert.Equal(t, []string{"https://bo.itch.io/a2", "https://ana.itch.io/a1"}, entryIDs(scopeFeed(t, r, "/feed?covers=all&tags=pixel-art&not=music")))
	assert.Equal(t, []string{"https://ana.itch.io/a1"}, entryIDs(scopeFeed(t, r, "/feed?covers=assets&q=older")), "a text search orders and dates the same")
	assert.Equal(t, []string{"https://bo.itch.io/a2", "https://ana.itch.io/a1"}, entryIDs(scopeFeed(t, r, "/feed?covers=assets&q=tileset")))
}

func TestFirstSeenDatingDoesNotChangeAnOriginalFeed(t *testing.T) {
	r := scopeFeedRouter(t, firstSeenAssets())
	feed := scopeFeed(t, r, "/feed")
	assert.Equal(t, []string{"https://bo.itch.io/a2", "https://ana.itch.io/a1"}, entryIDs(feed))
	assert.Equal(t, "https://itchgrep.com/feed", feed.ID)
	assert.Equal(t, time.Unix(1_700_100_000, 0).UTC().Format(time.RFC3339), feed.Entries[0].Updated)
	assert.Equal(t, "itchgrep — New Assets", feed.Title)
	assert.Equal(t, entryIDs(feed), entryIDs(scopeFeed(t, r, "/feed?kind=games")), "an old address keeps listing assets")
}

func TestFeedWithHostileTitlesIsStillValidXML(t *testing.T) {
	assets := []models.Asset{
		{GameId: "h1", Title: "<script>alert(1)</script> & \"quotes\" \x01\x08 ]]> <!--", Author: "<b>x</b>", Description: "</summary><evil/>", Link: "https://x.itch.io/h?a=1&b=2", Kind: models.KindGames, InvPopularity: 1, Dated: 20000},
	}
	r := scopeFeedRouter(t, assets)
	w := get(t, r, "/feed?covers=games")
	require.Equal(t, http.StatusOK, w.Code)
	var feed atomFeedXML
	require.NoError(t, xml.Unmarshal(w.Body.Bytes(), &feed))
	require.Len(t, feed.Entries, 1)
	assert.Contains(t, feed.Entries[0].Title, "<script>alert(1)</script>", "kept as text, escaped by the encoder")
	assert.NotContains(t, w.Body.String(), "<script>")
	assert.NotContains(t, w.Body.String(), "<evil/>")
}

func TestThePanelStatesTheRealFeedLimit(t *testing.T) {
	assert.Equal(t, maxFeedEntries, templates.FeedEntryLimit)
}

func TestFeedScopesComeFromOneList(t *testing.T) {
	for _, s := range models.FeedScopes {
		got, ok := models.FeedScopeFor(s.Value)
		assert.True(t, ok, s.Value)
		assert.Equal(t, s, got)
	}
	_, ok := models.FeedScopeFor("misc")
	assert.False(t, ok)
	assert.Equal(t, "all", models.FeedScopeForKind("").Value)
	assert.Equal(t, models.KindGames, models.FeedScopeForKind(models.KindGames).Value)
}
