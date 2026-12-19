//go:build !js

package edgeform

import (
	"encoding/json"
	"testing"
)

// editorFixture: edges a and b, both {"mode":"readwrite"} (all tables).
func editorFixture(t *testing.T) (*Editor, func(id, cfg string, rev int64) *EdgeState) {
	t.Helper()
	s := schemas(t)["data-api"]
	e := &Editor{}
	sync := func(id, cfg string, rev int64) *EdgeState {
		return e.Sync(id, FromConfig(s, json.RawMessage(cfg)), cfg, rev)
	}
	return e, sync
}

func restrict(d Draft) Draft {
	d = d.Clone()
	d.Enums["mode"], d.AllTables, d.Tables = "read", false, []string{"notes"}
	return d
}

// F1: A's save fails while B is selected. B keeps its own draft and base; a
// save of B sends only what B's form changed, never A's restriction.
func TestEditorSwitchDuringDelayedFailure(t *testing.T) {
	e, sync := editorFixture(t)
	a := sync("a", `{"mode":"readwrite"}`, 5)
	e.Edit("a", restrict(a.Draft))
	reqA, ok := e.Save("a")
	if !ok || string(reqA.Patch) != `{"mode":"read","tables":["notes"]}` {
		t.Fatalf("save a: %+v %v", reqA, ok)
	}
	// The person selects b while a's request is on its way.
	b := sync("b", `{"mode":"readwrite"}`, 5)
	if !b.Draft.AllTables || b.Draft.Enums["mode"] != "readwrite" || b.Dirty() {
		t.Fatalf("b shows a's draft: %+v", b.Draft)
	}
	e.Done(reqA, Result{Err: "No network: the change was not saved."})
	b = sync("b", `{"mode":"readwrite"}`, 5)
	if b.Dirty() || b.Err != "" || !b.Draft.AllTables {
		t.Fatalf("a's failure reached b: %+v", b)
	}
	if _, ok := e.Save("b"); ok {
		t.Fatal("b has nothing to save, but Save sent something")
	}
	// b's own change patches b's own base.
	d := b.Draft.Clone()
	d.Enums["mode"] = "write"
	e.Edit("b", d)
	reqB, _ := e.Save("b")
	if reqB.ID != "b" || string(reqB.Patch) != `{"mode":"write","tables":null}` {
		t.Fatalf("save b: %+v", reqB)
	}
	// a keeps its error and its draft for when the person comes back.
	a = sync("a", `{"mode":"readwrite"}`, 5)
	if a.Err == "" || !a.Dirty() || a.Saving {
		t.Fatalf("a after failure: %+v", a)
	}
}

func TestEditorSwitchDuringDelayedSuccess(t *testing.T) {
	e, sync := editorFixture(t)
	a := sync("a", `{"mode":"readwrite"}`, 5)
	e.Edit("a", restrict(a.Draft))
	reqA, _ := e.Save("a")
	b := sync("b", `{"mode":"readwrite"}`, 5)
	e.Done(reqA, Result{OK: true, Rev: 6})
	b = sync("b", `{"mode":"readwrite"}`, 6)
	if b.Dirty() || b.Waiting(6) || !b.Draft.AllTables {
		t.Fatalf("a's success reached b: %+v", b)
	}
	// Until a snapshot at revision 6 shows a, a waits with its draft.
	a = sync("a", `{"mode":"readwrite"}`, 5)
	if !a.Waiting(5) || a.Draft.AllTables {
		t.Fatalf("a before its snapshot: %+v", a)
	}
	a = sync("a", `{"mode":"read","tables":["notes"]}`, 6)
	if a.Waiting(6) || a.Dirty() || a.Draft.AllTables || a.Base.Enums["mode"] != "read" {
		t.Fatalf("a after its snapshot: %+v", a)
	}
}

func TestEditorIgnoresAnOlderRequest(t *testing.T) {
	e, sync := editorFixture(t)
	a := sync("a", `{}`, 1)
	d := a.Draft.Clone()
	d.Enums["mode"] = "readwrite"
	e.Edit("a", d)
	old, _ := e.Save("a")
	// The edge is forgotten (it left the model) and selected again later: the
	// old answer belongs to a request the new state never made.
	e.Prune(func(string) bool { return false })
	sync("a", `{}`, 2)
	e.Done(old, Result{Err: "late"})
	if a = sync("a", `{}`, 2); a.Err != "" || a.Saving {
		t.Fatalf("an older generation's answer was applied: %+v", a)
	}
	// Done for an edge with no state does nothing.
	e.Done(Request{ID: "zzz", Gen: 99}, Result{OK: true, Rev: 3})
}

