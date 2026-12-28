// Package flight shares one computation among the requests that ask for the
// same thing at the same time, and stops it when every one of them has gone.
package flight

import (
	"context"
	"errors"
	"sync"
)

// Group runs at most one computation per key at a time.
type Group[V any] struct {
	mu      sync.Mutex
	flights map[string]*call[V]
}

type call[V any] struct {
	done   chan struct{}
	val    V
	err    error
	cancel context.CancelFunc
	// waiters counts the callers still interested, guarded by Group.mu.
	waiters int
}

// Do returns the result of fn for key. Callers that arrive while a computation
// for the key is running wait for it and share its value and error.
//
// fn gets a context of its own, not the first caller's: it ends only when every
// caller waiting on the computation has gone (their contexts are done), so the
// caller that happened to start it leaving never fails the others, and a
// computation nobody wants any more stops. A caller whose context ends returns
// its error at once. A caller that joins a computation just as it is cancelled
// for want of waiters starts a new one instead of inheriting the cancellation.
//
// shared reports whether the result came from a computation another caller
// started.
func (g *Group[V]) Do(ctx context.Context, key string, fn func(context.Context) (V, error)) (val V, shared bool, err error) {
	for {
		g.mu.Lock()
		if g.flights == nil {
			g.flights = make(map[string]*call[V])
		}
		if c, ok := g.flights[key]; ok {
			c.waiters++
			g.mu.Unlock()
			val, err = g.wait(ctx, c)
			if errors.Is(err, context.Canceled) && ctx.Err() == nil {
				continue
			}
			return val, true, err
		}
		fctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		c := &call[V]{done: make(chan struct{}), cancel: cancel, waiters: 1}
		g.flights[key] = c
		g.mu.Unlock()

		// The starter is a waiter like any other: if its client leaves and no one
		// else has joined, the computation is cancelled; if others have, it runs on
		// and the starter returns when it ends.
		stop := context.AfterFunc(ctx, g.leaver(c))

		// Released in a defer so that a panic in fn cannot leave waiters blocked
		// on a computation nobody will finish.
		defer func() {
			stop()
			g.mu.Lock()
			if g.flights[key] == c {
				delete(g.flights, key)
			}
			g.mu.Unlock()
			cancel()
			close(c.done)
		}()
		c.val, c.err = fn(fctx)
		return c.val, false, c.err
	}
}

// wait blocks until the computation ends or ctx does, and gives up the caller's
// claim on it either way.
func (g *Group[V]) wait(ctx context.Context, c *call[V]) (V, error) {
	defer g.leaver(c)()
	select {
	case <-c.done:
		return c.val, c.err
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
}

// leaver returns a function that gives up one claim on c, once however often it
// is called. The last claim to go cancels the computation.
func (g *Group[V]) leaver(c *call[V]) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			c.waiters--
			last := c.waiters == 0
			g.mu.Unlock()
			if last {
				c.cancel()
			}
		})
	}
}

// Waiting is the number of callers still interested in the computation for key,
// zero when none is running. For tests.
func (g *Group[V]) Waiting(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if c, ok := g.flights[key]; ok {
		return c.waiters
	}
	return 0
}
