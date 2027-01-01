package listings

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"itchgrep/internal/spool"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
)

// sortBudget and sortFanIn are how much the sorts of titles and author names hold
// in memory and how many runs they merge at once. Zero is the sorter's default; a
// test lowers them to make a short list go through several files.
var sortBudget, sortFanIn = 0, 0

// SetSortLimitsForTest sets the budget and fan-in of the sorts WriteStream makes
// and returns a function that puts them back.
func SetSortLimitsForTest(budget, fanIn int) (restore func()) {
	ob, of := sortBudget, sortFanIn
	sortBudget, sortFanIn = budget, fanIn
	return func() { sortBudget, sortFanIn = ob, of }
}

// Source is a list of listings in popularity order that can be read from start
// to end, one listing at a time. The listing passed to fn is valid only during
// the call. A source is read once by WriteStream, so it may be a file read as it
// goes.
type Source interface {
	Len() int
	Each(fn func(i int, a *models.Asset) error) error
}

// builder collects the columns of listings one at a time, in popularity order.
// What is kept per listing is a handful of numbers; the titles go to a ranker
// (in memory for the webserver's own load, in a sorted file for the data
// service) and nothing else about a listing's text is kept.
type builder struct {
	c      *Columns
	rates  money.Rates
	titles titleRanker
	tagIDs map[string]uint32
	ids    []uint32
	next   int
	det    detailBuilder
}

func newBuilder(n int, rates money.Rates, titles titleRanker) *builder {
	return &builder{
		det: detailBuilder{n: n},
		c: &Columns{
			N:         n,
			Pop:       make([]int64, n),
			Recency:   make([]int64, n),
			FirstSeen: make([]int64, n),
			USD:       make([]float64, n),
			Flags:     make([]uint8, n),
			Author:    make([]uint64, n),
			TagOff:    make([]int32, n+1),
		},
		rates:  rates,
		titles: titles,
		tagIDs: make(map[string]uint32, 1024),
	}
}

// add reads the columns off the next listing.
func (b *builder) add(a *models.Asset) error {
	i := b.next
	b.next++
	c := b.c
	if err := b.titles.add(i, strings.ToLower(strings.TrimSpace(a.Title))); err != nil {
		return err
	}
	c.USD[i], _ = a.PriceUSD(b.rates)
	if a.Free() {
		c.Flags[i] |= FlagFree
	}
	if a.KindOrAsset() == models.KindGames {
		c.Flags[i] |= FlagGames
	}
	c.Flags[i] |= moreKindBits(a.Kind)
	b.det.add(i, a)
	c.Pop[i] = a.InvPopularity
	c.Recency[i] = a.RecencyRank()
	c.FirstSeen[i] = a.FirstSeenUnix()

	b.ids = b.ids[:0]
	for _, t := range a.Tags {
		id, ok := b.tagIDs[t]
		if !ok {
			id = uint32(len(c.TagSlugs))
			own := strings.Clone(t)
			b.tagIDs[own] = id
			c.TagSlugs = append(c.TagSlugs, own)
		}
		b.ids = append(b.ids, id)
	}
	slices.Sort(b.ids)
	b.ids = slices.Compact(b.ids)
	c.TagList = append(c.TagList, b.ids...)
	c.TagOff[i+1] = int32(len(c.TagList))
	return nil
}

// finish numbers the titles, which completes the columns but for the authors.
func (b *builder) finish() (*Columns, error) {
	groups, err := b.titles.groups(b.c.N)
	if err != nil {
		return nil, err
	}
	b.c.TitleGroup = groups
	b.c.Details = b.det.finish()
	return b.c, nil
}

// titleRanker numbers distinct titles in ascending order, so that listings with
// equal titles share a number. Ordering by (group, position) is the A to Z
// ordering.
type titleRanker interface {
	add(pos int, title string) error
	groups(n int) ([]int32, error)
}

// memoryTitles keeps every title and sorts them: for a list that is already
// whole in memory.
type memoryTitles struct{ titles []string }

func newMemoryTitles(n int) *memoryTitles { return &memoryTitles{titles: make([]string, n)} }

func (m *memoryTitles) add(pos int, title string) error {
	m.titles[pos] = title
	return nil
}

