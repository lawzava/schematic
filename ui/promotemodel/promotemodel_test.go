package promotemodel

import (
	"strings"
	"testing"
)

func TestChipAndPromoteButton(t *testing.T) {
	cases := []struct {
		name     string
		json     string
		chip     string
		state    string
		enabled  bool
		hintPart string
	}{
		{"never promoted, draft has blocks", `{"state":"idle","differs":true,"draftRevision":4}`, "Prod · not promoted", "none", true, "first time"},
		{"in sync", `{"state":"applied","differs":false,"current":{"seq":2,"revision":9}}`, "Prod · generation 2 · rev 9", "ok", false, "already runs"},
		{"draft ahead", `{"state":"idle","differs":true,"draftRevision":12,"current":{"seq":2,"revision":9}}`, "Prod · generation 2 · rev 9", "ok", true, "revision 12"},
		{"promoting", `{"state":"applying","differs":true,"current":{"seq":2,"revision":9}}`, "Prod · promoting…", "busy", false, "running"},
		{"failed", `{"state":"failed","differs":true,"current":{"seq":2,"revision":9},"last":{"seq":3,"status":"failed"}}`, "Prod · generation 2 · promote failed", "failed", true, "revision"},
		{"restoring", `{"state":"restoring","differs":false}`, "Prod · starting…", "busy", false, "running"},
	}
	for _, c := range cases {
		st, err := ParseStatus([]byte(c.json))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := st.ChipText(); got != c.chip {
			t.Errorf("%s: chip %q, want %q", c.name, got, c.chip)
		}
		if st.ChipState() != c.state || st.PromoteEnabled() != c.enabled || !strings.Contains(st.PromoteHint(), c.hintPart) {
			t.Errorf("%s: state %s enabled %v hint %q", c.name, st.ChipState(), st.PromoteEnabled(), st.PromoteHint())
		}
	}
	if _, err := ParseStatus([]byte(`{"state":"weird"}`)); err == nil {
		t.Error("an unknown state was accepted")
	}
}

const destructivePlan = `{"id":"p1","revision":12,"generation":3,"from":2,"destructive":true,"steps":[
 {"block":"b1","name":"shop","safety":"safe","description":"Add a column to table orders","reason":"Adds an empty column; existing rows are kept."},
 {"block":"b1","name":"shop","safety":"destructive","description":"Drop table logs (120 rows)","reason":"Removes the table and all of its rows. This cannot be undone."},
 {"block":"b2","name":"web","safety":"disruptive","description":"Remove the address /prod/old/ of frontend web","reason":"Something that was answering stops."}]}`

func TestDestructivePlanNeedsTheCheckBox(t *testing.T) {
	p, err := ParsePlan([]byte(destructivePlan))
	if err != nil {
		t.Fatal(err)
	}
	var d Dialog
	d.OpenPlan(p)
	v := d.View(func(id string) string {
		if id == "b2" {
			return "Web app"
		}
		return ""
	})
	if !v.Open || len(v.Groups) != 2 || v.Groups[0].Title != "shop" || v.Groups[1].Title != "Web app" {
		t.Fatalf("groups = %+v", v.Groups)
	}
	if !v.NeedsCheck || v.Checked || v.PromoteEnabled || v.Warning == "" || !strings.Contains(v.CheckLabel, "Drop table logs (120 rows)") {
		t.Fatalf("view = %+v", v)
	}
	if got := v.Groups[0].Steps[1]; !got.Destructive || !strings.Contains(got.Label, "Destructive") || got.Reason == "" {
		t.Fatalf("destructive step = %+v", got)
	}
	if _, _, ok := d.Begin(); ok {
		t.Fatal("Promote started without the check")
	}
	d.SetChecked(true)
	if v := d.View(nil); !v.PromoteEnabled || !v.Checked {
		t.Fatalf("view after the check = %+v", v)
	}
	id, destructive, ok := d.Begin()
	if !ok || id != "p1" || !destructive {
		t.Fatalf("Begin = %q %v %v", id, destructive, ok)
	}
	if _, _, ok := d.Begin(); ok {
		t.Fatal("a second Promote started while one runs")
	}
	if v := d.View(nil); !v.Busy || v.PromoteEnabled {
		t.Fatalf("view while busy = %+v", v)
	}
}

