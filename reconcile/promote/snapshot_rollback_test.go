package promote_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/reconcile/promote"
)

// snapshots is a Snapshotter that records when it ran. It keeps the refs it
// handed out and applies the retention it is told, like the SQLite adapter.
type snapshots struct {
	mu     sync.Mutex
	ad     *adapter
	err    error
	refs   []string
	atCall [][]string // the adapter's applied steps when each snapshot ran
	keep   []int
	prot   [][]string
}

func (s *snapshots) Snapshot(_ context.Context, label string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ad.mu.Lock()
	s.atCall = append(s.atCall, slices.Clone(s.ad.calls))
	s.ad.mu.Unlock()
	if s.err != nil {
		return "", s.err
	}
	ref := "/data/snapshots/prod/" + label
	s.refs = append(s.refs, ref)
	return ref, nil
}

func (s *snapshots) Prune(_ context.Context, keep int, protect []string) (promote.SnapshotUse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keep = append(s.keep, keep)
	s.prot = append(s.prot, slices.Clone(protect))
	var kept []string
	for i, ref := range s.refs {
		if i >= len(s.refs)-keep || slices.Contains(protect, ref) {
			kept = append(kept, ref)
		}
	}
	removed := len(s.refs) - len(kept)
	s.refs = kept
	return promote.SnapshotUse{Count: len(kept), Removed: removed, Bytes: int64(len(kept)) * 4096, Keep: keep}, nil
}

// M5.2: every promote takes a snapshot first, before any step applies, and the
// generation names it.
func TestPromoteSnapshotsBeforeAnyStepApplies(t *testing.T) {
	r := newRig(t)
	r.add("n1", "data", "shop", "orders")
	g := r.promote(false)
	if g.Status != "applied" || g.SnapshotRef != "/data/snapshots/prod/g00000001" {
		t.Fatalf("generation = %+v", g)
	}
	if len(r.snap.atCall) != 1 || len(r.snap.atCall[0]) != 0 {
		t.Fatalf("the snapshot ran after steps applied: %v", r.snap.atCall)
	}
	if r.rec.gens[0].SnapshotRef != g.SnapshotRef {
		t.Fatalf("the record names %q", r.rec.gens[0].SnapshotRef)
	}
	// A promote that changes nothing still takes one: every promote does.
	g = r.promote(false)
	if g.SnapshotRef != "/data/snapshots/prod/g00000002" || len(r.snap.atCall) != 2 {
		t.Fatalf("empty promote = %+v, snapshots %d", g, len(r.snap.atCall))
	}
}

// M5.2: when the snapshot fails, nothing applies and the failure is recorded.
func TestSnapshotFailureAbortsThePromoteWithNothingApplied(t *testing.T) {
	r := newRig(t)
	r.add("n1", "data", "shop", "orders")
	r.promote(false)
	published := len(r.published)
	calls := len(r.ad.calls)
	r.add("n2", "data", "crm", "contacts")
	r.snap.err = errors.New("no space left on device")
	g := r.promote(false)
	if g.Status != "failed" || g.Seq != 2 || !strings.Contains(g.Result, "no space left on device") || !strings.Contains(g.Result, "Nothing was applied") || !strings.Contains(g.Result, "snapshot") {
		t.Fatalf("generation = %+v", g)
	}
	if len(r.ad.calls) != calls || len(r.published) != published {
		t.Fatalf("a failed snapshot let steps run: adapter %v, published %d", r.ad.calls, len(r.published))
	}
	st, _ := r.svc.Status(context.Background())
	if st.Current == nil || st.Current.Seq != 1 || st.State != promote.Failed {
		t.Fatalf("status = %+v", st)
	}
	// Once the disk has room, the next promote goes through.
	r.snap.err = nil
	if g := r.promote(false); g.Status != "applied" || g.Seq != 3 {
		t.Fatalf("retry = %+v", g)
	}
}

