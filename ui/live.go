//go:build js

package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"sync"
	"syscall/js"
	"time"

	"github.com/lawzava/schematic/ui/hook"
	"github.com/lawzava/schematic/ui/proj"
	"github.com/lawzava/schematic/ui/scene"
)

// sink is what the live link needs from the canvas.
type sink interface {
	// applyModel runs build while holding the canvas lock and puts its result
	// on the canvas, unless build reports false. The canvas lock is taken
	// before live.mu everywhere, so a drag that ends in a frame registers its
	// pending drop before or after a whole snapshot application, never in
	// between.
	applyModel(build func() (snap proj.Snapshot, blocks []*scene.Block, edges []scene.Edge, ok bool))
	setStatus(msg string)
}

// live keeps the canvas in step with the server. It loads the default
// project's snapshot, subscribes to the project's event stream, and refetches
// the snapshot whenever an event says the model moved (proj.Refresher decides
// when). It also sends the layout of a dragged block.
type live struct {
	sink sink
	hook *hook.Hook

	session string

	mu       sync.Mutex // guards everything below
	project  string
	snap     proj.Snapshot
	haveSnap bool
	ref      proj.Refresher
	pend     proj.Pending
	keys     proj.Keys

	// onApplied, when set, receives the body of each snapshot that was put on
	// the canvas (the inspector reads notes, config and field sources from it).
	onApplied     func(body []byte)
	onChromeEvent func(typ, data string)
	onChromeState func(state string)
	// onPrompt receives the JSON of a "prompt" event: progress of the
	// edit-time LLM, from any tab.
	onPrompt func(data string)
	// onPlan receives the JSON of a draft plan status: pushed by the "plan"
	// event, or fetched (fetched is true) with the number of events that had
	// arrived when the fetch began.
	onPlan func(data string, fetched bool, eventsBefore int)
	// planEvents counts the plan events received; guarded by mu.
	planEvents int
	// onPromote receives the JSON of the prod promote status: pushed by the
	// "promote" event, or fetched.
	onPromote func(data string)
	// onRuns receives the JSON of a "runs" event (logic runs finished), or ""
	// when the stream opened and runs may have been missed.
	onRuns func(data string)
}

func newLive(s sink, h *hook.Hook) *live {
	session, err := proj.NewSession(rand.Reader)
	if err != nil {
		// No entropy: the clock still makes tabs distinct in practice.
		session = fmt.Sprintf("tab-%016x", time.Now().UnixNano())
	}
	return &live{sink: s, hook: h, session: session}
}

// start loads the model and opens the event stream. It returns at once.
func (l *live) start() {
	l.hook.SetLive("connecting")
	go func() {
		l.findProject()
		l.mu.Lock()
		first := l.ref.Event(0, true)
		l.mu.Unlock()
		if first {
			l.fetchLoop()
		}
		l.openStream()
	}()
}

// findProject asks which project to show, retrying until the server answers.
func (l *live) findProject() {
	for attempt := 0; ; attempt++ {
		status, body, err := fetchJSON("GET", "/api/project", "")
		switch {
		case err == nil && status == 200:
			var p struct {
				ID string `json:"id"`
			}
			if json.Unmarshal([]byte(body), &p) == nil && p.ID != "" {
				l.mu.Lock()
				l.project = p.ID
				l.mu.Unlock()
				return
			}
			l.sink.setStatus("The server sent an unreadable project.")
		case err == nil && status == 404:
			l.sink.setStatus("This server has no project to show.")
		default:
			l.sink.setStatus("Cannot reach the server. Retrying...")
		}
		time.Sleep(proj.Backoff(attempt))
	}
}

func (l *live) projectID() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.project
}

func (l *live) apiPath(rest string) string {
	return "/api/projects/" + url.PathEscape(l.projectID()) + rest
}

