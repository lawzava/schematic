package api

import (
	"encoding/json"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawzava/schematic/runtime/logic"
)

type fakeRuns map[string][]logic.Run

func (f fakeRuns) Runs(block string) []logic.Run { return f[block] }

// M4.2: GET runs lists the recent runs of a logic block, newest first, with
// per-step timing.
func TestM42GetRunsListsRecentRuns(t *testing.T) {
	e := newEnv(t)
	runs := fakeRuns{"blk": {
		{ID: "r2", Block: "blk", Trigger: "t", TriggerKind: "trigger.http", Status: "error", Error: "step load: boom",
			StartedAt: time.Unix(20, 0).UTC(), EndedAt: time.Unix(21, 0).UTC(), DurationMS: 1000,
			Steps: []logic.StepRun{{Node: "n1", Slug: "load", Kind: "step.call", Status: "error", Error: "boom", Attempts: 2, DurationMS: 900}}},
		{ID: "r1", Block: "blk", Status: "ok", Steps: []logic.StepRun{}},
	}}
	srv := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, DefaultProject: e.project, Runs: runs}))
	t.Cleanup(srv.Close)
	base := srv.URL + "/api/projects/" + e.project + "/blocks/"

	code, body := doJSON(t, "GET", base+"blk/runs", "")
	list, _ := body["runs"].([]any)
	if code != 200 || len(list) != 2 {
		t.Fatalf("GET runs = %d %v", code, body)
	}
	first := list[0].(map[string]any)
	step := first["steps"].([]any)[0].(map[string]any)
	if first["id"] != "r2" || first["status"] != "error" || first["error"] != "step load: boom" || step["attempts"] != 2.0 || step["durationMs"] != 900.0 {
		t.Fatalf("first run = %v", first)
	}
	code, body = doJSON(t, "GET", base+"blk/runs?limit=1", "")
	if list, _ = body["runs"].([]any); code != 200 || len(list) != 1 {
		t.Fatalf("limit = %d %v", code, body)
	}
	if code, body = doJSON(t, "GET", base+"nobody/runs", ""); code != 200 || len(body["runs"].([]any)) != 0 {
		t.Fatalf("unknown block = %d %v", code, body)
	}
	if code, _ = doJSON(t, "GET", base+"blk/runs?limit=zero", ""); code != 400 {
		t.Fatalf("bad limit = %d", code)
	}
	if code, _ = doJSON(t, "GET", srv.URL+"/api/projects/other/blocks/blk/runs", ""); code != 404 {
		t.Fatalf("other project = %d", code)
	}
}

func (f fakeRuns) Latest() []logic.Run {
	out := []logic.Run{}
	for _, b := range slices.Sorted(maps.Keys(f)) {
		if len(f[b]) > 0 {
			out = append(out, f[b][0])
		}
	}
	return out
}

// M4.2 (issue #114): GET runs/latest gives the newest outcome of every logic
// block in one request, for the canvas marker of a failed run.
func TestM42GetLatestRuns(t *testing.T) {
	e := newEnv(t)
	runs := fakeRuns{
		"b2": {{ID: "r3", Block: "b2", TriggerKind: "trigger.schedule", Status: "error", Error: "step send: no from address", Steps: []logic.StepRun{}}},
		"b1": {{ID: "r2", Block: "b1", Status: "ok", Steps: []logic.StepRun{}}, {ID: "r1", Block: "b1", Status: "error"}},
	}
	srv := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, DefaultProject: e.project, Runs: runs}))
	t.Cleanup(srv.Close)

	code, body := doJSON(t, "GET", srv.URL+"/api/projects/"+e.project+"/runs/latest", "")
	list, _ := body["runs"].([]any)
	if code != 200 || len(list) != 2 {
		t.Fatalf("GET runs/latest = %d %v", code, body)
	}
	first, second := list[0].(map[string]any), list[1].(map[string]any)
	if first["block"] != "b1" || first["status"] != "ok" || second["block"] != "b2" || second["status"] != "error" ||
		second["error"] != "step send: no from address" || second["triggerKind"] != "trigger.schedule" {
		t.Fatalf("latest = %v", list)
	}
	if code, _ = doJSON(t, "GET", srv.URL+"/api/projects/other/runs/latest", ""); code != 404 {
		t.Fatalf("other project = %d", code)
	}
	empty := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, DefaultProject: e.project, Runs: fakeRuns{}}))
	t.Cleanup(empty.Close)
	if code, body = doJSON(t, "GET", empty.URL+"/api/projects/"+e.project+"/runs/latest", ""); code != 200 || len(body["runs"].([]any)) != 0 {
		t.Fatalf("no runs = %d %v", code, body)
	}
}

