package cache

import (
	"cmp"
	"container/heap"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"itchgrep/internal/logging"
	"itchgrep/pkg/models"
	"math"
	"slices"
	"time"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/search"
	"github.com/blevesearch/bleve/v2/search/query"
)

// docMap lets a text search be ranked, sorted and counted from the engine's
// memory instead of from the index's doc values.
//
// The index finds the matches. What a match needs besides its score (the sort
// key, the tags to count) is the same thing the engine already holds for every
// asset, so the only thing a match has to say is which asset it is. It says it
// as the index's own document number, which the index hands to the collector
// without reading anything, and pos turns that into a position in the asset
// list. Reading a doc value for every match was most of what a text search cost.
//
// This leans on two behaviors of bleve that its documentation does not promise,
// so the cache checks both when it loads a dataset (see verify) and refuses a
// dataset that fails: that a document number is the 8 bytes of
// DocumentMatch.IndexInternalID, and that it is the same number the index's
// reader reports for the document's external id. The numbers only stay put
// while the index is open read-only; a writable one renumbers documents when it
// merges segments, which is why the cache opens it that way (see openGuarded).
type docMap struct {
	// pos[n] is the position in the dataset's asset list of the asset whose
	// document is number n, or -1 for a number no document uses or a document
	// with no asset behind it (the index and assets.json are published together
	// but not atomically, so a load can find the two disagreeing). Such a match is
	// counted in the total and never shown.
	pos []int32

	// explicit is a bit per document number, set when the asset behind it is
	// explicit: the compact table a count of hidden matches reads, one word per 64
	// documents instead of two dependent loads per match. Nil when nothing is
	// explicit.
	explicit []uint64

	// rank[k][p] is where asset p stands among all assets in ordering k, counting
	// ties the way the index counts them: by the ordering's key, then InvPopularity,
	// then document number (the order the index met the documents in). A smaller
	// rank is earlier. The extra last ordering is popularity, which relevance
	// sorts fall back to for equal scores. Equal ranks cannot occur.
	rank [numOrders + 1][]int32
}

// rankPopular is the ordering that only has InvPopularity and document order,
// the tail every other ordering ends in.
const rankPopular = int(numOrders)

// docNumber reads a document number out of IndexInternalID.
func docNumber(id []byte) (uint64, error) {
	if len(id) != 8 {
		return 0, fmt.Errorf("cache: the index gave a document id of %d bytes, not 8", len(id))
	}
	return binary.BigEndian.Uint64(id), nil
}

