package templates

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFeedURLForNamesTheScopeAndDropsTabAndSort(t *testing.T) {
	f := Filters{Query: "tile", Kind: models.KindGames, Sort: models.SortPrice, Price: "free"}
	all, _ := models.FeedScopeFor("all")
	assert.Equal(t, "/feed?covers=all&price=free&q=tile", f.FeedURLFor(all))
	games, _ := models.FeedScopeFor(models.KindGames)
	assert.Equal(t, "/feed?covers=games&price=free&q=tile", f.FeedURLFor(games))
	assert.Equal(t, "/feed?kind=games&price=free&q=tile", f.FeedURL(), "the original address is untouched")
}

func TestFeedScopeFollowsTheTabAndAssetsWithoutGames(t *testing.T) {
	games := Results{HasGames: true}
	assert.Equal(t, "all", Filters{}.FeedScope(games).Value)
	assert.Equal(t, models.KindAssets, Filters{Kind: models.KindAssets}.FeedScope(games).Value)
	assert.Equal(t, models.KindGames, Filters{Kind: models.KindGames}.FeedScope(games).Value)
	assert.Equal(t, models.KindAssets, Filters{}.FeedScope(Results{}).Value, "no games in the data, so the All tab is assets")
	tools := Results{MoreKinds: []string{models.KindTools}}
	assert.Equal(t, "all", Filters{}.FeedScope(tools).Value)
	assert.Equal(t, models.KindTools, Filters{Kind: models.KindTools}.FeedScope(tools).Value, "each category tab has its own scope")
}

func TestEveryKindHasAFeedScopeAndAllCoversThemAll(t *testing.T) {
	for _, k := range models.MoreKinds {
		s := models.FeedScopeForKind(k)
		assert.Equal(t, k, s.Kind)
		assert.Equal(t, k, s.Value)
		_, many := models.KindNoun(k)
		assert.Equal(t, many, s.Noun)
		got, ok := models.FeedScopeFor(k)
		assert.True(t, ok, k)
		assert.Equal(t, s, got)
	}
	all, _ := models.FeedScopeFor("all")
	every := []string{models.KindAssets, models.KindGames}
	every = append(every, models.MoreKinds...)
	nouns := all.NounsIn(every)
	for _, s := range models.FeedScopes {
		if s.Kind != "" {
			assert.Contains(t, nouns, s.Noun, s.Value)
		}
	}
}

func TestPanelNamesOnlyKindsTheDataHas(t *testing.T) {
	all, _ := models.FeedScopeFor("all")
	assert.Equal(t, "game assets and games", all.NounsIn([]string{models.KindAssets, models.KindGames}))
	assert.Equal(t, "game assets, games and tools", all.NounsIn([]string{models.KindAssets, models.KindGames, models.KindTools}))
	assert.Equal(t, "game assets", all.NounsIn([]string{models.KindAssets}))
	assert.NotContains(t, all.NounsIn([]string{models.KindAssets, models.KindTools}), "books")

	r := Results{HasGames: true, MoreKinds: []string{models.KindBooks}}
	assert.Equal(t, []string{models.KindAssets, models.KindGames, models.KindBooks}, r.FeedKinds())
	assert.Equal(t, []string{models.KindAssets}, Results{}.FeedKinds())
}

func TestFollowNoteIsTrueForEveryScope(t *testing.T) {
	every := []string{models.KindAssets, models.KindGames}
	every = append(every, models.MoreKinds...)
	for _, s := range models.FeedScopes {
		note := Filters{}.FollowNote(s, every, true, true, false)
		assert.Contains(t, note, s.NounsIn(every), s.Value)
		assert.Contains(t, note, "newest first", s.Value)
		assert.Contains(t, note, "up to 50", s.Value)
		assert.Contains(t, note, "Explicit listings stay hidden.", s.Value)
		assert.NotContains(t, note, "come last", s.Value)
		assert.NotContains(t, note, "Listings with no known date", s.Value)
		assert.NotContains(t, note, "Game assets with no known date", s.Value, "a game asset is dated by when it was first seen")
		if s.Kind == models.KindAssets {
			assert.NotContains(t, note, "no known date", s.Value)
		} else {
			assert.Contains(t, note, " with no known date are left out.", s.Value)
		}
	}
	all, _ := models.FeedScopeFor("all")
	assert.Contains(t, all.NounsIn(every), "games")
	assert.Contains(t, all.NounsIn(every), "game assets")
	assert.Contains(t, Filters{Explicit: true}.FollowNote(all, every, true, false, true), "shows explicit listings, so the feed does too")
	assert.NotContains(t, Filters{}.FollowNote(all, every, true, false, false), "xplicit", "a dataset with nothing hidden says nothing about it")
	assert.Contains(t, Filters{Sort: models.SortGems}.FollowNote(all, every, true, false, false), "does not follow the Hidden gems sort")
}

