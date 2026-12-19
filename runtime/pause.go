package runtime

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// PauseWait bounds how long a Data API request waits for a pause to end before
// it answers 503 (M5.4). The request's own context can end the wait sooner.
const PauseWait = 30 * time.Second

// gate lets requests run together and a pause run alone: Pause waits until
// the requests that hold the gate have left, keeps new ones waiting, runs, and
// lets them in again. Pauses queue behind each other.
type gate struct {
	mu     sync.Mutex
	active int
	// paused is non-nil from the start of a pause to its end, when it is
	// closed. idle is closed when the last request leaves during a pause.
	paused chan struct{}
	idle   chan struct{}
}

// wait blocks until no pause holds the gate, then returns with g.mu held. It
// returns the context's error, with g.mu released, when ctx ends first.
func (g *gate) wait(ctx context.Context) error {
	g.mu.Lock()
	for g.paused != nil {
		ch := g.paused
		g.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
		g.mu.Lock()
	}
	return nil
}

func (g *gate) enter(ctx context.Context) error {
	if err := g.wait(ctx); err != nil {
		return err
	}
	g.active++
	g.mu.Unlock()
	return nil
}

func (g *gate) leave() {
	g.mu.Lock()
	g.active--
	if g.active == 0 && g.idle != nil {
		close(g.idle)
		g.idle = nil
	}
	g.mu.Unlock()
}

func (g *gate) pause(ctx context.Context, fn func() error) error {
	if err := g.wait(ctx); err != nil {
		return err
	}
	g.paused = make(chan struct{})
	var idle chan struct{}
	if g.active > 0 {
		idle = make(chan struct{})
		g.idle = idle
	}
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		close(g.paused)
		g.paused, g.idle = nil, nil
		g.mu.Unlock()
	}()
	if idle != nil {
		select {
		case <-idle:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fn()
}

// Pause runs fn while no request of this Data API touches the database: it
// waits for the requests in flight (bounded by ctx; its end fails the pause
// and fn does not run), holds new ones back while fn runs, and lets them in
// again afterwards. Every caller of the database goes through ServeHTTP (the
// HTTP routes, logic steps and code nodes), so fn may close and replace the
// file. The draft data refresh uses it (M5.4).
func (d *DataAPI) Pause(ctx context.Context, fn func() error) error {
	return d.gate.pause(ctx, fn)
}

// admit lets a request in, waiting up to PauseWait for a pause to end. It
// returns the function that lets it out, or nil after answering 503.
func (d *DataAPI) admit(w http.ResponseWriter, r *http.Request) func() {
	ctx, cancel := context.WithTimeout(r.Context(), PauseWait)
	defer cancel()
	if err := d.gate.enter(ctx); err != nil {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the " + d.env + " data is being refreshed; try again in a moment"})
		return nil
	}
	return d.gate.leave
}
