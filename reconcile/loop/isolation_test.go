package loop

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Issue #65: an adapter whose unit of failure is one resource (the static
// adapter) fails only that resource's block. The other blocks apply, the graph
// is published so they are served, the pass shows failed, records no
// generation, and retries until the resource heals.
func TestM26ResourceFailureIsolatedPerBlock(t *testing.T) {
	for _, phase := range []string{"plan", "apply"} {
		t.Run(phase, func(t *testing.T) {
			rec := &recorder{}
			r := newRig(t, 5*time.Millisecond, func(c *Config) { c.Record = rec })
			r.settled(0)
			for len(r.pubs) > 0 {
				<-r.pubs
			}
			fail := map[string]error{"bad/alt.site": errors.New("upload was not found")}
			r.b.set(func(f *fakeAdapter) {
				if phase == "plan" {
					f.planErrs = fail
				} else {
					f.applyErrs = fail
				}
			})
			r.m.set(node("bad", "alt.site"), node("good", "alt.site"), node("data", "t"))
			r.l.Notify()
			s := r.wait("the bad block to fail", func(s Status) bool { return s.State == Failed && s.Revision == 1 })
			if b := blockOf(t, s, "bad"); b.State != Failed || !strings.Contains(b.Message, "upload was not found") {
				t.Fatalf("bad block = %+v", b)
			}
			for _, id := range []string{"good", "data"} {
				if b := blockOf(t, s, id); b.State != Applied {
					t.Fatalf("block %s = %+v, want applied", id, b)
				}
			}
			if !r.b.isApplied("good/alt.site") || !r.a.isApplied("data/t") || r.b.isApplied("bad/alt.site") {
				t.Fatal("the healthy resources did not apply")
			}
			select {
			case g := <-r.pubs:
				if len(g.Resources) != 3 {
					t.Fatalf("published graph = %+v", g)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the healthy blocks were not published")
			}
			if n := len(rec.list()); n != 1 {
				t.Fatalf("a pass with a failed block was recorded: %+v", rec.list())
			}
			// It retries without a model change and applies once healed.
			r.b.set(func(f *fakeAdapter) { f.planErrs, f.applyErrs = nil, nil })
			r.settled(1)
			if !r.b.isApplied("bad/alt.site") {
				t.Fatal("the healed resource did not apply")
			}
			if got := rec.list(); len(got) != 2 || got[1].Revision != 1 {
				t.Fatalf("recorded = %+v, want revision 1 once everything applied", got)
			}
		})
	}
}
