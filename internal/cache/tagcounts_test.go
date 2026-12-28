package cache

import (
	"fmt"
	"slices"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// vocabularyAssets is a dataset whose tag vocabulary is wider than the 200 the
// sidebar facet keeps: 260 one-off tags beside a few common ones.
func vocabularyAssets() []models.Asset {
	var assets []models.Asset
	for i := 0; i < 260; i++ {
		assets = append(assets, models.Asset{
			GameId: fmt.Sprintf("%d", 100+i), Title: fmt.Sprintf("Pack %03d", i), Author: "ana",
			Tags: []string{"2d", fmt.Sprintf("rare-%03d", i)}, InvPopularity: int64(i + 1),
		})
	}
	assets = append(assets, models.Asset{
		GameId: "900", Title: "Dungeon Game", Author: "bo", Kind: models.KindGames,
		Tags: []string{"2d", "horror", "rare-000"}, InvPopularity: 1000,
	})
	return assets
}

func tagMap(tags []models.Tag) map[string]int64 {
	out := make(map[string]int64, len(tags))
	for _, t := range tags {
		out[t.Slug] = t.Count
	}
	return out
}

func TestTagCountsCoversTheWholeVocabularyNotOnlyTheFirst200(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, vocabularyAssets())

	head, err := c.Find(SearchOptions{Page: 1})
	require.NoError(t, err)
	assert.Len(t, head.Tags, maxFacetTags, "the sidebar head is capped")

	all, err := c.TagCounts(SearchOptions{})
	require.NoError(t, err)
	counts := tagMap(all)
	assert.Len(t, all, 260+2, "every tag, once: 260 rare ones, 2d, and horror")
	assert.Equal(t, int64(261), counts["2d"])
	assert.Equal(t, int64(2), counts["rare-000"])
	assert.Equal(t, int64(1), counts["rare-259"], "a tag past the cap is there")
	assert.Equal(t, "2d", all[0].Slug, "most used first")
}

func TestTagCountsFollowTheMatches(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, vocabularyAssets())

	games, err := c.TagCounts(SearchOptions{Kind: models.KindGames})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"2d", "horror", "rare-000"}, slugs(games))

	narrowed, err := c.TagCounts(SearchOptions{Tags: []string{"horror"}})
	require.NoError(t, err)
	counts := tagMap(narrowed)
	assert.Equal(t, int64(1), counts["horror"], "an applied tag counts every match")
	assert.Equal(t, int64(1), counts["rare-000"], "a tag on one match is not dropped by a floor")
	assert.NotContains(t, counts, "rare-001")

	text, err := c.TagCounts(SearchOptions{Query: "dungeon"})
	require.NoError(t, err)
	assert.Contains(t, slugs(text), "horror")
	assert.NotContains(t, slugs(text), "rare-001")
}

func TestTagCountsKeepsHiddenTagsSoTheyCanBeUnhidden(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, vocabularyAssets())

	got, err := c.TagCounts(SearchOptions{Kind: models.KindAssets, ExcludeTags: []string{"horror"}})
	require.NoError(t, err)
	counts := tagMap(got)
	assert.Contains(t, counts, "horror", "listed although no match carries it")
	assert.Equal(t, int64(1), counts["horror"], "with its catalog-wide count")
	assert.Equal(t, int64(260), counts["2d"], "the games are out")
}

func TestTagCountsOfAnUnknownSimilarSourceIsEmpty(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, vocabularyAssets())
	got, err := c.TagCounts(SearchOptions{Like: "no-such-id"})
	require.NoError(t, err)
	assert.Empty(t, got)
}

func slugs(tags []models.Tag) []string {
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		out = append(out, t.Slug)
	}
	return out
}

func TestTagVocabularyIsTheDataTagsAndTheUniverseOnce(t *testing.T) {
	c := newLoadedCacheFromAssets(t, 36, vocabularyAssets())
	vocab := c.TagVocabulary()
	assert.Contains(t, vocab, "2d")
	assert.Contains(t, vocab, "rare-259")
	assert.Contains(t, vocab, "horror")
	assert.True(t, slices.IsSorted(vocab))
	assert.Equal(t, len(vocab), len(slices.Compact(slices.Clone(vocab))))
}