// buildDocMap maps the documents of idx, which must be open read-only, onto
// data, and checks the mapping against what the index itself says (see verify).
// newSort says whether the index carries the field the newest ordering sorts
// by: an index that does not sorts every document equal under it, and the
// rank does the same.
func buildDocMap(idx bleve.Index, ids listSource, pop []int64, e *engine, newSort bool) (*docMap, error) {
	total := ids.Len()
	start := time.Now()
	adv, err := idx.Advanced()
	if err != nil {
		return nil, fmt.Errorf("cache: reading the index's documents: %w", err)
	}
	r, err := adv.Reader()
	if err != nil {
		return nil, fmt.Errorf("cache: reading the index's documents: %w", err)
	}
	defer r.Close()
	all, err := r.DocIDReaderAll()
	if err != nil {
		return nil, fmt.Errorf("cache: reading the index's documents: %w", err)
	}
	defer all.Close()

	// docOf[p] is the document number of the asset at p, or MaxInt32 for an asset
	// the index does not have, which sorts last and is never matched.
	docOf := make([]int32, total)
	for i := range docOf {
		docOf[i] = math.MaxInt32
	}
	dm := &docMap{}
	docs := 0
	for {
		id, err := all.Next()
		if err != nil {
			return nil, fmt.Errorf("cache: reading the index's documents: %w", err)
		}
		if id == nil {
			break
		}
		n, err := docNumber(id)
		if err != nil {
			return nil, err
		}
		if n >= math.MaxInt32 {
			return nil, fmt.Errorf("cache: the index has a document numbered %d", n)
		}
		ext, err := r.ExternalID(id)
		if err != nil {
			return nil, fmt.Errorf("cache: reading the index's documents: %w", err)
		}
		for uint64(len(dm.pos)) <= n {
			dm.pos = append(dm.pos, -1)
		}
		docs++
		p, ok := ids.Pos(ext)
		if !ok {
			continue
		}
		dm.pos[n] = int32(p)
		docOf[p] = int32(n)
	}
	if mapped := countMapped(docOf); docs != mapped || total != mapped {
		logging.Warning("The index has %d documents and the asset list %d assets, %d of them in both; documents with no asset are counted but never shown, and assets with no document are found only by a search with no text", docs, total, mapped)
	}
	if want, err := idx.DocCount(); err != nil || uint64(docs) != want {
		return nil, fmt.Errorf("cache: mapped %d documents, but the index says it has %d (%v)", docs, want, err)
	}

	dm.rank = rankTables(pop, e, docOf)
	if !newSort {
		dm.rank[orderNew] = dm.rank[rankPopular]
	}

	if err := dm.verify(idx, ids, docs); err != nil {
		return nil, err
	}
	if e != nil && e.nExplicit > 0 {
		dm.explicit = make([]uint64, (len(dm.pos)+63)/64)
		for n, p := range dm.pos {
			if p >= 0 && e.isExplicit(int(p)) {
				dm.explicit[n>>6] |= 1 << (uint(n) & 63)
			}
		}
	}
	logging.Info("Mapped %d documents onto %d assets in %v", docs, total, time.Since(start).Round(time.Millisecond))
	return dm, nil
}

// rankTables ranks every asset in every ordering k (an orderKind, or
// rankPopular for none): by its key, then InvPopularity, then document number,
// then position. It sorts once by the three tie-breakers, which every ordering
// shares, and then splits that order by each ordering's group with a stable
// counting sort, which keeps the tie-breakers' order inside a group.
func rankTables(pop []int64, e *engine, docOf []int32) [numOrders + 1][]int32 {
	base := make([]int32, len(pop))
	for i := range base {
		base[i] = int32(i)
	}
	slices.SortFunc(base, func(a, b int32) int {
		return cmp.Or(
			cmp.Compare(pop[a], pop[b]),
			cmp.Compare(docOf[a], docOf[b]),
			cmp.Compare(a, b),
		)
	})
	var out [numOrders + 1][]int32
	popular := make([]int32, len(pop))
	for r, p := range base {
		popular[p] = int32(r)
	}
	out[rankPopular] = popular
	for k := 0; k < int(numOrders); k++ {
		groups := e.groups[k]
		// start[g] is where group g begins in the ranking.
		var ng int32
		for _, g := range groups {
			ng = max(ng, g+1)
		}
		start := make([]int32, ng+1)
		for _, g := range groups {
			start[g+1]++
		}
		for g := int32(0); g < ng; g++ {
			start[g+1] += start[g]
		}
		rank := make([]int32, len(pop))
		for _, p := range base {
			g := groups[p]
			rank[p] = start[g]
			start[g]++
		}
		out[k] = rank
	}
	return out
}

