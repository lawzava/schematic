package model

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var bg = context.Background()

// addBlock adds a top-level block and returns its ID.
func (f *fixture) addBlock(actor Actor, id, slug, config string) {
	f.t.Helper()
	f.apply(actor, f.head(), NodeAdd{ID: id, Kind: "data", Slug: slug, Config: json.RawMessage(config)})
}

// TestM7StaleWritesAreRejectedPerField is oracle M7: two changes from the
// same revision touch the same field, the second is rejected; changes to
// other fields both apply.
func TestM7StaleWritesAreRejectedPerField(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.addBlock(user, n, "orders", `{"db":{"engine":"sqlite"},"size":1}`)
	base := f.head() // 1

	// First change from base: sets /size.
	f.apply(agentA, base, NodeConfigure{ID: n, Patch: json.RawMessage(`{"size":2}`)})
	if f.head() != base+1 {
		t.Fatalf("head = %d", f.head())
	}

	// Second change from the same base, same field: rejected.
	_, err := f.Apply(bg, f.change(agentB, base, NodeConfigure{ID: n, Patch: json.RawMessage(`{"size":3}`)}))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.BaseRevision != base || ce.Head != base+1 || !slices.Contains(ce.Fields, "n/"+n+"/config/size") {
		t.Fatalf("conflict detail = %+v", ce)
	}
	jsonEq(t, f.node(n).Config, `{"db":{"engine":"sqlite"},"size":2}`)

	// Another change from the same base, different field: applies.
	f.apply(agentB, base, NodeConfigure{ID: n, Patch: json.RawMessage(`{"db":{"engine":"sqlite3"}}`)})
	jsonEq(t, f.node(n).Config, `{"db":{"engine":"sqlite3"},"size":2}`)

	// Intent does not overlap with config.
	f.apply(user, base, NodeSetIntent{ID: n, Text: "keeps orders"})

	// Overlap is by path prefix: replacing /db conflicts with the change to /db/engine.
	_, err = f.Apply(bg, f.change(agentA, base, NodeConfigure{ID: n, Patch: json.RawMessage(`{"db":null}`)}))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("prefix overlap: err = %v", err)
	}
	// A fresh base succeeds.
	f.apply(agentA, f.head(), NodeConfigure{ID: n, Patch: json.RawMessage(`{"db":null}`)})
	jsonEq(t, f.node(n).Config, `{"size":2}`)
}

func TestM7ConflictRejectsTheWholeChange(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.addBlock(user, n, "orders", `{"size":1}`)
	base := f.head()
	f.apply(agentA, base, NodeConfigure{ID: n, Patch: json.RawMessage(`{"size":2}`)})
	before := f.hash()

	_, err := f.Apply(bg, f.change(agentB, base,
		NodeAdd{ID: tid(2), Kind: "data", Slug: "other"},
		NodeConfigure{ID: n, Patch: json.RawMessage(`{"size":9}`)},
	))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v", err)
	}
	if f.hash() != before || f.head() != base+1 {
		t.Fatal("a rejected change left traces")
	}
}

func TestM7RemovedNodeConflictsWithStaleEdit(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.addBlock(user, n, "orders", `{"size":1}`)
	base := f.head()
	f.apply(user, base, NodeRemove{ID: n})
	_, err := f.Apply(bg, f.change(agentA, base, NodeConfigure{ID: n, Patch: json.RawMessage(`{"size":2}`)}))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
}

func TestOneChangeIsOneRevision(t *testing.T) {
	f := newFixture(t)
	r := f.apply(user, 0,
		NodeAdd{ID: tid(1), Kind: "frontend", Slug: "web"},
		NodeAdd{ID: tid(2), Kind: "data", Slug: "db"},
		EdgeConnect{ID: tid(3), From: tid(1), FromPort: "data", To: tid(2), ToPort: "data-api"},
	)
	if r.Revision != 1 || f.head() != 1 {
		t.Fatalf("revision = %d, head = %d", r.Revision, f.head())
	}
	if !slices.Equal(r.IDs, []string{tid(1), tid(2), tid(3)}) {
		t.Fatalf("ids = %v", r.IDs)
	}
	snap, err := f.Snapshot(bg, f.project)
	if err != nil || len(snap.Nodes) != 2 || len(snap.Edges) != 1 || snap.Revision != 1 {
		t.Fatalf("snapshot = %+v, err = %v", snap, err)
	}
}