func TestEditorStaleResetsToTheServer(t *testing.T) {
	e, sync := editorFixture(t)
	a := sync("a", `{"mode":"readwrite"}`, 5)
	e.Edit("a", restrict(a.Draft))
	req, _ := e.Save("a")
	e.Done(req, Result{Err: "changed", Stale: true})
	a = sync("a", `{"mode":"write"}`, 6)
	if a.Dirty() || a.Draft.Enums["mode"] != "write" || a.Err != "changed" || a.BaseRev != 6 {
		t.Fatalf("after a conflict: %+v", a)
	}
}

// F6: the grant on screen is one decision. A save sends every grant field
// the form shows, so it claims both paths; and when another tab changes a
// shown field under a changed draft, the form says so and saves nothing
// until the person applies or discards their draft.
func TestEditorGrantChangedElsewhere(t *testing.T) {
	e, sync := editorFixture(t)
	a := sync("a", `{"tables":["orders"],"mode":"read"}`, 5)
	d := a.Draft.Clone()
	d.Enums["mode"] = "readwrite"
	e.Edit("a", d)
	// Another tab removes tables: every table.
	a = sync("a", `{"mode":"read"}`, 6)
	if !a.Elsewhere() {
		t.Fatalf("a shown field changed under a changed draft, but the form does not say so: %+v", a)
	}
	if a.Now.AllTables != true || a.Draft.AllTables || a.BaseRev != 5 {
		t.Fatalf("now %+v draft %+v base rev %d", a.Now, a.Draft, a.BaseRev)
	}
	if _, ok := e.Save("a"); ok {
		t.Fatal("Save sent a grant while the form shows a stale one")
	}
	// Apply mine: the draft is saved against what the server has now, in full.
	e.ApplyMine("a")
	a = e.State("a")
	if a.Elsewhere() || a.BaseRev != 6 || !a.Dirty() {
		t.Fatalf("after Apply mine: %+v", a)
	}
	req, ok := e.Save("a")
	if !ok || req.BaseRev != 6 || string(req.Patch) != `{"mode":"readwrite","tables":["orders"]}` {
		t.Fatalf("save after Apply mine: %+v %v", req, ok)
	}

	// Discard mine: the form shows the server's grant and is clean.
	b := sync("b", `{"tables":["orders"],"mode":"read"}`, 5)
	d = b.Draft.Clone()
	d.Enums["mode"] = "readwrite"
	e.Edit("b", d)
	sync("b", `{"mode":"read"}`, 6)
	e.DiscardMine("b")
	if b = e.State("b"); b.Elsewhere() || b.Dirty() || !b.Draft.AllTables || b.BaseRev != 6 {
		t.Fatalf("after Discard mine: %+v", b)
	}

	// A change elsewhere that shows nothing new (same grant) needs no answer.
	c := sync("c", `{"mode":"read"}`, 5)
	d = c.Draft.Clone()
	d.Enums["mode"] = "write"
	e.Edit("c", d)
	if c = sync("c", `{"mode":"read","other":1}`, 6); c.Elsewhere() {
		t.Fatalf("a hidden field change asked about the grant: %+v", c)
	}
}

// F6: the request carries the whole grant the form shows, with null for "all
// tables" and for an unset mode, so the server's per-field check covers both.
func TestEditorSaveSendsTheWholeShownGrant(t *testing.T) {
	e, sync := editorFixture(t)
	a := sync("a", `{"tables":["orders"]}`, 1)
	d := a.Draft.Clone()
	d.AllTables, d.Tables = true, nil
	e.Edit("a", d)
	req, _ := e.Save("a")
	if string(req.Patch) != `{"mode":null,"tables":null}` {
		t.Fatalf("patch %s", req.Patch)
	}
}

func TestEditorFollowsTheServerUntilEdited(t *testing.T) {
	e, sync := editorFixture(t)
	sync("a", `{}`, 1)
	a := sync("a", `{"mode":"write"}`, 2)
	if a.Draft.Enums["mode"] != "write" || a.BaseRev != 2 {
		t.Fatalf("a clean draft did not follow the server: %+v", a)
	}
	d := a.Draft.Clone()
	d.Enums["mode"] = "read"
	e.Edit("a", d)
	a = sync("a", `{"mode":"readwrite"}`, 3)
	if a.Draft.Enums["mode"] != "read" || a.BaseRev != 2 || !a.Elsewhere() {
		t.Fatalf("an edited draft must keep its base and say the grant changed elsewhere: %+v", a)
	}
	if _, ok := e.Save("a"); ok {
		t.Fatal("saved over a grant changed elsewhere without the person's answer")
	}
	e.ApplyMine("a")
	if _, ok := e.Save("a"); !ok {
		t.Fatal("save")
	}
	if _, ok := e.Save("a"); ok {
		t.Fatal("a second save while one is on its way")
	}
}
