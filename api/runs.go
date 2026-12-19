package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/lawzava/schematic/runtime/logic"
)

// RunSource is the logic executor as the API sees it: the recent runs of a
// logic block, the last finished first, and the latest outcome of every block.
type RunSource interface {
	Runs(block string) []logic.Run
	Latest() []logic.Run
}

// routeRuns serves the runs of both environments under
// /environments/{env}/..., and the unprefixed draft routes that released UIs
// (v0.1.1 and v0.1.2) call.
func (s *server) routeRuns(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/projects/{project}/blocks/{block}/runs", s.getRuns)
	mux.HandleFunc("GET /api/projects/{project}/runs/latest", s.getLatestRuns)
	mux.HandleFunc("GET /api/projects/{project}/environments/{env}/blocks/{block}/runs", s.getRuns)
	mux.HandleFunc("GET /api/projects/{project}/environments/{env}/runs/latest", s.getLatestRuns)
}

// runSource finds the executor the path names, draft when it names none, or
// writes a 404.
func (s *server) runSource(w http.ResponseWriter, r *http.Request) RunSource {
	var src RunSource
	switch r.PathValue("env") {
	case "", "draft":
		src = s.cfg.Runs
	case "prod":
		src = s.cfg.ProdRuns
	}
	if r.PathValue("project") != s.cfg.DefaultProject || src == nil {
		writeCoded(w, http.StatusNotFound, "not_found", "no logic runs for this project and environment", nil)
		return nil
	}
	return src
}

// getRuns lists the recent runs of a logic block in one environment. A run
// record holds timings and error messages only, never payloads.
func (s *server) getRuns(w http.ResponseWriter, r *http.Request) {
	src := s.runSource(w, r)
	if src == nil {
		return
	}
	runs := src.Runs(r.PathValue("block"))
	if runs == nil {
		runs = []logic.Run{}
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeCoded(w, http.StatusBadRequest, "invalid", "limit must be a positive integer", nil)
			return
		}
		runs = runs[:min(n, len(runs))]
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// getLatestRuns lists the latest outcome of every logic block that has run in
// one environment, ordered by block ID: one request for the canvas, not one
// per block.
func (s *server) getLatestRuns(w http.ResponseWriter, r *http.Request) {
	src := s.runSource(w, r)
	if src == nil {
		return
	}
	runs := src.Latest()
	if runs == nil {
		runs = []logic.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// RunNotice tells the project's event stream that logic runs of one
// environment finished: a "runs" event whose data names the blocks that ran
// and the environment, {"blocks":[...],"env":"prod"}. Each environment has a
// notice of its own. Clients released before prod runs read only blocks, so a
// prod event makes them refetch their draft runs, which is harmless. Events
// are ephemeral (Live.Broadcast) and coalesced: one broadcast at a time, and
// the next one at least an interval after the previous one returned, however
// many runs finish, so a busy trigger cannot flood the stream. A client
// refetches what it shows; a client that missed an event refetches when its
// stream reopens.
type RunNotice struct {
	send  func(data []byte)
	env   string
	every time.Duration
	now   func() time.Time
	after func(d time.Duration, f func()) (stop func() bool)

	mu      sync.Mutex
	idle    *sync.Cond // signalled when a broadcast returns
	blocks  map[string]bool
	last    time.Time   // when the last broadcast returned
	timer   func() bool // stops the pending timer; nil when none is set
	sending bool        // a broadcast is in flight
	stopped bool
}

// NewRunNotice returns a notice for the runs of env in project that sends at
// most one event per interval.
func NewRunNotice(l *Live, project, env string, every time.Duration) *RunNotice {
	send := func(data []byte) { l.Broadcast(project, "runs", data) }
	after := func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }
	return newRunNotice(send, env, every, time.Now, after)
}

func newRunNotice(send func([]byte), env string, every time.Duration, now func() time.Time, after func(time.Duration, func()) func() bool) *RunNotice {
	n := &RunNotice{send: send, env: env, every: every, now: now, after: after, blocks: map[string]bool{}}
	n.idle = sync.NewCond(&n.mu)
	return n
}

// Ran records that a run of block finished. It never blocks on the stream.
func (n *RunNotice) Ran(block string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped {
		return
	}
	n.blocks[block] = true
	n.scheduleLocked()
}

// scheduleLocked sets the timer for the blocks waiting, unless one is set or a
// broadcast is in flight (it schedules when it returns).
func (n *RunNotice) scheduleLocked() {
	if n.timer != nil || n.sending || n.stopped || len(n.blocks) == 0 {
		return
	}
	wait := max(0, n.every-n.now().Sub(n.last))
	n.timer = n.after(wait, n.flush)
}

// flush broadcasts the blocks waiting. It runs on the timer.
func (n *RunNotice) flush() {
	n.mu.Lock()
	n.timer = nil
	if n.stopped || n.sending || len(n.blocks) == 0 {
		n.mu.Unlock()
		return
	}
	blocks := make([]string, 0, len(n.blocks))
	for b := range n.blocks {
		blocks = append(blocks, b)
	}
	n.blocks = map[string]bool{}
	n.sending = true
	n.mu.Unlock()

	slices.Sort(blocks)
	if raw, err := json.Marshal(map[string]any{"blocks": blocks, "env": n.env}); err == nil {
		n.send(raw)
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	n.sending = false
	n.last = n.now()
	n.idle.Broadcast()
	n.scheduleLocked()
}

// Stop drops the pending event, ignores later runs and waits for a broadcast
// in flight: nothing is broadcast after Stop returns.
func (n *RunNotice) Stop() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stopped = true
	if n.timer != nil {
		n.timer()
		n.timer = nil
	}
	for n.sending {
		n.idle.Wait()
	}
}