func TestFollowNoteSaysWhatTheFeedHoldsWhenNothingIsDated(t *testing.T) {
	every := []string{models.KindAssets, models.KindGames, models.KindTools}
	all, _ := models.FeedScopeFor("all")
	games, _ := models.FeedScopeFor(models.KindGames)
	assets, _ := models.FeedScopeFor(models.KindAssets)

	note := Filters{}.FollowNote(all, every, false, false, false)
	assert.Contains(t, note, "The feed lists new game assets that match this search, newest first, up to 50.")
	assert.Contains(t, note, "Games and tools have no known dates yet, so they are not in the feed for now.")
	assert.NotContains(t, note, "Listings with no known date")

	note = Filters{}.FollowNote(assets, every, false, false, false)
	assert.Equal(t, "The feed lists new game assets that match this search, newest first, up to 50.", note, "an assets feed is what it always was")

	note = Filters{}.FollowNote(games, every, false, false, false)
	assert.Contains(t, note, "No games have a known date yet, so the feed is empty for now.")
}

func TestScopedFeedTitleNamesTheDetailChoices(t *testing.T) {
	choices := &DetailChoices{Engines: []DetailOption{{Slug: "godot", Name: "Godot"}}, Platforms: []DetailOption{{Slug: "linux", Name: "Linux"}}}
	f := Filters{Details: models.DetailFilter{Engine: "godot", Platform: "linux"}}
	tools := models.FeedScopeForKind(models.KindTools)

	feed := NewScopedFeed(f, tools, nil, money.Fallback(), time.Unix(1700000000, 0), "", choices, true)
	assert.Equal(t, "itchgrep — Linux, Godot, tools", feed.Title)
	assert.Equal(t, "itchgrep — New Tools", NewScopedFeed(Filters{}, tools, nil, money.Fallback(), time.Unix(1700000000, 0), "", nil, true).Title)
	assert.Equal(t, "itchgrep — New Listings", NewScopedFeed(Filters{}, models.FeedScopes[0], nil, money.Fallback(), time.Unix(1700000000, 0), "", nil, true).Title)
}

func TestDetailChoicesFollowIntoEveryAddress(t *testing.T) {
	f := Filters{Query: "tile", Details: models.DetailFilter{Platform: "linux", Engine: "godot", License: "cc0", Session: "hour", Input: "gamepad", Language: "es", Access: "subtitles"}}
	all := models.FeedScopes[0]
	for _, addr := range []string{f.FeedURLFor(all), f.FeedURL(), f.ShareURL(), f.PageURL(2), f.FragmentURL(2)} {
		u, err := url.Parse(addr)
		require.NoError(t, err)
		q := u.Query()
		for param, want := range map[string]string{ParamPlatform: "linux", ParamEngine: "godot", ParamLicense: "cc0", ParamSession: "hour", ParamInput: "gamepad", ParamLanguage: "es", ParamAccess: "subtitles"} {
			assert.Equal(t, want, q.Get(param), addr+" "+param)
		}
	}
	assert.True(t, f.Narrowed())
}

