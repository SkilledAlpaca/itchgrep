package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeList(t *testing.T, name string, assets ...models.Asset) string {
	t.Helper()
	data, err := json.Marshal(append([]models.Asset{}, assets...))
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, data, 0o644))
	return path
}

func pack(id, title, price string, tags ...string) models.Asset {
	return models.Asset{GameId: id, Title: title, Price: price, Link: "https://" + id + ".itch.io/p", Tags: tags}
}

func game(id string, ranked bool) models.Asset {
	pop := int64(300)
	if !ranked {
		pop = models.UnrankedPopularity + 5
	}
	return models.Asset{GameId: id, Kind: models.KindGames, InvPopularity: pop}
}

func TestCompareCounts(t *testing.T) {
	base := writeList(t, "base.json",
		pack("1", "One", "$5"),
		pack("2", "Two", "$5"),
		pack("3", "Three", ""),
		pack("4", "Four", ""),
		pack("5", "Five", ""),
		pack("6", "Six (old)", ""),
		game("g1", true),
	)
	full := writeList(t, "full.json",
		pack("1", "One", "$5"),
		pack("2", "Two", "$3"),
		pack("4", "Four", ""),
		pack("5", "Five", ""),
		pack("6", "Six", "", "a", "b", "c"),
		pack("n1", "New one", "", "a", "b", "c"),
		pack("n2", "New two", "", "a"),
		game("g1", true), game("g2", true), game("g3", true), game("s1", false), game("s2", false),
	)
	light := writeList(t, "light.json",
		pack("1", "One", "$5"),
		pack("2", "Two", "$3"),
		pack("5", "Five", ""),
		pack("6", "Six (old)", "", "a", "b"),
		pack("n1", "New one", "", "a", "b"),
		game("g1", true), game("g2", true), game("s1", false), game("s2", false), game("s3", false), game("s4", false), game("s5", false),
	)

	r, err := compare(base, full, light)

	require.NoError(t, err)
	assert.Equal(t, 6, r.BaseAssets)
	assert.Equal(t, 7, r.FullAssets)
	assert.Equal(t, 5, r.LightAssets)

	assert.Equal(t, 2, r.NewInFull, "n1 and n2 are not in the base")
	assert.Equal(t, 1, r.NewInBoth, "the light run has n1 only")
	assert.InDelta(t, 0.5, r.NewShare(), 1e-9)
	assert.InDelta(t, 3.0, r.AvgTagsFull, 1e-9)
	assert.InDelta(t, 2.0, r.AvgTagsLight, 1e-9, "the light run retagged n1 with fewer tags")
	assert.InDelta(t, 2.0/3.0, r.TagShare(), 1e-9)

	assert.Equal(t, 1, r.Touched, "only asset 2 was repriced by the light run")
	assert.Equal(t, 1, r.TouchedEqual, "and it agrees with the full crawl")
	assert.InDelta(t, 1.0, r.TouchedShare(), 1e-9)

	assert.Equal(t, 5, r.InBoth)
	assert.Equal(t, 1, r.Differ, "asset 6 has its old title in the light list and the new one in the full")
	assert.InDelta(t, 0.2, r.DifferShare(), 1e-9)

	assert.InDelta(t, 0.4, r.ChangeRate, 1e-9, "the full crawl changed assets 2 and 6 of the 5 it shares with the base")
	assert.InDelta(t, 0.8, r.StaleShare(5), 1e-9, "0.4 a week, 2 weeks old on average")
	assert.InDelta(t, 0.0, r.StaleShare(1), 1e-9)

	assert.Equal(t, 2, r.MissingLight, "assets 3 and 4 are gone from the light list")
	assert.Equal(t, 1, r.MissingLightInFull, "the full crawl still has asset 4")
	assert.InDelta(t, 0.5, r.RemovedInFullShare(), 1e-9)

	assert.Equal(t, 3, r.RankedFull, "scanned games are not counted")
	assert.Equal(t, 2, r.RankedLight)
	assert.InDelta(t, 2.0/3.0, r.RankedRatio(), 1e-9)
}

func TestCompareOfNothingIsZeroNotNaN(t *testing.T) {
	empty := writeList(t, "empty.json")

	r, err := compare(empty, empty, empty)

	require.NoError(t, err)
	assert.Zero(t, r.NewShare())
	assert.Zero(t, r.TagShare())
	assert.Zero(t, r.TouchedShare())
	assert.Zero(t, r.DifferShare())
	assert.Zero(t, r.RemovedInFullShare())
	assert.Zero(t, r.RankedRatio())
}

func TestCompareNeedsReadableLists(t *testing.T) {
	good := writeList(t, "good.json", pack("1", "One", ""))
	bad := filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte(`{"not":"a list"}`), 0o644))

	_, err := compare(good, bad, good)
	assert.Error(t, err)
	_, err = compare(good, good, filepath.Join(t.TempDir(), "missing.json"))
	assert.Error(t, err)
}
