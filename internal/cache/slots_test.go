package cache

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/pkg/models"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// blockIndex holds every search until released or its context ends, and counts
// how many are inside at once.
type blockIndex struct {
	indexAPI
	running, peak atomic.Int64
	started       chan struct{}
	release       chan struct{}
	cancelled     atomic.Int64
}

func newBlockIndex(inner bleve.Index) *blockIndex {
	return &blockIndex{indexAPI: inner, started: make(chan struct{}, 64), release: make(chan struct{})}
}

func (b *blockIndex) SearchInContext(ctx context.Context, req *bleve.SearchRequest) (*bleve.SearchResult, error) {
	n := b.running.Add(1)
	defer b.running.Add(-1)
	for {
		p := b.peak.Load()
		if n <= p || b.peak.CompareAndSwap(p, n) {
			break
		}
	}
	b.started <- struct{}{}
	select {
	case <-b.release:
	case <-ctx.Done():
		b.cancelled.Add(1)
		return nil, ctx.Err()
	}
	return b.indexAPI.SearchInContext(ctx, req)
}

func (b *blockIndex) waitStarted(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-b.started:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of %d searches started", i, n)
		}
	}
}

type found struct {
	res Results
	err error
}

func findAsync(ctx context.Context, c *Cache, q string) <-chan found {
	out := make(chan found, 1)
	go func() {
		res, err := c.FindContext(ctx, SearchOptions{Query: q, Page: 1})
		out <- found{res, err}
	}()
	return out
}

func TestSearchesInTheIndexAreBoundedAndTheRestAreRefused(t *testing.T) {
	c := newQuietCache(t)
	c.SetSearchLimit(2, 100*time.Millisecond)
	blk := newBlockIndex(c.cur.index)
	c.cur.index = blk

	answers := make(chan found, 5)
	for _, q := range []string{"pixel", "zebra", "music", "icons", "fonts"} {
		go func() {
			res, err := c.FindContext(context.Background(), SearchOptions{Query: q, Page: 1})
			answers <- found{res, err}
		}()
	}
	blk.waitStarted(t, 2)

	for i := 0; i < 3; i++ {
		select {
		case f := <-answers:
			assert.ErrorIs(t, f.err, ErrBusy)
		case <-time.After(3 * time.Second):
			t.Fatal("a request past the limit was not refused within the wait")
		}
	}
	assert.EqualValues(t, 2, blk.peak.Load(), "never more than the limit inside the index")
	close(blk.release)
	for i := 0; i < 2; i++ {
		assert.NoError(t, (<-answers).err)
	}
	assert.Eventually(t, func() bool { return c.slots.inUse() == 0 }, 3*time.Second, 5*time.Millisecond)
}

func TestAWaitingRequestLeavesAtOnceWhenItsClientGoes(t *testing.T) {
	c := newQuietCache(t)
	c.SetSearchLimit(1, time.Minute)
	blk := newBlockIndex(c.cur.index)
	c.cur.index = blk

	holder := findAsync(context.Background(), c, "pixel")
	blk.waitStarted(t, 1)

	ctx, cancel := context.WithCancel(context.Background())
	waiter := findAsync(ctx, c, "zebra")
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case f := <-waiter:
		assert.ErrorIs(t, f.err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("a request waiting for a slot stayed after its client left")
	}
	close(blk.release)
	assert.NoError(t, (<-holder).err)
}

