package edgeform

import "encoding/json"

// Editor keeps the person's work on edge configs, one state per edge, so a
// draft, a save on its way or its answer never reaches another edge (review
// of #112, F1). Every save carries the edge ID and a generation; an answer
// for a state that was dropped and made again is ignored.
type Editor struct {
	edges map[string]*EdgeState
	gen   uint64
}

// EdgeState is one edge's form: the server config the draft began from (Base,
// read at BaseRev with the raw config BaseConfig), the draft the form shows,
// and the save in progress or its outcome.
type EdgeState struct {
	Base, Draft Draft
	BaseConfig  string
	BaseRev     int64
	Saving      bool
	AckRev      int64 // after a save: kept until a snapshot reaches it
	Err         string
	gen         uint64 // the request in flight
	reset       bool   // the next snapshot replaces base and draft

	// Now is the grant the server shows when it changed a shown field after
	// the draft's base while the draft was changed (Elsewhere): the form says
	// so and saves nothing until the person applies or discards the draft.
	Now       Draft
	NowConfig string
	NowRev    int64
	elsewhere bool
}

// Elsewhere reports that a shown grant field changed on the server under the
// person's changed draft.
func (s *EdgeState) Elsewhere() bool { return s.elsewhere }

// Dirty reports whether the draft differs from its base.
func (s *EdgeState) Dirty() bool {
	_, changed := s.Draft.Patch(s.Base)
	return changed
}

// Waiting reports whether an accepted save is not yet in the snapshot at rev.
func (s *EdgeState) Waiting(rev int64) bool { return s.AckRev > 0 && rev < s.AckRev }

// Request is one edge.configure save: the whole grant the edge's form shows
// (Draft.Grant), made against the revision its base was read at.
type Request struct {
	ID      string
	Patch   json.RawMessage
	BaseRev int64
	Gen     uint64
}

// Result is the server's answer to a Request.
type Result struct {
	OK    bool
	Rev   int64  // the revision the change made
	Err   string // the problem, in words, when not OK
	Stale bool   // a conflict: the form shows the server's settings again
}

// Sync brings the edge's state in line with its config in the snapshot at
// revision rev and returns it. A draft the person has not changed follows the
// server; a changed one keeps its base, so the server refuses its save when
// someone changed the same fields since. A save on its way, or accepted and
// not yet in a snapshot, keeps what the form shows.
func (e *Editor) Sync(id string, server Draft, cfg string, rev int64) *EdgeState {
	if e.edges == nil {
		e.edges = map[string]*EdgeState{}
	}
	st := e.edges[id]
	if st == nil {
		st = &EdgeState{}
		e.edges[id] = st
		st.follow(server, cfg, rev)
		return st
	}
	switch {
	case st.Saving, st.Waiting(rev):
	case st.AckRev > 0 || st.reset || !st.Dirty():
		st.follow(server, cfg, rev)
	default:
		// A changed draft keeps its base. When a field the form shows moved
		// on the server, the stale value must not stay on screen unnoticed.
		_, moved := server.Patch(st.Base)
		st.elsewhere = moved
		if moved {
			st.Now, st.NowConfig, st.NowRev = server, cfg, rev
		}
	}
	return st
}

func (st *EdgeState) follow(server Draft, cfg string, rev int64) {
	st.Base, st.Draft, st.BaseConfig, st.BaseRev = server, server.Clone(), cfg, rev
	st.AckRev, st.reset, st.elsewhere = 0, false, false
}

// ApplyMine keeps the person's draft over a grant changed elsewhere: its base
// becomes what the server has now, so a save replaces that, in full.
func (e *Editor) ApplyMine(id string) {
	if st := e.edges[id]; st != nil && st.elsewhere && !st.Saving {
		st.Base, st.BaseConfig, st.BaseRev = st.Now, st.NowConfig, st.NowRev
		st.elsewhere, st.Err = false, ""
	}
}

// DiscardMine drops the person's draft for the grant changed elsewhere.
func (e *Editor) DiscardMine(id string) {
	if st := e.edges[id]; st != nil && st.elsewhere && !st.Saving {
		st.follow(st.Now, st.NowConfig, st.NowRev)
		st.Err = ""
	}
}

// State returns the edge's state, or nil before its first Sync.
func (e *Editor) State(id string) *EdgeState { return e.edges[id] }

// Edit replaces the edge's draft with what its form now shows.
func (e *Editor) Edit(id string, d Draft) {
	if st := e.edges[id]; st != nil && !st.Saving {
		st.Draft, st.Err = d, ""
	}
}

// Save starts saving the edge's draft. It reports false when there is
// nothing to send or a save of the edge is already on its way.
func (e *Editor) Save(id string) (Request, bool) {
	st := e.edges[id]
	if st == nil || st.Saving || st.elsewhere || !st.Dirty() {
		return Request{}, false
	}
	e.gen++
	st.gen, st.Saving, st.Err = e.gen, true, ""
	// The whole shown grant, not only what changed: it claims every shown
	// field, so the server refuses it when any of them changed since BaseRev.
	return Request{ID: id, Patch: st.Draft.Grant(), BaseRev: st.BaseRev, Gen: e.gen}, true
}

// Done applies the answer to a save to the edge it was made for. An answer
// for an edge without state, or for an older request, changes nothing.
func (e *Editor) Done(req Request, res Result) {
	st := e.edges[req.ID]
	if st == nil || !st.Saving || st.gen != req.Gen {
		return
	}
	st.Saving = false
	switch {
	case res.OK && res.Rev > 0:
		st.AckRev = res.Rev
	case res.OK:
		st.reset = true
	default:
		st.Err = res.Err
		st.reset = res.Stale
	}
}

// Prune drops the state of every edge keep rejects, for edges that left the
// model.
func (e *Editor) Prune(keep func(id string) bool) {
	for id := range e.edges {
		if !keep(id) {
			delete(e.edges, id)
		}
	}
}
