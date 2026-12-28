package web

import (
	"container/list"
	"context"
	"sync"

	"itchgrep/internal/flight"
)

// bodyCache keeps rendered response bodies that are built again, identically,
// for every request: the tag list (about 2.3 MB: some 4,200 tags), the feed, and the sitemap.
// A body is a function of the request's canonical filters and the dataset
// generation, so an entry is valid until the generation changes, and the cache
// empties itself when it sees a new one. Memory is bounded by entry count and
// by total bytes, evicting the least recently used. Concurrent requests for a
// body being built share that one build (see flight.Group).
type bodyCache struct {
	maxEntries int
	maxBytes   int

	mu    sync.Mutex
	gen   string
	bytes int
	ll    *list.List // front is most recently used; elements hold *bodyItem
	items map[string]*list.Element

	flights flight.Group[[]byte]
}

type bodyItem struct {
	key  string
	body []byte
}

func newBodyCache(maxEntries, maxBytes int) *bodyCache {
	return &bodyCache{
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		ll:         list.New(),
		items:      make(map[string]*list.Element),
	}
}

// get returns the body for key under generation gen, building it with build on
// a miss. An error is shared with the callers waiting on that build and is not
// stored. The returned slice is shared: callers must not modify it.
func (b *bodyCache) get(ctx context.Context, gen, key string, build func(context.Context) ([]byte, error)) ([]byte, error) {
	b.mu.Lock()
	b.sync(gen)
	if el, ok := b.items[key]; ok {
		b.ll.MoveToFront(el)
		body := el.Value.(*bodyItem).body
		b.mu.Unlock()
		return body, nil
	}
	b.mu.Unlock()

	body, _, err := b.flights.Do(ctx, gen+"\x00"+key, func(ctx context.Context) ([]byte, error) {
		body, err := build(ctx)
		if err == nil {
			b.store(gen, key, body)
		}
		return body, err
	})
	return body, err
}

// sync starts a new generation, dropping every entry, when gen is not the
// current one. Caller holds mu.
func (b *bodyCache) sync(gen string) {
	if b.gen == gen {
		return
	}
	b.gen = gen
	b.bytes = 0
	b.ll.Init()
	b.items = make(map[string]*list.Element)
}

// store keeps a body, unless it was built for a generation that has since
// passed or is too large to share the cache with anything else.
func (b *bodyCache) store(gen, key string, body []byte) {
	if len(body) > b.maxBytes/2 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.gen != gen {
		return
	}
	if el, ok := b.items[key]; ok {
		b.bytes -= len(el.Value.(*bodyItem).body)
		b.ll.Remove(el)
	}
	b.items[key] = b.ll.PushFront(&bodyItem{key: key, body: body})
	b.bytes += len(body)
	for b.ll.Len() > b.maxEntries || b.bytes > b.maxBytes {
		oldest := b.ll.Back()
		it := oldest.Value.(*bodyItem)
		b.ll.Remove(oldest)
		delete(b.items, it.key)
		b.bytes -= len(it.body)
	}
}

// size is the entry count and total bytes held, for tests.
func (b *bodyCache) size() (entries, bytes int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ll.Len(), b.bytes
}
