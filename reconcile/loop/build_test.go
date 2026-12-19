package loop

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBuilds stands in for the logic executor's code builds.
type fakeBuilds struct {
	mu   sync.Mutex
	list []Build
}

func (f *fakeBuilds) set(list ...Build) {
	f.mu.Lock()
	f.list = list
	f.mu.Unlock()
}

func (f *fakeBuilds) builds() []Build {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Build(nil), f.list...)
}

// Issue #126: a code build that the publish started is part of the pass. While
// it runs, its block and the draft read pending; a failed build fails only its
// block and the draft, with the compiler's message, and records no generation;
// the fixed model applies and is recorded once its build ends.
func TestM44BuildFailureFailsOnlyItsBlock(t *testing.T) {
	rec := &recorder{}
	fb := &fakeBuilds{}
	r := newRig(t, 5*time.Millisecond, func(c *Config) { c.Record = rec; c.Builds = fb.builds })
	r.settled(0)
	base := len(rec.list())

	fb.set(Build{Block: "logic", State: Pending, Message: "Building the code of step calc."})
	r.m.set(node("logic", "step"), node("data", "t"))
	r.l.Notify()
	s := r.wait("the build to show", func(s Status) bool { return s.Revision == 1 && s.State == Pending && len(s.Blocks) == 2 })
	if b := blockOf(t, s, "logic"); b.State != Pending || b.Message != "Building the code of step calc." {
		t.Fatalf("building block = %+v", b)
	}
	if b := blockOf(t, s, "data"); b.State != Applied {
		t.Fatalf("other block = %+v", b)
	}
	if n := len(rec.list()); n != base {
		t.Fatalf("a pass with a running build was recorded: %+v", rec.list())
	}

	const msg = "Step calc does not build:\nnode.go:5:6: func main is not allowed"
	fb.set(Build{Block: "logic", State: Failed, Message: msg})
	r.l.BuildsChanged()
	s = r.wait("the build to fail", func(s Status) bool { return s.State == Failed })
	if b := blockOf(t, s, "logic"); b.State != Failed || b.Message != msg {
		t.Fatalf("failed block = %+v", b)
	}
	if b := blockOf(t, s, "data"); b.State != Applied {
		t.Fatalf("other block = %+v", b)
	}
	if s.Revision != 1 {
		t.Fatalf("revision = %d", s.Revision)
	}
	if n := len(rec.list()); n != base {
		t.Fatalf("a pass with a failed build was recorded: %+v", rec.list())
	}
	// Nothing retries a build failure: only a model change can fix it.
	time.Sleep(150 * time.Millisecond)
	if st := r.l.Status(); st.State != Failed {
		t.Fatalf("status after a while = %+v", st)
	}

	// The fix builds, then applies and records one generation.
	fb.set(Build{Block: "logic", State: Pending, Message: "Building the code of step calc."})
	r.m.set(node("logic", "step", "fixed"), node("data", "t"))
	r.l.Notify()
	r.wait("the fix to build", func(s Status) bool { return s.Revision == 2 && s.State == Pending && len(s.Blocks) == 2 })
	fb.set()
	r.l.BuildsChanged()
	r.settled(2)
	if got := rec.list(); len(got) != base+1 || got[len(got)-1].Revision != 2 {
		t.Fatalf("recorded = %+v, want revision 2 once its build ended", got)
	}
	// A late signal records nothing more.
	r.l.BuildsChanged()
	time.Sleep(50 * time.Millisecond)
	if got := rec.list(); len(got) != base+1 {
		t.Fatalf("a late build signal recorded again: %+v", got)
	}
}

// A slow build does not hold the loop: a model change while it runs gets its
// own pass, and the old pass's build ending does not overwrite that status.
func TestM44SlowBuildDoesNotHoldTheLoop(t *testing.T) {
	fb := &fakeBuilds{}
	r := newRig(t, 5*time.Millisecond, func(c *Config) { c.Builds = fb.builds })
	r.settled(0)
	fb.set(Build{Block: "logic", State: Pending, Message: "Building the code of step calc."})
	r.m.set(node("logic", "route.step"))
	r.l.Notify()
	r.wait("the build to show", func(s Status) bool { return s.Revision == 1 && s.State == Pending && len(s.Blocks) == 1 })

	// The model drops the code block: nothing builds anymore.
	fb.set()
	r.m.set(node("data", "t"))
	r.l.Notify()
	r.settled(2)
	fb.set(Build{Block: "logic", State: Failed, Message: "old build failed"})
	r.l.BuildsChanged()
	time.Sleep(50 * time.Millisecond)
	if st := r.l.Status(); st.State != Applied || st.Revision != 2 || strings.Contains(st.Message, "old") {
		t.Fatalf("status = %+v", st)
	}
}