func TestChangeIsAtomic(t *testing.T) {
	f := newFixture(t)
	_, err := f.Apply(bg, f.change(user, 0,
		NodeAdd{ID: tid(1), Kind: "data", Slug: "a"},
		NodeSetIntent{ID: tid(99), Text: "nobody"}, // missing node
	))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	snap, _ := f.Snapshot(bg, f.project)
	if len(snap.Nodes) != 0 || f.head() != 0 {
		t.Fatalf("partial apply: %+v head %d", snap, f.head())
	}
	recs, _ := f.Timeline(bg, f.project, 0, 100)
	if len(recs) != 0 {
		t.Fatalf("op log has %d rows after a failed change", len(recs))
	}
}

func TestIdempotentReplay(t *testing.T) {
	f := newFixture(t)
	ch := f.change(user, 0, NodeAdd{Kind: "data", Slug: "orders"}) // ID left empty
	r1, err := f.Apply(bg, ch)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Replayed || len(r1.IDs) != 1 || !ValidID(r1.IDs[0]) {
		t.Fatalf("first result = %+v", r1)
	}
	// Same key and same change: same result, nothing new written.
	r2, err := f.Apply(bg, ch)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Replayed || r2.ChangeID != r1.ChangeID || r2.Revision != r1.Revision || !slices.Equal(r2.IDs, r1.IDs) {
		t.Fatalf("replay = %+v, first = %+v", r2, r1)
	}
	if f.head() != 1 {
		t.Fatalf("head = %d", f.head())
	}
	recs, _ := f.Timeline(bg, f.project, 0, 100)
	if len(recs) != 1 {
		t.Fatalf("op rows = %d", len(recs))
	}
	// Same key, different change: refused.
	ch2 := ch
	ch2.Ops = []Op{NodeAdd{Kind: "data", Slug: "customers"}}
	if _, err := f.Apply(bg, ch2); !errors.Is(err, ErrIdempotencyMismatch) {
		t.Fatalf("err = %v", err)
	}
	// A replay still works after the head moved on.
	f.apply(user, f.head(), NodeAdd{Kind: "data", Slug: "x"})
	if r3, err := f.Apply(bg, ch); err != nil || !r3.Replayed || r3.Revision != 1 {
		t.Fatalf("late replay = %+v, %v", r3, err)
	}
	// Keys are per project.
	p2, _ := f.CreateProject(bg, "other")
	ch.ProjectID = p2.ID
	if r4, err := f.Apply(bg, ch); err != nil || r4.Replayed {
		t.Fatalf("other project = %+v, %v", r4, err)
	}
}

func TestMalformedChangesAreRejected(t *testing.T) {
	f := newFixture(t)
	good := NodeAdd{ID: tid(1), Kind: "data", Slug: "a"}
	cases := map[string]Change{
		"no ops":            f.change(user, 0),
		"no key":            {ProjectID: f.project, Actor: user, Ops: []Op{good}},
		"bad actor":         f.change(Actor{Type: "robot"}, 0, good),
		"agent no session":  f.change(Actor{Type: ActorAgent, ID: "x"}, 0, good),
		"future base":       f.change(user, 5, good),
		"negative base":     f.change(user, -1, good),
		"bad slug":          f.change(user, 0, NodeAdd{Kind: "data", Slug: "Has Space"}),
		"no kind":           f.change(user, 0, NodeAdd{Slug: "a"}),
		"bad id":            f.change(user, 0, NodeAdd{ID: "short", Kind: "data", Slug: "a"}),
		"config not object": f.change(user, 0, NodeAdd{Kind: "data", Slug: "a", Config: json.RawMessage(`[1]`)}),
		"config not json":   f.change(user, 0, NodeAdd{Kind: "data", Slug: "a", Config: json.RawMessage(`{`)}),
		"nil op":            f.change(user, 0, nil),
	}
	for name, ch := range cases {
		if _, err := f.Apply(bg, ch); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	missing := f.change(user, 0, good)
	missing.ProjectID = tid(77)
	if _, err := f.Apply(bg, missing); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: err = %v", err)
	}
	if f.head() != 0 {
		t.Fatal("head moved")
	}
}

