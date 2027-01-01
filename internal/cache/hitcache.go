package cache

import (
	"container/list"
	"context"
	"errors"
	"itchgrep/pkg/models"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// hitCacheSize is how many distinct searches the hit cache holds, text searches
// and the engine's answers (see maxEngineHit) together, per loaded dataset.
//
// Memory is bounded by this count. An entry is a list of positions, at most
// hitCacheDepth pages of int32s for a text search and maxEngineHit for the
// engine (about 1.5 KB at the default page size), and the sidebar, at most
// maxFacetTags tags of 40 bytes (8 KB; the unnarrowed sidebar is the dataset's
// own list and costs nothing), plus the key. About 10 KB an entry, so 1,024
// entries are about 10 MB for the dataset in use, and for a moment about
// twice that while a refresh has swapped in the next one and the last requests
// still answering from the old one finish. The number is about how many
// different searches are in flight over a few minutes (the tabs, the tag pages,
// the pages of each list), not about memory.
const hitCacheSize = 1024

// hitCacheDepth is how many pages of hits an entry holds. A visitor who scrolls
// ten pages deep has read 360 results; beyond that the request goes to the
// index, which is also the answer for the rare deep link.
const hitCacheDepth = 10

// hitEntry is one cached text search: the hits in order, as positions in
// Cache.data, plus what is the same for every page of them. The sidebar is
// ranked for the whole result set, so it is computed once here rather than
// per page.
type hitEntry struct {
	pos   []int32
	total int64
	tags  []models.Tag
	// anyWord marks a result set from the any-word fallback, so every page
	// of it reports the same thing.
	anyWord bool
	// explicit is how many of the matches are explicit: hidden ones when the
	// request hides them, ones among the results when it does not.
	explicit int64
	// cat is the tab counts of the same search (see Catalogs): set when a
	// request asked for them, and kept with the hits so a repeat costs nothing.
	// Two requests may fill it at once, with the same answer.
	cat atomic.Pointer[Catalogs]
	// sim is a similarity list, for an entry of the cache that holds those (see
	// simCacheSize) and no other.
	sim *simList
}

// catalogs is the entry's tab counts, nil when none was asked for yet.
func (e *hitEntry) catalogs() *Catalogs { return e.cat.Load() }

// peek returns the entry for key if there is one, and refreshes it as the most
// recently used. For answers that are cheap enough that concurrent identical
// requests need not share one computation (see get for those), so there is no
// flight to join.
func (h *hitCache) peek(key string) *hitEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	el, ok := h.items[key]
	if !ok {
		return nil
	}
	h.ll.MoveToFront(el)
	h.hits.Add(1)
	return el.Value.(*hitItem).entry
}

// put keeps an entry computed by the caller, unless the key is there already.
func (h *hitCache) put(key string, e *hitEntry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.misses.Add(1)
	if _, ok := h.items[key]; ok {
		return
	}
	h.items[key] = h.ll.PushFront(&hitItem{key: key, entry: e})
	for h.ll.Len() > h.max {
		oldest := h.ll.Back()
		h.ll.Remove(oldest)
		delete(h.items, oldest.Value.(*hitItem).key)
	}
}

// hitCacheable reports whether a request belongs in the hit cache: a text
// query, which is the one request that costs a pass through the index every
// time. Capped requests (/feed) are not paged and are not repeated by a person
// scrolling.
func hitCacheable(opts SearchOptions) bool {
	return opts.Query != "" && opts.Limit == 0
}

// hitKey names a search by everything that shapes its hits except the page:
// the page is a slice of the entry. NoFacets is left out on purpose. A request
// for page 2 asks for no sidebar, but the entry it fills is the one page 1
// shares, so it carries the sidebar either way.
func hitKey(opts SearchOptions) string {
	var b strings.Builder
	field := func(s string) {
		b.WriteString(s)
		b.WriteByte(0)
	}
	field(opts.Query)
	field(opts.resolvedSort())
	field(opts.Price)
	if opts.hasRange {
		field(strconv.FormatFloat(opts.usdLo, 'g', -1, 64))
		field(strconv.FormatFloat(opts.usdHi, 'g', -1, 64))
	} else {
		field("")
	}
	field(opts.Author)
	field(opts.resolvedKind())
	field(opts.Like)
	// Each detail filter on its own, so the same word in two filters is two keys.
	for _, d := range [...]string{opts.Details.Platform, opts.Details.Engine, opts.Details.License, opts.Details.Session, opts.Details.Input, opts.Details.Language, opts.Details.Access} {
		field(d)
	}
	field(strconv.FormatInt(opts.MinFirstSeen, 10))
	// The two modes answer differently from the same words: a list that hides
	// explicit listings must never be served to one that shows them, or the other
	// way round. Read after degraded, so it is the mode actually in force.
	field(strconv.FormatBool(opts.HideExplicit))
	// Order within a list is not meaningful to the search, and a differently
	// ordered URL must not be a second entry.
	field(joinSorted(opts.Tags))
	field(joinSorted(opts.ExcludeTags))
	return b.String()
}

