package loop

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// refreshRig is a rig whose loop also pauses the draft data, recording what
// ran inside the pause.
type refreshRig struct {
	*rig
	mu     sync.Mutex
	inside bool
	log    []string
}

func newRefreshRig(t *testing.T, more ...func(*Config)) *refreshRig {
	t.Helper()
	rr := &refreshRig{}
	wire := func(c *Config) {
		c.DataBarrier = func(_ context.Context, fn func() error) error {
			rr.note("pause")
			rr.mu.Lock()
			rr.inside = true
			rr.mu.Unlock()
			err := fn()
			rr.mu.Lock()
			rr.inside = false
			rr.mu.Unlock()
			rr.note("resume")
			return err
		}
		pub := c.Publish
		c.Publish = func(ctx context.Context, g compile.ResourceGraph) error {
			rr.mu.Lock()
			in := rr.inside
			rr.mu.Unlock()
			if in {
				rr.note("publish")
			}
			return pub(ctx, g)
		}
	}
	rr.rig = newRig(t, 10*time.Millisecond, append([]func(*Config){wire}, more...)...)
	return rr
}

func (rr *refreshRig) note(s string) {
	rr.mu.Lock()
	rr.log = append(rr.log, s)
	rr.mu.Unlock()
}

func (rr *refreshRig) notes() []string {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return append([]string(nil), rr.log...)
}

// prodCopy makes the fake adapter hold exactly prod's resources, as a copied
// database file would.
func (rr *refreshRig) prodCopy(keys ...string) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) {
		rr.note("swap")
		rr.a.set(func(f *fakeAdapter) {
			f.applied = map[string]bool{}
			for _, k := range keys {
				f.applied[k] = true
			}
		})
		return true, nil
	}
}

