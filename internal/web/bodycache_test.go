package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBodyCacheBuildsOnceForManyConcurrentRequests(t *testing.T) {
	b := newBodyCache(8, 1<<20)
	var builds atomic.Int64
	release := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, err := b.get(context.Background(), "g1", "k", func(context.Context) ([]byte, error) {
				builds.Add(1)
				<-release
				return []byte("body"), nil
			})
			assert.NoError(t, err)
			assert.Equal(t, "body", string(body))
		}()
	}
	assert.Eventually(t, func() bool { return b.flights.Waiting("g1\x00k") == 50 }, 3*time.Second, 2*time.Millisecond)
	close(release)
	wg.Wait()
	assert.EqualValues(t, 1, builds.Load())

	_, err := b.get(context.Background(), "g1", "k", func(context.Context) ([]byte, error) {
		builds.Add(1)
		return nil, nil
	})
	require.NoError(t, err)
	assert.EqualValues(t, 1, builds.Load(), "the next request is a hit")
}

func TestBodyCacheDropsEverythingOnANewGeneration(t *testing.T) {
	b := newBodyCache(8, 1<<20)
	build := func(s string) func(context.Context) ([]byte, error) {
		return func(context.Context) ([]byte, error) { return []byte(s), nil }
	}
	_, _ = b.get(context.Background(), "g1", "k", build("old"))
	got, _ := b.get(context.Background(), "g2", "k", build("new"))
	assert.Equal(t, "new", string(got))
	entries, _ := b.size()
	assert.Equal(t, 1, entries)
}

func TestBodyCacheStaysWithinItsBounds(t *testing.T) {
	b := newBodyCache(4, 1000)
	for i := 0; i < 20; i++ {
		_, err := b.get(context.Background(), "g", fmt.Sprint(i), func(context.Context) ([]byte, error) { return make([]byte, 300), nil })
		require.NoError(t, err)
	}
	entries, bytes := b.size()
	assert.LessOrEqual(t, entries, 4)
	assert.LessOrEqual(t, bytes, 1000)

	_, _ = b.get(context.Background(), "g", "huge", func(context.Context) ([]byte, error) { return make([]byte, 600), nil })
	before, _ := b.size()
	_, _ = b.get(context.Background(), "g", "huge2", func(context.Context) ([]byte, error) { return make([]byte, 600), nil })
	after, _ := b.size()
	assert.Equal(t, before, after, "a body over half the budget is served but not kept")
}

func TestBodyCacheDoesNotKeepErrorsAndDoesNotFailOthersWhenTheStarterLeaves(t *testing.T) {
	b := newBodyCache(8, 1<<20)
	_, err := b.get(context.Background(), "g", "k", func(context.Context) ([]byte, error) { return nil, errors.New("boom") })
	require.Error(t, err)
	got, err := b.get(context.Background(), "g", "k", func(context.Context) ([]byte, error) { return []byte("ok"), nil })
	require.NoError(t, err)
	assert.Equal(t, "ok", string(got))

	release := make(chan struct{})
	starter, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	go func() {
		_, _ = b.get(starter, "g", "k2", func(ctx context.Context) ([]byte, error) {
			close(started)
			select {
			case <-release:
				return []byte("shared"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
	}()
	<-started
	result := make(chan string, 1)
	go func() {
		body, err := b.get(context.Background(), "g", "k2", func(context.Context) ([]byte, error) { return []byte("mine"), nil })
		if err != nil {
			result <- "error: " + err.Error()
			return
		}
		result <- string(body)
	}()
	assert.Eventually(t, func() bool { return b.flights.Waiting("g\x00k2") == 2 }, 3*time.Second, 2*time.Millisecond)
	cancel()
	time.Sleep(30 * time.Millisecond)
	close(release)
	assert.Equal(t, "shared", <-result)
}

func TestRepeatedHeavyBodiesAreServedWithoutTheIndex(t *testing.T) {
	c := deepCache(t, 60)
	c.SetSearchLimit(1, time.Millisecond)
	r, h := newTestRouter()
	h.cache = c

	targets := []string{"/results/tags?tags=nothing-here&q=pixel", "/feed?q=pixel", "/feed", "/sitemap.xml", "/results/tags"}
	first := map[string]string{}
	for _, target := range targets {
		w := get(t, r, target)
		require.Equal(t, http.StatusOK, w.Code, target)
		first[target] = w.Body.String()
	}

	release, err := c.AcquireSearchSlot(context.Background())
	require.NoError(t, err)
	defer release()
	for _, target := range targets {
		w := get(t, r, target)
		require.Equal(t, http.StatusOK, w.Code, "%s: a repeat must not need the index", target)
		assert.Equal(t, first[target], w.Body.String(), target)
	}

	// A different filter is a different body, and needs the index.
	assert.Equal(t, http.StatusServiceUnavailable, get(t, r, "/results/tags?q=other").Code)
	assert.Equal(t, http.StatusServiceUnavailable, get(t, r, "/feed?q=other").Code)
}