// M4.2 (issue #114): finished runs reach the event stream as a "runs" event
// naming the blocks that ran and the environment they ran in. Each
// environment has a notice of its own.
func TestM42RunNoticeReachesTheStream(t *testing.T) {
	e := newEnv(t)
	sub, _ := e.live.subscribe(e.project)
	for _, env := range []string{"draft", "prod"} {
		n := NewRunNotice(e.live, e.project, env, time.Hour)
		t.Cleanup(n.Stop)
		n.Ran("b1")
		select {
		case ev := <-sub.ch:
			var data struct {
				Env    string
				Blocks []string
			}
			if ev.Type != "runs" || json.Unmarshal(ev.Data, &data) != nil || strings.Join(data.Blocks, ",") != "b1" || data.Env != env {
				t.Fatalf("event = %s %s, want env %s", ev.Type, ev.Data, env)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no runs event")
		}
	}
}

// Prod runs (founder request, 2026-11-16): both run endpoints take an
// environment, /environments/{env}/blocks/{b}/runs and
// /environments/{env}/runs/latest, for draft and prod. The unprefixed routes
// stay as draft aliases for released UIs. Prod answers an empty list before
// its first promote; an unknown environment is a 404.
func TestM42RunsByEnvironment(t *testing.T) {
	e := newEnv(t)
	draft := fakeRuns{"blk": {{ID: "d1", Block: "blk", Status: "ok", Steps: []logic.StepRun{}}}}
	prod := fakeRuns{"blk": {{ID: "p2", Block: "blk", Status: "error", Error: "step send: boom", Steps: []logic.StepRun{}},
		{ID: "p1", Block: "blk", Status: "ok", Steps: []logic.StepRun{}}}}
	srv := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, DefaultProject: e.project, Runs: draft, ProdRuns: prod}))
	t.Cleanup(srv.Close)
	proj := srv.URL + "/api/projects/" + e.project
	ids := func(path string) (int, string) {
		t.Helper()
		code, body := doJSON(t, "GET", proj+path, "")
		list, _ := body["runs"].([]any)
		var out []string
		for _, r := range list {
			out = append(out, r.(map[string]any)["id"].(string))
		}
		return code, strings.Join(out, ",")
	}
	for path, want := range map[string]string{
		"/blocks/blk/runs":                           "d1",
		"/runs/latest":                               "d1",
		"/environments/draft/blocks/blk/runs":        "d1",
		"/environments/draft/runs/latest":            "d1",
		"/environments/prod/blocks/blk/runs":         "p2,p1",
		"/environments/prod/blocks/blk/runs?limit=1": "p2",
		"/environments/prod/runs/latest":             "p2",
		"/environments/prod/blocks/nobody/runs":      "",
	} {
		if code, got := ids(path); code != 200 || got != want {
			t.Errorf("GET %s = %d %q, want %q", path, code, got, want)
		}
	}
	for _, path := range []string{"/environments/stage/blocks/blk/runs", "/environments/stage/runs/latest"} {
		if code, _ := doJSON(t, "GET", proj+path, ""); code != 404 {
			t.Errorf("GET %s = %d, want 404", path, code)
		}
	}
	if code, _ := doJSON(t, "GET", srv.URL+"/api/projects/other/environments/prod/runs/latest", ""); code != 404 {
		t.Errorf("other project = %d", code)
	}
	if code, _ := doJSON(t, "GET", proj+"/environments/prod/blocks/blk/runs?limit=0", ""); code != 400 {
		t.Errorf("bad limit = %d", code)
	}

	// Before the first promote the prod executor has no runs: an empty list.
	fresh := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, DefaultProject: e.project, Runs: draft, ProdRuns: fakeRuns{}}))
	t.Cleanup(fresh.Close)
	for _, path := range []string{"/environments/prod/blocks/blk/runs", "/environments/prod/runs/latest"} {
		code, body := doJSON(t, "GET", fresh.URL+"/api/projects/"+e.project+path, "")
		if list, ok := body["runs"].([]any); code != 200 || !ok || len(list) != 0 {
			t.Errorf("GET %s before a promote = %d %v", path, code, body)
		}
	}
	// A server without a prod executor has no prod runs.
	noProd := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, DefaultProject: e.project, Runs: draft}))
	t.Cleanup(noProd.Close)
	if code, _ := doJSON(t, "GET", noProd.URL+"/api/projects/"+e.project+"/environments/prod/runs/latest", ""); code != 404 {
		t.Errorf("no prod executor = %d", code)
	}
}

// fakeTimers runs a RunNotice on a fake clock: AfterFunc only records the
// callback and its delay; the test fires it.
type fakeTimers struct {
	mu    sync.Mutex
	now   time.Time
	due   []fakeTimer
	fired int
}

type fakeTimer struct {
	d       time.Duration
	f       func()
	stopped *bool
}

func (c *fakeTimers) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *fakeTimers) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	stopped := new(bool)
	c.due = append(c.due, fakeTimer{d, f, stopped})
	return func() bool { c.mu.Lock(); defer c.mu.Unlock(); *stopped = true; return true }
}

