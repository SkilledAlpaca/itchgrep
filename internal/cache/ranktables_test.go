package cache

import (
	"cmp"
	"math/rand"
	"slices"
	"testing"
)

// rankByOld is the algorithm rankTables replaced: one full sort per ordering.
func rankByOld(pop []int64, e *engine, docOf []int32, k int) []int32 {
	order := make([]int32, len(pop))
	for i := range order {
		order[i] = int32(i)
	}
	group := func(p int32) int32 {
		if k == rankPopular {
			return 0
		}
		return e.groups[k][p]
	}
	slices.SortFunc(order, func(a, b int32) int {
		return cmp.Or(
			cmp.Compare(group(a), group(b)),
			cmp.Compare(pop[a], pop[b]),
			cmp.Compare(docOf[a], docOf[b]),
			cmp.Compare(a, b),
		)
	})
	rank := make([]int32, len(pop))
	for r, p := range order {
		rank[p] = int32(r)
	}
	return rank
}

func TestRankTablesMatchTheOneSortPerOrderingAlgorithm(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for _, n := range []int{0, 1, 2, 50, 5000} {
		pop := make([]int64, n)
		docOf := make([]int32, n)
		e := &engine{n: n}
		for k := range e.groups {
			e.groups[k] = make([]int32, n)
		}
		for i := 0; i < n; i++ {
			// Few distinct values, so that ties and every tie-breaker are used.
			pop[i] = int64(rng.Intn(20))
			docOf[i] = int32(rng.Intn(30))
			if rng.Intn(10) == 0 {
				docOf[i] = 1<<31 - 1
			}
			for k := range e.groups {
				e.groups[k][i] = int32(rng.Intn(1 + 3*(k+1)))
			}
		}
		// Groups are dense from zero, as the engine makes them.
		for k := range e.groups {
			seen := map[int32]bool{}
			for _, g := range e.groups[k] {
				seen[g] = true
			}
			keys := make([]int32, 0, len(seen))
			for g := range seen {
				keys = append(keys, g)
			}
			slices.Sort(keys)
			dense := map[int32]int32{}
			for i, g := range keys {
				dense[g] = int32(i)
			}
			for i, g := range e.groups[k] {
				e.groups[k][i] = dense[g]
			}
		}
		got := rankTables(pop, e, docOf)
		for k := range got {
			if want := rankByOld(pop, e, docOf, k); !slices.Equal(got[k], want) {
				t.Fatalf("n=%d ordering %d: ranks differ from the old algorithm", n, k)
			}
		}
	}
}
