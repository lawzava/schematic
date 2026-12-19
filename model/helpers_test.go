package model

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

var (
	user   = Actor{Type: ActorUser, ID: "founder", Session: "tab-1"}
	agentA = Actor{Type: ActorAgent, ID: "claude", Session: "session-a"}
	agentB = Actor{Type: ActorAgent, ID: "codex", Session: "session-b"}
	llm    = Actor{Type: ActorLLM, ID: "in-app", Session: "tab-1"}
)

// tid returns a valid, readable ULID for fixtures.
func tid(n int) string { return fmt.Sprintf("%026d", n) }

// fixture is a store with a deterministic clock and ID source.
type fixture struct {
	*Store
	t       *testing.T
	project string
	key     atomic.Int64
	now     atomic.Int64
}

func newFixture(t *testing.T, opts ...Option) *fixture {
	t.Helper()
	f := &fixture{t: t}
	var ids atomic.Int64
	ids.Store(1000)
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	all := append([]Option{
		WithClock(func() time.Time { return base.Add(time.Duration(f.now.Add(1)) * time.Second) }),
		WithIDFunc(func() string { return tid(int(ids.Add(1))) }),
	}, opts...)
	s, err := Open(filepath.Join(t.TempDir(), "model.db"), all...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f.Store = s
	p, err := s.CreateProject(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	f.project = p.ID
	return f
}

// change builds a change with a fresh idempotency key.
func (f *fixture) change(actor Actor, base int64, ops ...Op) Change {
	return Change{
		ProjectID:      f.project,
		BaseRevision:   base,
		IdempotencyKey: fmt.Sprintf("key-%d", f.key.Add(1)),
		Actor:          actor,
		Ops:            ops,
	}
}

// apply applies a change that must succeed.
func (f *fixture) apply(actor Actor, base int64, ops ...Op) Result {
	f.t.Helper()
	r, err := f.Apply(context.Background(), f.change(actor, base, ops...))
	if err != nil {
		f.t.Fatalf("Apply: %v", err)
	}
	return r
}

func (f *fixture) head() int64 {
	f.t.Helper()
	p, err := f.GetProject(context.Background(), f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	return p.HeadRevision
}

func (f *fixture) hash() string {
	f.t.Helper()
	h, err := f.SemanticHash(context.Background(), f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	return h
}

func (f *fixture) node(id string) Node {
	f.t.Helper()
	snap, err := f.Snapshot(context.Background(), f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, n := range snap.Nodes {
		if n.ID == id {
			return n
		}
	}
	f.t.Fatalf("node %s not found", id)
	return Node{}
}

func (f *fixture) sources(owner string) map[string]FieldSource {
	f.t.Helper()
	fs, err := f.FieldSources(context.Background(), owner)
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]FieldSource{}
	for _, s := range fs {
		out[s.Path] = s
	}
	return out
}

func jsonEq(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Fatalf("json = %s, want %s", gb, wb)
	}
}
