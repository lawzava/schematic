package runtime_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/runtime"
	"github.com/lawzava/schematic/runtime/internal/caller"
)

// Issue #75 (M6): a logic-only table is reachable only by an in-process call of
// a logic block, and only through that block's edge. The logic signal is a
// context value that no HTTP request can carry; the consumer header alone,
// even naming the logic block, gets 403.
func TestM6LogicOnlyNeedsAnInProcessLogicCall(t *testing.T) {
	f := newFixture(t)
	g := compile.ResourceGraph{Environment: "draft", Resources: []compile.Resource{
		tableRes("t-vault", vaultSpec), tableRes("t-notes", notesSpec),
		policyRes("e1", "logic1", "readwrite", "t-vault", "t-notes"),
		policyRes("e2", "fe", "readwrite", "t-vault", "t-notes"),
		policyRes("e3", "peek", "read", "t-notes"),
	}}
	pol, tabs, err := runtime.ParseGraph(g)
	if err != nil {
		t.Fatal(err)
	}
	f.api.Swap(pol, tabs)
	logic := func(id string) context.Context { return caller.WithLogic(context.Background(), id) }

	// Over HTTP, whatever the consumer header says, logic-only is closed.
	for _, who := range []string{"fe", "logic1"} {
		w := f.as(t, who, "GET", "/tables/vault", "")
		status(t, w, 403)
		if !strings.Contains(reason(w), "logic-only") {
			t.Fatalf("%s: reason %q", who, reason(w))
		}
		status(t, f.as(t, who, "POST", "/tables/notes", `{"body":"x"}`), 403)
	}

	// The logic block's own in-process call reads and writes through its edge.
	status(t, f.call(t, logic("logic1"), "", "POST", "/tables/notes", `{"body":"hello"}`), 201)
	status(t, f.call(t, logic("logic1"), "", "GET", "/tables/vault", ""), 200)
	// The context names the consumer; a header cannot change it.
	status(t, f.call(t, logic("logic1"), "fe", "GET", "/tables/vault", ""), 200)
	w := f.call(t, logic("ghost"), "logic1", "GET", "/tables/vault", "")
	status(t, w, 403)
	if !strings.Contains(reason(w), "edge") {
		t.Fatalf("ghost: reason %q", reason(w))
	}
	// Edges still scope a logic call: no grant for the table, or the wrong mode.
	status(t, f.call(t, logic("peek"), "", "GET", "/tables/vault", ""), 403)
	status(t, f.call(t, logic("peek"), "", "POST", "/tables/notes", `{"body":"x"}`), 403)
}

// call is fixture.do with a request context, as an in-process caller sends it.
func (f *fixture) call(t *testing.T, ctx context.Context, consumer, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	req.Header.Set(runtime.HeaderEnvironment, "draft")
	if consumer != "" {
		req.Header.Set(runtime.HeaderConsumer, consumer)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, req)
	return w
}
