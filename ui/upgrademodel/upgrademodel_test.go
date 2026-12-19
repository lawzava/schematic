package upgrademodel

import (
	"strings"
	"testing"

	"github.com/lawzava/schematic/ui/promotemodel"
)

func TestNoticeTargetsTheDraftFirst(t *testing.T) {
	cases := []struct {
		draft, prod bool
		want        Target
	}{
		{false, false, None},
		{true, false, Draft},
		{true, true, Draft},
		{false, true, Prod},
	}
	for _, c := range cases {
		if got := NoticeFor(c.draft, c.prod); got != c.want {
			t.Errorf("NoticeFor(%v, %v) = %q, want %q", c.draft, c.prod, got, c.want)
		}
	}
	if Draft.Text() != "Stack upgrade available" || Prod.Text() != "Stack upgrade available" || None.Text() != "" {
		t.Fatal("the notice text is the same for both environments")
	}
	if !strings.Contains(Draft.Hint("a", "b"), "draft") || !strings.Contains(Prod.Hint("a", "b"), "promote") {
		t.Fatalf("hints: %q, %q", Draft.Hint("a", "b"), Prod.Hint("a", "b"))
	}
}

const draftPlan = `{"available":true,"from":"mvp2-v0","to":"mvp2-v1","revision":4,"destructive":false,"empty":false,"steps":[
 {"block":"b1","key":"b1/route","action":"publish","safety":"safe","description":"Move the address /preview/web/ to /draft/web/"},
 {"block":"b2","key":"b2/table.t","action":"rebuild","safety":"disruptive","description":"Rebuild table orders"}]}`

func TestParsePlanAndDialogView(t *testing.T) {
	p, err := ParsePlan([]byte(draftPlan))
	if err != nil {
		t.Fatal(err)
	}
	var d Dialog
	if d.View(nil).Open {
		t.Fatal("the zero dialog is open")
	}
	d.OpenPlan(p)
	v := d.View(func(id string) string {
		if id == "b1" {
			return "Web app"
		}
		return ""
	})
	if !v.Open || !strings.Contains(v.Title, "draft") || !strings.Contains(v.Intro, "mvp2-v0") || !strings.Contains(v.Intro, "mvp2-v1") {
		t.Fatalf("view = %+v", v)
	}
	if len(v.Groups) != 2 || v.Groups[0].Title != "Web app" || v.Groups[1].Title != "b2" {
		t.Fatalf("groups = %+v", v.Groups)
	}
	st := v.Groups[0].Steps[0]
	if st.Label != promotemodel.SafetyLabel("safe") || !strings.Contains(st.Text, "/draft/web/") {
		t.Fatalf("step = %+v", st)
	}
	if !v.ConfirmEnabled || v.Warning != "" {
		t.Fatalf("confirm %v warning %q", v.ConfirmEnabled, v.Warning)
	}
}

func TestEmptyAndDestructiveAndProblemPlans(t *testing.T) {
	var d Dialog
	empty, _ := ParsePlan([]byte(`{"available":true,"from":"a","to":"b","empty":true,"steps":[]}`))
	d.OpenPlan(empty)
	if v := d.View(nil); !strings.Contains(v.Intro, "only moves the pin") || !v.ConfirmEnabled {
		t.Fatalf("empty = %+v", v)
	}
	destr, _ := ParsePlan([]byte(`{"available":true,"from":"a","to":"b","destructive":true,"steps":[{"block":"x","key":"x/t","action":"drop","safety":"destructive","description":"Drop table logs"}]}`))
	d.OpenPlan(destr)
	if v := d.View(nil); !strings.Contains(v.Warning, "confirm") {
		t.Fatalf("destructive = %+v", v)
	}
	bad, _ := ParsePlan([]byte(`{"available":true,"from":"a","to":"b","problems":["Block needs a slug."],"steps":[]}`))
	d.OpenPlan(bad)
	v := d.View(nil)
	if v.ConfirmEnabled || len(v.Groups) != 1 || v.Groups[0].Title != "Problems" {
		t.Fatalf("problems = %+v", v)
	}
	if _, _, ok := d.Begin(); ok {
		t.Fatal("began an upgrade that does not compile")
	}
	gone, _ := ParsePlan([]byte(`{"available":false}`))
	d.OpenPlan(gone)
	if v := d.View(nil); v.ConfirmEnabled || !strings.Contains(v.Intro, "newest") {
		t.Fatalf("not available = %+v", v)
	}
}

func TestParsePlanRejectsUnknownSafety(t *testing.T) {
	if _, err := ParsePlan([]byte(`{"available":true,"steps":[{"safety":"fine"}]}`)); err == nil {
		t.Fatal("accepted an unknown safety class")
	}
	if _, err := ParsePlan([]byte(`x`)); err == nil {
		t.Fatal("accepted garbage")
	}
}

func TestBeginAndFinish(t *testing.T) {
	p, _ := ParsePlan([]byte(draftPlan))
	var d Dialog
	if _, _, ok := d.Begin(); ok {
		t.Fatal("began with the dialog closed")
	}
	d.OpenPlan(p)
	if _, _, ok := d.Begin(); !ok {
		t.Fatal("cannot begin")
	}
	if v := d.View(nil); !v.Busy || v.ConfirmEnabled {
		t.Fatalf("busy view = %+v", v)
	}
	if _, _, ok := d.Begin(); ok {
		t.Fatal("began twice")
	}
	d.Finish(200, `{"state":"applied"}`)
	if v := d.View(nil); v.Busy || !strings.Contains(v.Result, "mvp2-v1") || v.Error != "" || v.ConfirmEnabled {
		t.Fatalf("after success = %+v", v)
	}

	d.OpenPlan(p)
	d.Begin()
	d.Finish(200, `{"state":"waiting"}`)
	if v := d.View(nil); !strings.Contains(v.Result, "confirm") {
		t.Fatalf("waiting = %+v", v)
	}

	for _, c := range []struct {
		status int
		body   string
		want   string
	}{
		{409, `{"code":"no_upgrade","error":"the draft already runs the newest stack"}`, "newest"},
		{500, `{"error":"cannot upgrade the stack: disk full"}`, "disk full"},
		{0, ``, "Cannot reach"},
		{502, ``, "502"},
	} {
		d.OpenPlan(p)
		d.Begin()
		d.Finish(c.status, c.body)
		v := d.View(nil)
		if !strings.Contains(v.Error, c.want) || v.Busy || !v.ConfirmEnabled {
			t.Errorf("status %d: %+v", c.status, v)
		}
	}
	d.Close()
	if d.IsOpen() {
		t.Fatal("still open")
	}
}