func TestSafePlanPromotesWithoutTheCheck(t *testing.T) {
	p, _ := ParsePlan([]byte(`{"id":"p2","revision":3,"generation":1,"from":0,"steps":[{"block":"b1","name":"shop","safety":"safe","description":"Create table orders","reason":"Creates an empty table."}]}`))
	var d Dialog
	d.OpenPlan(p)
	d.SetChecked(true) // no effect: nothing destructive
	v := d.View(nil)
	if v.NeedsCheck || !v.PromoteEnabled || !strings.Contains(v.Intro, "first time") || v.ConfirmLabel != "Publish" {
		t.Fatalf("view = %+v", v)
	}
	id, destructive, ok := d.Begin()
	if !ok || id != "p2" || destructive {
		t.Fatalf("Begin = %q %v %v", id, destructive, ok)
	}
	d.Finish(200, `{"generation":{"seq":1,"status":"applied"}}`)
	v = d.View(nil)
	if v.Result != "Published" || v.Error != "" || v.Busy || !v.ShowApps {
		t.Fatalf("view after = %+v", v)
	}
	d.OpenStatus()
	if v := d.View(nil); v.ShowApps || v.Result != "" {
		t.Fatal("reopening status replayed publish success")
	}
	p.From, p.Generation, p.ID = 1, 2, "p3"
	d.OpenPlan(p)
	if _, _, ok := d.Begin(); !ok || d.View(nil).ShowApps {
		t.Fatal("republish must wait for confirmation")
	}
	d.Finish(200, `{"generation":{"seq":2,"status":"applied"}}`)
	if !d.View(nil).ShowApps {
		t.Fatal("republishing must reopen live links")
	}
}

func TestStaleAndFailedAnswers(t *testing.T) {
	p, _ := ParsePlan([]byte(destructivePlan))
	var d Dialog
	d.OpenPlan(p)
	d.SetChecked(true)
	d.Begin()
	d.Finish(409, `{"code":"stale_plan","error":"x","plan":{"id":"p9","revision":13,"generation":3,"from":2,"steps":[{"block":"b1","name":"shop","safety":"safe","description":"Add a column to table orders","reason":"r"}]}}`)
	v := d.View(nil)
	if v.Error != StaleMessage || v.NeedsCheck || v.Checked || !v.PromoteEnabled || v.Busy {
		t.Fatalf("view after a stale answer = %+v", v)
	}
	id, _, ok := d.Begin()
	if !ok || id != "p9" {
		t.Fatalf("Begin after a stale answer = %q %v", id, ok)
	}
	d.Finish(500, `{"code":"apply_failed","error":"Not promoted: disk full. Nothing was applied.","generation":{"seq":4,"status":"failed"}}`)
	v = d.View(nil)
	if !strings.Contains(v.Error, "disk full") || v.Result != "" {
		t.Fatalf("view after a failure = %+v", v)
	}
	d.OpenPlan(p)
	d.Begin()
	d.Finish(0, "")
	if d.View(nil).Error != "Cannot reach the server." {
		t.Fatalf("transport failure = %q", d.View(nil).Error)
	}
}

func TestProblemsBlockPromote(t *testing.T) {
	p, _ := ParsePlan([]byte(`{"revision":3,"generation":1,"steps":[],"problems":[{"block":"b1","message":"Block needs a URL path segment slug."}]}`))
	var d Dialog
	d.OpenPlan(p)
	v := d.View(nil)
	if v.PromoteEnabled || len(v.Groups) != 1 || !strings.Contains(v.Groups[0].Steps[0].Text, "slug") {
		t.Fatalf("view = %+v", v)
	}
	if _, _, ok := d.Begin(); ok {
		t.Fatal("promoted a head that does not compile")
	}
}

func TestStatusViewHasNoPromote(t *testing.T) {
	var d Dialog
	d.OpenStatus()
	v := d.View(nil)
	if !v.Open || !v.ReadOnly || v.PromoteEnabled {
		t.Fatalf("view = %+v", v)
	}
	if _, _, ok := d.Begin(); ok {
		t.Fatal("promoted from the status view")
	}
	d.Close()
	if d.IsOpen() {
		t.Fatal("still open")
	}
}

func TestShortChipTextFitsAPhoneRow(t *testing.T) {
	for json, want := range map[string]string{
		`{"state":"idle","differs":true}`:                                           "Live · none",
		`{"state":"applied","current":{"seq":12,"revision":90}}`:                    "Live · v12",
		`{"state":"applying","current":{"seq":1}}`:                                  "Live · updating",
		`{"state":"failed","current":{"seq":1},"last":{"seq":2,"status":"failed"}}`: "Live · failed",
	} {
		st, err := ParseStatus([]byte(json))
		if err != nil {
			t.Fatal(err)
		}
		if got := st.ShortChipText(); got != want || len([]rune(got)) > 20 {
			t.Errorf("%s: short chip %q, want %q", json, got, want)
		}
	}
}