// M5.4: after the swap the draft plans again on top of the copy: a table only
// the draft has is created again, and the pass runs inside the data pause.
func TestM54RefreshReplansOnTopOfTheCopy(t *testing.T) {
	rr := newRefreshRig(t)
	rr.m.set(node("d", "orders", "notes"))
	rr.l.Notify()
	rr.settled(1)
	before := rr.a.applyCount()

	if err := rr.l.Refresh(context.Background(), rr.prodCopy("d/orders")); err != nil {
		t.Fatal(err)
	}
	if !rr.a.isApplied("d/notes") || !rr.a.isApplied("d/orders") {
		t.Fatal("the draft-only table was not created on top of the copy")
	}
	last := rr.a.lastApply()
	if rr.a.applyCount() != before+1 || len(last.Steps) != 1 || last.Steps[0].Key != "d/notes" || last.Steps[0].Action != "create" {
		t.Fatalf("apply after the refresh = %+v", last)
	}
	if st := rr.l.Status(); st.State != Applied {
		t.Fatalf("status = %+v", st)
	}
	want := []string{"pause", "swap", "publish", "resume"}
	if got := rr.notes(); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

// M10: a table prod has and the draft dropped is a destructive step after a
// refresh; it waits for the usual confirmation.
func TestM10RefreshWithATableTheDraftDroppedWaitsForConfirm(t *testing.T) {
	rr := newRefreshRig(t)
	rr.m.set(node("d", "orders"))
	rr.l.Notify()
	rr.settled(1)
	if err := rr.l.Refresh(context.Background(), rr.prodCopy("d/orders", "d/legacy")); err != nil {
		t.Fatal(err)
	}
	st := rr.l.Status()
	if st.State != Waiting || st.PlanID == "" {
		t.Fatalf("status = %+v, want waiting", st)
	}
	if !rr.a.isApplied("d/legacy") {
		t.Fatal("dropped without a confirmation")
	}
	if err := rr.l.Confirm(context.Background(), st.PlanID); err != nil {
		t.Fatal(err)
	}
	if rr.a.isApplied("d/legacy") {
		t.Fatal("still there after the confirmation")
	}
}

// A failed swap re-plans nothing and reports its error.
func TestM54RefreshSwapFailureRunsNoPass(t *testing.T) {
	rr := newRefreshRig(t)
	rr.m.set(node("d", "orders"))
	rr.l.Notify()
	rr.settled(1)
	reads := rr.m.readCount()
	boom := errors.New("copy failed")
	if err := rr.l.Refresh(context.Background(), func(context.Context) (bool, error) { return false, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if rr.m.readCount() != reads {
		t.Fatal("a pass ran after a failed swap")
	}
	if st := rr.l.Status(); st.State != Applied {
		t.Fatalf("status = %+v", st)
	}
}

// Review round 1, P2: a swap that replaced the data but still failed (its
// final sync) re-plans on the new data before requests resume, and the error
// is reported.
func TestM54RefreshReplacedWithAnErrorStillReplans(t *testing.T) {
	rr := newRefreshRig(t)
	rr.m.set(node("d", "orders", "notes"))
	rr.l.Notify()
	rr.settled(1)
	boom := errors.New("sync failed")
	copied := rr.prodCopy("d/orders")
	err := rr.l.Refresh(context.Background(), func(ctx context.Context) (bool, error) {
		_, _ = copied(ctx)
		return true, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the swap error", err)
	}
	if !rr.a.isApplied("d/notes") {
		t.Fatal("no pass ran on the replaced data")
	}
	want := []string{"pause", "swap", "publish", "resume"}
	if got := rr.notes(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

// A pause that cannot start fails the refresh before the swap.
func TestM54RefreshPauseFailureSkipsTheSwap(t *testing.T) {
	rr := newRefreshRig(t, func(c *Config) {
		c.DataBarrier = func(context.Context, func() error) error { return context.DeadlineExceeded }
	})
	var swapped atomic.Bool
	err := rr.l.Refresh(context.Background(), func(context.Context) (bool, error) { swapped.Store(true); return true, nil })
	if !errors.Is(err, context.DeadlineExceeded) || swapped.Load() {
		t.Fatalf("err = %v swapped = %v", err, swapped.Load())
	}
}

// No pass plans or applies while the swap runs, even when the model changes
// meanwhile (run with -race).
func TestM54NoPassRunsDuringTheSwap(t *testing.T) {
	var swapping atomic.Bool
	var overlap atomic.Int32
	rr := newRefreshRig(t, func(c *Config) {
		c.Adapters[0] = &planWatch{fakeAdapter: c.Adapters[0].(*fakeAdapter), busy: &swapping, overlap: &overlap}
	})
	rr.m.set(node("d", "orders"))
	rr.l.Notify()
	rr.settled(1)
	for i := 0; i < 5; i++ {
		err := rr.l.Refresh(context.Background(), func(ctx context.Context) (bool, error) {
			swapping.Store(true)
			defer swapping.Store(false)
			rr.m.set(node("d", "orders"))
			rr.l.Notify()
			time.Sleep(30 * time.Millisecond)
			return true, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if overlap.Load() != 0 {
		t.Fatalf("%d plans ran during a swap", overlap.Load())
	}
}

type planWatch struct {
	*fakeAdapter
	busy    *atomic.Bool
	overlap *atomic.Int32
}

func (p *planWatch) Plan(ctx context.Context, env string, desired []compile.Resource) (reconcile.Plan, error) {
	if p.busy.Load() {
		p.overlap.Add(1)
	}
	return p.fakeAdapter.Plan(ctx, env, desired)
}

// A refresh waits for the last applied pass to be recorded: it swaps nothing
// while that recording fails, so the pass after the swap always plans on top
// of the copy and a draft-only table is created again.
func TestM54RefreshWaitsForAnUnrecordedPass(t *testing.T) {
	rec := &recorder{}
	rr := newRefreshRig(t, func(c *Config) { c.Record = rec })
	rr.settled(0)
	rec.mu.Lock()
	rec.fail = errors.New("database is locked")
	rec.mu.Unlock()
	rr.m.set(node("d", "orders", "notes"))
	rr.l.Notify()
	rr.wait("the recording to fail", func(s Status) bool { return s.State == Failed && s.Revision == 1 })

	if err := rr.l.Refresh(context.Background(), rr.prodCopy("d/orders")); err == nil {
		t.Fatal("refresh swapped while the applied pass was not recorded")
	}
	for _, n := range rr.notes() {
		if n == "swap" {
			t.Fatal("the data was swapped while the applied pass was not recorded")
		}
	}

	rec.mu.Lock()
	rec.fail = nil
	rec.mu.Unlock()
	if err := rr.l.Refresh(context.Background(), rr.prodCopy("d/orders")); err != nil {
		t.Fatal(err)
	}
	if !rr.a.isApplied("d/notes") {
		t.Fatal("the draft-only table was not created on top of the copy")
	}
	if st := rr.l.Status(); st.State != Applied {
		t.Fatalf("status = %+v", st)
	}
}
