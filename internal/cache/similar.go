package cache

import (
	"cmp"
	"container/heap"
	"context"
	"itchgrep/pkg/models"
	"math"
	"slices"
	"strconv"
	"sync"
)

// What "similar" means, in one place.
//
// A listing is its tags, each weighted by how much it tells: ln(1 + N/n) for a
// tag n of the N listings carry, so "unreal-engine" counts for less than
// "monster-taming". The likeness of two listings is the weighted cosine of their
// tag sets: the squared weights of the tags they share, over the product of the
// two lengths. A listing that carries every tag there is does not win by that.
// Titles, descriptions, and authors are not read; a listing's genre is already
// one of its tags.
//
// The list for a source is the best similarCap of each catalog that share at
// least two tags with it (one, when the source has only one) and score at least
// similarFloor.
const (
	// similarCap is how many listings of each catalog a list holds. Per catalog
	// rather than across both: the visitor who opens a game's list and switches
	// to Assets would otherwise find it empty whenever 500 games ranked higher.
	// The three tab counts therefore add up to at most twice this.
	similarCap = 500

	// similarFloor is the least score a listing needs. Chosen on the real
	// catalog: read 20 listings at random from each score band for five
	// sources of both catalogs, about two in three from 0.25 up were things a
	// person would call related, 0.20 to 0.25 fewer than half, 0.15 to 0.20 one
	// in six. It only matters to sources with fewer than similarCap close
	// neighbors; the cap decides for the common ones.
	similarFloor = 0.25

	// similarMinShared is how many tags a listing must share with the source,
	// or the source's own count when it has fewer.
	similarMinShared = 2
)

// weighTags fills tagWeight and norm from the tag lists, which must be loaded.
func (e *engine) weighTags(n int) {
	count := make([]int, len(e.tagSlugs))
	for _, t := range e.tagList {
		count[t]++
	}
	e.tagWeight = make([]float64, len(e.tagSlugs))
	for id, c := range count {
		e.tagWeight[id] = math.Log(1 + float64(n)/float64(c))
	}
	e.norm = make([]float64, n)
	for i := 0; i < n; i++ {
		var sq float64
		for _, t := range e.tagList[e.tagOff[i]:e.tagOff[i+1]] {
			w := e.tagWeight[t]
			sq += w * w
		}
		e.norm[i] = math.Sqrt(sq)
	}
}

// simList is the listings similar to one source, immutable once built and shared
// by every request that asks for it.
type simList struct {
	// pos are the positions in the asset list, most similar first: score, then
	// popularity order (position), so the order is the same on every request.
	pos []int32
	// byPos are the same positions in popularity order, and rankAt[k] is where
	// byPos[k] stands in pos.
	byPos  []int32
	rankAt []int32
	// noTags is set when the source has no tags, so nothing can be compared.
	noTags bool

	src  listSource
	once sync.Once
	ids  []string
}

// rankOf is the place of the listing at position p in the list, which must be
// in it.
func (l *simList) rankOf(p int32) int32 {
	k, _ := slices.BinarySearch(l.byPos, p)
	return l.rankAt[k]
}

// has reports whether the listing at position p is in the list.
func (l *simList) has(p int32) bool {
	_, ok := slices.BinarySearch(l.byPos, p)
	return ok
}

// gameIDs are the listings' ids, for a query the search index answers.
func (l *simList) gameIDs() []string {
	l.once.Do(func() {
		l.ids = make([]string, len(l.pos))
		for i, p := range l.pos {
			l.ids[i] = l.src.ID(int(p))
		}
	})
	return l.ids
}

// quantize rounds a score to nine decimals. Machines that fuse a multiply and an
// add give sums that differ in the last bit; without this two listings that
// tie on paper could be ordered by that noise, differently on each machine.
func quantize(score float64) float64 { return math.Round(score*1e9) / 1e9 }

// scored is one candidate of a list under construction.
type scored struct {
	score float64
	pos   int32
}

// worse reports whether a ranks below b: a lower score, or the same score and
// a later position.
func (a scored) worse(b scored) bool {
	if a.score != b.score {
		return a.score < b.score
	}
	return a.pos > b.pos
}

// compare orders best first.
func (a scored) compare(b scored) int {
	switch {
	case a.worse(b):
		return 1
	case b.worse(a):
		return -1
	}
	return 0
}

// bestHeap keeps the best similarCap candidates, the worst on top.
type bestHeap []scored

