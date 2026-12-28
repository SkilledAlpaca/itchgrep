package templates

import (
	"fmt"
	"strings"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
)

func poolTags(n int) []models.Tag {
	tags := make([]models.Tag, n)
	for i := range tags {
		tags[i] = models.Tag{Slug: fmt.Sprintf("tag-%03d", i), Count: int64(1000 - i)}
	}
	return tags
}

func TestPoolIsTheHundredMostUsedAndNoMore(t *testing.T) {
	attr := PoolAttr(Filters{}, poolTags(250))
	entries := strings.Split(attr, "|")
	assert.Len(t, entries, poolSize)
	assert.Equal(t, "tag-000:1000", entries[0])
	assert.Equal(t, "tag-099:901", entries[99])
}

func TestPoolIsLeftOutWhenThereIsNothingToDraw(t *testing.T) {
	assert.Empty(t, PoolAttr(Filters{}, poolTags(popularTags)), "no more tags than slots: the block already shows them all")
	assert.Empty(t, PoolAttr(Filters{}, poolTags(3)))
	assert.NotEmpty(t, PoolAttr(Filters{}, poolTags(popularTags+1)))
}

func TestPoolIsOnlyForAnUnfilteredFrontPageSoNoShownOrHiddenTagIsOffered(t *testing.T) {
	tags := poolTags(40)
	for name, f := range map[string]Filters{
		"search":   {Query: "pixel"},
		"tag":      {Tags: []string{"tag-001"}},
		"hidden":   {NotTags: []string{"tag-001"}},
		"price":    {Price: "free"},
		"range":    {Max: "5"},
		"author":   {Author: "ana"},
		"similar":  {Like: "12"},
		"all tags": {AllTags: true},
	} {
		assert.Empty(t, PoolAttr(f, tags), name)
	}
	for name, f := range map[string]Filters{
		"all":    {},
		"assets": {Kind: models.KindAssets},
		"games":  {Kind: models.KindGames},
		"sorted": {Sort: "recent"},
	} {
		assert.NotEmpty(t, PoolAttr(f, tags), name)
	}
}

func TestPoolHasNoDuplicatesAndKeepsTheOrder(t *testing.T) {
	attr := PoolAttr(Filters{}, poolTags(60))
	seen := map[string]bool{}
	last := int64(1 << 40)
	for _, e := range strings.Split(attr, "|") {
		parts := strings.Split(e, ":")
		assert.False(t, seen[parts[0]], parts[0])
		seen[parts[0]] = true
		var n int64
		fmt.Sscan(parts[1], &n)
		assert.LessOrEqual(t, n, last)
		last = n
	}
}

func TestPoolSendsANameOnlyWhereTheScriptCouldNotMakeIt(t *testing.T) {
	tags := append(poolTags(20), models.Tag{Slug: "2d", Count: 5}, models.Tag{Slug: "pixel-art", Count: 4}, models.Tag{Slug: "a|b", Count: 3}, models.Tag{Slug: "UPPER", Count: 2})
	attr := PoolAttr(Filters{}, tags)
	assert.Contains(t, attr, "|2d:5:2D|")
	assert.Contains(t, attr, "|pixel-art:4")
	assert.NotContains(t, attr, "a|b", "a slug the format cannot quote is left out")
	assert.NotContains(t, attr, "UPPER")
}

func TestPoolKeyIsTheTab(t *testing.T) {
	assert.Equal(t, "all", PoolKey(Filters{}))
	assert.Equal(t, models.KindGames, PoolKey(Filters{Kind: models.KindGames}))
}
