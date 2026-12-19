package loop

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
)

// cfgNode is a fake node with the full fakeRegistry config.
func cfgNode(id string, cfg map[string]any) compile.Node {
	raw, _ := json.Marshal(cfg)
	return compile.Node{ID: id, Kind: "k", KindVersion: 1, Slug: id, Config: raw}
}

// lastPub drains the published graphs and returns the newest one.
func (r *rig) lastPub() compile.ResourceGraph {
	r.t.Helper()
	var g compile.ResourceGraph
	got := false
	for len(r.pubs) > 0 {
		g, got = <-r.pubs, true
	}
	if !got {
		r.t.Fatal("nothing was published")
	}
	return g
}

func keysOf(g compile.ResourceGraph) []string {
	var out []string
	for _, r := range g.Resources {
		out = append(out, r.Key)
	}
	return out
}

// Issue #113: an incomplete block is an editing state. The pass applies and
// publishes everything that is complete, shows what is missing per block,
// names what a dependent block waits for, and is not a failure. It records no
// draft generation; the pass that completes the model does.
func TestM26IncompleteAppliesTheRestAndShowsWhatIsMissing(t *testing.T) {
	rec := &recorder{}
	r := newRig(t, 5*time.Millisecond, func(c *Config) { c.Record = rec })
	r.settled(0)
	r.m.set(
		cfgNode("d", map[string]any{"res": []string{"t1", "t2"}, "incomplete": map[string]string{"t2": `Table "t2" needs a column.`}}),
		cfgNode("f", map[string]any{"res": []string{"route.main"}, "deps": map[string][]string{"route.main": {"d/t2"}}}),
		node("g", "route.other"),
	)
	r.l.Notify()
	s := r.wait("incomplete", func(s Status) bool { return s.State == Incomplete && s.Revision == 1 })
	if b := blockOf(t, s, "d"); b.State != Incomplete || b.Message != `Table "t2" needs a column.` {
		t.Fatalf("block d = %+v", b)
	}
	if b := blockOf(t, s, "f"); b.State != Incomplete || b.Message != `Waits for block "d": Table "t2" needs a column.` {
		t.Fatalf("block f = %+v", b)
	}
	if b := blockOf(t, s, "g"); b.State != Applied {
		t.Fatalf("block g = %+v", b)
	}
	if !r.a.isApplied("d/t1") || r.a.isApplied("d/t2") {
		t.Fatal("the complete resource must apply and the incomplete one must not")
	}
	if got := keysOf(r.lastPub()); !slices.Equal(got, []string{"d/t1", "g/route.other"}) {
		t.Fatalf("published %v", got)
	}
	if n := len(rec.list()); n != 1 {
		t.Fatalf("an incomplete pass was recorded: %+v", rec.list())
	}
	time.Sleep(60 * time.Millisecond) // no retry: only a model change helps
	if got := r.l.Status(); got.Seq != s.Seq {
		t.Fatalf("an incomplete pass retried: %+v", got)
	}

	r.m.set(node("d", "t1", "t2"), cfgNode("f", map[string]any{"res": []string{"route.main"}, "deps": map[string][]string{"route.main": {"d/t2"}}}), node("g", "route.other"))
	r.l.Notify()
	r.settled(2)
	if !r.a.isApplied("d/t2") || len(rec.list()) != 2 {
		t.Fatalf("the completed model did not apply and record: %+v", rec.list())
	}
	if got := keysOf(r.lastPub()); !slices.Equal(got, []string{"d/t1", "d/t2", "f/route.main", "g/route.other"}) {
		t.Fatalf("published %v", got)
	}
}