func TestSlugsAreUniquePerParent(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, NodeAdd{ID: tid(1), Kind: "data", Slug: "a"}, NodeAdd{ID: tid(2), Kind: "logic", Slug: "b"})
	if _, err := f.Apply(bg, f.change(user, 1, NodeAdd{Kind: "data", Slug: "a"})); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("top-level duplicate: %v", err)
	}
	// Same slug under different parents is fine; the same under one is not.
	f.apply(user, 1, NodeAdd{ID: tid(3), Kind: "step", Parent: tid(2), Slug: "a"})
	if _, err := f.Apply(bg, f.change(user, 2, NodeAdd{Kind: "step", Parent: tid(2), Slug: "a"})); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("child duplicate: %v", err)
	}
	if _, err := f.Apply(bg, f.change(user, 2, NodeAdd{ID: tid(1), Kind: "data", Slug: "z"})); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate id: %v", err)
	}
	// Rename keeps the ID and refuses a taken slug.
	f.apply(user, 2, NodeRename{ID: tid(1), Slug: "orders", DisplayName: "Orders"})
	n := f.node(tid(1))
	if n.ID != tid(1) || n.Slug != "orders" || n.DisplayName != "Orders" {
		t.Fatalf("renamed = %+v", n)
	}
	if _, err := f.Apply(bg, f.change(user, 3, NodeRename{ID: tid(1), Slug: "b"})); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("rename onto taken slug: %v", err)
	}
}

func TestRemoveNodeCascades(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0,
		NodeAdd{ID: tid(1), Kind: "logic", Slug: "flow"},
		NodeAdd{ID: tid(2), Kind: "step", Parent: tid(1), Slug: "s1"},
		NodeAdd{ID: tid(3), Kind: "data", Slug: "db"},
		EdgeConnect{ID: tid(4), From: tid(1), FromPort: "p", To: tid(3), ToPort: "q"},
		EdgeConnect{ID: tid(5), From: tid(2), FromPort: "p", To: tid(3), ToPort: "q"},
	)
	f.apply(user, 1,
		LayoutSet{NodeID: tid(2), X: 1, Y: 2, W: 3, H: 4},
		NoteAdd{NodeID: tid(2), Body: "about the step"},
	)
	f.apply(user, 1, NodeRemove{ID: tid(1)})
	snap, _ := f.Snapshot(bg, f.project)
	if len(snap.Nodes) != 1 || snap.Nodes[0].ID != tid(3) || len(snap.Edges) != 0 {
		t.Fatalf("snapshot after remove = %+v", snap)
	}
	if ns, _ := f.Notes(bg, tid(2)); len(ns) != 0 {
		t.Fatalf("notes of a removed node: %v", ns)
	}
}

func TestIntentNoteInkRoundTrip(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.addBlock(user, n, "orders", `{}`)

	// Intent is a revisioned, semantic field.
	r := f.apply(agentA, 1, NodeSetIntent{ID: n, Text: "holds customer orders"})
	if r.Revision != 2 || f.node(n).Intent != "holds customer orders" {
		t.Fatalf("intent: rev %d node %+v", r.Revision, f.node(n))
	}

	// Notes: add, thread order, resolve.
	r1 := f.apply(agentA, 2, NoteAdd{NodeID: n, Body: "should this be partitioned?"})
	r2 := f.apply(user, 2, NoteAdd{NodeID: n, Body: "no, small data"})
	if r1.Revision != 2 || r2.Revision != 2 {
		t.Fatalf("notes bumped the revision: %d %d", r1.Revision, r2.Revision)
	}
	notes, err := f.Notes(bg, n)
	if err != nil || len(notes) != 2 {
		t.Fatalf("notes = %+v, %v", notes, err)
	}
	if notes[0].Body != "should this be partitioned?" || notes[0].Actor != agentA || notes[0].Resolved {
		t.Fatalf("note 0 = %+v", notes[0])
	}
	if notes[1].Actor != user {
		t.Fatalf("note 1 = %+v", notes[1])
	}
	f.apply(user, 2, NoteResolve{ID: notes[0].ID})
	notes, _ = f.Notes(bg, n)
	if !notes[0].Resolved || notes[1].Resolved {
		t.Fatalf("resolved flags = %v %v", notes[0].Resolved, notes[1].Resolved)
	}
	if _, err := f.Apply(bg, f.change(user, 2, NoteResolve{ID: tid(88)})); !errors.Is(err, ErrNotFound) {
		t.Fatalf("resolve unknown note: %v", err)
	}
	if _, err := f.Apply(bg, f.change(user, 2, NoteAdd{NodeID: n, Body: "  "})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty note: %v", err)
	}

	// Ink: add, read back, remove.
	strokes := json.RawMessage(`[{"pts":[[0,0],[5,5]],"w":2}]`)
	ir := f.apply(user, 2, InkAdd{Strokes: strokes})
	inks, err := f.Ink(bg, f.project)
	if err != nil || len(inks) != 1 || inks[0].ID != ir.IDs[0] {
		t.Fatalf("ink = %+v, %v", inks, err)
	}
	jsonEq(t, inks[0].Strokes, string(strokes))
	f.apply(user, 2, InkRemove{ID: ir.IDs[0]})
	if inks, _ := f.Ink(bg, f.project); len(inks) != 0 {
		t.Fatalf("ink after remove = %+v", inks)
	}
	if _, err := f.Apply(bg, f.change(user, 2, InkRemove{ID: ir.IDs[0]})); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove twice: %v", err)
	}
	if _, err := f.Apply(bg, f.change(user, 2, InkAdd{Strokes: json.RawMessage(`{`)})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad strokes: %v", err)
	}
}