// verify runs every document of the index through the same collector hook a
// search uses and checks that the number it reports maps to the asset whose id
// the index reports for that document, that a number with no asset is one whose
// id is not in the asset list, and that no document is missed or seen twice. It
// makes the two assumptions in docMap's comment facts about this index rather
// than beliefs about bleve, and it is the check that fails when an upgrade of
// bleve changes either. About as slow as the mapping itself.
func (dm *docMap) verify(idx bleve.Index, ids listSource, docs int) error {
	seen := make([]bool, len(dm.pos))
	count := 0
	maker := search.MakeDocumentMatchHandler(func(sc *search.SearchContext) (search.DocumentMatchHandler, bool, error) {
		return func(d *search.DocumentMatch) error {
			if d == nil {
				return nil
			}
			defer sc.DocumentMatchPool.Put(d)
			n, err := docNumber(d.IndexInternalID)
			if err != nil {
				return err
			}
			ext, err := sc.IndexReader.ExternalID(d.IndexInternalID)
			if err != nil {
				return err
			}
			if n >= uint64(len(dm.pos)) {
				return fmt.Errorf("cache: the index matched document %d (%q), past the %d the mapping read", n, ext, len(dm.pos))
			}
			if seen[n] {
				return fmt.Errorf("cache: the index matched document %d twice", n)
			}
			seen[n] = true
			count++
			if p := dm.pos[n]; p >= 0 {
				if id := ids.ID(int(p)); id != ext {
					return fmt.Errorf("cache: document %d is %q in the index but the mapping says %q", n, ext, id)
				}
			} else if _, ok := ids.Pos(ext); ok {
				return fmt.Errorf("cache: document %d (%q) has an asset but the mapping dropped it", n, ext)
			}
			return nil
		}, false, nil
	})
	ctx := context.WithValue(context.Background(), search.MakeDocumentMatchHandlerKey, maker)
	if _, err := idx.SearchInContext(ctx, bleve.NewSearchRequestOptions(bleve.NewMatchAllQuery(), 0, 0, false)); err != nil {
		return fmt.Errorf("cache: checking the document numbers: %w", err)
	}
	if count != docs {
		return fmt.Errorf("cache: the collector hook saw %d of the index's %d documents", count, docs)
	}
	return nil
}

// errNoDocument is what a search stops with if the index hands the collector a
// document the mapping cannot place. It cannot happen on a dataset that passed
// verify, and a search that sees it fails rather than answer wrongly.
var errNoDocument = errors.New("cache: the index returned a document the loaded mapping does not know")

// hit is one match kept by a top-k search.
type hit struct {
	score float64
	rank  int32
	pos   int32
}

// topHits is a heap of the best matches so far with the worst on top. byScore
// puts the higher score first and falls back to rank; otherwise rank decides
// alone.
type topHits struct {
	h       []hit
	byScore bool
}

func (t *topHits) worse(a, b hit) bool {
	if t.byScore && a.score != b.score {
		return a.score < b.score
	}
	if a.rank != b.rank {
		return a.rank > b.rank
	}
	// The same rank (a tie in the hidden gems ordering) is told apart by position,
	// so the same request gives the same page every time.
	return a.pos > b.pos
}
func (t *topHits) Len() int           { return len(t.h) }
func (t *topHits) Less(i, j int) bool { return t.worse(t.h[i], t.h[j]) }
func (t *topHits) Swap(i, j int)      { t.h[i], t.h[j] = t.h[j], t.h[i] }
func (t *topHits) Push(x any)         { t.h = append(t.h, x.(hit)) }
func (t *topHits) Pop() any {
	x := t.h[len(t.h)-1]
	t.h = t.h[:len(t.h)-1]
	return x
}

// collected is what one pass over the matches of a query yields.
type collected struct {
	// pos are the positions of the best k matches in order.
	pos []int32
	// total is the number of matches, including those with no asset behind them.
	total int64
	// counts is how many matches carry each tag, by the engine's tag id; nil when
	// the tags were not asked for.
	counts []int32
	// dropped is the number of matches with no asset behind them.
	dropped int
	// explicit is how many matches are explicit listings, of the catalog the pass
	// is for: the ones left out when it hides them, the ones counted in total when
	// it does not.
	explicit int64
}

// catalogSplit is how a pass over the matches of a text search counts the
// catalogs, for the tab counts. The query it runs has no catalog clause: every
// match is counted under its catalog, and only the matches of only (all of them
// when empty) are ranked, counted in total and have their tags counted. So one
// search answers for the tab it is on and for the others.
type catalogSplit struct {
	only string
	n    [models.NumKinds]int64
}