// fetchLoop fetches snapshots until the Refresher says the screen is current.
// Exactly one runs at a time: the Refresher hands out the right to start it.
func (l *live) fetchLoop() {
	attempt := 0
	for {
		// The generation this fetch starts in; a resync meanwhile makes its
		// answer stale and Fetched drops it.
		l.mu.Lock()
		gen := l.ref.Gen()
		l.mu.Unlock()
		snap, body, err := l.fetchSnapshot()
		if err != nil {
			consoleLog("snapshot:", err.Error())
			l.sink.setStatus("Cannot load the model. Retrying...")
			time.Sleep(proj.Backoff(attempt))
			attempt++
			continue
		}
		attempt = 0
		again := false
		applied := false
		l.sink.applyModel(func() (proj.Snapshot, []*scene.Block, []scene.Edge, bool) {
			l.mu.Lock()
			defer l.mu.Unlock()
			var apply bool
			apply, again = l.ref.Fetched(snap.Seq, gen)
			if !apply {
				return proj.Snapshot{}, nil, nil, false // stale: a resync overtook it
			}
			l.pend.Settle(snap.Seq)
			l.snap, l.haveSnap = snap, true
			applied = true
			blocks, edges := proj.Build(snap, &l.pend)
			return snap, blocks, edges, true
		})
		if applied && l.onApplied != nil {
			l.onApplied(body)
		}
		if !again {
			return
		}
	}
}

// rebuild redraws the latest snapshot with the pending drops as they are
// now. Call it after an override was removed, so the canvas shows what the
// snapshot says instead of the position the override held.
func (l *live) rebuild() {
	l.sink.applyModel(func() (proj.Snapshot, []*scene.Block, []scene.Edge, bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if !l.haveSnap {
			return proj.Snapshot{}, nil, nil, false
		}
		blocks, edges := proj.Build(l.snap, &l.pend)
		return l.snap, blocks, edges, true
	})
}

func (l *live) fetchSnapshot() (proj.Snapshot, []byte, error) {
	status, body, err := fetchJSON("GET", l.apiPath("/snapshot"), "")
	if err != nil {
		return proj.Snapshot{}, nil, err
	}
	if status != 200 {
		return proj.Snapshot{}, nil, fmt.Errorf("server said %d", status)
	}
	snap, err := proj.ParseSnapshot([]byte(body))
	return snap, []byte(body), err
}

// refresh asks for a snapshot unconditionally (a reconnect, a failed write).
func (l *live) refresh() {
	l.mu.Lock()
	start := l.ref.Event(0, true)
	l.mu.Unlock()
	if start {
		go l.fetchLoop()
	}
}

// onEvent handles one server-sent event.
func (l *live) onEvent(typ, data string) {
	ev, err := proj.ParseEvent(typ, data)
	if err != nil {
		consoleLog("event:", err.Error())
		return
	}
	if !ev.Known {
		return
	}
	if l.onChromeEvent != nil {
		l.onChromeEvent(typ, data)
	}
	l.mu.Lock()
	start := l.ref.Event(ev.Seq, ev.Resync)
	l.mu.Unlock()
	if start {
		go l.fetchLoop()
	}
}

// planEventCount is how many plan events have arrived.
func (l *live) planEventCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.planEvents
}

// fetchPlan loads the draft plan status. A server without a draft loop
// answers 404 and the plan UI stays hidden.
func (l *live) fetchPlan() {
	l.mu.Lock()
	before := l.planEvents
	l.mu.Unlock()
	status, body, err := fetchJSON("GET", l.apiPath("/plan"), "")
	if err != nil || status != 200 {
		return
	}
	if l.onPlan != nil {
		l.onPlan(body, true, before)
	}
}

// fetchPromote loads the prod status (what prod runs, and whether the draft
// head differs). A server without a promotion service answers 404; nothing is
// shown then.
func (l *live) fetchPromote() {
	status, body, err := fetchJSON("GET", l.apiPath("/promote"), "")
	if err != nil || status != 200 {
		return
	}
	if l.onPromote != nil {
		l.onPromote(body)
	}
}

// planPromote computes the readable plan for promoting the draft head. It
// blocks, so call it from a goroutine. A transport failure has status 0.
func (l *live) planPromote() (int, string) {
	status, text, err := fetchJSON("POST", l.apiPath("/promote/plan"), "{}")
	if err != nil {
		return 0, ""
	}
	return status, text
}

// planPromoteUpgrade computes the promote plan that also moves prod to the
// newest stack (M5.3). It blocks, so call it from a goroutine.
func (l *live) planPromoteUpgrade() (int, string) {
	status, text, err := fetchJSON("POST", l.apiPath("/promote/plan"), `{"upgrade":true}`)
	if err != nil {
		return 0, ""
	}
	return status, text
}

// fetchDraftUpgrade loads the plan of moving the draft to the newest stack. It
// blocks, so call it from a goroutine.
func (l *live) fetchDraftUpgrade() (int, string) {
	status, text, err := fetchJSON("GET", l.apiPath("/plan/upgrade"), "")
	if err != nil {
		return 0, ""
	}
	return status, text
}

