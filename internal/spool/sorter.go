package spool

import (
	"bytes"
	"container/heap"
	"fmt"
	"io"
	"os"
	"slices"
)

// Sorter sorts pairs of a key and a value that do not fit in memory. Pairs are
// collected up to a budget of bytes, sorted and written to a file (a run); when
// the pairs are all in, the runs are merged, no more than FanIn at a time, so
// the memory it needs is the budget plus a small buffer for each run being
// merged, however many pairs there are. Pairs come out in ascending order of
// key and then of value, which makes the order total: the same pairs always
// come out in the same order.
type Sorter struct {
	run    *Run
	prefix string
	budget int
	fanIn  int

	arena []byte
	ents  []sortEnt
	runs  []sortRun
	seq   int
	count int
}

// sortRun is a run file and how many pairs it holds, so that a file cut at a
// record boundary is found when it is read.
type sortRun struct {
	path string
	n    int
}

type sortEnt struct{ off, klen, vlen uint32 }

// DefaultBudget and DefaultFanIn are what NewSorter uses for a zero budget or
// fan-in: 48 MiB held at a time, and 48 runs merged at a time with 256 KiB of
// read buffer for each.
const (
	DefaultBudget = 48 << 20
	DefaultFanIn  = 48
	runBuffer     = 256 << 10
)

// NewSorter makes a sorter that keeps its runs in run's folder under names that
// start with prefix. budget is how many bytes of pairs it holds before it writes
// a run, and fanIn is how many runs it merges at once.
func NewSorter(run *Run, prefix string, budget, fanIn int) *Sorter {
	if budget <= 0 {
		budget = DefaultBudget
	}
	if fanIn < 2 {
		fanIn = DefaultFanIn
	}
	return &Sorter{run: run, prefix: prefix, budget: budget, fanIn: fanIn}
}

// Add adds a pair. Both slices are copied.
func (s *Sorter) Add(key, val []byte) error {
	if uint64(len(s.arena))+uint64(len(key))+uint64(len(val)) >= 1<<32-1 {
		if err := s.spill(); err != nil {
			return err
		}
	}
	s.ents = append(s.ents, sortEnt{off: uint32(len(s.arena)), klen: uint32(len(key)), vlen: uint32(len(val))})
	s.arena = append(s.arena, key...)
	s.arena = append(s.arena, val...)
	s.count++
	if len(s.arena)+len(s.ents)*12 >= s.budget {
		return s.spill()
	}
	return nil
}

// Len is how many pairs were added.
func (s *Sorter) Len() int { return s.count }

// Runs is how many run files exist now, for tests.
func (s *Sorter) Runs() int { return len(s.runs) }

func (s *Sorter) key(e sortEnt) []byte { return s.arena[e.off : e.off+e.klen] }
func (s *Sorter) val(e sortEnt) []byte { return s.arena[e.off+e.klen : e.off+e.klen+e.vlen] }

func (s *Sorter) sortMemory() {
	slices.SortFunc(s.ents, func(a, b sortEnt) int {
		if c := bytes.Compare(s.key(a), s.key(b)); c != 0 {
			return c
		}
		return bytes.Compare(s.val(a), s.val(b))
	})
}

// spill sorts what is in memory and writes it as a run.
func (s *Sorter) spill() error {
	if len(s.ents) == 0 {
		return nil
	}
	s.sortMemory()
	path := s.newRunPath()
	f, err := Create(path)
	if err != nil {
		return fmt.Errorf("spool: %w", err)
	}
	for _, e := range s.ents {
		if err := writePair(f, s.key(e), s.val(e)); err != nil {
			f.Abort()
			return fmt.Errorf("spool: writing %s: %w", path, err)
		}
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("spool: writing %s: %w", path, err)
	}
	s.runs = append(s.runs, sortRun{path: path, n: len(s.ents)})
	s.arena, s.ents = s.arena[:0], s.ents[:0]
	return nil
}

func (s *Sorter) newRunPath() string {
	s.seq++
	return s.run.Path(fmt.Sprintf("%s-%05d.run", s.prefix, s.seq))
}

func writePair(w io.Writer, k, v []byte) error {
	if err := WriteRecord(w, k); err != nil {
		return err
	}
	return WriteRecord(w, v)
}

// Iterator reads the sorted pairs. The slices Next returns are valid until the
// next call.
type Iterator struct {
	mem   *Sorter
	memAt int

	h       runHeap
	pending *runReader
	files   []*os.File
	paths   []string

	// want is how many pairs the runs hold together, and got how many have been
	// returned: a run cut at a record boundary reads without error, and only the
	// count tells.
	want, got int
}

// openRuns opens the run files and primes the merge.
func openRuns(runs []sortRun) (*Iterator, error) {
	it := &Iterator{}
	for _, r := range runs {
		it.paths = append(it.paths, r.path)
		it.want += r.n
	}
	for _, r := range runs {
		f, err := os.Open(r.path)
		if err != nil {
			it.Close()
			return nil, fmt.Errorf("spool: %w", err)
		}
		it.files = append(it.files, f)
		rr := &runReader{r: NewRecordReader(f, runBuffer), idx: len(it.h)}
		ok, err := rr.advance()
		if err != nil {
			it.Close()
			return nil, err
		}
		if ok {
			it.h = append(it.h, rr)
		}
	}
	heap.Init(&it.h)
	return it, nil
}

