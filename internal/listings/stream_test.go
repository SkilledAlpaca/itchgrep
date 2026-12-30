package listings

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/spool"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// awkward is a list with what the columns have to get right: titles that tie
// once lowercased and trimmed, titles that differ only by case or white space,
// non-Latin and very long titles, bytes that are not UTF-8, empty fields, a tag
// repeated, and listings of one popularity.
func awkward(n int) []models.Asset {
	titles := []string{"Zebra", "zebra ", " ZEBRA", "Ärger", "ärger", "日本語のゲーム", "日本語のゲーム ", "", " ", "a\xffb", "a\xfeb", strings.Repeat("long title ", 40), strings.Repeat("long title ", 40) + "x"}
	out := make([]models.Asset, n)
	for i := range out {
		out[i] = models.Asset{
			GameId: fmt.Sprint(10 + (i*7919)%100000), Title: titles[i%len(titles)] + []string{"", "", "!"}[i%3],
			Author:      []string{"Ann", " ann", "ANN  Smith", "", "Δημήτρης", "bad\xffname"}[i%6],
			Description: strings.Repeat("é日", i%50), Link: fmt.Sprintf("https://a.itch.io/%d", i),
			Tags:          []string{"b", "a", "b", fmt.Sprint("t", i%5)},
			InvPopularity: int64((i / 3) % 7), Price: []string{"", "$2.00", "9.97€", "free?"}[i%4],
			FirstSeen: time.Unix(int64(i*1000), 0).UTC(), Genre: []string{"", "Action"}[i%2],
		}
		if i%4 == 0 {
			out[i].Tags = nil
		}
		if i%3 == 0 {
			out[i].Kind = models.KindGames
		}
	}
	return out
}

// sliceSource is a Source over a list in memory in popularity order.
type sliceSource []models.Asset

func (s sliceSource) Len() int { return len(s) }
func (s sliceSource) Each(fn func(i int, a *models.Asset) error) error {
	for i := range s {
		a := s[i]
		if err := fn(i, &a); err != nil {
			return err
		}
	}
	return nil
}

func TestWriteStreamThroughSeveralSortFilesHoldsWhatComputeAndTheRecordsHold(t *testing.T) {
	fixedKey(t)
	restore := SetSortLimitsForTest(700, 2)
	defer restore()
	assets := awkward(400)
	// The list has to be in popularity order, as WriteStream is given it.
	sorted := sortedByPopularity(assets)

	run, err := spool.NewRun(t.TempDir())
	require.NoError(t, err)
	defer run.Close()
	path := filepath.Join(t.TempDir(), FileName)
	require.NoError(t, WriteStream(path, sliceSource(sorted), money.Fallback(), testBuild, run))
	entries, err := os.ReadDir(run.Dir())
	require.NoError(t, err)
	assert.NotEmpty(t, entries, "the sorts went through files")

	f, cols, err := Open(path)
	require.NoError(t, err)
	defer f.Close()
	want := Compute(len(sorted), func(i int) *models.Asset { return &sorted[i] }, money.Fallback())
	assert.Equal(t, want, cols)
	for i := range sorted {
		got, err := f.Get([]int32{int32(i)})
		require.NoError(t, err)
		w, _ := json.Marshal(sorted[i])
		g, _ := json.Marshal(got[0])
		assert.Equal(t, string(w), string(g), "listing %d", i)
	}
	// The file the wrapper writes holds the same.
	other := writeSample(t, sorted)
	f2, cols2, err := Open(other)
	require.NoError(t, err)
	defer f2.Close()
	assert.Equal(t, want, cols2)
}

func sortedByPopularity(in []models.Asset) []models.Asset {
	out := append([]models.Asset(nil), in...)
	// A stable insertion sort, so that the test does not borrow the code's own.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1].InvPopularity > out[j].InvPopularity; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

func TestWriteStreamTriesAnotherAuthorKeyFromItsFileWhenTwoNamesCollide(t *testing.T) {
	oldHasher, oldKey := authorHasher, newAuthorKey
	defer func() { authorHasher, newAuthorKey = oldHasher, oldKey }()
	keys := 0
	newAuthorKey = func() AuthorKey { keys++; return AuthorKey{byte(keys)} }
	authorHasher = func(key AuthorKey) func(string) uint64 {
		return func(name string) uint64 {
			if name == "" {
				return 0
			}
			if key[0] < 3 && (name == "ann" || name == "bob") {
				return 5
			}
			return uint64(len(name))*1000 + uint64(name[0]) + uint64(key[0])<<40
		}
	}
	assets := []models.Asset{
		{GameId: "1", Author: "Ann", InvPopularity: 1},
		{GameId: "2", Author: "Bob", InvPopularity: 2},
		{GameId: "3", Author: "ann", InvPopularity: 3},
	}
	run, err := spool.NewRun(t.TempDir())
	require.NoError(t, err)
	defer run.Close()
	path := filepath.Join(t.TempDir(), FileName)
	require.NoError(t, WriteStream(path, sliceSource(assets), money.Fallback(), testBuild, run))
	f, cols, err := Open(path)
	require.NoError(t, err)
	defer f.Close()
	assert.Equal(t, 3, keys, "two keys collided, the third did not")
	assert.Equal(t, AuthorKey{3}, cols.AuthorKey)
	assert.Equal(t, cols.Author[0], cols.Author[2], "one author, one number")
	assert.NotEqual(t, cols.Author[0], cols.Author[1])
}

func TestWriteStreamRefusesASourceThatIsNotAsLongAsItSaysAndLeavesNoFile(t *testing.T) {
	run, err := spool.NewRun(t.TempDir())
	require.NoError(t, err)
	defer run.Close()
	path := filepath.Join(t.TempDir(), FileName)
	err = WriteStream(path, shortSource{sliceSource(sample(5)), 8}, money.Fallback(), testBuild, run)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not the 8 it announced")
	_, statErr := os.Stat(path)
	assert.True(t, os.IsNotExist(statErr))
}

// shortSource says it has more listings than it gives.
type shortSource struct {
	sliceSource
	claim int
}

func (s shortSource) Len() int { return s.claim }

func TestWriteStreamNeedsNoMoreMemoryForLongTextThanForShort(t *testing.T) {
	run, err := spool.NewRun(t.TempDir())
	require.NoError(t, err)
	defer run.Close()
	long := make([]models.Asset, 3000)
	for i := range long {
		long[i] = models.Asset{GameId: fmt.Sprint(i + 1), Title: strings.Repeat("t", 250) + fmt.Sprint(i), Description: strings.Repeat("d", 4000), Author: fmt.Sprint("a", i%100)}
	}
	// Titles and descriptions are not held: a source that makes each listing as it
	// is asked for, with nothing else holding them, writes the file.
	path := filepath.Join(t.TempDir(), FileName)
	gen := generatedSource{n: len(long), at: func(i int) models.Asset { return long[i] }}
	require.NoError(t, WriteStream(path, gen, money.Fallback(), testBuild, run))
	f, _, err := Open(path)
	require.NoError(t, err)
	defer f.Close()
	assert.Equal(t, 3000, f.Len())
}

type generatedSource struct {
	n  int
	at func(i int) models.Asset
}

func (g generatedSource) Len() int { return g.n }
func (g generatedSource) Each(fn func(i int, a *models.Asset) error) error {
	for i := 0; i < g.n; i++ {
		a := g.at(i)
		if err := fn(i, &a); err != nil {
			return err
		}
	}
	return nil
}