func TestDegradedProdIsShownAndStillPromotable(t *testing.T) {
	st, err := ParseStatus([]byte(`{"state":"degraded","differs":true,"current":{"seq":1,"revision":4},"pending":[{"safety":"destructive","description":"Rebuild table orders (3 rows)","reason":"Not taken on a restart."}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if st.ChipText() != "Prod · generation 1 · degraded" || st.ShortChipText() != "Live · degraded" || st.ChipState() != "failed" || !st.PromoteEnabled() || len(st.Pending) != 1 {
		t.Fatalf("status = %+v chip %q", st, st.ChipText())
	}
}

// A degraded prod whose generation equals the draft head can still be
// repaired: Promote is enabled and says why.
func TestDegradedProdWithAnEqualDraftCanBeRepaired(t *testing.T) {
	st, err := ParseStatus([]byte(`{"state":"degraded","differs":false,"current":{"seq":1,"revision":4},"pending":[{"safety":"destructive","description":"Rebuild table orders"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !st.PromoteEnabled() || !strings.Contains(st.PromoteHint(), "pending") {
		t.Fatalf("enabled %v hint %q", st.PromoteEnabled(), st.PromoteHint())
	}
	st.State = "applying"
	if st.PromoteEnabled() {
		t.Fatal("Promote is enabled while a promotion runs")
	}
	st.State = "idle"
	if st.PromoteEnabled() {
		t.Fatal("Promote is enabled for an idle prod that equals the draft")
	}
}

func TestUnknownSafetyIsRejected(t *testing.T) {
	if _, err := ParsePlan([]byte(`{"steps":[{"safety":"fine"}]}`)); err == nil {
		t.Fatal("an unknown safety class was accepted")
	}
}

// Issue #113 (judge nit): a draft with incomplete blocks cannot be promoted.
// The dialog says so, labels each problem Incomplete, and keeps Destructive
// for destructive steps. A compile problem reads "Cannot promote".
func TestM26RefusedPromoteWording(t *testing.T) {
	p, _ := ParsePlan([]byte(`{"revision":3,"generation":1,"steps":[],"problems":[{"block":"b1","message":"Block \"data\" is incomplete: Table \"customers\" needs a column.","incomplete":true}]}`))
	var d Dialog
	d.OpenPlan(p)
	v := d.View(nil)
	if v.Title != "Cannot promote to prod" || v.Intro != "The draft has incomplete blocks. Finish or delete them first:" {
		t.Fatalf("title %q intro %q", v.Title, v.Intro)
	}
	if s := v.Groups[0].Steps[0]; s.Label != "Incomplete" || s.Safety != "problem" || v.PromoteEnabled {
		t.Fatalf("step = %+v enabled %v", s, v.PromoteEnabled)
	}
	p, _ = ParsePlan([]byte(`{"revision":3,"generation":1,"steps":[],"problems":[{"block":"b1","message":"Block needs a URL path segment slug."}]}`))
	d.OpenPlan(p)
	v = d.View(nil)
	if v.Title != "Cannot promote to prod" || v.Intro != "The draft does not compile for prod. Fix it first:" || v.Groups[0].Steps[0].Label != "Cannot promote" {
		t.Fatalf("view = %+v", v)
	}
	// Review of #126 (F1): a failure of the server does not blame the draft.
	p, _ = ParsePlan([]byte(`{"revision":3,"generation":1,"steps":[],"problems":[{"block":"b1","message":"Block \"report\": Step calc could not be built right now (1 code builds are already waiting). Try again.","temporary":true}]}`))
	d.OpenPlan(p)
	v = d.View(nil)
	if v.Title != "Cannot promote to prod" || v.Intro != "The code could not be built right now. Close this and promote again in a moment:" || v.Groups[0].Steps[0].Label != "Try again" {
		t.Fatalf("view = %+v", v)
	}
}

// Issue #117: a generation recorded before results counted plan steps says
// how many adapter groups it applied; the row must not read as a step count.
func TestGenerationResultTextKeepsOldCountsReadable(t *testing.T) {
	for in, want := range map[string]string{
		"Applied 15 plan steps.":                          "Applied 15 plan steps.",
		"Applied 4 step(s).":                              "Applied the whole plan (in 4 groups).",
		"Rolled back to generation 1. Applied 2 step(s).": "Rolled back to generation 1. Applied the whole plan (in 2 groups).",
		"Not promoted: disk full.":                        "Not promoted: disk full.",
	} {
		if got := (Generation{Result: in}).ResultText(); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
