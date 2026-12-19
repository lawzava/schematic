package api

import (
	"context"
	"sync"
)

// writeGate lets model writes run side by side (shared) while a pause (the
// draft loop's destructive apply) runs alone (exclusive). Waiting is bounded by
// a context, so a stalled holder never hangs a caller. Once a pause is waiting,
// new writers queue behind it, so a steady stream of writes cannot starve it.
// The zero value is ready to use.
type writeGate struct {
	mu      sync.Mutex
	pausing bool          // a pause holds the gate or waits for writers to drain
	writers int           // writes in flight
	changed chan struct{} // closed and replaced on every state change
}

func (g *writeGate) wake() {
	if g.changed != nil {
		close(g.changed)
	}
	g.changed = make(chan struct{})
}

// wait blocks until the gate changes or ctx ends. Call with g.mu held; it
// returns with g.mu released.
func (g *writeGate) wait(ctx context.Context) error {
	if g.changed == nil {
		g.changed = make(chan struct{})
	}
	ch := g.changed
	g.mu.Unlock()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// enter takes the gate in shared mode. Pair it with leave.
func (g *writeGate) enter(ctx context.Context) error {
	for {
		g.mu.Lock()
		if !g.pausing {
			g.writers++
			g.mu.Unlock()
			return nil
		}
		if err := g.wait(ctx); err != nil {
			return err
		}
	}
}

func (g *writeGate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.writers--
	g.wake()
}

// pause runs fn with the gate held exclusively: no write is in flight and none
// starts until fn returns. When ctx ends first, fn does not run and the gate
// opens again.
func (g *writeGate) pause(ctx context.Context, fn func() error) error {
	for { // become the one pause
		g.mu.Lock()
		if !g.pausing {
			g.pausing = true
			break
		}
		if err := g.wait(ctx); err != nil {
			return err
		}
	}
	defer func() {
		g.mu.Lock()
		g.pausing = false
		g.wake()
		g.mu.Unlock()
	}()
	for g.writers > 0 { // drain writes in flight
		if err := g.wait(ctx); err != nil {
			return err // wait released g.mu; the deferred func reopens the gate
		}
		g.mu.Lock()
	}
	g.mu.Unlock()
	return fn()
}