// upgradeDraft moves the draft to the newest stack. It blocks, so call it from
// a goroutine.
func (l *live) upgradeDraft() (int, string) {
	body, err := json.Marshal(map[string]any{"actor": map[string]string{"type": "user", "session": l.session}})
	if err != nil {
		return 0, ""
	}
	status, text, err := fetchJSON("POST", l.apiPath("/plan/upgrade"), string(body))
	if err != nil {
		return 0, ""
	}
	return status, text
}

// confirmPromote approves one promote plan and waits until it is applied. It
// blocks, so call it from a goroutine.
func (l *live) confirmPromote(planID string, destructive bool) (int, string) {
	body, err := json.Marshal(map[string]any{
		"planId":             planID,
		"confirmDestructive": destructive,
		"actor":              map[string]string{"type": "user", "session": l.session},
	})
	if err != nil {
		return 0, ""
	}
	status, text, err := fetchJSON("POST", l.apiPath("/promote/confirm"), string(body))
	if err != nil {
		return 0, ""
	}
	return status, text
}

// planRollback computes the plan that rolls prod back to generation seq. It
// blocks, so call it from a goroutine. A transport failure has status 0.
func (l *live) planRollback(seq int64) (int, string) {
	body, err := json.Marshal(map[string]any{"generation": seq})
	if err != nil {
		return 0, ""
	}
	status, text, err := fetchJSON("POST", l.apiPath("/rollback/plan"), string(body))
	if err != nil {
		return 0, ""
	}
	return status, text
}

// confirmRollback approves one rollback plan and waits until it is applied.
// It blocks, so call it from a goroutine.
func (l *live) confirmRollback(seq int64, planID string, destructive bool) (int, string) {
	body, err := json.Marshal(map[string]any{
		"generation":         seq,
		"planId":             planID,
		"confirmDestructive": destructive,
		"actor":              map[string]string{"type": "user", "session": l.session},
	})
	if err != nil {
		return 0, ""
	}
	status, text, err := fetchJSON("POST", l.apiPath("/rollback/confirm"), string(body))
	if err != nil {
		return 0, ""
	}
	return status, text
}

// confirmPlan approves the destructive plan with the given ID. It blocks, so
// call it from a goroutine. A transport failure has status 0.
func (l *live) confirmPlan(planID string) (int, string) {
	body, err := json.Marshal(map[string]any{
		"planId": planID,
		"actor":  map[string]string{"type": "user", "session": l.session},
	})
	if err != nil {
		return 0, ""
	}
	status, text, err := fetchJSON("POST", l.apiPath("/plan/confirm"), string(body))
	if err != nil {
		return 0, ""
	}
	return status, text
}

// stream is one EventSource and the callbacks that must outlive it.
type stream struct {
	es    js.Value
	funcs []js.Func
}

func (s *stream) listen(event string, fn func(e js.Value)) {
	f := js.FuncOf(func(_ js.Value, a []js.Value) any {
		fn(a[0])
		return nil
	})
	s.funcs = append(s.funcs, f)
	s.es.Call("addEventListener", event, f)
}

func (s *stream) close() {
	s.es.Call("close")
	for _, f := range s.funcs {
		f.Release()
	}
}

