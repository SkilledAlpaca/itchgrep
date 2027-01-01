package storage

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math/rand"
	"runtime"
	"testing"
	"time"

	"itchgrep/pkg/models"
)

// syntheticTags returns n tag slugs of realistic length and a Zipf draw over
// them: a few hundred tags on most listings and a long tail on very few.
func syntheticTags(n int) ([]string, *rand.Zipf, *rand.Rand) {
	r := rand.New(rand.NewSource(7))
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("tag-%d-%s", i, []string{"art", "game", "pack", "2d", "retro", "kit", "jam"}[i%7])
	}
	return names, rand.NewZipf(r, 1.1, 8, uint64(n-1)), r
}

// syntheticCounter counts a million listings: 150,000 assets, 50,000 ranked
// games and 800,000 games found only by the catalog scan, each with one to
// eleven tags (six on average) drawn from a vocabulary of vocab slugs.
func syntheticCounter(vocab int) (*tagCounter, time.Duration) {
	names, z, r := syntheticTags(vocab)
	c := newTagCounter()
	var counting time.Duration
	var a models.Asset
	for i := 0; i < 1_000_000; i++ {
		a = models.Asset{Kind: models.KindGames, InvPopularity: 5}
		switch {
		case i < 150_000:
			a.Kind = models.KindAssets
		case i >= 200_000:
			a.InvPopularity = models.UnrankedPopularity
		}
		a.Tags = a.Tags[:0]
		for k, n := 0, 1+r.Intn(11); k < n; k++ {
			a.Tags = append(a.Tags, names[z.Uint64()])
		}
		t := time.Now()
		c.add(&a)
		counting += time.Since(t)
	}
	return c, counting
}

func BenchmarkTagCounterMillionListings(b *testing.B) {
	for _, vocab := range []int{20_000, 200_000} {
		b.Run(fmt.Sprintf("vocab%d", vocab), func(b *testing.B) {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			c, took := syntheticCounter(vocab)
			runtime.ReadMemStats(&after)

			start := time.Now()
			w := c.week(time.Now())
			built := time.Since(start)
			start = time.Now()
			raw, _ := json.Marshal(w)
			var gz bytes.Buffer
			zw := gzip.NewWriter(&gz)
			zw.Write(raw)
			zw.Close()
			b.Logf("counting 1M listings: %s; building the entry %s; encoding and gzip %s; heap in use after %.1f MB; distinct tags %d/%d/%d, kept %d/%d/%d; one week: %.2f MB JSON, %.2f MB gzip; 104 weeks: %.0f MB JSON, %.0f MB gzip",
				took, built, time.Since(start), float64(after.HeapInuse-before.HeapInuse)/1e6,
				w.Assets.DistinctTags, w.Games.DistinctTags, w.GamesUnranked.DistinctTags,
				len(w.Assets.Tags), len(w.Games.Tags), len(w.GamesUnranked.Tags),
				float64(len(raw))/1e6, float64(gz.Len())/1e6,
				104*float64(len(raw))/1e6, 104*float64(gz.Len())/1e6)
			b.ReportMetric(float64(took.Milliseconds()), "ms/1M")
		})
	}
}