func (h bestHeap) Len() int           { return len(h) }
func (h bestHeap) Less(i, j int) bool { return h[i].worse(h[j]) }
func (h bestHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *bestHeap) Push(x any)        { *h = append(*h, x.(scored)) }
func (h *bestHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

func (h *bestHeap) offer(c scored) {
	if len(*h) < similarCap {
		heap.Push(h, c)
	} else if (*h)[0].worse(c) {
		(*h)[0] = c
		heap.Fix(h, 0)
	}
}

// sorted is the heap's candidates best first.
func (h bestHeap) sorted() []scored {
	out := slices.Clone(h)
	slices.SortFunc(out, scored.compare)
	return out
}

// similarTo builds the list for the listing at position src: one pass over the
// tags of every listing, no index.
func (e *engine) similarTo(src int, ids listSource) *simList {
	srcTags := e.tagList[e.tagOff[src]:e.tagOff[src+1]]
	out := &simList{src: ids}
	if len(srcTags) == 0 {
		out.noTags = true
		return out
	}
	// sq[t] is the squared weight of a tag the source carries, zero for any other.
	sq := make([]float64, len(e.tagSlugs))
	for _, t := range srcTags {
		sq[t] = e.tagWeight[t] * e.tagWeight[t]
	}
	srcNorm := e.norm[src]
	need := min(similarMinShared, len(srcTags))

	var games, assets, more bestHeap
	for i := 0; i < e.n; i++ {
		if i == src {
			continue
		}
		var dot float64
		shared := 0
		for _, t := range e.tagList[e.tagOff[i]:e.tagOff[i+1]] {
			if s := sq[t]; s > 0 {
				dot += s
				shared++
			}
		}
		if shared < need {
			continue
		}
		score := quantize(dot / (srcNorm * e.norm[i]))
		if score < quantize(similarFloor) {
			continue
		}
		switch e.kindNo[i] {
		case 1:
			games.offer(scored{score, int32(i)})
		case 0:
			assets.offer(scored{score, int32(i)})
		default:
			more.offer(scored{score, int32(i)})
		}
	}

	all := append(append(games.sorted(), assets.sorted()...), more.sorted()...)
	slices.SortFunc(all, scored.compare)
	out.pos = make([]int32, len(all))
	for k, c := range all {
		out.pos[k] = c.pos
	}
	out.byPos = slices.Clone(out.pos)
	slices.Sort(out.byPos)
	out.rankAt = make([]int32, len(out.pos))
	for k, p := range out.pos {
		i, _ := slices.BinarySearch(out.byPos, p)
		out.rankAt[i] = int32(k)
	}
	return out
}

// simCacheSize is how many sources' lists a dataset keeps. A list is about
// 12 KB (500 positions of each catalog, three int32 slices of them), so 512 are
// about 6 MB, twice that while a refresh has swapped in the next dataset and the
// last requests still read the old one. They live in a cache of their own so
// that a crawler walking every source evicts only other lists, never the answers
// of the searches people are making.
const simCacheSize = 512

// simSlotCount is how many lists may be built at once. A build is a pass over
// the whole catalog's tags, a few milliseconds of one core; two at a time keep
// a crawl of different sources from taking every core from the front page, and
// the wait for a slot ends in ErrBusy (a 503 with Retry-After) like a search's.
const simSlotCount = 2

// similar is the list of listings similar to the source at position src, built
// once per dataset and source: concurrent requests for it share one build. The
// build takes a slot only a build takes.
func (v *view) similar(ctx context.Context, src int) (*simList, error) {
	if v.sims == nil {
		return v.eng.similarTo(src, v.src), nil
	}
	ent, err := v.sims.getContext(ctx, strconv.Itoa(src), func(ctx context.Context) (*hitEntry, error) {
		release, err := v.simSlots.acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
		return &hitEntry{sim: v.eng.similarTo(src, v.src)}, nil
	})
	if err != nil {
		return nil, err
	}
	return ent.sim, nil
}

// sortLike puts matched, which holds positions in popularity order, in the order
// of sortKey. Ties in a key end in popularity order, as the orderings of every
// listing do.
func (e *engine) sortLike(matched []int32, sim *simList, sortKey string) {
	var group []int32
	switch sortKey {
	case models.SortSimilar:
		slices.SortFunc(matched, func(a, b int32) int { return cmp.Compare(sim.rankOf(a), sim.rankOf(b)) })
		return
	case models.SortTitle:
		group = e.groups[orderTitle]
	case models.SortPrice:
		group = e.groups[orderPrice]
	case models.SortRecent:
		group = e.groups[orderRecent]
	case models.SortNew:
		group = e.groups[orderNew]
	case models.SortGems:
		slices.SortFunc(matched, func(a, b int32) int { return cmp.Or(cmp.Compare(e.gemRank(a), e.gemRank(b)), cmp.Compare(a, b)) })
		return
	case models.SortDated:
		slices.SortFunc(matched, func(a, b int32) int { return cmp.Or(cmp.Compare(e.datedRank(a), e.datedRank(b)), cmp.Compare(a, b)) })
		return
	default:
		return
	}
	slices.SortFunc(matched, func(a, b int32) int { return cmp.Or(cmp.Compare(group[a], group[b]), cmp.Compare(a, b)) })
}