func joinSorted(list []string) string {
	if len(list) < 2 {
		return strings.Join(list, ",")
	}
	cp := slices.Clone(list)
	slices.Sort(cp)
	return strings.Join(cp, ",")
}

// hitCache is a least-recently-used cache of hitEntry with single-flight fill:
// concurrent requests for the same key share one pass through the index.
// Each loaded dataset has its own, so an answer can never outlive the dataset
// it was computed from.
type hitCache struct {
	max int

	mu      sync.Mutex
	ll      *list.List // front is most recently used; elements hold *hitItem
	items   map[string]*list.Element
	flights map[string]*hitFlight

	// Counters for tests and for the log line a refresh writes.
	hits, misses atomic.Uint64
}

type hitItem struct {
	key   string
	entry *hitEntry
}

// hitFlight is one fill in progress. Its context belongs to the flight, not to
// the request that started it: that request leaving must not fail the others
// waiting on the same answer. The flight is cancelled only when nobody is left
// waiting for it, so an abandoned search stops and a shared one runs on.
type hitFlight struct {
	done  chan struct{}
	entry *hitEntry
	err   error

	ctx     context.Context
	cancel  context.CancelFunc
	waiters int // guarded by hitCache.mu
}

func newHitCache(max int) *hitCache {
	return &hitCache{
		max:     max,
		ll:      list.New(),
		items:   make(map[string]*list.Element),
		flights: make(map[string]*hitFlight),
	}
}

// get is getContext with no cancellation.
func (h *hitCache) get(key string, fill func() (*hitEntry, error)) (*hitEntry, error) {
	return h.getContext(context.Background(), key, func(context.Context) (*hitEntry, error) { return fill() })
}

// getContext returns the entry for key, computing it with fill on a miss.
// Callers that arrive while a fill is running wait for it and share its result,
// error included; an error is not cached, so the next request tries again.
//
// fill gets the flight's context, which ends when every caller waiting on the
// flight has gone (their contexts are done). A caller whose own context ends
// returns its error at once; the fill carries on for any others. A caller that
// joins a flight which was cancelled for want of waiters, just as it arrives,
// starts a new one rather than inheriting that cancellation.
func (h *hitCache) getContext(ctx context.Context, key string, fill func(context.Context) (*hitEntry, error)) (*hitEntry, error) {
	for {
		h.mu.Lock()
		if el, ok := h.items[key]; ok {
			h.ll.MoveToFront(el)
			entry := el.Value.(*hitItem).entry
			h.mu.Unlock()
			h.hits.Add(1)
			return entry, nil
		}
		if fl, ok := h.flights[key]; ok {
			fl.waiters++
			h.mu.Unlock()
			entry, err := h.wait(ctx, fl)
			if errors.Is(err, context.Canceled) && ctx.Err() == nil {
				continue
			}
			if ctx.Err() == nil {
				h.hits.Add(1)
			}
			return entry, err
		}
		fctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		fl := &hitFlight{done: make(chan struct{}), ctx: fctx, cancel: cancel, waiters: 1}
		h.flights[key] = fl
		h.mu.Unlock()
		h.misses.Add(1)

		// The starter is a waiter like any other: if its client leaves and no one
		// else has joined, the fill is cancelled; if others have, it runs on and
		// the starter returns when it ends.
		leave := h.leaver(fl)
		stop := context.AfterFunc(ctx, leave)

		// Released in a defer so that a panic in fill cannot leave waiters blocked
		// on a flight nobody will finish.
		defer func() {
			stop()
			h.mu.Lock()
			if h.flights[key] == fl {
				delete(h.flights, key)
			}
			if fl.err == nil && fl.entry != nil {
				h.items[key] = h.ll.PushFront(&hitItem{key: key, entry: fl.entry})
				for h.ll.Len() > h.max {
					oldest := h.ll.Back()
					h.ll.Remove(oldest)
					delete(h.items, oldest.Value.(*hitItem).key)
				}
			}
			h.mu.Unlock()
			cancel()
			close(fl.done)
		}()
		fl.entry, fl.err = fill(fctx)
		return fl.entry, fl.err
	}
}

// wait blocks until the flight ends or ctx does, and releases the caller's
// claim on the flight either way.
func (h *hitCache) wait(ctx context.Context, fl *hitFlight) (*hitEntry, error) {
	leave := h.leaver(fl)
	defer leave()
	select {
	case <-fl.done:
		return fl.entry, fl.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// leaver returns a function that gives up one claim on fl, once however often
// it is called. The last claim to go cancels the flight.
func (h *hitCache) leaver(fl *hitFlight) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			fl.waiters--
			last := fl.waiters == 0
			h.mu.Unlock()
			if last {
				fl.cancel()
			}
		})
	}
}

// len is the number of cached entries.
func (h *hitCache) len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ll.Len()
}
