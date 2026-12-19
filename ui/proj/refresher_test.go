package proj

import (
	"strings"
	"testing"
)

// sim drives a Refresher against a fake server whose head sequence is srv.
// At most one fetch is outstanding, as in the browser code.
type sim struct {
	t     *testing.T
	r     Refresher
	srv   int64
	fetch *simFetch
	shown int64 // sequence of the last snapshot the canvas applied
	log   []string
}

type simFetch struct {
	gen    int64
	served bool
	snap   int64
}

func (s *sim) note(f string) { s.log = append(s.log, f) }

func (s *sim) started() { s.fetch = &simFetch{gen: s.r.Gen()} }

func (s *sim) event(seq int64) {
	s.note("ev")
	if s.r.Event(seq, false) {
		s.started()
	}
}

func (s *sim) resync(seq int64) {
	s.note("rs")
	if s.r.Event(seq, true) {
		s.started()
	}
}

// serve reads the snapshot at the server's current head, as the server does
// between receiving the request and answering it.
func (s *sim) serve() {
	s.note("sv")
	if s.fetch != nil && !s.fetch.served {
		s.fetch.served, s.fetch.snap = true, s.srv
	}
}

// done delivers the outstanding fetch's answer.
func (s *sim) done() {
	s.note("dn")
	f := s.fetch
	if f == nil {
		return
	}
	s.serve()
	s.fetch = nil
	apply, again := s.r.Fetched(f.snap, f.gen)
	if apply {
		if f.gen != s.r.Gen() {
			s.t.Fatalf("%s: a snapshot of generation %d was applied in generation %d", s.trace(), f.gen, s.r.Gen())
		}
		s.shown = f.snap
	}
	if again {
		s.started()
	}
}

func (s *sim) trace() string { return strings.Join(s.log, " ") }

// drain completes fetches until none is left.
func (s *sim) drain() {
	for i := 0; s.fetch != nil; i++ {
		if i > 20 {
			s.t.Fatalf("%s: fetches never settle", s.trace())
		}
		s.done()
	}
}

// resetBase is the sequence the replaced log restarts at.
const resetBase = 2

// step is one action of a script.
type step byte

const (
	evNew  step = 'E' // the server publishes a new event and the canvas hears of it
	reset  step = 'R' // the log is replaced: head drops to resetBase, resync arrives
	srvDo  step = 'S' // the outstanding fetch is served (reads the head)
	finish step = 'D' // the outstanding fetch's answer arrives
)

func run(t *testing.T, script string) *sim {
	s := &sim{t: t}
	for _, c := range script {
		switch step(c) {
		case evNew:
			s.srv++
			s.event(s.srv)
		case reset:
			s.srv = resetBase
			s.resync(resetBase)
		case srvDo:
			s.serve()
		case finish:
			s.done()
		default:
			t.Fatalf("bad step %q", c)
		}
	}
	s.drain()
	return s
}

func check(t *testing.T, s *sim, script string) {
	t.Helper()
	if s.r.Applied() != s.srv || s.shown != s.srv {
		t.Fatalf("script %q (%s): applied %d, shown %d, want the head %d", script, s.trace(), s.r.Applied(), s.shown, s.srv)
	}
}

func TestRefresherInterleavings(t *testing.T) {
	cases := map[string]string{
		"plain event":                     "ED",
		"events during a fetch":           "ESEED",
		"event after the serve":           "ESED",
		"resync alone":                    "ER",
		"stale fetch done after resync":   "EDEDESRD",
		"repro: event after reset base":   "EEDEDESRED",
		"stale served before the reset":   "EDEDESRSED",
		"stale done before reset events":  "EDEDESRDED",
		"reset then events then stale":    "EDEDERESDD",
		"two resets":                      "EDEDESRRED",
		"reset while idle then event":     "EDEDRE",
		"event, reset, event, done":       "EDEDEREDSD",
		"events after reset before serve": "EDEDESREESD",
	}
	for name, script := range cases {
		t.Run(name, func(t *testing.T) { check(t, run(t, script), script) })
	}
}

// Every sequence of up to seven actions ends with the canvas on the head.
func TestRefresherEveryInterleavingReachesTheHead(t *testing.T) {
	actions := []byte{byte(evNew), byte(reset), byte(srvDo), byte(finish)}
	var gen func(prefix []byte, n int)
	count := 0
	gen = func(prefix []byte, n int) {
		if len(prefix) > 0 {
			script := string(prefix)
			s := run(t, script)
			check(t, s, script)
			count++
		}
		if n == 0 {
			return
		}
		for _, a := range actions {
			gen(append(prefix[:len(prefix):len(prefix)], a), n-1)
		}
	}
	gen(nil, 7)
	if count < 10000 {
		t.Fatalf("only %d scripts ran", count)
	}
}

func TestRefresherReproStaleFetchRestoresOldApplied(t *testing.T) {
	var r Refresher
	// applied 10.
	r.Event(10, false)
	g0 := r.Gen()
	apply, again := r.Fetched(10, g0)
	if !apply || again {
		t.Fatalf("setup: %v %v", apply, again)
	}
	// A fetch for 11 is in flight, then a resync to 2 arrives.
	if !r.Event(11, false) {
		t.Fatal("11 must start a fetch")
	}
	staleGen := r.Gen()
	if r.Event(2, true) {
		t.Fatal("one fetch at a time")
	}
	// Event 5 arrives: above the new base, below the old applied.
	r.Event(5, false)
	// The stale fetch (snapshot 11) returns: it must not move applied.
	apply, again = r.Fetched(11, staleGen)
	if apply || !again {
		t.Fatalf("stale fetch: apply=%v again=%v, want dropped and refetched", apply, again)
	}
	if r.Applied() != 0 {
		t.Fatalf("applied = %d after a stale snapshot", r.Applied())
	}
	// The forced fetch sees snapshot 2 (event 5 not in it yet).
	apply, again = r.Fetched(2, r.Gen())
	if !apply || !again {
		t.Fatalf("snapshot 2: apply=%v again=%v, want applied and another fetch for event 5", apply, again)
	}
	apply, again = r.Fetched(5, r.Gen())
	if !apply || again || r.Applied() != 5 {
		t.Fatalf("snapshot 5: apply=%v again=%v applied=%d", apply, again, r.Applied())
	}
}

func TestRefresherIgnoresEventsAlreadyInSnapshot(t *testing.T) {
	var r Refresher
	r.Event(3, false)
	r.Fetched(8, r.Gen())
	if r.Event(8, false) || r.Event(7, false) {
		t.Fatal("events at or below the applied seq are already in the snapshot")
	}
	if !r.Event(9, false) {
		t.Fatal("a newer event must fetch")
	}
}

func TestRefresherSnapshotCoversQueuedEvent(t *testing.T) {
	var r Refresher
	r.Event(1, false)
	r.Event(2, false) // queued while the fetch is in flight
	if _, again := r.Fetched(4, r.Gen()); again {
		t.Fatal("the snapshot (seq 4) already includes event 2")
	}
}
