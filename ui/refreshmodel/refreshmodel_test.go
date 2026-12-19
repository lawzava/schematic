package refreshmodel

import (
	"strings"
	"testing"
)

const preview = `{"available":true,"generation":3,"title":"Refresh draft data from prod",
 "text":"Replaces draft data with a copy of prod generation 3; draft changes to data are lost.",
 "notes":["Draft users are kept: users are not copied.","Prod values and secrets are never copied."]}`

func TestM54DialogShowsTheServerWordingAndConfirms(t *testing.T) {
	var d Dialog
	if d.View().Open {
		t.Fatal("the zero dialog is open")
	}
	if _, ok := d.Begin(); ok {
		t.Fatal("a closed dialog began a refresh")
	}
	p, err := ParsePreview([]byte(preview))
	if err != nil {
		t.Fatal(err)
	}
	d.Open(p)
	v := d.View()
	if !v.Open || v.Title != "Refresh draft data from prod" || !strings.Contains(v.Text, "prod generation 3") ||
		len(v.Notes) != 2 || !v.ConfirmEnabled || v.ConfirmLabel != "Replace draft data" {
		t.Fatalf("view = %+v", v)
	}
	gen, ok := d.Begin()
	if !ok || gen != 3 {
		t.Fatalf("Begin = %d %v", gen, ok)
	}
	if v := d.View(); !v.Busy || v.ConfirmEnabled || v.ConfirmLabel != "Refreshing…" {
		t.Fatalf("busy view = %+v", v)
	}
	if _, ok := d.Begin(); ok {
		t.Fatal("a second refresh began while one runs")
	}
	d.Finish(200, `{"generation":3,"plan":{"state":"applied"}}`)
	if v := d.View(); v.Result != "Draft data is now a copy of prod generation 3." || v.ConfirmEnabled || v.Busy {
		t.Fatalf("done view = %+v", v)
	}
}

func TestM54DialogBeforeTheFirstPromoteCannotConfirm(t *testing.T) {
	p, err := ParsePreview([]byte(`{"available":false,"title":"Refresh draft data from prod","text":"Promote first; draft data starts empty.","notes":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	var d Dialog
	d.Open(p)
	if v := d.View(); v.ConfirmEnabled || v.Text != "Promote first; draft data starts empty." {
		t.Fatalf("view = %+v", v)
	}
	if _, ok := d.Begin(); ok {
		t.Fatal("began a refresh without prod data")
	}
}

func TestM54DialogAnswers(t *testing.T) {
	p, _ := ParsePreview([]byte(preview))
	cases := []struct {
		status        int
		body          string
		result, error string
		gen           int64
	}{
		{200, `{"generation":3,"plan":{"state":"waiting"}}`, "Draft data is now a copy of prod generation 3. A step that removes data waits for you to confirm it.", "", 3},
		{409, `{"code":"stale_refresh","error":"prod changed","refresh":{"available":true,"generation":4,"title":"t","text":"Replaces draft data with a copy of prod generation 4; draft changes to data are lost.","notes":[]}}`, "", "Prod changed since you opened this. Review the new text, then confirm again.", 4},
		{409, `{"code":"no_prod_data","error":"Promote first; draft data starts empty."}`, "", "Promote first; draft data starts empty.", 3},
		{0, ``, "", "Cannot reach the server.", 3},
		{502, ``, "", "The server said 502.", 3},
	}
	for _, c := range cases {
		var d Dialog
		d.Open(p)
		d.Begin()
		d.Finish(c.status, c.body)
		v := d.View()
		if v.Result != c.result || v.Error != c.error || v.Busy {
			t.Errorf("%d %s: view = %+v", c.status, c.body, v)
		}
		if gen, ok := d.Begin(); c.status == 409 && strings.Contains(c.body, "stale") && (!ok || gen != c.gen) {
			t.Errorf("after a stale answer Begin = %d %v, want the new generation", gen, ok)
		}
	}
}

func TestM54RequestBody(t *testing.T) {
	if got := ConfirmBody("s-1", 3); got != `{"actor":{"session":"s-1","type":"user"},"confirm":true,"generation":3}` {
		t.Fatalf("body = %s", got)
	}
	if _, err := ParsePreview([]byte(`{"available":true,"generation":0}`)); err == nil {
		t.Fatal("an available refresh without a generation was accepted")
	}
}
