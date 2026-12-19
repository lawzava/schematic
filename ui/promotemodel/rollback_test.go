package promotemodel

import (
	"strings"
	"testing"
)

const rollbackPlan = `{"id":"r1","revision":4,"generation":3,"from":2,"rollbackTo":1,"destructive":true,
 "notes":["Rolling back re-applies the configuration of generation 1 only. Data is never restored.","Create table logs: the table starts empty."],
 "steps":[{"block":"b1","name":"shop","safety":"destructive","description":"Rebuild table orders (2 rows); removed column data is discarded","reason":"Removes data. This cannot be undone."}]}`

// M5.2: the rollback plan opens in the same dialog, worded as a rollback, with
// the same destructive check box.
func TestRollbackPlanUsesTheSameDialog(t *testing.T) {
	p, err := ParsePlan([]byte(rollbackPlan))
	if err != nil {
		t.Fatal(err)
	}
	if p.RollbackTo != 1 || len(p.Notes) != 2 {
		t.Fatalf("plan = %+v", p)
	}
	var d Dialog
	d.OpenPlan(p)
	v := d.View(nil)
	if v.Title != "Roll back to generation 1 · new generation 3" || !strings.Contains(v.Intro, "generation 2") || !strings.Contains(v.Intro, "generation 1") {
		t.Fatalf("title %q intro %q", v.Title, v.Intro)
	}
	if len(v.Notes) != 2 || !strings.Contains(v.Notes[0], "Data is never restored") {
		t.Fatalf("notes = %v", v.Notes)
	}
	if v.ConfirmLabel != "Roll back" || !v.NeedsCheck || v.PromoteEnabled || v.Warning == "" {
		t.Fatalf("view = %+v", v)
	}
	if d.RollbackTo() != 1 {
		t.Fatalf("RollbackTo = %d", d.RollbackTo())
	}
	if _, _, ok := d.Begin(); ok {
		t.Fatal("rolled back without the check")
	}
	d.SetChecked(true)
	id, destructive, ok := d.Begin()
	if !ok || id != "r1" || !destructive {
		t.Fatalf("Begin = %q %v %v", id, destructive, ok)
	}
	d.Finish(200, `{"generation":{"seq":3,"status":"applied"}}`)
	v = d.View(nil)
	if v.Result != "Rolled back to generation 1. Prod now runs generation 3." || v.Error != "" {
		t.Fatalf("result = %q error %q", v.Result, v.Error)
	}
	// A promote plan has no rollback target and the promote wording.
	d.OpenPlan(Plan{ID: "p", Generation: 4, From: 3, Revision: 5})
	if v := d.View(nil); d.RollbackTo() != 0 || v.ConfirmLabel != "Publish" || strings.Contains(v.Title, "Roll back") {
		t.Fatalf("promote view = %+v", v)
	}
}

func TestRollbackStaleAnswerKeepsTheRollbackPlan(t *testing.T) {
	p, _ := ParsePlan([]byte(rollbackPlan))
	var d Dialog
	d.OpenPlan(p)
	d.SetChecked(true)
	d.Begin()
	d.Finish(409, `{"code":"stale_plan","error":"x","plan":{"id":"r2","revision":4,"generation":3,"from":2,"rollbackTo":1,"steps":[]}}`)
	v := d.View(nil)
	if v.Error != StaleMessage || d.RollbackTo() != 1 || v.NeedsCheck {
		t.Fatalf("view = %+v rollbackTo %d", v, d.RollbackTo())
	}
	d.Finish(409, `{"code":"not_rollbackable","error":"promote: cannot roll back to that generation: prod already runs generation 1"}`)
	if !strings.Contains(d.View(nil).Error, "already runs") {
		t.Fatalf("error = %q", d.View(nil).Error)
	}
}

func TestRollbackButtonAppearsOnlyOnAppliedNonCurrentGenerations(t *testing.T) {
	st, err := ParseStatus([]byte(`{"state":"idle","current":{"seq":3,"revision":4},"differs":false,"snapshots":{"count":3,"bytes":12288,"keep":10}}`))
	if err != nil {
		t.Fatal(err)
	}
	if st.Snapshots == nil || st.Snapshots.Count != 3 {
		t.Fatalf("snapshots = %+v", st.Snapshots)
	}
	gens, err := ParseGenerations([]byte(`{"generations":[
	 {"seq":3,"status":"applied","revision":4},
	 {"seq":2,"status":"failed","revision":3,"snapshotRef":"/data/app/snapshots/prod/g00000002"},
	 {"seq":1,"status":"applied","revision":2,"snapshotRef":"/data/app/snapshots/prod/g00000001"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]bool{3: false, 2: false, 1: true}
	for _, g := range gens {
		if got := st.CanRollBackTo(g); got != want[g.Seq] {
			t.Errorf("CanRollBackTo(%d) = %v, want %v", g.Seq, got, want[g.Seq])
		}
	}
	if gens[1].SnapshotRef == "" || gens[2].SnapshotNote() == "" || !strings.Contains(gens[2].SnapshotNote(), "manual recovery") || gens[0].SnapshotNote() != "" {
		t.Fatalf("snapshot notes: %q %q %q", gens[0].SnapshotNote(), gens[1].SnapshotNote(), gens[2].SnapshotNote())
	}
	if got := st.Snapshots.Summary(); got != "3 snapshots on disk, 12.0 KiB. The newest 10 and the current generation's are kept." {
		t.Errorf("summary = %q", got)
	}
	// Nothing rolls back while a promotion runs, or before prod has a generation.
	st.State = "applying"
	if st.CanRollBackTo(gens[2]) {
		t.Error("rollback offered while a promotion runs")
	}
	if (Status{State: "idle"}).CanRollBackTo(gens[2]) {
		t.Error("rollback offered before the first promote")
	}
	if got := gens[2].RollbackLabel(); got != "Roll back to this generation" {
		t.Errorf("label = %q", got)
	}
	if got := gens[2].RollbackAria(); got != "Roll back to generation 1" {
		t.Errorf("aria = %q", got)
	}
}