func TestEveryOpRecordsActorAndSession(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.apply(agentA, 0, NodeAdd{ID: n, Kind: "data", Slug: "a"}, NodeSetIntent{ID: n, Text: "x"})
	f.apply(user, 1, LayoutSet{NodeID: n, X: 1}, NoteAdd{NodeID: n, Body: "hi"})
	f.apply(llm, 1, NodeConfigure{ID: n, Patch: json.RawMessage(`{"a":1}`)})
	recs, err := f.Timeline(bg, f.project, 0, 100)
	if err != nil || len(recs) != 5 {
		t.Fatalf("timeline = %d rows, %v", len(recs), err)
	}
	want := []struct {
		typ   string
		actor Actor
	}{
		{"node.add", agentA}, {"node.setIntent", agentA},
		{"layout.set", user}, {"note.add", user},
		{"node.configure", llm},
	}
	for i, w := range want {
		r := recs[i]
		if r.Type != w.typ || r.Actor != w.actor || r.CreatedAt == "" || r.ChangeID == "" || r.IdempotencyKey == "" {
			t.Errorf("record %d = %+v, want %s by %+v", i, r, w.typ, w.actor)
		}
	}
	if recs[0].ChangeID != recs[1].ChangeID || recs[1].ChangeID == recs[2].ChangeID {
		t.Error("change grouping wrong")
	}
	// Paging.
	page, _ := f.Timeline(bg, f.project, recs[1].ID, 2)
	if len(page) != 2 || page[0].ID != recs[2].ID {
		t.Fatalf("page = %+v", page)
	}
}

func TestValidatorSeam(t *testing.T) {
	v := &rejectingValidator{}
	f := newFixture(t, WithValidator(v))
	n := tid(1)
	f.addBlock(user, n, "a", `{"ok":true}`)
	if v.nodeCalls != 1 {
		t.Fatalf("calls = %d", v.nodeCalls)
	}
	// The validator sees the merged config, not the patch.
	_, err := f.Apply(bg, f.change(user, 1, NodeConfigure{ID: n, Patch: json.RawMessage(`{"bad":true}`)}))
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "bad is not allowed") {
		t.Fatalf("err = %v", err)
	}
	if v.lastConfig != `{"bad":true,"ok":true}` {
		t.Fatalf("validator saw %s", v.lastConfig)
	}
	jsonEq(t, f.node(n).Config, `{"ok":true}`)
	if f.head() != 1 {
		t.Fatal("head moved")
	}
	// Edges go through it too.
	f.addBlock(user, tid(2), "b", `{}`)
	v.rejectEdges = true
	_, err = f.Apply(bg, f.change(user, 2, EdgeConnect{From: n, FromPort: "x", To: tid(2), ToPort: "y"}))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("edge: %v", err)
	}
}

