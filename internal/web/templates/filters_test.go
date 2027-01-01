package templates

import (
	"itchgrep/pkg/models"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestShareURLEscapesTheQuery(t *testing.T) {
	// A search for "a&b" would otherwise truncate at the ampersand and produce
	// a link that searches for "a".
	f := Filters{Query: "a&b"}
	assert.Equal(t, "/?q=a%26b", f.ShareURL())
}

func TestShareURLOfNothingIsTheRoot(t *testing.T) {
	// Not "/?" - the front page must have exactly one address, or a shared
	// cache holds two copies of it.
	assert.Equal(t, "/", Filters{}.ShareURL())
}

func TestDefaultsAreOmittedFromTheURL(t *testing.T) {
	// Same page, same address. Encoding a sort that matches what the server
	// would have picked anyway doubles the cache keys for no behavior change.
	assert.Equal(t, "/", Filters{Sort: models.SortPopular}.ShareURL())
	assert.Equal(t, "/?q=x", Filters{Query: "x", Sort: models.SortRelevance}.ShareURL())

	// A non-default sort does have to be carried.
	assert.Equal(t, "/?sort=title", Filters{Sort: models.SortTitle}.ShareURL())
}

func TestTagsAreSortedSoOneStateHasOneURL(t *testing.T) {
	// Arriving at {2d, pixel-art} by clicking them in either order must produce
	// the same URL, or the edge caches the same result set twice.
	a := Filters{}.WithTag("pixel-art").WithTag("2d")
	b := Filters{}.WithTag("2d").WithTag("pixel-art")

	assert.Equal(t, []string{"2d", "pixel-art"}, a.Tags)
	assert.Equal(t, a.ShareURL(), b.ShareURL())
	assert.Equal(t, "/?tags=2d%2Cpixel-art", a.ShareURL())
}

func TestTagCountIsBounded(t *testing.T) {
	// Each tag is another conjunct in the query, so a hand-written URL with
	// fifty of them must not become a fifty-way intersection.
	f := Filters{}
	for _, tag := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		f = f.WithTag(tag)
	}
	assert.Len(t, f.Tags, MaxTags)
}

func TestFiltersAreImmutable(t *testing.T) {
	// Templates build many variant links off one Filters - a chip per tag, each
	// "current state minus this one" - so a With* that mutated in place would
	// have every link on the page describing a different state than intended.
	base := Filters{}.WithTag("2d").WithTag("fonts")
	_ = base.WithoutTag("2d")
	_ = base.WithTag("rpg")
	_ = base.WithAuthor("someone")

	assert.Equal(t, []string{"2d", "fonts"}, base.Tags)
	assert.Empty(t, base.Author)
}

func TestClearedKeepsTheQuery(t *testing.T) {
	// "Clear filters" sits next to the results of a search. Dropping the search
	// itself would empty the page rather than widen it.
	f := Filters{Query: "tileset", Price: models.PricingFree}.WithTag("2d")
	cleared := f.Cleared()

	assert.Equal(t, "tileset", cleared.Query)
	assert.Empty(t, cleared.Tags)
	assert.Empty(t, cleared.Price)
}

func TestFragmentURLCarriesThePage(t *testing.T) {
	f := Filters{Query: "pixel art"}.WithTag("2d")
	assert.Equal(t, "/results?page=3&q=pixel+art&tags=2d", f.FragmentURL(3))
}

func TestFeedURLOfNothingIsTheBarePath(t *testing.T) {
	assert.Equal(t, "/feed", Filters{}.FeedURL())
}

func TestFeedURLCarriesTheSameFiltersAsShareURL(t *testing.T) {
	// A feed reader has to be able to subscribe to exactly what a results page
	// shows: same tags, same query, in the same canonical order ShareURL uses.
	f := Filters{Query: "pixel art"}.WithTag("2d").WithTag("free")
	assert.Equal(t, "/feed?q=pixel+art&tags=2d%2Cfree", f.FeedURL())
	assert.Equal(t, "/?q=pixel+art&tags=2d%2Cfree", f.ShareURL())
}

func TestFeedURLNeverCarriesSort(t *testing.T) {
	// The feed's ordering is always newest-arrival-first regardless of what a
	// results page is sorted by, so encoding it would only make two URLs
	// cache-key the same feed differently.
	f := Filters{Sort: models.SortTitle}
	assert.NotContains(t, f.FeedURL(), "sort=")
}

func TestResolvedSortDependsOnWhetherAnythingWasSearchedFor(t *testing.T) {
	// With no query every document scores the same, so "best match" would be an
	// arbitrary order presented as a ranking.
	assert.Equal(t, models.SortPopular, Filters{}.ResolvedSort())
	assert.Equal(t, models.SortRelevance, Filters{Query: "x"}.ResolvedSort())
	assert.Equal(t, models.SortTitle, Filters{Sort: models.SortTitle}.ResolvedSort())
}

