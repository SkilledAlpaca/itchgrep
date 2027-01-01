package models

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
)

func game(id, genre string, tags ...string) Asset {
	return Asset{GameId: id, Kind: KindGames, Genre: genre, Tags: tags}
}

func readings(m map[string]string) GameTagFile {
	f := NewGameTagFile()
	for id, slugs := range m {
		f.Games[id] = GameTagReading{Slugs: slugs, Outcome: GameTagOK}
	}
	return f
}

func vocabOf(slugs ...string) map[string]struct{} {
	v := map[string]struct{}{}
	for _, s := range slugs {
		v[s] = struct{}{}
	}
	return v
}

func TestMergeAddsPageTagsAndKeepsTagPageTags(t *testing.T) {
	assets := []Asset{game("1", "Puzzle", "from-tag-page")}
	MergeGameTags(assets, readings(map[string]string{"1": "pixel-art puzzle"}), vocabOf("pixel-art", "puzzle"))
	assert.Equal(t, []string{"from-tag-page", "pixel-art", "puzzle"}, assets[0].Tags)
}

func TestMergeIsIdempotent(t *testing.T) {
	mk := func() []Asset {
		return []Asset{game("1", "Action", "a"), game("2", "", "b"), {GameId: "3", Tags: []string{"x"}}}
	}
	f := readings(map[string]string{"1": "a c d", "2": "e", "3": "zz"})
	v := vocabOf("c", "d", "e", "zz")
	once := mk()
	MergeGameTags(once, f, v)
	twice := mk()
	MergeGameTags(twice, f, v)
	MergeGameTags(twice, f, v)
	assert.Equal(t, once, twice)
	assert.Equal(t, []string{"x"}, once[2].Tags, "an asset is not a game and is left alone")
}

func TestMergeVocabularyAndSharingThreshold(t *testing.T) {
	var assets []Asset
	f := NewGameTagFile()
	for i := 0; i < MinSharedGameTag; i++ {
		id := fmt.Sprint(i)
		assets = append(assets, game(id, ""))
		slugs := "shared"
		if i == 0 {
			slugs += " oneoff vocab"
		}
		f.Games[id] = GameTagReading{Slugs: slugs, Outcome: GameTagOK}
	}
	MergeGameTags(assets, f, vocabOf("vocab"))
	assert.Equal(t, []string{"shared", "vocab"}, assets[0].Tags, "shared by five and in the vocabulary stay, the one-off goes")
	assert.Equal(t, []string{"shared"}, assets[1].Tags)

	assets = assets[:MinSharedGameTag-1]
	delete(f.Games, fmt.Sprint(MinSharedGameTag-1))
	for i := range assets {
		assets[i].Tags = nil
	}
	MergeGameTags(assets, f, vocabOf())
	assert.Empty(t, assets[1].Tags, "four games share it, one short")
}

func TestMergeDropsMalformedSlugs(t *testing.T) {
	f := NewGameTagFile()
	f.Games["1"] = GameTagReading{Slugs: "good BAD -lead a_b ok", Outcome: GameTagOK}
	assets := []Asset{game("1", "")}
	MergeGameTags(assets, f, vocabOf("good", "BAD", "-lead", "a_b", "ok"))
	assert.Equal(t, []string{"good", "ok"}, assets[0].Tags)
}

func TestMergeLimitsTagsPerGameWithoutDroppingExisting(t *testing.T) {
	existing := make([]string, 28)
	for i := range existing {
		existing[i] = fmt.Sprintf("e%02d", i)
	}
	f := readings(map[string]string{"1": "p1 p2 p3 p4"})
	assets := []Asset{game("1", "", existing...)}
	MergeGameTags(assets, f, vocabOf("p1", "p2", "p3", "p4"))
	assert.Len(t, assets[0].Tags, MaxTagsPerGame)
	for _, e := range existing {
		assert.Contains(t, assets[0].Tags, e)
	}
	before := append([]string(nil), assets[0].Tags...)
	MergeGameTags(assets, f, vocabOf("p1", "p2", "p3", "p4"))
	assert.Equal(t, before, assets[0].Tags)
}

func TestMergeKeepsAnExplicitTagThatIsRareOrDoesNotFit(t *testing.T) {
	existing := make([]string, 30)
	for i := range existing {
		existing[i] = fmt.Sprintf("e%02d", i)
	}
	f := readings(map[string]string{"1": "p1 nsfw", "2": "futanari"})
	assets := []Asset{game("1", "", existing...), game("2", "")}
	MergeGameTags(assets, f, vocabOf("p1"))
	assert.Contains(t, assets[0].Tags, "nsfw", "kept though the tags are full and one game has it")
	assert.NotContains(t, assets[0].Tags, "p1", "the other tag still has no room")
	assert.Equal(t, []string{"futanari"}, assets[1].Tags, "kept though only one game has it")
	assert.True(t, assets[0].Explicit() && assets[1].Explicit())
	before := append([]string(nil), assets[0].Tags...)
	MergeGameTags(assets, f, vocabOf("p1"))
	assert.Equal(t, before, assets[0].Tags)
}

