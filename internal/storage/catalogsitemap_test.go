package storage

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"itchgrep/internal/spool"

	bolt "go.etcd.io/bbolt"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readOld hands the chunks of a read to AddLinks one at a time, the way the
// sitemap read did before the links were sorted.
func readOld(t *testing.T, chunks [][]string, gen int) (added int, err error) {
	t.Helper()
	for _, chunk := range chunks {
		err = WithCatalog(func(c *Catalog) error {
			n, err := c.AddLinks(chunk, gen)
			added += n
			return err
		})
		if err != nil {
			return added, err
		}
	}
	return added, nil
}

// readNew collects the chunks in a LinkSpool and commits them.
func readNew(t *testing.T, ctx context.Context, chunks [][]string, gen int) (added int, err error) {
	t.Helper()
	s, err := NewLinkSpool(0)
	require.NoError(t, err)
	defer s.Close()
	for _, chunk := range chunks {
		require.NoError(t, s.Add(chunk))
	}
	return s.Commit(ctx, gen)
}

// dumpCatalog lists every key and value of the four buckets, sorted.
func dumpCatalog(t *testing.T) []string {
	t.Helper()
	var out []string
	require.NoError(t, WithCatalog(func(c *Catalog) error {
		return c.db.View(func(tx *bolt.Tx) error {
			for _, name := range [][]byte{bucketLinks, bucketTodo, bucketPages, bucketMeta} {
				if err := tx.Bucket(name).ForEach(func(k, v []byte) error {
					out = append(out, fmt.Sprintf("%s|%s|%s", name, hex.EncodeToString(k), hex.EncodeToString(v)))
					return nil
				}); err != nil {
					return err
				}
			}
			return nil
		})
	}))
	return out
}

// countdownCtx ends after Err has been asked n times, which is once for each
// batch the commit writes.
type countdownCtx struct {
	context.Context
	left int
}

func (c *countdownCtx) Err() error {
	if c.left <= 0 {
		return context.Canceled
	}
	c.left--
	return nil
}

func lowBatch(t *testing.T, n int) {
	t.Helper()
	prev := sitemapBatch
	sitemapBatch = n
	t.Cleanup(func() { sitemapBatch = prev })
}

// sitemapWorld makes links the way a sitemap lists them, in an order that has
// nothing to do with the order of the bucket.
func sitemapWorld(n int, seed uint64) []string {
	rng := rand.New(rand.NewPCG(seed, 7))
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("https://u%05d.itch.io/g%d", rng.IntN(1<<20), i)
	}
	return out
}

func cut(links []string, size int) [][]string {
	var out [][]string
	for len(links) > 0 {
		n := min(size, len(links))
		out = append(out, links[:n])
		links = links[n:]
	}
	return out
}

// the reads the equality tests run: each is a list of (links, gen).
type sitemapReadStep struct {
	chunks [][]string
	gen    int
	err    bool
}

func catalogScenarioSteps() []sitemapReadStep {
	first := sitemapWorld(3000, 1)
	messy := slices.Clone(first)
	messy = append(messy, "HTTPS://U00001.ITCH.IO/g1/", first[5]+"/", first[6]+"?x=1#top", "junk", "", "ftp://a.itch.io/x", first[5], first[5])
	messy = slices.Insert(messy, 100, first[2000], first[2999])

	rng := rand.New(rand.NewPCG(9, 9))
	second := slices.DeleteFunc(slices.Clone(first), func(string) bool { return rng.IntN(10) == 0 })
	for i := 0; i < 400; i++ {
		second = slices.Insert(second, rng.IntN(len(second)), fmt.Sprintf("https://fresh%d.itch.io/new%d", i%37, i))
	}

	third := slices.Clone(second)
	failed := cut(third, 500)
	failed = append(failed[:2], failed[3:5]...)
	failed = append(failed, cut(sitemapWorld(300, 5), 150)...)

	return []sitemapReadStep{
		{chunks: cut(messy, 700), gen: 1},
		{chunks: cut(second, 650), gen: 2},
		{chunks: failed, gen: 3},
		{chunks: cut(slices.Concat(third[:1500], sitemapWorld(200, 6), third[1500:]), 333), gen: 3},
		{chunks: cut(third, 800), gen: 4},
	}
}

func seedFinalRecord(t *testing.T, link string) {
	t.Helper()
	raw, err := json.Marshal(CatalogRecord{Outcome: CatalogOK})
	require.NoError(t, err)
	require.NoError(t, WithCatalog(func(c *Catalog) error {
		return c.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(bucketPages).Put([]byte(link), raw) })
	}))
}

func TestASortedSitemapReadGivesTheBucketsOfTheChunkByChunkRead(t *testing.T) {
	lowBatch(t, 300)
	steps := catalogScenarioSteps()
	seeded := steps[0].chunks[1][3]

	run := func(useSpool bool) (dumps [][]string, added []int) {
		catalogDir(t)
		norm, _ := NormalizeLink(seeded)
		seedFinalRecord(t, norm)
		for _, st := range steps {
			var n int
			var err error
			if useSpool {
				n, err = readNew(t, context.Background(), st.chunks, st.gen)
			} else {
				n, err = readOld(t, st.chunks, st.gen)
			}
			require.NoError(t, err)
			added = append(added, n)
			dumps = append(dumps, dumpCatalog(t))
		}
		return dumps, added
	}
	oldDumps, oldAdded := run(false)
	newDumps, newAdded := run(true)

	assert.Equal(t, oldAdded, newAdded)
	for i := range steps {
		assert.Equal(t, oldDumps[i], newDumps[i], "step %d: links, queue, records and meta are the same", i)
	}
	assert.Greater(t, oldAdded[0], 2000)
	assert.Positive(t, oldAdded[1], "the second read adds links")
	assert.Positive(t, oldAdded[2], "the read with failed files still adds what it has")
}