func TestFormatCountGroupsThousands(t *testing.T) {
	assert.Equal(t, "0", humanizeCount(0))
	assert.Equal(t, "999", humanizeCount(999))
	assert.Equal(t, "1,000", humanizeCount(1000))
	assert.Equal(t, "17,488", humanizeCount(17488))
	assert.Equal(t, "108,697", humanizeCount(108697))
}

func TestRequiringAndExcludingTheSameTagCannotBothStand(t *testing.T) {
	// A URL asserting both is contradictory. Resolving it in favor of the more
	// recent instruction is the only reading that leaves either control doing
	// what its label says.
	excluded := Filters{}.WithTag("2d").WithNotTag("2d")
	assert.Empty(t, excluded.Tags)
	assert.Equal(t, []string{"2d"}, excluded.NotTags)

	required := Filters{}.WithNotTag("2d").WithTag("2d")
	assert.Equal(t, []string{"2d"}, required.Tags)
	assert.Empty(t, required.NotTags)
}

func TestCurrencyIsNotTreatedAsAFilter(t *testing.T) {
	// It changes how prices read, not which assets are shown. Offering to
	// "clear filters" because somebody chose euros would describe a display
	// preference as a constraint - and clearing it would undo their choice.
	f := Filters{Currency: "EUR"}
	assert.False(t, f.Any())
	assert.Equal(t, "EUR", f.WithTag("2d").Cleared().Currency)
}

func TestEveryFilterSurvivesTheUrlRoundTrip(t *testing.T) {
	f := Filters{Query: "tiles", Author: "ana", Price: models.PricingUnder5,
		Sort: models.SortPrice, Currency: "EUR"}.WithTag("2d").WithNotTag("3d")

	v := f.Values()
	assert.Equal(t, "tiles", v.Get("q"))
	assert.Equal(t, "2d", v.Get("tags"))
	assert.Equal(t, "3d", v.Get("not"))
	assert.Equal(t, "ana", v.Get("author"))
	assert.Equal(t, models.PricingUnder5, v.Get("price"))
	assert.Equal(t, models.SortPrice, v.Get("sort"))
	assert.Equal(t, "EUR", v.Get("cur"))
}

func TestSelectingTheSameAuthorAgainClearsIt(t *testing.T) {
	f := Filters{}.WithAuthor("ana")
	assert.Equal(t, "ana", f.Author)
	assert.Empty(t, f.WithAuthor("ana").Author, "the control is a toggle, not a one-way door")
}

func TestLikeJoinsTheCanonicalParameterOrder(t *testing.T) {
	// like has to round-trip through ShareURL exactly like every other
	// filter. url.Values.Encode() sorts keys alphabetically, so the same
	// state always produces the same address regardless of which order the
	// fields were set in.
	f := Filters{Query: "tiles", Like: "42"}.WithTag("2d")
	assert.Equal(t, "/?like=42&q=tiles&tags=2d", f.ShareURL())
}

func TestASimilarityListIsNarrowedByADetailFilterOrTheGemsSort(t *testing.T) {
	assert.False(t, Filters{Like: "42"}.LikeNarrowed())
	assert.True(t, Filters{Like: "42", Details: models.DetailFilter{Engine: "godot"}}.LikeNarrowed())
	assert.True(t, Filters{Like: "42", Sort: models.SortGems}.LikeNarrowed())
	assert.False(t, Filters{Like: "42", Sort: models.SortSimilar}.LikeNarrowed())
	assert.False(t, Filters{Details: models.DetailFilter{Engine: "godot"}}.LikeNarrowed(), "no similarity list, nothing to narrow")
}

func TestWithLikeStartsANewListInTheSourcesCatalog(t *testing.T) {
	f := Filters{Query: "tiles", Author: "ana", Price: models.PricingFree, Currency: "EUR", Sort: models.SortTitle, Kind: models.KindAssets, Like: "7", AllTags: true}.WithTag("2d").WithNotTag("3d")
	next := f.WithLike("42", models.KindGames)

	assert.Equal(t, Filters{Like: "42", Kind: models.KindGames, Price: models.PricingFree, Currency: "EUR"}, next,
		"the words, tags, hidden tags, creator, and sort belonged to the old list; the price and currency are the visitor's")
	assert.Equal(t, "/?cur=EUR&kind=games&like=42&price=free", next.ShareURL())
	assert.Equal(t, "42", f.WithLike("42", models.KindGames).WithLike("42", models.KindGames).Like, "asking again is not a way back")

	ranged := Filters{}.WithRange("5", "20").WithLike("1", models.KindAssets)
	assert.True(t, ranged.HasRange(), "a price range is a price")
}

