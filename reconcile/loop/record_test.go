package loop

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/compile/stacktest"
)

// recorder is the caller's draft generation store: it keeps every applied
// pass it was told about.
type recorder struct {
	mu     sync.Mutex
	passes []AppliedPass
	fail   error
}

func (r *recorder) Applied(_ context.Context, a AppliedPass) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	r.passes = append(r.passes, a)
	return nil
}

func (r *recorder) list() []AppliedPass {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.passes)
}

// Section 6.3: every pass that applied tells the recorder what it applied
// (revision, stack, plan and result), one call per pass; a failed or waiting
// pass tells it nothing.
func TestDraftRecordsEveryAppliedPass(t *testing.T) {
	rec := &recorder{}
	r := newRig(t, 5*time.Millisecond, func(c *Config) { c.Record = rec })
	r.settled(0)
	for i, res := range [][]string{{"a"}, {"a", "b"}, {"a", "b", "c"}} {
		r.m.set(node("n1", res...))
		r.l.Notify()
		r.settled(int64(i + 1))
	}
	got := rec.list()
	if len(got) != 4 {
		t.Fatalf("recorded %d passes, want 4: %+v", len(got), got)
	}
	for i, a := range got {
		if a.Revision != int64(i) || a.StackVersion != compile.StackVersion {
			t.Fatalf("pass %d = %+v", i, a)
		}
	}
	if p := got[1]; !strings.Contains(p.Plan, "revision 1") || !strings.Contains(p.Plan, "[safe] create n1/a") || p.Result != "Applied 1 step(s)." {
		t.Fatalf("pass 1 plan = %q result = %q", p.Plan, p.Result)
	}
	if p := got[0]; !strings.Contains(p.Plan, "No block changes") {
		t.Fatalf("empty pass plan = %q", p.Plan)
	}

	// A failed apply records nothing.
	r.a.set(func(f *fakeAdapter) { f.failApply = errors.New("disk full") })
	r.m.set(node("n1", "a", "b", "c", "d"))
	r.l.Notify()
	r.wait("the failure", func(s Status) bool { return s.State == Failed && s.Revision == 4 })
	// A destructive plan waits and records nothing until it applies.
	r.m.set(node("n1", "a", "b"))
	r.l.Notify()
	r.wait("the destructive plan to wait", func(s Status) bool { return s.State == Waiting && s.Revision == 5 })
	if n := len(rec.list()); n != 4 {
		t.Fatalf("a failed or waiting pass was recorded: %+v", rec.list())
	}
}

// A pass whose recording failed is retried by recording again, with the plan
// and result of the steps it applied, not by planning again (which would find
// nothing left to do).
func TestDraftRecordRetryKeepsTheAppliedPlan(t *testing.T) {
	rec := &recorder{}
	r := newRig(t, 5*time.Millisecond, func(c *Config) { c.Record = rec })
	r.settled(0)
	rec.mu.Lock()
	rec.fail = errors.New("database is locked")
	rec.mu.Unlock()
	r.m.set(node("n1", "a"))
	r.l.Notify()
	r.wait("the recording to fail", func(s Status) bool {
		return s.State == Failed && s.Revision == 1 && strings.Contains(s.Message, "database is locked")
	})
	applies, reads := r.a.applyCount(), r.m.readCount()
	rec.mu.Lock()
	rec.fail = nil
	rec.mu.Unlock()
	r.settled(1)
	got := rec.list()
	if len(got) != 2 {
		t.Fatalf("recorded %+v", got)
	}
	if p := got[1]; p.Revision != 1 || !strings.Contains(p.Plan, "[safe] create n1/a") || p.Result != "Applied 1 step(s)." {
		t.Fatalf("retried record = %+v", p)
	}
	if r.a.applyCount() != applies || r.m.readCount() != reads {
		t.Fatalf("the retry planned again: applies %d to %d, reads %d to %d", applies, r.a.applyCount(), reads, r.m.readCount())
	}
	if st := r.l.Status(); blockOf(t, st, "n1").State != Applied || st.Message != "" {
		t.Fatalf("status after the retry = %+v", st)
	}
}

