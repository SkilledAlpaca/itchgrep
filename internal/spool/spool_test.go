package spool

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pair struct{ k, v []byte }

func drain(t *testing.T, it *Iterator) []pair {
	t.Helper()
	var out []pair
	for {
		k, v, ok, err := it.Next()
		require.NoError(t, err)
		if !ok {
			return out
		}
		out = append(out, pair{slices.Clone(k), slices.Clone(v)})
	}
}

func sortedCopy(in []pair) []pair {
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b pair) int {
		if c := bytes.Compare(a.k, b.k); c != 0 {
			return c
		}
		return bytes.Compare(a.v, b.v)
	})
	return out
}

func TestSorterOrdersPairsInMemoryAndAcrossRunsAndMergePasses(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	var in []pair
	for i := 0; i < 3000; i++ {
		k := make([]byte, rng.IntN(12))
		for j := range k {
			k[j] = byte('a' + rng.IntN(3))
		}
		v := binary.BigEndian.AppendUint32(nil, uint32(i))
		if i%7 == 0 {
			v = bytes.Repeat(v, 200)
		}
		in = append(in, pair{k, v})
	}
	want := sortedCopy(in)

	for _, tc := range []struct {
		name         string
		budget, fan  int
		wantRunsOver int
	}{
		{"one run in memory", 1 << 30, 4, 0},
		{"several runs, one merge", 20000, 64, 3},
		{"many runs, several passes", 4000, 3, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, err := NewRun(t.TempDir())
			require.NoError(t, err)
			defer run.Close()
			s := NewSorter(run, "t", tc.budget, tc.fan)
			for _, p := range in {
				require.NoError(t, s.Add(p.k, p.v))
			}
			assert.Equal(t, len(in), s.Len())
			it, err := s.Finish()
			require.NoError(t, err)
			defer it.Close()
			got := drain(t, it)
			if tc.wantRunsOver > 0 {
				assert.GreaterOrEqual(t, s.Runs(), 2, "the pairs went through files")
			} else {
				assert.Zero(t, s.Runs())
			}
			require.Equal(t, len(want), len(got))
			for i := range want {
				require.True(t, bytes.Equal(want[i].k, got[i].k) && bytes.Equal(want[i].v, got[i].v), "pair %d", i)
			}
		})
	}
}

