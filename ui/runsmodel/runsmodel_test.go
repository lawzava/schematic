package runsmodel

import (
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)

// The body GET /api/projects/{p}/blocks/{b}/runs answers with: the run that
// finished last first.
const listBody = `{"runs":[
 {"id":"r9","block":"b1","trigger":"t1","triggerKind":"trigger.schedule","status":"error",
  "error":"step send-report: the message has no from address: set one on the night2-mail integration block",
  "startedAt":"2026-11-16T11:59:55Z","endedAt":"2026-11-16T11:59:56.5Z","durationMs":1500,
  "steps":[{"node":"n1","slug":"load","kind":"step.map","status":"ok","attempts":1,"durationMs":3},
           {"node":"n2","slug":"send-report","kind":"step.call","status":"error","error":"the message has no from address: set one on the night2-mail integration block","attempts":1,"durationMs":1}]},
 {"id":"r8","block":"b1","trigger":"t2","triggerKind":"trigger.http","status":"timeout","error":"the run took longer than 30 s","startedAt":"2026-11-16T11:59:00Z","endedAt":"2026-11-16T11:59:30Z","durationMs":30000,"steps":[]},
 {"id":"r7","block":"b1","trigger":"t1","triggerKind":"trigger.schedule","status":"ok","startedAt":"2026-11-16T11:58:00Z","endedAt":"2026-11-16T11:58:00.42Z","durationMs":420,"steps":[]}
]}`

// Issue #114: the inspector lists the runs in the server's order, the run
// that finished last first.
func TestM42RunsLastFinishedFirst(t *testing.T) {
	runs, err := ParseList([]byte(listBody))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	if got := strings.Join(ids, " "); got != "r9 r8 r7" {
		t.Fatalf("order = %s, want r9 r8 r7", got)
	}
	if _, err := ParseList([]byte(`{"runs":`)); err == nil {
		t.Fatal("a broken body parsed")
	}
	if runs, err := ParseList([]byte(`{"runs":[]}`)); err != nil || len(runs) != 0 {
		t.Fatalf("empty = %v %v", runs, err)
	}
}

