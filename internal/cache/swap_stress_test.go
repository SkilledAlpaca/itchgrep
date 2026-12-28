package cache

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSearchesStayWholeThroughManyQuickSwaps runs text searches, filtered
// pages and tag counts from many goroutines while the dataset is replaced again
// and again, each time with the previous index's files deleted from disk. Every
// answer must come from one dataset: its assets all carry the generation the
// dataset was published as, and that generation is the one its stamp names.
// An index closed under a request, or a request that saw half of each dataset,
// fails here (or faults, under -race).
func TestSearchesStayWholeThroughManyQuickSwaps(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	base := time.Now().Add(time.Hour).Truncate(time.Second)
	c := NewCache(36)
	t.Cleanup(func() { _ = c.Close() })
	publish := func(gen int) {
		// A reader must not start a refresh between the write of assets.json and
		// the stamp put on it below, which it can once expiryCheckTTL has passed:
		// it would load this generation under the time of the write.
		c.expiryCheckMu.Lock()
		c.lastExpiryCheck = time.Now().Add(time.Hour)
		c.expiryCheckMu.Unlock()
		assets := fixtures()
		for i := range assets {
			assets[i].Title += fmt.Sprintf(" gen%d", gen)
		}
		require.NoError(t, storage.PutAssets(assets))
		replaceIndexDir(t, assets)
		touchAssets(t, base.Add(time.Duration(gen)*time.Second))
	}
	publish(0)
	require.NoError(t, c.RefreshDataCache())

	genOf := func(title string) int {
		i := strings.LastIndex(title, " gen")
		if i < 0 {
			return -1
		}
		var g int
		_, _ = fmt.Sscanf(title[i:], " gen%d", &g)
		return g
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var answers, busy atomic.Int64
	check := func(opts SearchOptions) {
		res, err := c.Find(opts)
		if err == ErrBusy {
			busy.Add(1)
			return
		}
		if !assert.NoError(t, err, "%+v", opts) {
			return
		}
		answers.Add(1)
		want := int(res.Dataset.Updated.Sub(base) / time.Second)
		for _, a := range res.Assets {
			if !assert.Equal(t, want, genOf(a.Title), "%+v: %q came from another dataset than the stamp %v", opts, a.Title, res.Dataset.Updated) {
				return
			}
		}
	}
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opts := []SearchOptions{
				{Query: "pixel", Page: 1},
				{Query: "art", Sort: "title", Page: 1},
				{Tags: []string{"2d"}, Page: 1},
				{Sort: "title", Page: 1},
				{Query: "pixel", Tags: []string{"2d"}, Page: 1},
			}
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				check(opts[(g+i)%len(opts)])
				if i%4 == 0 {
					if _, err := c.TagCounts(SearchOptions{Query: "pixel"}); err != nil && err != ErrBusy {
						assert.NoError(t, err)
					}
				}
			}
		}()
	}

	const swaps = 40
	for gen := 1; gen <= swaps; gen++ {
		publish(gen)
		expire(c)
		c.EnsureFresh()
		require.Eventually(t, func() bool { return c.DataUpdatedTime().Equal(base.Add(time.Duration(gen) * time.Second)) }, 20*time.Second, time.Millisecond, "generation %d loaded", gen)
	}
	close(stop)
	wg.Wait()
	assert.Greater(t, answers.Load(), int64(swaps), "readers must have been answered throughout")
	t.Logf("%d answers, %d busy, across %d swaps", answers.Load(), busy.Load(), swaps)
}