// openStream subscribes to the project's events starting after the snapshot
// on screen. The browser reconnects by itself and resumes with
// Last-Event-ID; every reconnect also refetches, because a stream that never
// delivered an event has no id to resume from. When the browser gives up
// (the server answered with an error status) the stream is recreated after a
// backoff.
func (l *live) openStream() {
	for attempt := 0; ; attempt++ {
		l.mu.Lock()
		after := l.ref.Applied()
		l.mu.Unlock()
		u := l.apiPath("/events") + "?after=" + strconv.FormatInt(after, 10)
		s := &stream{es: global.Get("EventSource").New(u)}
		closed := make(chan struct{})
		opened := false
		s.listen("open", func(js.Value) {
			l.hook.SetLive("open")
			if l.onChromeState != nil {
				l.onChromeState("open")
			}
			publish(l.hook)
			if opened {
				l.refresh() // reconnected: events may have been lost
			}
			opened = true
			attempt = -1 // a working stream resets the backoff
			go l.fetchPlan()
			go l.fetchPromote()
			if l.onRuns != nil {
				l.onRuns("")
			}
		})
		s.listen("runs", func(e js.Value) {
			if l.onRuns != nil {
				l.onRuns(e.Get("data").String())
			}
		})
		s.listen("promote", func(e js.Value) {
			if l.onPromote != nil {
				l.onPromote(e.Get("data").String())
			}
		})
		s.listen("plan", func(e js.Value) {
			l.mu.Lock()
			l.planEvents++
			l.mu.Unlock()
			if l.onPlan != nil {
				l.onPlan(e.Get("data").String(), false, 0)
			}
		})
		s.listen("prompt", func(e js.Value) {
			if l.onPrompt != nil {
				l.onPrompt(e.Get("data").String())
			}
		})
		for _, typ := range []string{"change", "resync"} {
			typ := typ
			s.listen(typ, func(e js.Value) { l.onEvent(typ, e.Get("data").String()) })
		}
		var once sync.Once
		s.listen("error", func(js.Value) {
			// EventSource hides the HTTP status, including a session expiry.
			go checkSession()
			l.hook.SetLive("reconnecting")
			if l.onChromeState != nil {
				l.onChromeState("reconnecting")
			}
			publish(l.hook)
			if s.es.Get("readyState").Int() == 2 { // CLOSED: no automatic retry
				once.Do(func() { close(closed) })
			}
		})
		<-closed
		s.close()
		time.Sleep(proj.Backoff(max(attempt, 0)))
	}
}

// drop registers a released drag so that snapshots keep showing it and
// queues its write. Call it in the same step that ends the drag (with the
// canvas lock held), then call kick once the lock is free.
func (l *live) drop(d scene.Drop) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pend.Drop(d.ID, d.X, d.Y, d.W, d.H)
}

// kick makes sure a goroutine is writing the queued layouts.
func (l *live) kick() { go l.pump() }

// pump writes queued layouts one at a time, in drop order, until none is
// left. Several pumps may run; Pending hands out one write at a time.
func (l *live) pump() {
	for {
		l.mu.Lock()
		if !l.haveSnap {
			l.mu.Unlock()
			return // keep early ink queued until the project snapshot arrives
		}
		s, ok := l.pend.Next()
		key, base := "", int64(0)
		if ok {
			// Revision at send time; layout touches no field, so it is only
			// informative. One key per write: its retries reuse it.
			key, base = l.keys.Next(l.session), l.snap.Revision
		}
		l.mu.Unlock()
		if !ok {
			return
		}
		l.write(s, key, base)
		l.mu.Lock()
		l.pend.Finished()
		l.mu.Unlock()
	}
}

// writeAttempts bounds the tries of one layout write.
const writeAttempts = 3

// write sends a layout.set change from this tab's user actor. A network error
// or a 5xx answer is retried with the same idempotency key, which the server
// treats as a replay, never a second write.
func (l *live) write(s proj.Send, key string, baseRev int64) {
	if s.Type != "" {
		l.writeInk(s, key, baseRev)
		return
	}
	g := s.Geom
	fail := func(why string) {
		consoleError("layout.set:", why)
		l.mu.Lock()
		removed := l.pend.Failed(s.ID, s.Token)
		l.mu.Unlock()
		if removed {
			l.rebuild()
		}
		l.refresh() // show the server's truth
	}
	body, err := proj.LayoutChange(l.session, key, baseRev, s.ID, g.X, g.Y, g.W, g.H)
	if err != nil {
		fail(err.Error())
		return
	}
	for attempt := 0; ; attempt++ {
		status, text, err := fetchJSON("POST", l.apiPath("/changes"), string(body))
		if err == nil && status == 200 {
			var res struct {
				Seq int64 `json:"seq"`
			}
			_ = json.Unmarshal([]byte(text), &res)
			l.mu.Lock()
			l.pend.Acked(s.ID, s.Token, res.Seq)
			removed := res.Seq > 0 && l.pend.Settle(l.ref.Applied())
			l.mu.Unlock()
			if removed {
				l.rebuild()
			}
			if res.Seq == 0 {
				l.refresh() // the event is not recorded yet; the next snapshot settles the drop
			}
			return
		}
		why := "server said " + strconv.Itoa(status) + ": " + text
		if err != nil {
			why = err.Error()
		}
		if (err != nil || status >= 500) && attempt+1 < writeAttempts {
			time.Sleep(proj.Backoff(attempt))
			continue
		}
		fail(why)
		return
	}
}