func (c *fakeTimers) pending() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []time.Duration
	for _, t := range c.due[c.fired:] {
		out = append(out, t.d)
	}
	return out
}

// fire runs the next callback, as an expired timer would, even if it was
// stopped: a stopped timer may already have been running.
func (c *fakeTimers) fire() {
	c.mu.Lock()
	t := c.due[c.fired]
	c.fired++
	c.mu.Unlock()
	t.f()
}

func (c *fakeTimers) advance(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

// sends records broadcasts. While hold is set, each broadcast reports its data
// on started and then blocks until hold is closed, as Broadcast does while
// Live.mu is contended.
type sends struct {
	mu      sync.Mutex
	got     []string
	active  int
	overlap bool
	started chan string
	hold    chan struct{}
}

func held() *sends { return &sends{started: make(chan string, 8), hold: make(chan struct{})} }

func (s *sends) send(data []byte) {
	s.mu.Lock()
	s.active++
	if s.active > 1 {
		s.overlap = true
	}
	s.mu.Unlock()
	if s.hold != nil {
		s.started <- string(data)
		<-s.hold
	}
	s.mu.Lock()
	s.active--
	s.got = append(s.got, string(data))
	s.mu.Unlock()
}

func (s *sends) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.got...)
}

// Review F3 (issue #114): one broadcast at a time. Runs that end while a
// broadcast waits for the stream are carried by the next event, which is due
// a full interval after that broadcast returned, never back to back.
func TestM42RunNoticeOneFlushAtATime(t *testing.T) {
	clock := &fakeTimers{now: time.Unix(1000, 0)}
	out := held()
	n := newRunNotice(out.send, "draft", time.Second, clock.Now, clock.AfterFunc)
	n.Ran("b2")
	n.Ran("b1")
	if got := clock.pending(); len(got) != 1 || got[0] != 0 {
		t.Fatalf("pending after the first runs = %v, want one immediate event", got)
	}
	go clock.fire()
	first := <-out.started // the broadcast has begun and waits for the stream
	if first != `{"blocks":["b1","b2"],"env":"draft"}` {
		t.Fatalf("first event = %s", first)
	}
	n.Ran("b3")
	n.Ran("b1")
	if got := clock.pending(); len(got) != 0 {
		t.Fatalf("a timer was set while a broadcast was in flight: %v", got)
	}
	clock.advance(300 * time.Millisecond) // the broadcast took this long
	close(out.hold)
	waitFor(t, func() bool { return len(out.list()) == 1 })
	waitFor(t, func() bool { return len(clock.pending()) == 1 })
	if got := clock.pending(); got[0] != time.Second {
		t.Fatalf("next event due in %v, want a full interval after the broadcast", got[0])
	}
	clock.fire()
	if got := out.list(); len(got) != 2 || got[1] != `{"blocks":["b1","b3"],"env":"draft"}` {
		t.Fatalf("events = %v", got)
	}
	// Quiet for longer than the interval: the next run is told at once.
	clock.advance(2 * time.Second)
	n.Ran("b4")
	if got := clock.pending(); len(got) != 1 || got[0] != 0 {
		t.Fatalf("pending after a quiet interval = %v", got)
	}
	clock.fire()
	if out.overlap {
		t.Fatal("two broadcasts ran at once")
	}
	if got := out.list(); len(got) != 3 {
		t.Fatalf("events = %v", got)
	}
}

// Review F3 (issue #114): Stop waits for a broadcast in flight, and nothing is
// broadcast after it returns: not by a timer that fires late, not for later
// runs.
func TestM42RunNoticeStopWaitsForTheFlush(t *testing.T) {
	clock := &fakeTimers{now: time.Unix(1000, 0)}
	out := held()
	n := newRunNotice(out.send, "draft", time.Second, clock.Now, clock.AfterFunc)
	n.Ran("b1")
	go clock.fire()
	<-out.started // in flight
	n.Ran("b2")   // pending behind the flight
	stopped := make(chan struct{})
	go func() { n.Stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("Stop returned while a broadcast was in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(out.hold)
	<-stopped
	if got := out.list(); len(got) != 1 {
		t.Fatalf("events at Stop = %v, want the one in flight", got)
	}
	n.Ran("b3")
	for len(clock.pending()) > 0 {
		clock.fire()
	}
	if got := out.list(); len(got) != 1 {
		t.Fatalf("a broadcast after Stop returned: %v", got)
	}

	// A timer that was due when Stop ran and fires afterwards sends nothing.
	clock2 := &fakeTimers{now: time.Unix(1000, 0)}
	out2 := &sends{}
	n2 := newRunNotice(out2.send, "draft", time.Second, clock2.Now, clock2.AfterFunc)
	n2.Ran("b1")
	n2.Stop()
	clock2.fire()
	if got := out2.list(); len(got) != 0 {
		t.Fatalf("a late timer broadcast after Stop: %v", got)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("condition not reached")
}