// rankKind is the index into docMap.rank for a sort.
func rankKind(sortKey string) int {
	switch sortKey {
	case models.SortTitle:
		return int(orderTitle)
	case models.SortPrice:
		return int(orderPrice)
	case models.SortRecent:
		return int(orderRecent)
	case models.SortNew:
		return int(orderNew)
	}
	return rankPopular
}

// collect runs q in the index and returns the best k matches in the order of
// sortKey, the match total, and, when wantTags is set, how many matches carry
// each tag. The index only finds and scores the matches; the rest comes from
// memory (see docMap). A catalogSplit also counts the matches of each catalog.
//
// With hide set, an explicit match is left out of the total, the tab counts, the
// tags, and the hits, and counted in collected.explicit instead; the same pass
// counts it, so a search is not made twice to say how many were hidden. Without
// hide, explicit matches are ranked like any other and counted there too.
//
// The matches are handed to a collector of this function's own rather than
// bleve's top-n collector, through the same document match handler hook
// bleve's collector calls for each match. That collector reads the sort keys
// and tags of every match from the index (a doc value read per match, the cost
// this avoids) and has no use for them here.
func (v *view) collect(ctx context.Context, q query.Query, sortKey string, like *simList, k int, wantTags bool, split *catalogSplit, hide bool, post *detailPred) (collected, error) {
	e, dm := v.eng, v.docs
	if post != nil && post.none {
		// An engine, license or other choice that nothing in the data has matches
		// no listing, whatever the text says: no search is run, and every count is
		// the zero the pass would have found.
		var out collected
		if wantTags {
			out.counts = make([]int32, len(e.tagSlugs))
		}
		return out, nil
	}
	rank := dm.rank[rankKind(sortKey)]
	byGems := sortKey == models.SortGems
	byDated := sortKey == models.SortDated
	// The likeness is a ranking of the similarity list alone, so it is read from
	// the list rather than from the ordering every asset has.
	byLikeness := sortKey == models.SortSimilar && like != nil
	top := &topHits{byScore: sortKey == models.SortRelevance}
	var out collected
	if wantTags {
		out.counts = make([]int32, len(e.tagSlugs))
	}
	var failed error
	onlyNo := -1
	if split != nil {
		onlyNo = models.KindIndex(split.only)
	}
	maker := search.MakeDocumentMatchHandler(func(sc *search.SearchContext) (search.DocumentMatchHandler, bool, error) {
		return func(d *search.DocumentMatch) error {
			if d == nil {
				return nil
			}
			score := d.Score
			n, err := docNumber(d.IndexInternalID)
			sc.DocumentMatchPool.Put(d)
			if err != nil {
				failed = err
				return err
			}
			if n >= uint64(len(dm.pos)) {
				failed = errNoDocument
				return failed
			}
			p := dm.pos[n]
			if p < 0 {
				out.dropped++
				return nil
			}
			if post != nil && !post.ok(e, int(p)) {
				return nil
			}
			x := e.isExplicit(int(p))
			if split != nil {
				if x && hide {
					if split.only == "" || int(e.kindNo[p]) == onlyNo {
						out.explicit++
					}
					return nil
				}
				split.n[e.kindNo[p]]++
				if split.only != "" && int(e.kindNo[p]) != onlyNo {
					return nil
				}
				out.total++
			} else if x && hide {
				out.explicit++
				return nil
			} else if post != nil {
				out.total++
			}
			if x {
				out.explicit++
			}
			if wantTags {
				for _, t := range e.tagList[e.tagOff[p]:e.tagOff[p+1]] {
					out.counts[t]++
				}
			}
			if k == 0 {
				return nil
			}
			h := hit{score: score, rank: rank[p], pos: p}
			if byLikeness {
				h.rank = like.rankOf(p)
			}
			if byGems {
				h.rank = e.gemRank(p)
			}
			if byDated {
				h.rank = e.datedRank(p)
			}
			if len(top.h) < k {
				heap.Push(top, h)
			} else if top.worse(top.h[0], h) {
				top.h[0] = h
				heap.Fix(top, 0)
			}
			return nil
		}, false, nil
	})
	req := bleve.NewSearchRequestOptions(q, 0, 0, false)
	res, err := v.indexSearch(context.WithValue(ctx, search.MakeDocumentMatchHandlerKey, maker), req)
	if err != nil {
		if failed != nil {
			return collected{}, failed
		}
		return collected{}, err
	}
	if split == nil && post == nil {
		// Hidden matches are in the index's total and not in the answer.
		out.total = int64(res.Total)
		if hide {
			out.total -= out.explicit
		}
	}
	out.pos = make([]int32, len(top.h))
	for i := len(out.pos) - 1; i >= 0; i-- {
		out.pos[i] = heap.Pop(top).(hit).pos
	}
	return out, nil
}

