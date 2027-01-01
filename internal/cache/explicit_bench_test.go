package cache

import (
	"context"
	"os"
	"testing"

	"itchgrep/pkg/models"
)

// TestTextPassCost prints the cost of a text search's pass over its matches with
// the explicit listings hidden and shown, for queries that match a large share of
// the catalog. It is skipped unless ITCHGREP_BENCH is set: it builds a 150,000
// listing index and measures, and asserts nothing.
func TestTextPassCost(t *testing.T) {
	if os.Getenv("ITCHGREP_BENCH") == "" {
		t.Skip("set ITCHGREP_BENCH=1 to measure")
	}
	all, _ := explicitMix(31, 150000)
	c := newLoadedCacheFromAssets(t, 36, all)
	v, done := c.view()
	defer done()
	ctx := context.Background()
	words := []string{"pixel", "sword", "forest", "tile", "icons", "robot", "castle", "zebra", "music", "loop", "alpha"}
	for _, hide := range []bool{false, true} {
		mode := "shown"
		if hide {
			mode = "hidden"
		}
		var n int
		r := testing.Benchmark(func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				n++
				opts := SearchOptions{Query: words[n%len(words)] + " " + words[(n/len(words))%len(words)] + " " + words[(n/7)%len(words)], HideExplicit: hide, WantCatalogs: true, Page: 1}
				if _, err := c.Find(opts); err != nil {
					b.Fatal(err)
				}
			}
		})
		t.Logf("Find 3 words %-8s %8.2f ms/op (%d runs)", mode, float64(r.NsPerOp())/1e6, r.N)
	}
	for _, query := range []string{"pixel", "pixel sword tile"} {
		for _, hide := range []bool{false, true} {
			mode := "shown"
			if hide {
				mode = "hidden"
			}
			q := buildQuery(SearchOptions{Query: query, HideExplicit: hide}, nil)
			run := func(name string, fn func() error) {
				r := testing.Benchmark(func(b *testing.B) {
					for i := 0; i < b.N; i++ {
						if err := fn(); err != nil {
							b.Fatal(err)
						}
					}
				})
				t.Logf("%-18s %-18s %8.2f ms/op", name, query+" "+mode, float64(r.NsPerOp())/1e6)
			}
			run("collect split", func() error {
				_, err := v.collect(ctx, q, models.SortPopular, nil, 36, true, &catalogSplit{}, hide, nil)
				return err
			})
			run("collect", func() error {
				_, err := v.collect(ctx, q, models.SortPopular, nil, 36, true, nil, hide, nil)
				return err
			})
			run("count", func() error {
				_, err := v.countMatches(ctx, q, hide)
				return err
			})
		}
	}
}