// M5.3 with a recorder: a stack upgrade writes no pin or generation of its
// own. The pass that applies on the new stack records it, with the upgrade in
// its plan; while that pass waits for a destructive confirmation nothing is
// recorded.
func TestM5DraftUpgradeIsRecordedByThePassThatAppliesIt(t *testing.T) {
	old := stacktest.Register(t)
	w := newStackWorld(t)
	rec := &pinRecorder{pin: w.pin}
	ctx := context.Background()
	first := w.binary(old)
	first.cfg.Record = rec
	first.runPass(ctx)
	l := w.binary(compile.Current())
	l.cfg.Record = rec
	l.runPass(ctx) // this fake records every pass; the caller skips unchanged ones
	base := len(rec.list())

	w.m.set() // removing the block drops its thing: destructive
	if err := l.Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
	// The status keeps the applied stack and shows the upgrade as pending.
	st := l.Status()
	if st.State != Waiting || st.Stack != old.Version || !st.UpgradeAvailable || !st.UpgradePending || st.UpgradeTarget != compile.StackVersion {
		t.Fatalf("status = %+v", st)
	}
	if len(rec.list()) != base || len(w.pin.sets) != 0 || w.pin.current() != old.Version {
		t.Fatalf("a waiting upgrade was recorded: %+v, pin writes %v", rec.list(), w.pin.sets)
	}
	if err := l.Confirm(ctx, st.PlanID); err != nil {
		t.Fatal(err)
	}
	if st := l.Status(); st.State != Applied || st.Stack != compile.StackVersion || st.UpgradeAvailable || st.UpgradePending || st.UpgradeTarget != "" {
		t.Fatalf("status after the upgrade applied = %+v", st)
	}
	got := rec.list()
	if len(got) != base+1 {
		t.Fatalf("records = %+v", got)
	}
	p := got[base]
	if p.StackVersion != compile.StackVersion || p.Revision != 2 ||
		!strings.Contains(p.Plan, "Upgrade the stack from "+old.Version+" to "+compile.StackVersion+".") ||
		!strings.Contains(p.Plan, "[destructive] Drop n1/thing") || p.Result != "Applied 1 step(s)." {
		t.Fatalf("upgrade record = %+v", p)
	}
	if w.pin.current() != compile.StackVersion || len(w.pin.sets) != 0 {
		t.Fatalf("pin = %q, writes %v", w.pin.current(), w.pin.sets)
	}
	// The recorded pin survives a restart.
	again := w.binary(compile.Current())
	again.cfg.Record = rec
	again.runPass(ctx)
	if st := again.Status(); st.Stack != compile.StackVersion || st.UpgradeAvailable || len(rec.list()) != base+2 {
		t.Fatalf("after restart = %+v, records %d", st, len(rec.list()))
	}
}

// An upgrade whose pass fails keeps showing the applied stack, with the
// upgrade pending and still offered; asking again retries it.
func TestM5DraftUpgradeThatFailsKeepsTheAppliedStack(t *testing.T) {
	old := stacktest.Register(t)
	w := newStackWorld(t)
	rec := &pinRecorder{pin: w.pin}
	ctx := context.Background()
	first := w.binary(old)
	first.cfg.Record = rec
	first.runPass(ctx)
	l := w.binary(compile.Current())
	l.cfg.Record = rec
	l.runPass(ctx)
	// A new block gives the adapter a step to fail on.
	w.m.set(compile.Node{ID: "n1", Kind: "frontend", KindVersion: 1, Slug: "shop", Config: json.RawMessage(`{}`)}, node("n2"))
	w.a.set(func(f *fakeAdapter) { f.failApply = errors.New("disk full") })
	if err := l.Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
	st := l.Status()
	if st.State != Failed || st.Stack != old.Version || !st.UpgradeAvailable || !st.UpgradePending || st.UpgradeTarget != compile.StackVersion {
		t.Fatalf("status after a failed upgrade = %+v", st)
	}
	if up, err := l.UpgradePlan(ctx); err != nil || !up.Available || up.From != old.Version {
		t.Fatalf("upgrade plan = %+v %v", up, err)
	}
	w.a.set(func(f *fakeAdapter) { f.failApply = nil })
	if err := l.Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
	if st := l.Status(); st.State != Applied || st.Stack != compile.StackVersion || st.UpgradePending || w.pin.current() != compile.StackVersion {
		t.Fatalf("status after the retried upgrade = %+v", st)
	}
}