func TestAnUnreadableEntryStopsBothWaysOfReading(t *testing.T) {
	lowBatch(t, 300)
	world := sitemapWorld(900, 3)
	norm, _ := NormalizeLink(world[100])
	for _, useSpool := range []bool{false, true} {
		catalogDir(t)
		_, err := readOld(t, cut(world[:300], 300), 1)
		require.NoError(t, err)
		require.NoError(t, WithCatalog(func(c *Catalog) error {
			return c.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(bucketLinks).Put([]byte(norm), []byte("bad")) })
		}))
		var rerr error
		if useSpool {
			_, rerr = readNew(t, context.Background(), cut(world, 300), 2)
		} else {
			_, rerr = readOld(t, cut(world, 300), 2)
		}
		require.Error(t, rerr)
		assert.Contains(t, rerr.Error(), "unreadable entry for "+norm)
		var meta CatalogMeta
		require.NoError(t, WithCatalog(func(c *Catalog) (err error) { meta, err = c.Meta(); return }))
		assert.Equal(t, meta.Links, len(linkGens(t)), "the catalog is whole after the error")
	}
}

// linkGens is every link with the generation that stamped it.
func linkGens(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	require.NoError(t, WithCatalog(func(c *Catalog) error {
		return c.db.View(func(tx *bolt.Tx) error {
			return tx.Bucket(bucketLinks).ForEach(func(k, v []byte) error {
				_, gen, ok := decodeLinkValue(v)
				if !ok {
					gen = -1
				}
				out[string(k)] = gen
				return nil
			})
		})
	}))
	return out
}

// checkCatalog verifies what every state of the catalog must hold, however the
// reads that made it ended: the counts of the meta record, unique sequence
// numbers below NextSeq, and a queue entry for exactly the links that need one.
func checkCatalog(t *testing.T) (queued map[string]bool) {
	t.Helper()
	queued = map[string]bool{}
	require.NoError(t, WithCatalog(func(c *Catalog) error {
		return c.db.View(func(tx *bolt.Tx) error {
			meta, err := readMeta(tx)
			require.NoError(t, err)
			n, seen := 0, map[uint64]string{}
			require.NoError(t, tx.Bucket(bucketLinks).ForEach(func(k, v []byte) error {
				seq, _, ok := decodeLinkValue(v)
				require.True(t, ok)
				assert.Less(t, seq, meta.NextSeq)
				assert.NotContains(t, seen, seq, "sequence numbers are unique")
				seen[seq] = string(k)
				n++
				return nil
			}))
			assert.Equal(t, meta.Links, n)
			todo := 0
			require.NoError(t, tx.Bucket(bucketTodo).ForEach(func(k, v []byte) error {
				todo++
				queued[string(v)] = true
				seq := ^uint64FromKey(k)
				assert.Equal(t, string(v), seen[seq], "a queue entry names the link whose sequence number it holds")
				return nil
			}))
			assert.Equal(t, meta.Todo, todo)
			return nil
		})
	}))
	return queued
}

func uint64FromKey(k []byte) (n uint64) {
	for _, b := range k {
		n = n<<8 | uint64(b)
	}
	return n
}

func TestAnInterruptedReadIsRepairedByTheNextReadOfTheGeneration(t *testing.T) {
	lowBatch(t, 200)
	first := sitemapWorld(2000, 11)
	second := slices.Concat(first[:1500], sitemapWorld(300, 12), first[1500:])
	rng := rand.New(rand.NewPCG(3, 3))
	rng.Shuffle(len(second), func(i, j int) { second[i], second[j] = second[j], second[i] })

	for stop := 0; stop <= 25; stop += 5 {
		catalogDir(t)
		_, err := readOld(t, cut(first, 500), 1)
		require.NoError(t, err)

		_, err = readNew(t, &countdownCtx{Context: context.Background(), left: stop}, cut(second, 500), 2)
		if stop <= 10 {
			require.ErrorIs(t, err, context.Canceled, "stop %d", stop)
		}
		checkCatalog(t)

		_, err = readNew(t, context.Background(), cut(second, 500), 2)
		require.NoError(t, err)
		queued := checkCatalog(t)
		gens := linkGens(t)

		catalogDir(t)
		_, err = readOld(t, cut(first, 500), 1)
		require.NoError(t, err)
		_, err = readOld(t, cut(second, 500), 2)
		require.NoError(t, err)
		assert.Equal(t, gens, linkGens(t), "stop %d: every link has the generation it has after a read that was not interrupted", stop)
		assert.Equal(t, checkCatalog(t), queued, "stop %d: the same links are queued", stop)
	}
}

func TestTheOldWayIsKeptWhenThereIsNoRoomForTheSortedRead(t *testing.T) {
	catalogDir(t)
	restore := spool.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 20, nil })
	defer restore()
	s, err := NewLinkSpool(5_000_000)
	assert.Nil(t, s)
	require.ErrorIs(t, err, spool.ErrNoSpace)
}

func TestTheSortedReadLeavesNoTemporaryFiles(t *testing.T) {
	lowBatch(t, 200)
	catalogDir(t)
	_, err := readNew(t, context.Background(), cut(sitemapWorld(1500, 4), 400), 1)
	require.NoError(t, err)
	assert.Zero(t, spool.Used(Dir()))
	entries := 0
	for _, e := range strings.Split(strings.Join(dumpCatalog(t), "\n"), "\n") {
		if strings.HasPrefix(e, "links|") {
			entries++
		}
	}
	assert.Equal(t, 1500, entries)
}