func TestARunningSearchStopsWhenItsClientGoesAndFreesTheSlot(t *testing.T) {
	c := newQuietCache(t)
	c.SetSearchLimit(1, time.Minute)
	blk := newBlockIndex(c.cur.index)
	c.cur.index = blk

	ctx, cancel := context.WithCancel(context.Background())
	out := findAsync(ctx, c, "pixel")
	blk.waitStarted(t, 1)
	cancel()
	select {
	case f := <-out:
		assert.ErrorIs(t, f.err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("the search ran on after its client left")
	}
	assert.EqualValues(t, 1, blk.cancelled.Load())
	assert.Eventually(t, func() bool { return c.slots.inUse() == 0 }, time.Second, 5*time.Millisecond)
}

func TestASharedSearchSurvivesTheClientThatStartedIt(t *testing.T) {
	c := newQuietCache(t)
	blk := newBlockIndex(c.cur.index)
	c.cur.index = blk

	first, cancelFirst := context.WithCancel(context.Background())
	starter := findAsync(first, c, "pixel")
	blk.waitStarted(t, 1)
	second := findAsync(context.Background(), c, "pixel")
	// Let the second join the flight before the first client goes.
	assert.Eventually(t, func() bool {
		c.cur.hits.mu.Lock()
		defer c.cur.hits.mu.Unlock()
		for _, fl := range c.cur.hits.flights {
			return fl.waiters == 2
		}
		return false
	}, 2*time.Second, 5*time.Millisecond)
	cancelFirst()
	time.Sleep(50 * time.Millisecond)
	assert.EqualValues(t, 0, blk.cancelled.Load(), "another client still wants the answer")
	close(blk.release)

	got := <-second
	require.NoError(t, got.err)
	assert.NotEmpty(t, got.res.Assets)
	<-starter
}

func TestASharedSearchStopsWhenEveryClientHasGone(t *testing.T) {
	c := newQuietCache(t)
	blk := newBlockIndex(c.cur.index)
	c.cur.index = blk

	ctxA, cancelA := context.WithCancel(context.Background())
	ctxB, cancelB := context.WithCancel(context.Background())
	a := findAsync(ctxA, c, "pixel")
	blk.waitStarted(t, 1)
	b := findAsync(ctxB, c, "pixel")
	assert.Eventually(t, func() bool {
		c.cur.hits.mu.Lock()
		defer c.cur.hits.mu.Unlock()
		for _, fl := range c.cur.hits.flights {
			return fl.waiters == 2
		}
		return false
	}, 2*time.Second, 5*time.Millisecond)
	cancelA()
	cancelB()
	<-a
	<-b
	assert.EqualValues(t, 1, blk.cancelled.Load(), "the abandoned search was stopped")
	assert.Eventually(t, func() bool { return c.slots.inUse() == 0 }, time.Second, 5*time.Millisecond)

	// And the next client is not handed the cancellation.
	close(blk.release)
	res, err := c.Find(SearchOptions{Query: "pixel", Page: 1})
	require.NoError(t, err)
	assert.NotEmpty(t, res.Assets)
}

func TestPagesAnsweredInMemoryNeverTakeASlot(t *testing.T) {
	c := newQuietCache(t)
	c.SetSearchLimit(1, 20*time.Millisecond)
	release, err := c.slots.acquire(context.Background())
	require.NoError(t, err)
	defer release()

	for _, opts := range []SearchOptions{
		{Page: 1},
		{Page: 1, Sort: models.SortTitle},
		{Page: 1, Tags: []string{"2d"}},
		{Page: 1, Kind: models.KindAssets, MinFirstSeen: 1, Sort: models.SortNew},
	} {
		_, err := c.Find(opts)
		assert.NoError(t, err, "%+v", opts)
	}
	_, err = c.Find(SearchOptions{Query: "pixel", Page: 1})
	assert.ErrorIs(t, err, ErrBusy, "a text search needs the index and so a slot")
}

func TestOnlyATagCountThatSearchesTextTakesASlot(t *testing.T) {
	c := newQuietCache(t)
	c.SetSearchLimit(1, 20*time.Millisecond)
	release, err := c.slots.acquire(context.Background())
	require.NoError(t, err)
	defer release()
	_, err = c.TagCountsContext(context.Background(), SearchOptions{Query: "pixel", Tags: []string{"2d"}})
	assert.ErrorIs(t, err, ErrBusy, "counting the tags of a text search needs the index")
	for _, opts := range []SearchOptions{{}, {Tags: []string{"2d"}}, {Kind: models.KindAssets, ExcludeTags: []string{"music"}}, {Like: "1"}} {
		_, err = c.TagCountsContext(context.Background(), opts)
		assert.NoError(t, err, "%+v is counted from memory", opts)
	}
}

func TestDefaultSlotsFollowGOMAXPROCSWithAFloor(t *testing.T) {
	assert.GreaterOrEqual(t, defaultSearchSlots(), minSearchSlots)
}

// newQuietCache is newLoadedCache with the staleness check already spent, so no
// request starts a refresh that would take the write lock under a test that is
// counting who is waiting.
func newQuietCache(t *testing.T) *Cache {
	t.Helper()
	c := newLoadedCache(t, 36)
	c.expiryCheckMu.Lock()
	c.lastExpiryCheck = time.Now()
	c.expiryCheckMu.Unlock()
	return c
}
