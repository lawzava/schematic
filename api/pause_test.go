package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

// Round 3 review: PauseWrites holds every model write (HTTP and MCP both go
// through Live.Apply) until fn returns, then they land.
func TestM26PauseWritesBlocksWritesUntilDone(t *testing.T) {
	e := newEnv(t)
	inside, release := make(chan struct{}), make(chan struct{})
	paused := make(chan error, 1)
	go func() {
		paused <- e.live.PauseWrites(context.Background(), func() error {
			close(inside)
			<-release
			return nil
		})
	}()
	<-inside

	done := make(chan int, 1)
	go func() {
		code, _, _ := e.post(e.change(tabUser, 0, model.NodeAdd{Kind: "service", Slug: "web"}))
		done <- code
	}()
	select {
	case code := <-done:
		t.Fatalf("a write landed while writes were paused (status %d)", code)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	if err := <-paused; err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Fatalf("write after the pause = %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the paused write never landed")
	}
}

// A destructive apply that stalls must not hang the canvas: the write gives
// up with 503 after the write wait.
func TestM26PausedWriteTimesOutWith503(t *testing.T) {
	e := newEnv(t, WithWriteWait(60*time.Millisecond))
	inside, release := make(chan struct{}), make(chan struct{})
	paused := make(chan error, 1)
	go func() {
		paused <- e.live.PauseWrites(context.Background(), func() error {
			close(inside)
			<-release
			return nil
		})
	}()
	<-inside
	code, r, raw := e.post(e.change(tabUser, 0, model.NodeAdd{Kind: "service", Slug: "web"}))
	if code != http.StatusServiceUnavailable || r.Code != "writes_paused" {
		t.Fatalf("paused write = %d %s", code, raw)
	}
	close(release)
	<-paused
	// Once the pause ends the same write goes through.
	if code, _, raw := e.post(e.change(tabUser, 0, model.NodeAdd{Kind: "service", Slug: "web"})); code != http.StatusOK {
		t.Fatalf("write after the pause = %d %s", code, raw)
	}
}

func TestM26WriteGate(t *testing.T) {
	var g writeGate
	ctx := context.Background()

	// Pause waits for a writer in flight, and gives up with the context.
	if err := g.enter(ctx); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if err := g.pause(short, func() error { t.Fatal("fn ran with a writer in flight"); return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("pause with a stuck writer = %v", err)
	}
	// A failed pause leaves the gate open for other writers.
	if err := g.enter(ctx); err != nil {
		t.Fatalf("gate stayed closed after a failed pause: %v", err)
	}
	g.leave()
	g.leave()

	// fn's error comes back unchanged.
	boom := errors.New("boom")
	if err := g.pause(ctx, func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("pause = %v", err)
	}
	// Pauses do not overlap.
	inside, release := make(chan struct{}), make(chan struct{})
	go g.pause(ctx, func() error { close(inside); <-release; return nil })
	<-inside
	second, cancel2 := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel2()
	if err := g.pause(second, func() error { t.Fatal("two pauses overlapped"); return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second pause = %v", err)
	}
	close(release)
}