func (m *memoryTitles) groups(n int) ([]int32, error) {
	titles := m.titles
	order := make([]int32, n)
	for i := range order {
		order[i] = int32(i)
	}
	slices.SortFunc(order, func(a, b int32) int {
		if c := strings.Compare(titles[a], titles[b]); c != 0 {
			return c
		}
		return int(a) - int(b)
	})
	out := make([]int32, n)
	var group int32
	for r, p := range order {
		if r > 0 && titles[order[r-1]] != titles[p] {
			group++
		}
		out[p] = group
	}
	return out, nil
}

// fileTitles sorts the titles in a file with a bounded amount of memory: the
// key is the title and the value is the position, so equal titles come out in
// position order.
type fileTitles struct{ s *spool.Sorter }

func (f *fileTitles) add(pos int, title string) error {
	return f.s.Add([]byte(title), binary.BigEndian.AppendUint32(nil, uint32(pos)))
}

func (f *fileTitles) groups(n int) ([]int32, error) {
	it, err := f.s.Finish()
	if err != nil {
		return nil, err
	}
	defer it.Close()
	out := make([]int32, n)
	var prev []byte
	var group int32
	first := true
	for {
		k, v, ok, err := it.Next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return out, nil
		}
		if !first && !bytes.Equal(prev, k) {
			group++
		}
		first = false
		prev = append(prev[:0], k...)
		out[binary.BigEndian.Uint32(v)] = group
	}
}

// authorStream hashes the authors of listings that are read once, in a file.
// Every folded name goes to a file in listing order and, with its hash, to a
// sorter, so that two different names with one hash are found without holding
// the names; another key is tried, from the file, when that happens.
type authorStream struct {
	run     *spool.Run
	names   *spool.File
	path    string
	hashes  []uint64
	key     AuthorKey
	sorter  *spool.Sorter
	hash    func(string) uint64
	attempt int
}

func newAuthorStream(run *spool.Run, n int) (*authorStream, error) {
	path := run.Path("authors.names")
	f, err := spool.Create(path)
	if err != nil {
		return nil, err
	}
	a := &authorStream{run: run, names: f, path: path, hashes: make([]uint64, 0, n)}
	a.start()
	return a, nil
}

func (a *authorStream) start() {
	a.attempt++
	a.key = newAuthorKey()
	a.hash = authorHasher(a.key)
	a.sorter = spool.NewSorter(a.run, fmt.Sprintf("authors%d", a.attempt), sortBudget, sortFanIn)
	a.hashes = a.hashes[:0]
}

func (a *authorStream) add(name string) error {
	if err := spool.WriteRecord(a.names, []byte(name)); err != nil {
		return err
	}
	h := a.hash(name)
	a.hashes = append(a.hashes, h)
	if h == 0 {
		return nil
	}
	return a.sorter.Add(binary.BigEndian.AppendUint64(nil, h), []byte(name))
}

// collided says whether two different names have the same hash under the
// current key.
func (a *authorStream) collided() (bool, error) {
	it, err := a.sorter.Finish()
	if err != nil {
		return false, err
	}
	defer it.Close()
	var prevKey, prevName []byte
	for {
		k, v, ok, err := it.Next()
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
		if bytes.Equal(prevKey, k) && !bytes.Equal(prevName, v) {
			return true, nil
		}
		prevKey, prevName = append(prevKey[:0], k...), append(prevName[:0], v...)
	}
}

// settle finishes the names file and, as Compute does, tries up to maxKeyTries
// keys until no two names share a hash. It reports whether it ended with a
// collision, and puts the hashes and the key in c.
func (a *authorStream) settle(c *Columns) (bool, error) {
	if err := a.names.Close(); err != nil {
		return false, err
	}
	for {
		collided, err := a.collided()
		if err != nil {
			return false, err
		}
		if !collided {
			copy(c.Author, a.hashes)
			c.AuthorKey = a.key
			c.Collided = false
			return false, nil
		}
		if a.attempt >= maxKeyTries {
			c.AuthorKey = a.key
			c.Collided = true
			return true, nil
		}
		if err := a.rehash(); err != nil {
			return false, err
		}
	}
}

// rehash makes a new key and hashes the names again, from the file.
func (a *authorStream) rehash() error {
	a.start()
	f, err := os.Open(a.path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := spool.NewRecordReader(f, 1<<20)
	for {
		name, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		h := a.hash(string(name))
		a.hashes = append(a.hashes, h)
		if h != 0 {
			if err := a.sorter.Add(binary.BigEndian.AppendUint64(nil, h), name); err != nil {
				return err
			}
		}
	}
}