func runFiles(t *testing.T, run *Run) []string {
	t.Helper()
	entries, err := os.ReadDir(run.Dir())
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestClosingTheIteratorRemovesTheRunFilesAndMayBeDoneTwice(t *testing.T) {
	for name, fanIn := range map[string]int{"one merge": 0, "several passes": 2} {
		t.Run(name, func(t *testing.T) {
			run, err := NewRun(t.TempDir())
			require.NoError(t, err)
			defer run.Close()
			s := NewSorter(run, "x", 400, fanIn)
			for i := 0; i < 300; i++ {
				require.NoError(t, s.Add([]byte(fmt.Sprintf("key%05d", (i*7919)%300)), []byte("value")))
			}
			require.Greater(t, s.Runs(), 2)
			it, err := s.Finish()
			require.NoError(t, err)
			assert.Nil(t, s.arena, "the buffer is let go once the runs are written")
			assert.NotEmpty(t, runFiles(t, run), "the files exist while the pairs are read")
			n := 0
			for {
				_, _, ok, err := it.Next()
				require.NoError(t, err)
				if !ok {
					break
				}
				n++
			}
			assert.Equal(t, 300, n)

			require.NoError(t, it.Close())
			assert.Empty(t, runFiles(t, run), "the run files, the merged ones too, are gone after Close, before the run is closed")
			assert.NoError(t, it.Close())
		})
	}
}

func TestSorterOfNothingIsEmpty(t *testing.T) {
	run, err := NewRun(t.TempDir())
	require.NoError(t, err)
	defer run.Close()
	it, err := NewSorter(run, "t", 0, 0).Finish()
	require.NoError(t, err)
	assert.Empty(t, drain(t, it))
}

func TestRecordReaderTellsACutFileFromAnEnd(t *testing.T) {
	var b bytes.Buffer
	require.NoError(t, WriteRecord(&b, []byte("hello")))
	require.NoError(t, WriteRecord(&b, nil))
	r := NewRecordReader(bytes.NewReader(b.Bytes()), 16)
	got, err := r.Next()
	require.NoError(t, err)
	assert.Equal(t, "hello", string(got))
	got, err = r.Next()
	require.NoError(t, err)
	assert.Empty(t, got)
	_, err = r.Next()
	assert.Equal(t, io.EOF, err)

	r = NewRecordReader(bytes.NewReader(b.Bytes()[:3]), 16)
	_, err = r.Next()
	assert.ErrorIs(t, err, ErrShort)
}

func TestRunRemovesItsFolderAndCleanStaleOnlyTakesWhatNobodyHolds(t *testing.T) {
	dir := t.TempDir()
	live, err := NewRun(dir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(live.Path("a"), []byte("x"), 0o644))

	// A run whose process died: the folder and the lock file are there, and
	// nobody holds the lock.
	root := Root(dir)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "run-1-1"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "run-1-1", "big"), make([]byte, 1000), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "run-1-1.lock"), nil, 0o644))
	// A folder with no lock file, old enough to be an orphan, and one too new.
	require.NoError(t, os.MkdirAll(filepath.Join(root, "orphan"), 0o755))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(root, "orphan"), old, old))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "fresh"), 0o755))

	assert.Equal(t, 2, CleanStale(dir))
	_, err = os.Stat(filepath.Join(root, "run-1-1"))
	assert.True(t, os.IsNotExist(err), "the dead run's folder is gone")
	_, err = os.Stat(filepath.Join(root, "run-1-1.lock"))
	assert.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(root, "orphan"))
	assert.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(root, "fresh"))
	assert.NoError(t, err, "a new folder with no lock yet is left alone")
	_, err = os.Stat(live.Path("a"))
	assert.NoError(t, err, "the run that holds its lock is never removed")

	assert.Equal(t, int64(1), Used(dir))
	require.NoError(t, live.Close())
	require.NoError(t, live.Close(), "closing twice is harmless")
	_, err = os.Stat(live.Dir())
	assert.True(t, os.IsNotExist(err))
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), "run-", "no run folder or lock file is left")
	}
}

func TestCheckSpaceRefusesWithAClearError(t *testing.T) {
	restore := SetFreeBytesForTest(func(string) (uint64, error) { return 3 << 30, nil })
	defer restore()
	assert.NoError(t, CheckSpace("/data", 2<<30, "the publish"))
	err := CheckSpace("/data", 5<<30, "the publish")
	require.ErrorIs(t, err, ErrNoSpace)
	assert.Contains(t, err.Error(), "5.0 GiB")
	assert.Contains(t, err.Error(), "3.0 GiB")
	assert.Contains(t, err.Error(), "stays online")

	SetFreeBytesForTest(func(string) (uint64, error) { return 0, fmt.Errorf("no statfs") })
	assert.NoError(t, CheckSpace("/data", 5<<30, "the publish"), "a volume that cannot be measured does not block")
}

func TestFileSyncsInStepsAndCountsWhatItWrote(t *testing.T) {
	dir := t.TempDir()
	f, err := Create(filepath.Join(dir, "f"))
	require.NoError(t, err)
	chunk := make([]byte, 1<<20)
	for i := 0; i < SyncStep>>20+3; i++ {
		_, err := f.Write(chunk)
		require.NoError(t, err)
	}
	require.NoError(t, f.Close())
	assert.Equal(t, int64((SyncStep>>20+3)<<20), f.Written())
	_, err = Create(filepath.Join(dir, "f"))
	assert.Error(t, err, "an existing file is never overwritten")
}
