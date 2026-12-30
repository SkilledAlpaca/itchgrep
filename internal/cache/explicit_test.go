package cache

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// explicitMix is parityAssets with some listings carrying an explicit tag, in a
// fixed pattern (about one in eight, spread over every explicit slug), and the
// same listings without those, so a test can hold one cache to another.
func explicitMix(seed int64, n int) (all, clean []models.Asset) {
	all = parityAssets(seed, n, true)
	for i := range all {
		if i%8 == 3 {
			all[i].Tags = append(all[i].Tags, models.ExplicitTags[(i/8)%len(models.ExplicitTags)])
			slices.Sort(all[i].Tags)
		}
		if !all[i].Explicit() {
			clean = append(clean, all[i])
		}
	}
	return all, clean
}

// ask is Find for a request that means the first page when it names none.
func (c *Cache) ask(opts SearchOptions) (Results, error) {
	if opts.Page == 0 {
		opts.Page = 1
	}
	return c.Find(opts)
}

func without(ids []string, drop map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !drop[id] {
			out = append(out, id)
		}
	}
	return out
}

func explicitIDs(assets []models.Asset) map[string]bool {
	out := map[string]bool{}
	for _, a := range assets {
		if a.Explicit() {
			out[a.GameId] = true
		}
	}
	return out
}

