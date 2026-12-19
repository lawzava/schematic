package promotemodel

import (
	"strings"
	"testing"
)

// M5.3: the promote dialog shows a stack upgrade plan as such.
func TestUpgradePlanTitleAndIntro(t *testing.T) {
	p, err := ParsePlan([]byte(`{"id":"u1","revision":5,"generation":3,"from":2,"stackVersion":"mvp2-v1","stackFrom":"mvp2-v0","empty":false,"steps":[
 {"block":"b1","name":"web","safety":"safe","description":"Move the address /live/web/ to /prod/web/","reason":"Takes effect when the plan finishes; no data is lost."}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var d Dialog
	d.OpenPlan(p)
	v := d.View(nil)
	if !strings.Contains(v.Title, "Upgrade prod stack") || !strings.Contains(v.Intro, "mvp2-v0") || !strings.Contains(v.Intro, "mvp2-v1") || !v.PromoteEnabled {
		t.Fatalf("view = %+v", v)
	}
	plain, _ := ParsePlan([]byte(`{"id":"p1","revision":5,"generation":3,"from":2,"steps":[]}`))
	d.OpenPlan(plain)
	if v := d.View(nil); strings.Contains(v.Title, "Upgrade") || strings.Contains(v.Intro, "stack") {
		t.Fatalf("an ordinary plan reads as an upgrade: %+v", v)
	}
}

func TestStatusCarriesTheUpgradeSignal(t *testing.T) {
	st, err := ParseStatus([]byte(`{"state":"idle","differs":false,"stackVersion":"mvp2-v0","stackCurrent":"mvp2-v1","upgradeAvailable":true,"current":{"seq":2,"revision":9}}`))
	if err != nil || !st.UpgradeAvailable || st.StackCurrent != "mvp2-v1" || st.StackVersion != "mvp2-v0" {
		t.Fatalf("%+v %v", st, err)
	}
}