func TestTheLikenessIsTheDefaultSortOfASimilarList(t *testing.T) {
	f := Filters{Like: "42"}
	assert.Equal(t, models.SortSimilar, f.ResolvedSort())
	assert.Equal(t, "/?like=42", f.WithSort(models.SortSimilar).ShareURL(), "the default is not written to the address")
	assert.Equal(t, "/?like=42&sort=popular", f.WithSort(models.SortPopular).ShareURL(), "any other order is")
	assert.Equal(t, models.SortSimilar, Filters{Like: "42", Query: "x"}.ResolvedSort(), "a word added to a list does not change its order")
	assert.Equal(t, models.SortPopular, Filters{}.ResolvedSort())
	assert.Equal(t, models.SortRelevance, Filters{Query: "x"}.ResolvedSort())
}

func TestWithoutLikeDropsOnlyLikeAndTheLikenessOrder(t *testing.T) {
	f := Filters{Query: "tiles", Like: "42"}.WithTag("2d")
	cleared := f.WithoutLike()

	assert.Empty(t, cleared.Like)
	assert.Equal(t, "tiles", cleared.Query)
	assert.Equal(t, []string{"2d"}, cleared.Tags)
	assert.Equal(t, models.SortRelevance, cleared.ResolvedSort(), "the ordinary default again")

	assert.Equal(t, models.SortTitle, Filters{Like: "42", Sort: models.SortTitle}.WithoutLike().Sort, "an order the visitor chose stays")
	assert.Empty(t, Filters{Like: "42", Sort: models.SortSimilar}.WithoutLike().Sort)
	assert.Empty(t, Filters{Like: "42", Sort: models.SortSimilar}.ChipsCleared().Sort)
	assert.Empty(t, Filters{Like: "42", Sort: models.SortSimilar}.Cleared().Sort)
}

func TestLikeCountsAsAFilter(t *testing.T) {
	assert.True(t, Filters{Like: "42"}.Any())
}

func TestClearedDropsLike(t *testing.T) {
	f := Filters{Query: "tiles", Like: "42"}
	assert.Empty(t, f.Cleared().Like)
	assert.Equal(t, "tiles", f.Cleared().Query)
}

func TestFeedURLKeepsLikeUnlikeSort(t *testing.T) {
	// A "new arrivals similar to X" feed is as coherent as a tag-filtered one,
	// so unlike sort, like has to survive onto the feed address.
	f := Filters{Sort: models.SortTitle, Like: "42"}
	assert.Equal(t, "/feed?like=42", f.FeedURL())
}

func TestEveryFilterSurvivesTheUrlRoundTripIncludingLike(t *testing.T) {
	f := Filters{Query: "tiles", Author: "ana", Price: models.PricingUnder5,
		Sort: models.SortPrice, Currency: "EUR", Like: "42"}.WithTag("2d").WithNotTag("3d")

	v := f.Values()
	assert.Equal(t, "42", v.Get("like"))
	assert.Equal(t, "/?author=ana&cur=EUR&like=42&not=3d&price=under-5&q=tiles&sort=price&tags=2d", f.ShareURL())
}

func TestRequiredAndExcludedTagsHaveSeparateCaps(t *testing.T) {
	f := Filters{}
	for _, tag := range []string{"a", "b", "c", "d", "e", "f"} {
		f = f.WithNotTag(tag)
	}
	assert.Len(t, f.NotTags, MaxNotTags)
	assert.True(t, f.AtNotTagLimit())
	assert.False(t, f.AtTagLimit(), "a full exclusion list does not use up the required-tag budget")

	f = f.WithTag("x")
	assert.Equal(t, []string{"x"}, f.Tags)
}

func TestTheCapsAreFour(t *testing.T) {
	// The WAF challenges three or more not= values and the public link space
	// grows with every extra tag; changing either number is a decision, not a
	// tweak (docs/patterns.md, "Add a search filter").
	assert.Equal(t, 4, MaxTags)
	assert.Equal(t, 4, MaxNotTags)
}

func TestBareMeansNothingEncodes(t *testing.T) {
	assert.True(t, Filters{}.Bare())
	assert.True(t, Filters{Sort: models.SortPopular}.Bare(), "the default sort is not encoded")
	assert.False(t, Filters{Query: "x"}.Bare())
	assert.False(t, Filters{Currency: "EUR"}.Bare(), "a tag page would drop the currency")
	assert.False(t, Filters{}.WithTag("2d").Bare())
}

func TestNarrowedIgnoresTheQueryAndDisplayChoices(t *testing.T) {
	assert.False(t, Filters{Query: "x", Currency: "EUR", Sort: models.SortTitle}.Narrowed())
	assert.True(t, Filters{Price: models.PricingFree}.Narrowed())
	assert.True(t, Filters{Like: "1"}.Narrowed())
	assert.True(t, Filters{Author: "a"}.Narrowed())
	assert.True(t, Filters{}.WithNotTag("a").Narrowed())
	assert.True(t, Filters{Query: "x"}.Any())
}
