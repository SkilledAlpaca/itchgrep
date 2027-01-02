package cache

import (
	"cmp"
	"math/rand"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// sortedOld is the closure orderByKey replaced: a sort of positions with the
// key read through a comparison function, then groups from neighboring keys.
func sortedOld(n int, less func(a, b int32) int) (out, groups []int32) {
	out = make([]int32, n)
	for i := range out {
		out[i] = int32(i)
	}
	slices.SortFunc(out, func(a, b int32) int {
		if c := less(a, b); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	})
	groups = make([]int32, n)
	var group int32
	for r, p := range out {
		if r > 0 && less(out[r-1], p) != 0 {
			group++
		}
		groups[p] = group
	}
	return out, groups
}

func TestOrderByKeyMatchesTheComparisonSort(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for _, n := range []int{0, 1, 2, 100, 20000} {
		i32 := make([]int32, n)
		i64 := make([]int64, n)
		f64 := make([]float64, n)
		for i := 0; i < n; i++ {
			i32[i] = int32(rng.Intn(40))
			i64[i] = int64(rng.Intn(1000)) - 500
			f64[i] = float64(rng.Intn(60)) / 4
		}
		check := func(name string, order, groups []int32, less func(a, b int32) int) {
			wo, wg := sortedOld(n, less)
			require.Equal(t, wo, order, "n=%d %s: order", n, name)
			require.Equal(t, wg, groups, "n=%d %s: groups", n, name)
		}
		o, g := orderByKey(i32, false)
		check("int32", o, g, func(a, b int32) int { return cmp.Compare(i32[a], i32[b]) })
		o, g = orderByKey(f64, false)
		check("float64", o, g, func(a, b int32) int { return cmp.Compare(f64[a], f64[b]) })
		o, g = orderByKey(i64, false)
		check("int64", o, g, func(a, b int32) int { return cmp.Compare(i64[a], i64[b]) })
		o, g = orderByKey(i64, true)
		check("int64 descending", o, g, func(a, b int32) int { return cmp.Compare(i64[b], i64[a]) })
	}
}