type rejectingValidator struct {
	nodeCalls   int
	lastConfig  string
	rejectEdges bool
}

func (v *rejectingValidator) ValidateNode(n Node, _ ModelView) (json.RawMessage, error) {
	config := n.Config
	v.nodeCalls++
	v.lastConfig = string(config)
	if strings.Contains(string(config), `"bad"`) {
		return nil, errors.New("bad is not allowed")
	}
	return config, nil
}

func (v *rejectingValidator) ValidateEdge(e Edge, from, to PortRef, _ ModelView) (json.RawMessage, error) {
	if v.rejectEdges {
		return nil, errors.New("incompatible ports")
	}
	return e.Config, nil
}

func TestEverythingSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.CreateProject(bg, "demo")
	if err != nil {
		t.Fatal(err)
	}
	n, _ := s.NewID()
	_, err = s.Apply(bg, Change{ProjectID: p.ID, IdempotencyKey: "k1", Actor: agentA, Ops: []Op{
		NodeAdd{ID: n, Kind: "data", Slug: "orders", Config: json.RawMessage(`{"a":1}`)},
		NodeSetIntent{ID: n, Text: "orders live here"},
		NoteAdd{NodeID: n, Body: "remember to index"},
		InkAdd{Strokes: json.RawMessage(`[1]`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	hash1, _ := s.SemanticHash(bg, p.ID)
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	notes, _ := s.Notes(bg, n)
	if len(notes) != 1 || notes[0].Actor != agentA || notes[0].Body != "remember to index" {
		t.Fatalf("notes = %+v", notes)
	}
	recs, _ := s.Timeline(bg, p.ID, 0, 10)
	if len(recs) != 4 || recs[0].Actor.Session != "session-a" {
		t.Fatalf("timeline = %+v", recs)
	}
	snap, _ := s.Snapshot(bg, p.ID)
	if snap.Nodes[0].Intent != "orders live here" || snap.Revision != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if h, _ := s.SemanticHash(bg, p.ID); h != hash1 {
		t.Fatal("hash changed across reopen")
	}
	if inks, _ := s.Ink(bg, p.ID); len(inks) != 1 {
		t.Fatalf("ink = %+v", inks)
	}
	// Idempotency state survives too.
	r, err := s.Apply(bg, Change{ProjectID: p.ID, IdempotencyKey: "k1", Actor: agentA, Ops: []Op{
		NodeAdd{ID: n, Kind: "data", Slug: "orders", Config: json.RawMessage(`{"a":1}`)},
		NodeSetIntent{ID: n, Text: "orders live here"},
		NoteAdd{NodeID: n, Body: "remember to index"},
		InkAdd{Strokes: json.RawMessage(`[1]`)},
	}})
	if err != nil || !r.Replayed {
		t.Fatalf("replay after reopen = %+v, %v", r, err)
	}
}

func TestChangeJSONRoundTrip(t *testing.T) {
	ch := Change{ProjectID: tid(1), BaseRevision: 3, IdempotencyKey: "k", Actor: agentA, Rationale: "because", Ops: []Op{
		NodeAdd{ID: tid(2), Kind: "data", KindVersion: 2, Slug: "a", DisplayName: "A", Config: json.RawMessage(`{"x":1}`)},
		NodeConfigure{ID: tid(2), Patch: json.RawMessage(`{"x":null}`)},
		LayoutSet{NodeID: tid(2), X: 1.5, Y: 2, W: 3, H: 4, Collapsed: true},
		FieldReset{OwnerID: tid(2), Path: "/x"},
		InkAdd{Strokes: json.RawMessage(`[1]`)},
	}}
	b, err := json.Marshal(ch)
	if err != nil {
		t.Fatal(err)
	}
	var back Change
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	b2, _ := json.Marshal(back)
	if string(b) != string(b2) || len(back.Ops) != 5 {
		t.Fatalf("round trip differs:\n%s\n%s", b, b2)
	}
	if _, ok := back.Ops[0].(NodeAdd); !ok {
		t.Fatalf("op 0 is %T", back.Ops[0])
	}
	if err := json.Unmarshal([]byte(`{"ops":[{"type":"nope","args":{}}]}`), &back); err == nil {
		t.Fatal("unknown op type accepted")
	}
}