func TestScopedFeedEntriesAreDatedByTheListingsOwnDate(t *testing.T) {
	day := 20000
	assets := []models.Asset{
		{GameId: "a", Title: "Dated", Link: "https://x.itch.io/a", Kind: models.KindGames, Dated: day, FirstSeen: time.Unix(1_700_000_000, 0)},
		{GameId: "b", Title: "Undated", Link: "https://x.itch.io/b", Kind: models.KindGames, FirstSeen: time.Unix(1_700_000_000, 0)},
	}
	all := models.FeedScopes[0]
	feed := NewScopedFeed(Filters{}, all, assets, money.Fallback(), time.Unix(1_800_000_000, 0), "", nil, true)
	require.Len(t, feed.Entries, 1, "an undated listing is never an entry")
	// A day is a date with no time, so it counts as the end of that day, the same
	// key the cache orders the feed by.
	want := time.Unix(int64(day)*86400+23*3600+59*60, 0).UTC().Format(time.RFC3339)
	assert.Equal(t, want, feed.Entries[0].Updated)
	assert.Equal(t, want, feed.Updated)

	asset := []models.Asset{{GameId: "e", Title: "Asset", Link: "https://x.itch.io/e", Dated: day, FirstSeen: time.Unix(1_700_000_000, 0)}}
	byFirstSeen := NewScopedFeed(Filters{}, all, asset, money.Fallback(), time.Unix(1_600_000_000, 0), "", nil, true)
	require.Len(t, byFirstSeen.Entries, 1)
	assert.Equal(t, time.Unix(1_700_000_000, 0).UTC().Format(time.RFC3339), byFirstSeen.Entries[0].Updated, "an asset is always dated by when it was first seen, never by a day")

	gameAsset := []models.Asset{
		{GameId: "c", Title: "Asset", Link: "https://x.itch.io/c", FirstSeen: time.Unix(1_700_000_000, 0)},
		{GameId: "d", Title: "Game", Link: "https://x.itch.io/d", Kind: models.KindGames, FirstSeen: time.Unix(1_700_000_000, 0)},
	}
	firstSeen := NewScopedFeed(Filters{}, all, gameAsset, money.Fallback(), time.Unix(1_600_000_000, 0), "", nil, true)
	require.Len(t, firstSeen.Entries, 1, "a game asset with no date is dated by when it was first seen; a game is not")
	assert.Equal(t, "https://x.itch.io/c", firstSeen.Entries[0].ID)
	assert.Equal(t, time.Unix(1_700_000_000, 0).UTC().Format(time.RFC3339), firstSeen.Entries[0].Updated)

	fallback := NewScopedFeed(Filters{}, all, assets, money.Fallback(), time.Unix(1_600_000_000, 0), "", nil, false)
	require.Len(t, fallback.Entries, 2)
	assert.Equal(t, time.Unix(1_700_000_000, 0).UTC().Format(time.RFC3339), fallback.Entries[0].Updated, "first-seen dates when no date is known anywhere")

	empty := NewScopedFeed(Filters{}, all, nil, money.Fallback(), time.Unix(1_600_000_000, 0), "", nil, true)
	assert.Empty(t, empty.Entries)
	assert.Equal(t, time.Unix(1_600_000_000, 0).UTC().Format(time.RFC3339), empty.Updated)
	body, err := empty.Render()
	require.NoError(t, err)
	assert.Contains(t, string(body), "<feed")
	assert.NotContains(t, string(body), "1970")
}

func TestAScopedFeedNeverDatesAnEntryAfterTheDataItDescribes(t *testing.T) {
	day := 20000
	crawl := time.Unix(int64(day)*86400+10*3600, 0)
	assets := []models.Asset{
		{GameId: "a", Title: "Today", Link: "https://x.itch.io/a", Kind: models.KindGames, Dated: day},
		{GameId: "b", Title: "Before", Link: "https://x.itch.io/b", Kind: models.KindGames, Dated: day - 1},
	}

	feed := NewScopedFeed(Filters{}, models.FeedScopes[0], assets, money.Fallback(), crawl, "", nil, true)

	require.Len(t, feed.Entries, 2)
	assert.Equal(t, crawl.UTC().Format(time.RFC3339), feed.Entries[0].Updated, "the end of today is later than the crawl, which is when it was last known")
	assert.Equal(t, feed.Entries[0].Updated, feed.Updated)
	assert.Equal(t, time.Unix(int64(day-1)*86400+23*3600+59*60, 0).UTC().Format(time.RFC3339), feed.Entries[1].Updated, "an earlier day is left as it is, so the order still agrees with the dates")
}

func TestFollowPanelCarriesAWholeAddressAndAPlainLink(t *testing.T) {
	f := Filters{Tags: []string{"pixel-art"}, Kind: models.KindGames}
	r := Results{HasGames: true, ExplicitHidden: true}

	var link, panel strings.Builder
	require.NoError(t, FollowLink(f, r).Render(context.Background(), &link))
	require.NoError(t, FollowPanel(f, r).Render(context.Background(), &panel))

	assert.Contains(t, link.String(), `href="/feed?covers=games&amp;tags=pixel-art"`, "works with scripting off")
	assert.Contains(t, link.String(), "Follow this search (RSS)")
	assert.Contains(t, panel.String(), `value="https://itchgrep.com/feed?covers=games&amp;tags=pixel-art"`)
	assert.Contains(t, panel.String(), "hidden", "closed until a script opens it")
	assert.Contains(t, panel.String(), "newest first")
	assert.NotContains(t, panel.String(), `role="status"`, "the page already has its live region")
}
