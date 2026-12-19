package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile/loop"
)

// Review finding: cron is part of a successful publish. When the Caddy load
// fails, the schedule that was running keeps running; the new cadence goes
// live together with the new routes once a publish succeeds.
func TestM42FailedPublishKeepsTheOldSchedule(t *testing.T) {
	e := newDraftEnv(t)
	api := e.apply(model.NodeAdd{Kind: "logic", Slug: "nightly"}).IDs[0]
	tick := e.apply(model.NodeAdd{Kind: "trigger.schedule", Parent: api, Slug: "tick", Config: json.RawMessage(`{"cron":"0 3 * * *"}`)}).IDs[0]
	d := e.app.draft
	active := func() string {
		got, err := d.cron.Observe(context.Background(), "draft")
		if err != nil || len(got) != 1 {
			return ""
		}
		var s struct{ Cron string }
		_ = json.Unmarshal(got[0].Spec, &s)
		return s.Cron
	}
	e.waitFor("the daily schedule", 3*time.Second, func() bool { return active() == "0 3 * * *" })

	d.mu.Lock()
	realLoad := d.load
	d.load = func([]byte) error { return errors.New("caddy: reload failed") }
	d.mu.Unlock()
	e.apply(model.NodeConfigure{ID: tick, Patch: json.RawMessage(`{"cron":"* * * * *"}`)})
	e.waitFor("the failed pass", 5*time.Second, func() bool {
		st := d.loop.Status()
		return st.State == "failed" && strings.Contains(st.Message+blockMessages(st.Blocks), "Cannot publish")
	})
	if got := active(); got != "0 3 * * *" {
		t.Fatalf("after a failed publish the active schedule is %q, want the old daily one", got)
	}

	d.mu.Lock()
	d.load = realLoad
	d.mu.Unlock()
	e.waitFor("the retry to publish", 10*time.Second, func() bool { return active() == "* * * * *" })
}

func blockMessages(blocks []loop.Block) string {
	var b strings.Builder
	for _, x := range blocks {
		b.WriteString(x.Message)
	}
	return b.String()
}