// Review F2 (issue #114): an older slow run that fails after a newer fast run
// succeeded finished last. The first row and the canvas mark agree on it: the
// list is not reordered by start time.
func TestM42OverlappingRunsAgreeWithTheMark(t *testing.T) {
	runs, err := ParseList([]byte(`{"runs":[
		{"id":"r1","block":"b1","status":"error","error":"step load: boom","startedAt":"2026-11-16T11:00:00Z","endedAt":"2026-11-16T11:00:10Z","durationMs":10000,"steps":[]},
		{"id":"r2","block":"b1","status":"ok","startedAt":"2026-11-16T11:00:05Z","endedAt":"2026-11-16T11:00:06Z","durationMs":1000,"steps":[]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	latest, err := ParseLatest([]byte(`{"runs":[{"id":"r1","block":"b1","status":"error","startedAt":"2026-11-16T11:00:00Z","endedAt":"2026-11-16T11:00:10Z","steps":[]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	first := View(runs[0], now)
	if first.ID != "r1" || first.State != StateFailed || !latest.Failed("b1") {
		t.Fatalf("first row = %+v, mark = %v; want the failure in both", first, latest.Failed("b1"))
	}
}

func TestM42RelativeTime(t *testing.T) {
	for _, c := range []struct {
		ago  time.Duration
		want string
	}{
		{-5 * time.Second, "just now"}, // the server clock is ahead
		{0, "just now"},
		{9 * time.Second, "just now"},
		{42 * time.Second, "42 s ago"},
		{2*time.Minute + 10*time.Second, "2 min ago"},
		{59 * time.Minute, "59 min ago"},
		{3*time.Hour + 5*time.Minute, "3 h ago"},
		{25 * time.Hour, "1 day ago"},
		{80 * time.Hour, "3 days ago"},
	} {
		if got := Relative(now.Add(-c.ago), now); got != c.want {
			t.Errorf("Relative(-%v) = %q, want %q", c.ago, got, c.want)
		}
	}
}

func TestM42DurationText(t *testing.T) {
	for ms, want := range map[int64]string{0: "0 ms", 420: "420 ms", 1500: "1.5 s", 30000: "30.0 s", 125000: "2 min 5 s"} {
		if got := Duration(ms); got != want {
			t.Errorf("Duration(%d) = %q, want %q", ms, got, want)
		}
	}
}

// A failed run shows its stored error and names the step that failed; a run
// that succeeded has neither. When says how long ago the run finished, the
// order of the list.
func TestM42RowOfAFailedRun(t *testing.T) {
	runs, _ := ParseList([]byte(listBody))
	row := View(runs[0], now)
	want := Row{
		ID: "r9", State: StateFailed, Status: "Failed", Trigger: "Schedule", When: "finished just now", Duration: "1.5 s",
		Started: runs[0].StartedAt,
		Step:    "send-report",
		Error:   "step send-report: the message has no from address: set one on the night2-mail integration block",
	}
	if row != want {
		t.Fatalf("row = %+v\nwant %+v", row, want)
	}
	if row := View(runs[1], now); row.State != StateFailed || row.Status != "Timed out" || row.Trigger != "HTTP" || row.Step != "" || row.Error != "the run took longer than 30 s" || row.When != "finished 30 s ago" {
		t.Fatalf("timeout row = %+v", row)
	}
	if row := View(runs[2], now); row.State != StateOK || row.Status != "OK" || row.Error != "" || row.Step != "" || row.When != "finished 1 min ago" || row.Duration != "420 ms" {
		t.Fatalf("ok row = %+v", row)
	}
	// A rejected event is a failure, and says why.
	if row := View(Run{Status: "rejected", Error: "event dropped: too many event runs are running or waiting"}, now); row.State != StateFailed || row.Status != "Rejected (queue full)" {
		t.Fatalf("rejected row = %+v", row)
	}
	// A record without an end time counts from its start.
	if row := View(Run{Status: "ok", StartedAt: now.Add(-3 * time.Minute)}, now); row.When != "finished 3 min ago" {
		t.Fatalf("row without an end = %+v", row)
	}
	for kind, want := range map[string]string{"trigger.event": "Event", "trigger.later": "later", "": "Unknown"} {
		if got := View(Run{TriggerKind: kind, Status: "ok"}, now).Trigger; got != want {
			t.Errorf("trigger %q = %q, want %q", kind, got, want)
		}
	}
	for status, want := range map[string]string{"rejected": StateFailed, "skipped": StateSkipped, "ok": StateOK, "error": StateFailed} {
		if got := View(Run{Status: status}, now).State; got != want {
			t.Errorf("state of %q = %q, want %q", status, got, want)
		}
	}
}

// The canvas marks a block whose newest outcome failed, and only that block;
// a later success clears the mark.
func TestM42CanvasMarkerFollowsTheLatestRun(t *testing.T) {
	l, err := ParseLatest([]byte(`{"runs":[
		{"id":"r3","block":"report","status":"error","error":"step send-report: boom","startedAt":"2026-11-16T11:00:00Z","steps":[]},
		{"id":"r4","block":"orders","status":"ok","startedAt":"2026-11-16T11:00:00Z","steps":[]},
		{"id":"r5","block":"slow","status":"timeout","startedAt":"2026-11-16T11:00:00Z","steps":[]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for block, want := range map[string]bool{"report": true, "orders": false, "slow": true, "never-ran": false} {
		if got := l.Failed(block); got != want {
			t.Errorf("Failed(%s) = %v, want %v", block, got, want)
		}
	}
	l, _ = ParseLatest([]byte(`{"runs":[{"id":"r6","block":"report","status":"ok","startedAt":"2026-11-16T11:01:00Z","steps":[]}]}`))
	if l.Failed("report") {
		t.Fatal("a later success did not clear the mark")
	}
	if _, err := ParseLatest([]byte(`[]`)); err == nil {
		t.Fatal("a broken body parsed")
	}
}

// A "runs" event names the blocks that ran and their environment; the
// inspector refetches only when it shows one of them in that environment. An
// event without an environment is a draft one.
func TestM42RunsEventNamesBlocks(t *testing.T) {
	n, err := ParseNotice(`{"blocks":["a","b"],"env":"prod"}`)
	if err != nil || n.Env != EnvProd || !n.Concerns(EnvProd, "b") || n.Concerns(EnvProd, "c") || n.Concerns(EnvDraft, "b") {
		t.Fatalf("notice = %+v %v", n, err)
	}
	n, err = ParseNotice(`{"blocks":["a"]}`)
	if err != nil || n.Env != EnvDraft || !n.Concerns(EnvDraft, "a") || n.Concerns(EnvProd, "a") {
		t.Fatalf("notice without env = %+v %v", n, err)
	}
	if _, err := ParseNotice(`nope`); err == nil {
		t.Fatal("a broken notice parsed")
	}
	if _, err := ParseNotice(`{"blocks":["a"],"env":"stage"}`); err == nil {
		t.Fatal("a notice of an unknown environment parsed")
	}
}

// Prod runs: the Draft / Prod switch is shown only once prod exists (after
// the first promote) and starts on Draft. Prod can be chosen only while it is
// shown; when prod goes away the list falls back to Draft.
func TestM42RunsSwitchFollowsProd(t *testing.T) {
	var s Switch
	if s.Shown() || s.Env() != EnvDraft || s.Select(EnvProd) || s.Env() != EnvDraft {
		t.Fatalf("before a promote: %+v shown=%v env=%s", s, s.Shown(), s.Env())
	}
	if s.SetProd(true) || !s.Shown() || s.Env() != EnvDraft {
		t.Fatalf("prod appeared: %+v", s)
	}
	if !s.Select(EnvProd) || s.Env() != EnvProd || s.Select(EnvProd) {
		t.Fatalf("choose prod: %+v", s)
	}
	if s.Select("stage") || s.Env() != EnvProd {
		t.Fatalf("an unknown environment was chosen: %+v", s)
	}
	if !s.SetProd(false) || s.Shown() || s.Env() != EnvDraft {
		t.Fatalf("prod went away: %+v", s)
	}
	if s.SetProd(true) || s.Env() != EnvDraft {
		t.Fatalf("prod came back on prod: %+v", s)
	}
	if !s.Select(EnvProd) || !s.Select(EnvDraft) || s.Env() != EnvDraft {
		t.Fatalf("back to draft: %+v", s)
	}
}

// Each environment has its own endpoints; the list and the status line say
// which environment they show.
func TestM42RunsPathsAndWordsPerEnvironment(t *testing.T) {
	for _, c := range []struct{ env, list, latest, status, empty string }{
		{EnvDraft, "/environments/draft/blocks/b%2F1/runs?limit=20", "/environments/draft/runs/latest", "Draft runs. Updated 12:00.", "No draft runs yet."},
		{EnvProd, "/environments/prod/blocks/b%2F1/runs?limit=20", "/environments/prod/runs/latest", "Prod runs. Updated 12:00.", "No prod runs yet."},
	} {
		if got := ListPath(c.env, "b/1", 20); got != c.list {
			t.Errorf("ListPath(%s) = %s", c.env, got)
		}
		if got := LatestPath(c.env); got != c.latest {
			t.Errorf("LatestPath(%s) = %s", c.env, got)
		}
		if got := StatusText(c.env, "12:00"); got != c.status {
			t.Errorf("StatusText(%s) = %s", c.env, got)
		}
		if got := EmptyText(c.env); got != c.empty {
			t.Errorf("EmptyText(%s) = %s", c.env, got)
		}
	}
}

// The canvas mark: a failed latest prod run reads "Last prod run failed" and
// wins over a failed draft run; a failed draft run alone reads as before; a
// later success in an environment clears its part.
func TestM42MarkerPrefersAFailedProdRun(t *testing.T) {
	draft, _ := ParseLatest([]byte(`{"runs":[
		{"id":"d1","block":"both","status":"error","steps":[]},
		{"id":"d2","block":"draft-only","status":"timeout","steps":[]},
		{"id":"d3","block":"prod-only","status":"ok","steps":[]},
		{"id":"d4","block":"fine","status":"ok","steps":[]}]}`))
	prod, _ := ParseLatest([]byte(`{"runs":[
		{"id":"p1","block":"both","status":"error","steps":[]},
		{"id":"p2","block":"draft-only","status":"ok","steps":[]},
		{"id":"p3","block":"prod-only","status":"rejected","steps":[]}]}`))
	for block, want := range map[string]string{
		"both": ProdMarkerText, "draft-only": MarkerText, "prod-only": ProdMarkerText, "fine": "", "never-ran": "",
	} {
		if got := Marker(draft, prod, block); got != want {
			t.Errorf("Marker(%s) = %q, want %q", block, got, want)
		}
	}
	if ProdMarkerText != "Last prod run failed" || MarkerText != "Last run failed" {
		t.Fatalf("texts = %q %q", ProdMarkerText, MarkerText)
	}
	// No prod outcomes at all (before a promote, or not loaded yet).
	if got := Marker(draft, nil, "both"); got != MarkerText {
		t.Fatalf("without prod = %q", got)
	}
	prod, _ = ParseLatest([]byte(`{"runs":[{"id":"p4","block":"both","status":"ok","steps":[]}]}`))
	if got := Marker(draft, prod, "both"); got != MarkerText {
		t.Fatalf("after a prod success = %q, want the draft failure", got)
	}
}
