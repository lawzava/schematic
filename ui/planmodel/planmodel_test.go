package planmodel

import (
	"strings"
	"testing"
)

const waitingJSON = `{"project":"p","env":"draft","seq":7,"state":"waiting","revision":3,"planId":"abc",
 "blocks":[
  {"id":"d1","state":"waiting","message":"Waiting for you to confirm destructive changes.","steps":[{"key":"d1/table.t1","action":"drop_table","description":"Drop table orders (120 rows)"}]},
  {"id":"f1","state":"applied"}]}`

func mustParse(t *testing.T, s string) Status {
	t.Helper()
	st, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestM26ParseStatus(t *testing.T) {
	st := mustParse(t, waitingJSON)
	if st.Seq != 7 || st.State != Waiting || st.PlanID != "abc" || len(st.Blocks) != 2 {
		t.Fatalf("status = %+v", st)
	}
	b, ok := st.Block("d1")
	if !ok || b.State != Waiting || len(b.Steps) != 1 || b.Steps[0].Description != "Drop table orders (120 rows)" {
		t.Fatalf("block = %+v %v", b, ok)
	}
	if _, ok := st.Block("nope"); ok {
		t.Fatal("found a block that is not there")
	}
}

func TestM26ParseRejectsUnknownState(t *testing.T) {
	for _, s := range []string{`{`, `{"state":"bogus","blocks":[]}`, `{"state":"applied","blocks":[{"id":"a","state":"x"}]}`} {
		if _, err := Parse([]byte(s)); err == nil {
			t.Fatalf("Parse(%s) accepted", s)
		}
	}
}

func TestM26DotsDifferByShapeAndColor(t *testing.T) {
	seenShape := map[Shape]State{}
	seenColor := map[RGB]State{}
	for _, s := range []State{Pending, Applying, Applied, Failed, Waiting, Incomplete} {
		d := DotFor(s)
		if d.Label == "" {
			t.Fatalf("%s has no label", s)
		}
		if prev, dup := seenShape[d.Shape]; dup {
			t.Fatalf("%s and %s share a shape", s, prev)
		}
		if prev, dup := seenColor[d.Color]; dup {
			t.Fatalf("%s and %s share a color", s, prev)
		}
		seenShape[d.Shape], seenColor[d.Color] = s, s
	}
}

func TestM26NoDotWithoutEntry(t *testing.T) {
	st := mustParse(t, waitingJSON)
	if _, ok := st.DotFor("other"); ok {
		t.Fatal("dot for a block without a status")
	}
	d, ok := st.DotFor("d1")
	if !ok || d.Shape != DotFor(Waiting).Shape {
		t.Fatalf("dot = %+v %v", d, ok)
	}
}

func TestM26StoreIgnoresOlderSeqButReplaceAlwaysApplies(t *testing.T) {
	var s Store
	if _, ok := s.Current(); ok {
		t.Fatal("empty store has a status")
	}
	mk := func(seq int64, state State) Status { return Status{Seq: seq, State: state} }
	if !s.Merge(mk(5, Applying)) {
		t.Fatal("first status refused")
	}
	if s.Merge(mk(4, Applied)) || s.Merge(mk(5, Applied)) {
		t.Fatal("older or equal seq applied")
	}
	if cur, _ := s.Current(); cur.State != Applying {
		t.Fatalf("current = %+v", cur)
	}
	if !s.Merge(mk(6, Applied)) {
		t.Fatal("newer refused")
	}
	// A restarted server counts from the start again; a fetch replaces.
	s.Replace(mk(1, Pending))
	if cur, _ := s.Current(); cur.Seq != 1 || cur.State != Pending {
		t.Fatalf("after Replace = %+v", cur)
	}
}

func TestM26DialogOpensOnlyForAWaitingPlan(t *testing.T) {
	var d Dialog
	name := func(id string) string { return map[string]string{"d1": "Data"}[id] }
	if v := d.View(mustParse(t, `{"state":"applied","blocks":[]}`), name); v.Open {
		t.Fatal("open for an applied plan")
	}
	v := d.View(mustParse(t, waitingJSON), name)
	if !v.Open || v.PlanID != "abc" || len(v.Groups) != 1 {
		t.Fatalf("view = %+v", v)
	}
	g := v.Groups[0]
	if g.Block != "d1" || g.Title != "Data" || len(g.Steps) != 1 || g.Steps[0] != "Drop table orders (120 rows)" {
		t.Fatalf("group = %+v", g)
	}
	if !v.ConfirmEnabled {
		t.Fatal("confirm disabled")
	}
}

func TestM26DialogGroupFallsBackToID(t *testing.T) {
	var d Dialog
	v := d.View(mustParse(t, waitingJSON), func(string) string { return "" })
	if v.Groups[0].Title != "d1" {
		t.Fatalf("title = %q", v.Groups[0].Title)
	}
}

func TestM26CancelClosesUntilANewPlanWaitsOrChipReopens(t *testing.T) {
	var d Dialog
	st := mustParse(t, waitingJSON)
	d.Cancel(st)
	if d.View(st, nil).Open {
		t.Fatal("still open after cancel")
	}
	other := mustParse(t, strings.Replace(waitingJSON, `"abc"`, `"def"`, 1))
	if !d.View(other, nil).Open {
		t.Fatal("a different waiting plan must open the dialog")
	}
	d.Cancel(other)
	d.Reopen()
	if !d.View(other, nil).Open {
		t.Fatal("chip did not reopen")
	}
}

func TestM26ConfirmIsEnabledOnce(t *testing.T) {
	var d Dialog
	st := mustParse(t, waitingJSON)
	id, ok := d.Begin(st)
	if !ok || id != "abc" {
		t.Fatalf("Begin = %q %v", id, ok)
	}
	if _, again := d.Begin(st); again {
		t.Fatal("second Begin while a confirmation is in flight")
	}
	if v := d.View(st, nil); v.ConfirmEnabled {
		t.Fatal("confirm still enabled while sending")
	}
	d.Finish(200, `{"state":"applied"}`)
	if d.View(st, nil).Error != "" {
		t.Fatal("error after success")
	}
	if d.View(mustParse(t, `{"state":"applied","blocks":[]}`), nil).Open {
		t.Fatal("open after success")
	}
}

func TestM26StaleConfirmationAsksToReview(t *testing.T) {
	var d Dialog
	st := mustParse(t, waitingJSON)
	d.Begin(st)
	d.Finish(409, `{"error":"x","code":"stale_plan"}`)
	v := d.View(st, nil)
	if v.Error != "The plan changed. Review it again." || !v.ConfirmEnabled || !v.Open {
		t.Fatalf("view = %+v", v)
	}
	// The next status with another plan clears the message.
	next := mustParse(t, strings.Replace(waitingJSON, `"abc"`, `"def"`, 1))
	if v := d.View(next, nil); v.Error != "" {
		t.Fatalf("error kept for a new plan: %q", v.Error)
	}
}

func TestM26ConfirmErrorShowsServerMessage(t *testing.T) {
	var d Dialog
	st := mustParse(t, waitingJSON)
	d.Begin(st)
	d.Finish(500, `{"error":"internal error"}`)
	if v := d.View(st, nil); v.Error != "internal error" || !v.ConfirmEnabled {
		t.Fatalf("view = %+v", v)
	}
	d.Begin(st)
	d.Finish(0, "")
	if v := d.View(st, nil); v.Error == "" {
		t.Fatal("transport failure shows no message")
	}
}

func TestM26Chip(t *testing.T) {
	cases := map[State]string{
		Pending: "Draft · pending", Applying: "Draft · applying", Applied: "Draft · applied",
		Failed: "Draft · failed", Waiting: "Draft · confirm",
	}
	for s, want := range cases {
		if got := ChipText(Status{State: s}); got != want {
			t.Fatalf("ChipText(%s) = %q, want %q", s, got, want)
		}
	}
}

func TestM26BlockLine(t *testing.T) {
	st := mustParse(t, waitingJSON)
	if got := st.BlockLine("d1"); !strings.HasPrefix(got, "Waiting for confirmation") || !strings.Contains(got, "Drop table orders (120 rows)") {
		t.Fatalf("line = %q", got)
	}
	if got := st.BlockLine("f1"); got != "Applied" {
		t.Fatalf("line = %q", got)
	}
	if got := st.BlockLine("zz"); got != "" {
		t.Fatalf("line = %q", got)
	}
	failed := mustParse(t, `{"state":"failed","blocks":[{"id":"a","state":"failed","message":"disk full"}]}`)
	if got := failed.BlockLine("a"); got != "Failed: disk full" {
		t.Fatalf("line = %q", got)
	}
	// Issue #126: a block whose code step builds says so.
	building := mustParse(t, `{"state":"pending","blocks":[{"id":"l","state":"pending","message":"Building step build-report."},{"id":"p","state":"pending"}]}`)
	if got := building.BlockLine("l"); got != "Pending: Building step build-report." {
		t.Fatalf("line = %q", got)
	}
	if got := building.BlockLine("p"); got != "Pending" {
		t.Fatalf("line = %q", got)
	}
}

// Issue #113: a block that is still being edited reads incomplete, with what
// it misses; the draft chip reads incomplete, not failed.
func TestM26IncompleteStatus(t *testing.T) {
	st := mustParse(t, `{"seq":3,"state":"incomplete","blocks":[
	 {"id":"d","state":"incomplete","message":"Table \"customers\" needs a column."},
	 {"id":"l","state":"incomplete","message":"Waits for block \"data\": Table \"customers\" needs a column."},
	 {"id":"g","state":"applied"}]}`)
	if got := st.BlockLine("d"); got != `Incomplete: Table "customers" needs a column.` {
		t.Fatalf("line = %q", got)
	}
	if got := st.BlockLine("l"); got != `Incomplete: Waits for block "data": Table "customers" needs a column.` {
		t.Fatalf("line = %q", got)
	}
	if got := ChipText(st); got != "Draft · partial" {
		t.Fatalf("chip = %q", got)
	}
	if got := ChipTitle(st); got != "Draft · partial: some blocks are incomplete, everything else applied." {
		t.Fatalf("title = %q", got)
	}
	if d, _ := st.DotFor("d"); d.Label != "Incomplete" {
		t.Fatalf("dot = %+v", d)
	}
}