// What an incomplete resource deployed before stays with its adapter: the
// adapter gets its last applied version and plans no removal.
func TestM26IncompleteKeepsWhatItDeployed(t *testing.T) {
	r := newRig(t, 5*time.Millisecond)
	r.settled(0)
	r.m.set(node("d", "t1", "site"), cfgNode("f", map[string]any{"res": []string{"route.main"}, "deps": map[string][]string{"route.main": {"d/site"}}}))
	r.l.Notify()
	r.settled(1)
	before := r.lastPub()

	r.m.set(
		cfgNode("d", map[string]any{"res": []string{"t1", "site"}, "incomplete": map[string]string{"site": "Frontend needs a source."}}),
		cfgNode("f", map[string]any{"res": []string{"route.main"}, "deps": map[string][]string{"route.main": {"d/site"}}, "spec": map[string]any{"changed": true}}),
	)
	r.l.Notify()
	s := r.wait("incomplete", func(s Status) bool { return s.State == Incomplete && s.Revision == 2 })
	if !r.a.isApplied("d/site") {
		t.Fatal("the incomplete resource was removed")
	}
	if b := blockOf(t, s, "d"); b.State != Incomplete || len(b.Steps) != 0 {
		t.Fatalf("block d = %+v", b)
	}
	// Publish gets the current complete graph only (review F1): the kept
	// resource is not served, and the route that waits for it, not an
	// adapter's, is neither kept nor published in its old version.
	got := r.lastPub()
	if !slices.Equal(keysOf(got), []string{"d/t1"}) || len(before.Resources) != 3 {
		t.Fatalf("published %v (before %v), want only d/t1", keysOf(got), keysOf(before))
	}
	if len(got.Edges) != 0 {
		t.Fatalf("edges = %+v", got.Edges)
	}
}

// A data-bearing resource that exists and turns incomplete (every column of a
// table was removed) is not an editing state: its block fails, and the data
// stays as it is. Nothing waits for a confirmation and nothing is dropped.
func TestM26IncompleteExistingDataFailsAndKeepsIt(t *testing.T) {
	rec := &recorder{}
	r := newRig(t, 5*time.Millisecond, func(c *Config) { c.Record = rec })
	r.settled(0)
	r.m.set(node("d", "t1", "t2"))
	r.l.Notify()
	r.settled(1)
	r.m.set(cfgNode("d", map[string]any{"res": []string{"t1", "t2", "t3"}, "data": []string{"t2"}, "incomplete": map[string]string{"t2": `Table "t2" needs a column.`}}))
	r.l.Notify()
	s := r.wait("failed", func(s Status) bool { return s.State == Failed && s.Revision == 2 })
	b := blockOf(t, s, "d")
	want := `Table "t2" needs a column. It holds data, so the draft keeps it and its data but does not serve it: add what is missing, or delete it to remove it.`
	if b.State != Failed || b.Message != want {
		t.Fatalf("block d = %+v", b)
	}
	if !r.a.isApplied("d/t2") || !r.a.isApplied("d/t3") {
		t.Fatal("the data was dropped, or the other resource did not apply")
	}
	r.a.mu.Lock()
	applies := slices.Clone(r.a.applies)
	r.a.mu.Unlock()
	for _, a := range applies {
		for _, st := range a.Steps {
			if st.Key == "d/t2" && st.Action == "drop" {
				t.Fatalf("drop applied: %+v", a)
			}
		}
	}
	if n := len(rec.list()); n != 2 {
		t.Fatalf("recorded %d passes, want 2", n)
	}
}

// After a start nothing was published yet, so an incomplete data-bearing
// resource that exists has no last version to keep. The adapter plans to drop
// it; the loop drops that destructive step instead, fails the block and keeps
// the data. Nothing waits for a confirmation.
func TestM26IncompleteExistingDataAfterAStartKeepsIt(t *testing.T) {
	r := newRig(t, 5*time.Millisecond, func(c *Config) {
		c.Adapters[0].(*fakeAdapter).applied["d/t2"] = true // applied before the start
	})
	r.m.set(cfgNode("d", map[string]any{"res": []string{"t1", "t2"}, "data": []string{"t2"}, "incomplete": map[string]string{"t2": `Table "t2" needs a column.`}}))
	r.l.Notify()
	s := r.wait("failed", func(s Status) bool { return s.State == Failed && s.Revision == 1 })
	if b := blockOf(t, s, "d"); b.State != Failed || !strings.HasPrefix(b.Message, `Table "t2" needs a column. It holds data`) {
		t.Fatalf("block d = %+v", b)
	}
	if !r.a.isApplied("d/t2") || !r.a.isApplied("d/t1") {
		t.Fatal("the data was dropped, or the complete resource did not apply")
	}
}