// A pass whose recording failed is recorded before any newer revision is
// reconciled, with its own plan: an edit that arrives meanwhile waits.
func TestDraftRecordRetryRecordsTheAppliedRevisionBeforeANewerOne(t *testing.T) {
	rec := &recorder{}
	r := newRig(t, 5*time.Millisecond, func(c *Config) { c.Record = rec })
	r.settled(0)
	rec.mu.Lock()
	rec.fail = errors.New("database is locked")
	rec.mu.Unlock()
	r.m.set(node("n1", "a"))
	r.l.Notify()
	r.wait("the recording to fail", func(s Status) bool { return s.State == Failed && s.Revision == 1 })
	r.m.set(node("n1", "a", "b"))
	r.l.Notify()
	time.Sleep(150 * time.Millisecond) // several retries while recording fails
	if r.a.isApplied("n1/b") {
		t.Fatal("a newer revision applied before the applied one was recorded")
	}
	rec.mu.Lock()
	rec.fail = nil
	rec.mu.Unlock()
	r.settled(2)
	got := rec.list()
	if len(got) != 3 || got[1].Revision != 1 || !strings.Contains(got[1].Plan, "[safe] create n1/a") ||
		got[2].Revision != 2 || !strings.Contains(got[2].Plan, "[safe] create n1/b") {
		t.Fatalf("records = %+v", got)
	}
}

// A head that cannot be read does not lose the pass that waits to be recorded.
func TestDraftRecordRetrySurvivesAHeadReadError(t *testing.T) {
	rec := &recorder{}
	var headFails atomic.Bool
	r := newRig(t, 5*time.Millisecond, func(c *Config) {
		c.Record = rec
		head := c.Head
		c.Head = func(ctx context.Context) (int64, error) {
			if headFails.Load() {
				return 0, errors.New("database is locked")
			}
			return head(ctx)
		}
	})
	r.settled(0)
	rec.mu.Lock()
	rec.fail = errors.New("database is locked")
	rec.mu.Unlock()
	r.m.set(node("n1", "a"))
	r.l.Notify()
	r.wait("the recording to fail", func(s Status) bool { return s.State == Failed && s.Revision == 1 })
	headFails.Store(true)
	rec.mu.Lock()
	rec.fail = nil
	rec.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for len(rec.list()) < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	got := rec.list()
	if len(got) < 2 || got[1].Revision != 1 || !strings.Contains(got[1].Plan, "[safe] create n1/a") {
		t.Fatalf("records = %+v", got)
	}
}

// pinRecorder records like the caller does: the recorded stack becomes the
// pin that Pinned reads.
type pinRecorder struct {
	recorder
	pin *pinStore
}

func (r *pinRecorder) Applied(ctx context.Context, a AppliedPass) error {
	if err := r.recorder.Applied(ctx, a); err != nil {
		return err
	}
	r.pin.mu.Lock()
	r.pin.version = a.StackVersion
	r.pin.mu.Unlock()
	return nil
}

// A recorded pass keeps the pin: the loop does not write it again through the
// pin store.
func TestDraftRecordKeepsThePin(t *testing.T) {
	w := newStackWorld(t)
	rec := &recorder{}
	l := w.binary(compile.Current())
	l.cfg.Record = rec
	l.runPass(context.Background())
	if st := l.Status(); st.State != Applied || len(rec.list()) != 1 || len(w.pin.sets) != 0 {
		t.Fatalf("status %+v, records %+v, pin writes %v", st, rec.list(), w.pin.sets)
	}

	// A recorder that fails fails the pass, which retries.
	rec.fail = errors.New("disk full")
	w.m.set(node("n1", "x"))
	if retry := l.runPass(context.Background()); !retry {
		t.Fatal("a failed record is not retried")
	}
	if st := l.Status(); st.State != Failed || !strings.Contains(st.Message, "disk full") {
		t.Fatalf("status = %+v", st)
	}
}