// countMatches is how many documents match q, and nothing else: no ranking, no
// hits, no tags. The matches are handed to a handler that drops them, so the
// index only walks its postings.
func (v *view) countMatches(ctx context.Context, q query.Query, hide bool) (int64, error) {
	var hidden int64
	dm := v.docs
	maker := search.MakeDocumentMatchHandler(func(sc *search.SearchContext) (search.DocumentMatchHandler, bool, error) {
		return func(d *search.DocumentMatch) error {
			if d == nil {
				return nil
			}
			if !hide || len(dm.explicit) == 0 {
				sc.DocumentMatchPool.Put(d)
				return nil
			}
			n, err := docNumber(d.IndexInternalID)
			sc.DocumentMatchPool.Put(d)
			if err != nil {
				return err
			}
			if n >= uint64(len(dm.pos)) {
				return errNoDocument
			}
			if dm.explicit[n>>6]>>(n&63)&1 != 0 {
				hidden++
			}
			return nil
		}, false, nil
	})
	res, err := v.indexSearch(context.WithValue(ctx, search.MakeDocumentMatchHandlerKey, maker), bleve.NewSearchRequestOptions(q, 0, 0, false))
	if err != nil {
		return 0, err
	}
	return int64(res.Total) - hidden, nil
}

// countKinds is how many matches of q each catalog holds, in one search that
// ranks nothing: the tab counts of a request whose answer did not count them. An
// explicit match is left out when hide is set, and a match that fails post is
// not counted.
//
// dropped is how many matches have no asset behind them, which no catalog can be
// told for.
func (v *view) countKinds(ctx context.Context, q query.Query, hide bool, post *detailPred) (n [models.NumKinds]int64, dropped int, err error) {
	e, dm := v.eng, v.docs
	if post != nil && post.none {
		return n, 0, nil // see collect: nothing matches, so no search is run
	}
	maker := search.MakeDocumentMatchHandler(func(sc *search.SearchContext) (search.DocumentMatchHandler, bool, error) {
		return func(d *search.DocumentMatch) error {
			if d == nil {
				return nil
			}
			id, err := docNumber(d.IndexInternalID)
			sc.DocumentMatchPool.Put(d)
			if err != nil {
				return err
			}
			if id >= uint64(len(dm.pos)) {
				return errNoDocument
			}
			p := dm.pos[id]
			if p < 0 {
				dropped++
				return nil
			}
			if (post != nil && !post.ok(e, int(p))) || (hide && e.isExplicit(int(p))) {
				return nil
			}
			n[e.kindNo[p]]++
			return nil
		}, false, nil
	})
	_, err = v.indexSearch(context.WithValue(ctx, search.MakeDocumentMatchHandlerKey, maker), bleve.NewSearchRequestOptions(q, 0, 0, false))
	return n, dropped, err
}

// countMapped is how many assets have a document.
func countMapped(docOf []int32) int {
	n := 0
	for _, d := range docOf {
		if d != math.MaxInt32 {
			n++
		}
	}
	return n
}