// Finish ends the adding and returns the pairs in order. The sorter must not be
// used after it, other than through the iterator. The iterator's Close removes
// the run files (the run's Close would too, later), so that the disk they hold
// is free as soon as the pairs have been read.
func (s *Sorter) Finish() (*Iterator, error) {
	if len(s.runs) == 0 {
		s.sortMemory()
		return &Iterator{mem: s}, nil
	}
	if err := s.spill(); err != nil {
		return nil, err
	}
	// The pairs are all in files now; the buffer is not needed while they merge.
	s.arena, s.ents = nil, nil
	for len(s.runs) > s.fanIn {
		var next []sortRun
		for i := 0; i < len(s.runs); i += s.fanIn {
			group := s.runs[i:min(i+s.fanIn, len(s.runs))]
			if len(group) == 1 {
				next = append(next, group[0])
				continue
			}
			merged, err := s.mergeToFile(group)
			if err != nil {
				return nil, err
			}
			next = append(next, merged)
		}
		s.runs = next
	}
	return openRuns(s.runs)
}

// mergeToFile merges the runs in group into one new run and removes them. It
// fails when the runs yield fewer pairs than they were written with.
func (s *Sorter) mergeToFile(group []sortRun) (sortRun, error) {
	it, err := openRuns(group)
	if err != nil {
		return sortRun{}, err
	}
	out := s.newRunPath()
	f, err := Create(out)
	if err != nil {
		it.Close()
		return sortRun{}, fmt.Errorf("spool: %w", err)
	}
	for {
		k, v, ok, err := it.Next()
		if err != nil {
			f.Abort()
			it.Close()
			return sortRun{}, err
		}
		if !ok {
			break
		}
		if err := writePair(f, k, v); err != nil {
			f.Abort()
			it.Close()
			return sortRun{}, fmt.Errorf("spool: writing %s: %w", out, err)
		}
	}
	if err := f.Close(); err != nil {
		it.Close()
		return sortRun{}, fmt.Errorf("spool: writing %s: %w", out, err)
	}
	n := it.got
	if err := it.Close(); err != nil {
		return sortRun{}, fmt.Errorf("spool: %w", err)
	}
	return sortRun{path: out, n: n}, nil
}

// Next returns the next pair, and false when there are no more.
func (it *Iterator) Next() (key, val []byte, ok bool, err error) {
	if it.mem != nil {
		s := it.mem
		if it.memAt >= len(s.ents) {
			return nil, nil, false, nil
		}
		e := s.ents[it.memAt]
		it.memAt++
		return s.key(e), s.val(e), true, nil
	}
	if it.pending != nil {
		more, err := it.pending.advance()
		if err != nil {
			return nil, nil, false, err
		}
		if more {
			heap.Fix(&it.h, it.pending.idx)
		} else {
			heap.Remove(&it.h, it.pending.idx)
		}
		it.pending = nil
	}
	if len(it.h) == 0 {
		if it.got != it.want {
			return nil, nil, false, fmt.Errorf("%w: the runs gave %d pairs of the %d written", ErrShort, it.got, it.want)
		}
		return nil, nil, false, nil
	}
	top := it.h[0]
	it.pending = top
	it.got++
	return top.key, top.val, true, nil
}

// Close closes the run files and removes them. It is safe to call twice.
func (it *Iterator) Close() error {
	var first error
	for _, f := range it.files {
		if err := f.Close(); err != nil && first == nil {
			first = err
		}
	}
	it.files = nil
	for _, p := range it.paths {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) && first == nil {
			first = err
		}
	}
	it.paths = nil
	if it.mem != nil {
		it.mem.arena, it.mem.ents = nil, nil
	}
	return first
}

// runReader reads the pairs of one run, keeping the current one.
type runReader struct {
	r        *RecordReader
	key, val []byte
	idx      int
}

func (r *runReader) advance() (bool, error) {
	k, err := r.r.Next()
	if err == io.EOF {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	r.key = append(r.key[:0], k...)
	v, err := r.r.Next()
	if err != nil {
		if err == io.EOF {
			err = ErrShort
		}
		return false, err
	}
	r.val = append(r.val[:0], v...)
	return true, nil
}

type runHeap []*runReader

func (h runHeap) Len() int { return len(h) }
func (h runHeap) Less(i, j int) bool {
	if c := bytes.Compare(h[i].key, h[j].key); c != 0 {
		return c < 0
	}
	return bytes.Compare(h[i].val, h[j].val) < 0
}
func (h runHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].idx, h[j].idx = i, j
}
func (h *runHeap) Push(x any) {
	r := x.(*runReader)
	r.idx = len(*h)
	*h = append(*h, r)
}
func (h *runHeap) Pop() any {
	old := *h
	n := len(old)
	r := old[n-1]
	*h = old[:n-1]
	return r
}