// M5.2: retention keeps the newest N and the snapshot of the current
// generation, and the status reports what the snapshots take.
func TestRetentionKeepsTheLastNPlusTheCurrentGeneration(t *testing.T) {
	r := newRigKeeping(t, 2)
	r.add("n1", "data", "shop", "orders")
	r.promote(false) // generation 1, the current one from here on
	r.ad.failOn = "n2/thing"
	r.add("n2", "data", "crm", "contacts")
	for i := 0; i < 4; i++ { // generations 2 to 5 fail, so the pointer stays on 1
		if g := r.promote(false); g.Status != "failed" {
			t.Fatalf("promote = %+v", g)
		}
	}
	want := []string{"/data/snapshots/prod/g00000001", "/data/snapshots/prod/g00000004", "/data/snapshots/prod/g00000005"}
	if !slices.Equal(r.snap.refs, want) {
		t.Fatalf("kept %v, want %v", r.snap.refs, want)
	}
	last := r.snap.prot[len(r.snap.prot)-1]
	if !slices.Contains(last, "/data/snapshots/prod/g00000001") {
		t.Fatalf("the current generation's snapshot was not protected: %v", last)
	}
	st, _ := r.svc.Status(context.Background())
	if st.Snapshots == nil || st.Snapshots.Count != 3 || st.Snapshots.Keep != 2 || st.Snapshots.Bytes != 3*4096 {
		t.Fatalf("status snapshots = %+v", st.Snapshots)
	}
}

// Retention fails closed: when the current generation's snapshot cannot be
// read, nothing is pruned this time, and the promote itself still succeeds.
func TestRetentionSkipsPruningWhenCurrentCannotBeRead(t *testing.T) {
	r := newRigKeeping(t, 1)
	r.add("n1", "data", "shop", "orders")
	r.promote(false)
	r.add("n2", "data", "crm", "contacts")
	r.rec.failCurrentAfterFinish = errors.New("generation store is down")
	pruned := len(r.snap.keep)
	g := r.promote(false)
	if g.Status != "applied" {
		t.Fatalf("generation = %+v", g)
	}
	if len(r.snap.keep) != pruned {
		t.Fatalf("pruned although the current generation could not be read: %v", r.snap.prot[pruned:])
	}
	if len(r.snap.refs) != 2 {
		t.Fatalf("snapshots left = %v, want both kept", r.snap.refs)
	}
	// Once Current is readable again, retention resumes.
	r.rec.failCurrentAfterFinish, r.rec.currentErr = nil, nil
	r.add("n3", "data", "x", "x")
	r.promote(false)
	if len(r.snap.keep) != pruned+1 {
		t.Fatal("retention did not resume")
	}
}

// The default is to keep the last 10.
func TestRetentionDefaultsToTen(t *testing.T) {
	r := newRig(t)
	r.add("n1", "data", "shop", "orders")
	r.promote(false)
	if len(r.snap.keep) != 1 || r.snap.keep[0] != promote.DefaultSnapshotKeep || promote.DefaultSnapshotKeep != 10 {
		t.Fatalf("retention keep = %v", r.snap.keep)
	}
}

// M5.2: a rollback creates a new generation whose model equals the target's,
// planned against prod as it is now. Nothing the target never had survives
// without the destructive gate (M10 in rollback).
func TestRollbackNeedsTheDestructiveConfirmAndRecordsANewGeneration(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.add("n1", "data", "shop", "orders")
	r.promote(false) // generation 1
	r.add("n2", "data", "crm", "contacts")
	r.promote(false) // generation 2 adds a table

	p, err := r.svc.PlanRollback(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if p.RollbackTo != 1 || p.From != 2 || p.Generation != 3 || !p.Destructive || p.ID == "" || p.Revision != r.rec.gens[0].Revision {
		t.Fatalf("plan = %+v", p)
	}
	// (The fake adapter also plans a harmless rename for every table it holds.)
	last := p.Steps[len(p.Steps)-1]
	if last.Safety != "destructive" || !strings.Contains(last.Description, "Drop table") || last.Key != "n2/thing" {
		t.Fatalf("steps = %+v", p.Steps)
	}
	if !strings.Contains(p.Text, "Roll back to generation 1") || !strings.Contains(p.Text, "Data is never restored") {
		t.Fatalf("text = %s", p.Text)
	}
	if len(p.Notes) < 2 {
		t.Fatalf("notes = %v", p.Notes)
	}
	calls := len(r.ad.calls)
	if _, err := r.svc.ConfirmRollback(ctx, 1, p.ID, false); !errors.Is(err, promote.ErrDestructiveUnconfirmed) {
		t.Fatalf("rollback without the destructive consent = %v", err)
	}
	if len(r.ad.calls) != calls || len(r.rec.gens) != 2 {
		t.Fatal("a rollback applied or recorded without consent")
	}
	// A promote plan ID does not approve a rollback, nor the other way round.
	pp, _ := r.svc.Plan(ctx)
	if _, err := r.svc.ConfirmRollback(ctx, 1, pp.ID, true); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("rollback approved by a promote plan = %v", err)
	}
	if _, err := r.svc.Confirm(ctx, p.ID, true); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("promote approved by a rollback plan = %v", err)
	}

	g, err := r.svc.ConfirmRollback(ctx, 1, p.ID, true)
	if err != nil || g.Status != "applied" || g.Seq != 3 {
		t.Fatalf("rollback = %+v %v", g, err)
	}
	if !strings.Contains(g.Result, "Rolled back to generation 1") || g.SnapshotRef != "/data/snapshots/prod/g00000003" {
		t.Fatalf("generation = %+v", g)
	}
	if _, ok := r.ad.things["n2/thing"]; ok {
		t.Fatal("the rollback did not remove the table")
	}
	if len(r.rec.gens) != 3 || r.rec.current != 3 {
		t.Fatalf("generations %d, pointer %d", len(r.rec.gens), r.rec.current)
	}
	if string(r.rec.models[3]) != string(r.rec.models[1]) || r.rec.gens[2].Hash != r.rec.gens[0].Hash || r.rec.gens[2].Revision != r.rec.gens[0].Revision {
		t.Fatalf("generation 3 is not generation 1: %s vs %s", r.rec.models[3], r.rec.models[1])
	}
	st, _ := r.svc.Status(ctx)
	if st.Current.Seq != 3 || !st.Differs {
		t.Fatalf("status = %+v", st) // the draft head still has the second table
	}
}