// Hiding is the same as the explicit listings never having been indexed: every
// list, total, sidebar and catalog count of a request that hides equals the one a
// dataset without them gives, and a request that shows equals what the cache
// gave before there was a choice. The requests are the parity test's random
// ones, so the engine, the browse path, and the sorted orderings are all held to
// it.
func TestHidingExplicitListingsIsTheDatasetWithoutThem(t *testing.T) {
	all, clean := explicitMix(20261229, 3000)
	full := newLoadedCacheFromAssets(t, 36, all)
	plain := newLoadedCacheFromAssets(t, 36, clean)
	rng := rand.New(rand.NewSource(7))
	var hiddenSome int
	for n := 0; n < 600; n++ {
		opts := randomRequest(rng, all)
		opts.Like = ""
		opts.WantCatalogs = n%2 == 0
		desc := fmt.Sprintf("#%d %+v", n, opts)

		hide := opts
		hide.HideExplicit = true
		got, err := full.ask(hide)
		require.NoError(t, err, desc)
		want, err := plain.ask(opts)
		require.NoError(t, err, desc)
		assert.Equal(t, ids(want), ids(got), desc)
		assert.Equal(t, want.Total, got.Total, desc)
		assert.Equal(t, bySlug(want.Tags), bySlug(got.Tags), "sidebar: "+desc)
		assert.Equal(t, want.Catalogs, got.Catalogs, "tabs: "+desc)
		assert.True(t, got.ExplicitHidden, desc)
		for _, a := range got.Assets {
			assert.False(t, a.Explicit(), desc)
		}

		shown, err := full.ask(opts)
		require.NoError(t, err, desc)
		assert.False(t, shown.ExplicitHidden, desc)
		assert.Equal(t, shown.Total-got.Total, got.ExplicitMatches, "hidden count: "+desc)
		assert.Equal(t, got.ExplicitMatches, shown.ExplicitMatches, "shown count: "+desc)
		if got.ExplicitMatches > 0 {
			hiddenSome++
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	assert.Greater(t, hiddenSome, 100, "a good share of requests must have something to hide")
}

// The same holds for the index path, which serves any request with text. One
// page holds every match here, so the hidden list is the shown list with the
// explicit ones removed, in the same order, and the count says how many.
func TestHidingExplicitListingsOnTheIndexPath(t *testing.T) {
	all, _ := explicitMix(20261230, 600)
	c := newLoadedCacheFromAssets(t, 400, all)
	explicit := explicitIDs(all)
	rng := rand.New(rand.NewSource(11))
	queries := []string{"pixel", "sword", "forest tile", "icons", "robot castle", "zebra", "music loop", "alpha pixel sword"}
	var hiddenSome int
	for n := 0; n < 200; n++ {
		opts := randomRequest(rng, all)
		opts.Like, opts.Limit, opts.MinFirstSeen, opts.Page = "", 0, 0, 1
		opts.Query = queries[rng.Intn(len(queries))]
		opts.WantCatalogs = n%2 == 0
		desc := fmt.Sprintf("#%d %+v", n, opts)

		shown, err := c.ask(opts)
		require.NoError(t, err, desc)
		opts.HideExplicit = true
		hidden, err := c.ask(opts)
		require.NoError(t, err, desc)
		if shown.Total > 400 || shown.AnyWordFallback {
			continue
		}
		assert.Equal(t, without(ids(shown), explicit), ids(hidden), desc)
		assert.Equal(t, shown.Total-hidden.Total, hidden.ExplicitMatches, desc)
		assert.False(t, hidden.AnyWordFallback, desc)
		if hidden.ExplicitMatches > 0 {
			hiddenSome++
		}
		if shown.Catalogs != nil && hidden.Catalogs != nil {
			assert.Equal(t, shown.Catalogs.Assets+shown.Catalogs.Games-(shown.Total-hidden.Total), hidden.Catalogs.Assets+hidden.Catalogs.Games, "tabs: "+desc)
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	assert.Greater(t, hiddenSome, 20, "some of the text searches must have something to hide")
}

// The two choices are separate entries in every cache a request passes through:
// asking in either order gives each its own answer, for a request the engine
// answers and for one the index does, and the second ask of each is a hit that
// still belongs to its own choice.
func TestTheTwoChoicesNeverShareACacheEntry(t *testing.T) {
	all, _ := explicitMix(20261231, 900)
	explicit := explicitIDs(all)
	for _, tc := range []struct {
		name string
		opts SearchOptions
	}{
		{"engine", SearchOptions{Tags: []string{"tag-01"}, Sort: models.SortTitle}},
		{"engine unfiltered sorted", SearchOptions{Sort: models.SortTitle}},
		{"index", SearchOptions{Query: "pixel"}},
	} {
		for _, hideFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s hide first %v", tc.name, hideFirst), func(t *testing.T) {
				c := newLoadedCacheFromAssets(t, 900, all)
				ask := func(hide bool) Results {
					o := tc.opts
					o.HideExplicit = hide
					r, err := c.ask(o)
					require.NoError(t, err)
					return r
				}
				order := []bool{hideFirst, !hideFirst, hideFirst, !hideFirst}
				var first [2]Results
				for i, hide := range order {
					r := ask(hide)
					if i < 2 {
						first[i] = r
					}
					assert.Equal(t, hide, r.ExplicitHidden, "ask %d", i)
					for _, a := range r.Assets {
						if hide {
							assert.False(t, explicit[a.GameId], "ask %d: explicit listing in a hidden answer", i)
						}
					}
					if i >= 2 {
						assert.Equal(t, ids(first[i-2]), ids(r), "ask %d repeats ask %d", i, i-2)
						assert.Equal(t, first[i-2].Total, r.Total)
						assert.Equal(t, first[i-2].ExplicitMatches, r.ExplicitMatches)
					}
				}
				assert.Greater(t, ask(false).Total, ask(true).Total, "something is hidden")
			})
		}
	}
}

func TestARequiredExplicitTagIsNotHiddenAndSaysSo(t *testing.T) {
	all, _ := explicitMix(20261232, 800)
	c := newLoadedCacheFromAssets(t, 900, all)
	want := 0
	for _, a := range all {
		if slices.Contains(a.Tags, "adult") {
			want++
		}
	}
	require.Positive(t, want)

	r, err := c.ask(SearchOptions{Tags: []string{"adult"}, HideExplicit: true})
	require.NoError(t, err)
	assert.EqualValues(t, want, r.Total)
	assert.True(t, r.ExplicitForced)
	assert.False(t, r.ExplicitHidden, "nothing was hidden")

	both, err := c.ask(SearchOptions{Tags: []string{"adult", "tag-00"}, HideExplicit: true})
	require.NoError(t, err)
	assert.True(t, both.ExplicitForced)

	r, err = c.ask(SearchOptions{Tags: []string{"tag-00"}, HideExplicit: true})
	require.NoError(t, err)
	assert.False(t, r.ExplicitForced, "an ordinary tag hides")
	assert.True(t, r.ExplicitHidden)
}

func TestForcedIsReportedWhenShowingWasAskedToo(t *testing.T) {
	all, _ := explicitMix(20261234, 800)
	c := newLoadedCacheFromAssets(t, 36, all)
	r, err := c.ask(SearchOptions{Tags: []string{"adult"}, HideExplicit: false})
	require.NoError(t, err)
	assert.True(t, r.ExplicitForced)
	var src string
	for _, a := range all {
		if a.Explicit() && len(a.Tags) >= 3 {
			src = a.GameId
			break
		}
	}
	require.NotEmpty(t, src)
	r, err = c.ask(SearchOptions{Like: src, HideExplicit: false})
	require.NoError(t, err)
	assert.True(t, r.ExplicitForced)
	r, err = c.ask(SearchOptions{Tags: []string{"tag-00"}, HideExplicit: false})
	require.NoError(t, err)
	assert.False(t, r.ExplicitForced)
}

func TestHidingAnExplicitTagListsItWithItsFullCount(t *testing.T) {
	all, _ := explicitMix(20261235, 800)
	c := newLoadedCacheFromAssets(t, 36, all)
	want := 0
	for _, a := range all {
		if slices.Contains(a.Tags, "nsfw") {
			want++
		}
	}
	require.Positive(t, want)
	tags, err := c.TagCounts(SearchOptions{ExcludeTags: []string{"nsfw"}, HideExplicit: true})
	require.NoError(t, err)
	var got int64 = -1
	for _, tg := range tags {
		if tg.Slug == "nsfw" {
			got = tg.Count
		}
	}
	assert.EqualValues(t, want, got)
}

func TestASimilarListOfAnExplicitListingIsNotHiddenButOthersAre(t *testing.T) {
	all, _ := explicitMix(20261233, 800)
	c := newLoadedCacheFromAssets(t, 36, all)
	var src, plainSrc string
	for _, a := range all {
		if len(a.Tags) < 3 {
			continue
		}
		if a.Explicit() && src == "" {
			src = a.GameId
		}
		if !a.Explicit() && plainSrc == "" {
			plainSrc = a.GameId
		}
	}
	require.NotEmpty(t, src)
	require.NotEmpty(t, plainSrc)

	r, err := c.ask(SearchOptions{Like: src, HideExplicit: true})
	require.NoError(t, err)
	assert.True(t, r.ExplicitForced)
	assert.False(t, r.ExplicitHidden)

	r, err = c.ask(SearchOptions{Like: plainSrc, HideExplicit: true})
	require.NoError(t, err)
	assert.False(t, r.ExplicitForced)
	assert.True(t, r.ExplicitHidden)
	for _, a := range r.Assets {
		assert.False(t, a.Explicit())
	}
}

// A search whose every match is explicit is empty, says how many are hidden, and
// does not fall back to matching any word (which would show unrelated results as
// if they answered the question).
func TestASearchWithOnlyExplicitMatchesIsEmptyAndCountsThem(t *testing.T) {
	assets := []models.Asset{
		{GameId: "1", Title: "Zeppelin Garden", Author: "a", Tags: []string{"nsfw"}, InvPopularity: 1},
		{GameId: "2", Title: "Zeppelin Night", Author: "a", Tags: []string{"hentai", "x"}, InvPopularity: 2},
		{GameId: "3", Title: "Garden Tiles", Author: "a", Tags: []string{"tiles"}, InvPopularity: 3},
	}
	c := newLoadedCacheFromAssets(t, 36, assets)

	r, err := c.ask(SearchOptions{Query: "zeppelin", HideExplicit: true})
	require.NoError(t, err)
	assert.Zero(t, r.Total)
	assert.Empty(t, r.Assets)
	assert.EqualValues(t, 2, r.ExplicitMatches)
	assert.False(t, r.AnyWordFallback)

	r, err = c.ask(SearchOptions{Query: "zeppelin", HideExplicit: false})
	require.NoError(t, err)
	assert.EqualValues(t, 2, r.Total)
	assert.EqualValues(t, 2, r.ExplicitMatches)
}

// A dataset that cannot say what is explicit (no tags at all) is answered as an
// ordinary one, with nothing hidden and nothing claimed.
func TestADatasetWithoutTagsHidesNothing(t *testing.T) {
	assets := []models.Asset{
		{GameId: "1", Title: "Alpha One", Author: "a", InvPopularity: 1},
		{GameId: "2", Title: "Alpha Two", Author: "a", InvPopularity: 2},
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	for _, opts := range []SearchOptions{{HideExplicit: true}, {HideExplicit: true, Query: "alpha"}, {HideExplicit: true, Sort: models.SortTitle}} {
		r, err := c.ask(opts)
		require.NoError(t, err)
		assert.EqualValues(t, 2, r.Total)
		assert.False(t, r.ExplicitHidden, "%+v", opts)
		assert.Zero(t, r.ExplicitMatches)
	}
}

func TestTagListingsCountOrdinaryTagsVisibleAndExplicitTagsInFull(t *testing.T) {
	assets := []models.Asset{
		{GameId: "1", Title: "a", Tags: []string{"pixel-art"}, InvPopularity: 1},
		{GameId: "2", Title: "b", Tags: []string{"pixel-art", "nsfw"}, InvPopularity: 2},
		{GameId: "3", Title: "c", Tags: []string{"pixel-art", "adult"}, InvPopularity: 3},
		{GameId: "4", Title: "d", Tags: []string{"nsfw"}, InvPopularity: 4},
		{GameId: "5", Title: "e", Tags: []string{"adult", "only-explicit"}, InvPopularity: 5},
	}
	c := newLoadedCacheFromAssets(t, 36, assets)
	got := map[string]int64{}
	for _, l := range c.TagListings(0) {
		got[l.Slug] = l.Total
	}
	assert.EqualValues(t, 1, got["pixel-art"], "ordinary tags count what a page of them shows")
	assert.EqualValues(t, 0, got["only-explicit"])
	assert.EqualValues(t, 2, got["nsfw"], "an explicit tag counts everything it holds")
	assert.EqualValues(t, 2, got["adult"])
	assert.Equal(t, 4, c.ExplicitCount(), "listings that are explicit")
}

func TestTheFrontPageOrderHidesExplicitListingsAtAnyPage(t *testing.T) {
	all, _ := explicitMix(20261234, 500)
	c := newLoadedCacheFromAssets(t, 36, all)
	explicit := explicitIDs(all)
	visible := len(all) - len(explicit)
	var seen int
	for page := int64(1); page <= int64(visible/36)+3; page++ {
		r, err := c.ask(SearchOptions{HideExplicit: true, Page: page})
		require.NoError(t, err)
		assert.EqualValues(t, visible, r.Total)
		for _, a := range r.Assets {
			assert.False(t, explicit[a.GameId])
			seen++
		}
	}
	assert.Equal(t, visible, seen, "every visible listing is on some page, once")
}

// bySlug is a sidebar as a set: the order of tags the engine places first is
// where each first appears in the data, which a dataset without some listings
// can change without any count differing.
func bySlug(tags []models.Tag) []models.Tag {
	out := slices.Clone(tags)
	slices.SortFunc(out, func(a, b models.Tag) int { return strings.Compare(a.Slug, b.Slug) })
	return out
}