func TestCapTagsKeepsEveryExplicitTag(t *testing.T) {
	var tags []string
	shared := map[string]int{}
	for i := 0; i < 40; i++ {
		s := fmt.Sprintf("t%02d", i)
		tags = append(tags, s)
		shared[s] = 100
	}
	tags = append(tags, "adult", "hentai")
	got := CapTags(tags, shared)
	assert.Len(t, got, MaxTagsPerGame)
	assert.Contains(t, got, "adult")
	assert.Contains(t, got, "hentai")
	small := []string{"b", "a"}
	assert.Equal(t, small, CapTags(small, nil), "a short list is left as it is")
}

func TestMergeIgnoresGonePagesAndFailures(t *testing.T) {
	f := NewGameTagFile()
	f.Games["1"] = GameTagReading{Slugs: "x", Outcome: GameTagGone}
	f.Games["2"] = GameTagReading{Outcome: GameTagFailed, Fails: 2}
	assets := []Asset{game("1", "", "t"), game("2", "", "t")}
	MergeGameTags(assets, f, vocabOf("x"))
	assert.Equal(t, []string{"t"}, assets[0].Tags)
	assert.Equal(t, []string{"t"}, assets[1].Tags)
}

func TestMergeNeverWritesThroughTheCallersSlice(t *testing.T) {
	orig := []string{"a", "b"}
	assets := []Asset{game("1", "", orig...)}
	MergeGameTags(assets, readings(map[string]string{"1": "c"}), vocabOf("c"))
	assert.Equal(t, []string{"a", "b"}, orig)
	assert.Equal(t, []string{"a", "b", "c"}, assets[0].Tags)
}

func TestMergeInternsTags(t *testing.T) {
	assets := []Asset{game("1", ""), game("2", "")}
	MergeGameTags(assets, readings(map[string]string{"1": "same", "2": "same"}), vocabOf("same"))
	assert.Equal(t, assets[0].Tags[0], assets[1].Tags[0])
}

func TestPruneDropsGamesAfterThreeAbsentPublishes(t *testing.T) {
	f := NewGameTagFile()
	f.Games["gone"] = GameTagReading{Outcome: GameTagOK}
	f.Games["here"] = GameTagReading{Outcome: GameTagOK, Missing: 2}
	present := map[string]struct{}{"here": {}}
	assert.Zero(t, f.Prune(present, 1))
	assert.Zero(t, f.Prune(present, 1), "the same publish counts once")
	assert.Zero(t, f.Prune(present, 2))
	assert.Equal(t, 1, f.Prune(present, 3))
	assert.NotContains(t, f.Games, "gone")
	assert.Zero(t, f.Games["here"].Missing)
}

func TestCountReadCountsOnlyIndexedGamesWithAPage(t *testing.T) {
	f := NewGameTagFile()
	f.Games["1"] = GameTagReading{Outcome: GameTagOK}
	f.Games["2"] = GameTagReading{Outcome: GameTagNone}
	f.Games["3"] = GameTagReading{Outcome: GameTagGone}
	f.Games["4"] = GameTagReading{Outcome: GameTagOK}
	assets := []Asset{game("1", ""), game("2", ""), game("3", ""), {GameId: "4"}, game("5", "")}
	assert.EqualValues(t, 2, CountRead(assets, f))
}

func TestJoinSlugsSortsDedupesAndValidates(t *testing.T) {
	assert.Equal(t, "a b c", JoinSlugs([]string{"c", "a", "b", "a", "Bad", ""}))
}

func TestInternerSharesRepeatedStringsAndLeavesValuesAlone(t *testing.T) {
	in := NewInterner()
	first := Asset{Author: string([]byte("ann")), Price: string([]byte("$1.00")), Genre: "Action", Kind: KindGames, Tags: []string{string([]byte("a")), "b"}}
	second := Asset{Author: string([]byte("ann")), Price: string([]byte("$1.00")), Genre: "Action", Kind: KindGames, Tags: []string{string([]byte("a")), "b"}}
	want := second
	want.Tags = []string{"a", "b"}

	in.Asset(&first)
	in.Asset(&second)

	assert.Equal(t, want, second, "values are unchanged")
	assert.Equal(t, reflect.ValueOf(first.Author).UnsafePointer(), reflect.ValueOf(second.Author).UnsafePointer())
	assert.Equal(t, reflect.ValueOf(first.Price).UnsafePointer(), reflect.ValueOf(second.Price).UnsafePointer())
	assert.Equal(t, reflect.ValueOf(first.Tags[0]).UnsafePointer(), reflect.ValueOf(second.Tags[0]).UnsafePointer())
}