// Rolling back a removed table recreates it empty, and says so.
func TestRollbackOfARemovedTableRecreatesItEmptyWithANote(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.add("n1", "data", "shop", "orders")
	r.promote(false) // generation 1 has the table
	r.nodes, r.revision = nil, r.revision+1
	r.promote(true) // generation 2 drops it
	if _, ok := r.ad.things["n1/thing"]; ok {
		t.Fatal("setup: the table is still there")
	}
	p, err := r.svc.PlanRollback(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if p.Destructive || len(p.Steps) != 1 || p.Steps[0].Action != "create_table" {
		t.Fatalf("plan = %+v", p)
	}
	joined := strings.Join(p.Notes, "\n")
	if !strings.Contains(joined, "starts empty") || !strings.Contains(joined, "not restored") {
		t.Fatalf("notes = %v", p.Notes)
	}
	if !strings.Contains(p.Text, "starts empty") {
		t.Fatalf("text lacks the note:\n%s", p.Text)
	}
	g, err := r.svc.ConfirmRollback(ctx, 1, p.ID, false)
	if err != nil || g.Status != "applied" || g.Seq != 3 {
		t.Fatalf("rollback = %+v %v", g, err)
	}
	if _, ok := r.ad.things["n1/thing"]; !ok {
		t.Fatal("the table was not recreated")
	}
}

func TestRollbackRefusesWhatIsNotRollbackable(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.svc.PlanRollback(ctx, 1); !errors.Is(err, promote.ErrNoGeneration) {
		t.Fatalf("no generations: %v", err)
	}
	r.add("n1", "data", "shop", "orders")
	r.promote(false)
	r.add("n2", "data", "crm", "contacts")
	r.ad.failOn = "n2/thing"
	if g := r.promote(false); g.Status != "failed" {
		t.Fatalf("setup: %+v", g)
	}
	for seq, want := range map[int64]error{1: promote.ErrNotRollbackable, 2: promote.ErrNotRollbackable, 3: promote.ErrNoGeneration, 0: promote.ErrNoGeneration, -4: promote.ErrNoGeneration} {
		if _, err := r.svc.PlanRollback(ctx, seq); !errors.Is(err, want) {
			t.Errorf("PlanRollback(%d) = %v, want %v", seq, err, want)
		}
		if _, err := r.svc.ConfirmRollback(ctx, seq, "0123456789abcdef", true); err == nil {
			t.Errorf("ConfirmRollback(%d) succeeded", seq)
		}
	}
	if len(r.rec.gens) != 2 {
		t.Fatalf("a refused rollback recorded a generation: %d", len(r.rec.gens))
	}
}

// A rollback that cannot take its snapshot applies nothing, like a promote.
func TestRollbackSnapshotFailureAppliesNothing(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.add("n1", "data", "shop", "orders")
	r.promote(false)
	r.nodes, r.revision = nil, r.revision+1
	r.promote(true)
	p, err := r.svc.PlanRollback(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	calls := len(r.ad.calls)
	r.snap.err = errors.New("disk full")
	g, err := r.svc.ConfirmRollback(ctx, 1, p.ID, false)
	if err != nil || g.Status != "failed" || !strings.Contains(g.Result, "Nothing was applied") || len(r.ad.calls) != calls {
		t.Fatalf("rollback = %+v %v, adapter calls %v", g, err, r.ad.calls)
	}
}
