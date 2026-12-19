package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/lawzava/schematic/model"
)

// routeProject registers the model, timeline and live-sync endpoints.
func (s *server) routeProject(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/project", s.defaultProject)
	mux.HandleFunc("POST /api/projects/{project}/changes", s.postChange)
	mux.HandleFunc("GET /api/projects/{project}/snapshot", s.getSnapshot)
	mux.HandleFunc("GET /api/projects/{project}/timeline", s.getTimeline)
	mux.HandleFunc("GET /api/projects/{project}/events", s.events)
	if s.cfg.Plan != nil {
		mux.HandleFunc("GET /api/projects/{project}/plan", s.getPlan)
		mux.HandleFunc("POST /api/projects/{project}/plan/confirm", s.confirmPlan)
		s.routeUpgrade(mux)
	}
	if s.cfg.Promote != nil {
		s.routePromote(mux)
	}
}

// projectOr404 checks that the project in the path exists. It writes the
// error response and returns false when it does not.
func (s *server) projectOr404(w http.ResponseWriter, r *http.Request) (model.Project, bool) {
	p, err := s.cfg.Model.GetProject(r.Context(), r.PathValue("project"))
	if err != nil {
		s.writeModelError(w, err)
		return model.Project{}, false
	}
	return p, true
}

func (s *server) defaultProject(w http.ResponseWriter, r *http.Request) {
	if s.cfg.DefaultProject == "" {
		writeError(w, http.StatusNotFound, "no default project")
		return
	}
	p, err := s.cfg.Model.GetProject(r.Context(), s.cfg.DefaultProject)
	if err != nil {
		s.writeModelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": p.ID, "name": p.Name, "revision": p.HeadRevision})
}

// postChange applies a change. The body is a model.Change in its wire form
// ({"project","baseRevision","idempotencyKey","actor","rationale","ops"});
// "project" may be omitted. The actor comes from the body: the UI sends type
// "user" with its tab's session, agents arrive through MCP later.
func (s *server) postChange(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "body is too large")
			return
		}
		writeError(w, http.StatusBadRequest, "cannot read body")
		return
	}
	var ch model.Change
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&ch); err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", "invalid change: "+err.Error(), nil)
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeCoded(w, http.StatusBadRequest, "invalid", "invalid change: trailing data after the JSON value", nil)
		return
	}
	if ch.ProjectID != "" && ch.ProjectID != p.ID {
		writeCoded(w, http.StatusBadRequest, "invalid", "change project does not match the URL", nil)
		return
	}
	ch.ProjectID = p.ID
	// Provenance is the server's to assert. Over HTTP only the person at the
	// canvas writes, as a user with a session; the in-app LLM is server
	// internal and agents arrive through MCP, where the server sets the actor.
	switch ch.Actor.Type {
	case model.ActorLLM, model.ActorSystem, model.ActorAgent:
		writeCoded(w, http.StatusForbidden, "forbidden_actor", "the HTTP API accepts only the user actor", nil)
		return
	case model.ActorUser:
		if ch.Actor.Session == "" {
			writeCoded(w, http.StatusBadRequest, "invalid", "a user actor needs a session", nil)
			return
		}
	}

	res, err := s.cfg.Live.Apply(r.Context(), ch)
	if err != nil {
		s.writeModelError(w, err)
		return
	}
	out := map[string]any{"changeId": res.ChangeID, "revision": res.Revision, "replayed": res.Replayed, "ids": res.IDs}
	if res.Seq > 0 {
		out["seq"] = res.Seq
	}
	if res.Pending {
		// Committed in the model; the event is not recorded yet. Retry with
		// the same idempotency key to get seq.
		out["pending"] = true
	}
	writeJSON(w, http.StatusOK, out)
}

// writeCoded writes {"error", "code", ...extra} with the given status.
func writeCoded(w http.ResponseWriter, status int, code, msg string, extra map[string]any) {
	body := map[string]any{"error": msg, "code": code}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, status, body)
}

// writeModelError maps a model error to its status:
//
//	*ConflictError          409 conflict, with baseRevision, head, fields
//	ErrIdempotencyMismatch  409 idempotency_mismatch
//	ErrDuplicate            409 duplicate
//	*ProposalError          422 proposal, with the pinned fields and the change
//	ErrInvalid              400 invalid
//	ErrNotFound             404 not_found
func (s *server) writeModelError(w http.ResponseWriter, err error) {
	var ce *model.ConflictError
	var pe *model.ProposalError
	switch {
	case errors.As(err, &ce):
		writeCoded(w, http.StatusConflict, "conflict", ce.Error(), map[string]any{
			"baseRevision": ce.BaseRevision, "head": ce.Head, "fields": ce.Fields,
		})
	case errors.As(err, &pe):
		fields := pe.Fields
		if fields == nil {
			fields = []model.FieldRef{}
		}
		writeCoded(w, http.StatusUnprocessableEntity, "proposal", pe.Error(), map[string]any{
			"fields": fields, "change": pe.Change,
		})
	case errors.Is(err, ErrWritesPaused):
		writeCoded(w, http.StatusServiceUnavailable, "writes_paused", "a destructive draft change is being applied; retry shortly", nil)
	case errors.Is(err, ErrEventsBehind):
		s.log.Error("event log behind", "err", err)
		writeCoded(w, http.StatusServiceUnavailable, "events_unavailable", "the event log is catching up; retry shortly", nil)
	case errors.Is(err, model.ErrIdempotencyMismatch):
		writeCoded(w, http.StatusConflict, "idempotency_mismatch", err.Error(), nil)
	case errors.Is(err, model.ErrDuplicate):
		writeCoded(w, http.StatusConflict, "duplicate", err.Error(), nil)
	case errors.Is(err, model.ErrNotFound):
		writeCoded(w, http.StatusNotFound, "not_found", err.Error(), nil)
	case errors.Is(err, model.ErrInvalid):
		writeCoded(w, http.StatusBadRequest, "invalid", err.Error(), nil)
	default:
		s.log.Error("model", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

type noteView struct {
	ID        string      `json:"id"`
	Node      string      `json:"node"`
	Actor     model.Actor `json:"actor"`
	Body      string      `json:"body"`
	CreatedAt string      `json:"createdAt"`
	Resolved  bool        `json:"resolved"`
}

type snapshotView struct {
	Project  string                `json:"project"`
	Name     string                `json:"name"`
	Revision int64                 `json:"revision"`
	Seq      int64                 `json:"seq"`
	Nodes    []model.Node          `json:"nodes"`
	Edges    []model.Edge          `json:"edges"`
	Layout   []model.Layout        `json:"layout"`
	Ink      []model.Ink           `json:"ink"`
	Notes    map[string][]noteView `json:"notes"`
	// FieldSources is the provenance of config fields by owner (node or edge
	// ID): one row per path whose source is not the default. An owner with no
	// rows has an empty list.
	FieldSources map[string][]sourceView `json:"fieldSources"`
}

type sourceView struct {
	Path   string       `json:"path"`
	Source model.Source `json:"source"`
	// Rationale is why an LLM change set the field; empty for other sources.
	Rationale string `json:"rationale,omitempty"`
}

// getSnapshot returns the semantic model with layout, ink and notes, the head
// revision, and the event sequence the state corresponds to: open the event
// stream with Last-Event-ID set to seq to receive everything after it.
func (s *server) getSnapshot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("project")
	var view snapshotView
	err := s.cfg.Live.readConsistent(r.Context(), id, func(seq int64) error {
		ctx := r.Context()
		p, err := s.cfg.Model.GetProject(ctx, id)
		if err != nil {
			return err
		}
		snap, err := s.cfg.Model.Snapshot(ctx, id)
		if err != nil {
			return err
		}
		view = snapshotView{Project: id, Name: p.Name, Revision: snap.Revision, Seq: seq,
			Nodes: snap.Nodes, Edges: snap.Edges, Notes: map[string][]noteView{}}
		if view.Layout, err = s.cfg.Model.Layouts(ctx, id); err != nil {
			return err
		}
		if view.Ink, err = s.cfg.Model.Ink(ctx, id); err != nil {
			return err
		}
		view.FieldSources = map[string][]sourceView{}
		owners := make([]string, 0, len(snap.Nodes)+len(snap.Edges))
		for _, n := range snap.Nodes {
			owners = append(owners, n.ID)
		}
		for _, ed := range snap.Edges {
			owners = append(owners, ed.ID)
		}
		for _, owner := range owners {
			rows, err := s.cfg.Model.FieldSources(ctx, owner)
			if err != nil {
				return err
			}
			list := make([]sourceView, 0, len(rows))
			for _, r := range rows {
				list = append(list, sourceView{r.Path, r.Source, r.Rationale})
			}
			view.FieldSources[owner] = list
		}
		for _, n := range snap.Nodes {
			notes, err := s.cfg.Model.Notes(ctx, n.ID)
			if err != nil {
				return err
			}
			for _, nt := range notes {
				view.Notes[n.ID] = append(view.Notes[n.ID], noteView{nt.ID, nt.NodeID, nt.Actor, nt.Body, nt.CreatedAt, nt.Resolved})
			}
		}
		return nil
	})
	if err != nil {
		s.writeModelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// readConsistent runs fn while no write is in progress, with the event
// sequence that the model state it reads corresponds to.
//
// Guarantee: when it returns without error, every change of the project that
// the model holds has an event with a sequence at or below seq. If the event
// log is behind the model (a failed write not repaired yet) it catches up
// first, and returns ErrEventsBehind when it cannot.
func (l *Live) readConsistent(ctx context.Context, project string, fn func(seq int64) error) error {
	l.mu.RLock()
	if !l.behind[project] {
		defer l.mu.RUnlock()
		return fn(l.seq)
	}
	l.mu.RUnlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.behind[project] {
		if _, err := l.syncLocked(ctx, project); err != nil {
			return fmt.Errorf("%w: %v", ErrEventsBehind, err)
		}
	}
	return fn(l.seq)
}

type timelineItem struct {
	ID             int64           `json:"id"`
	Change         string          `json:"change"`
	Actor          model.Actor     `json:"actor"`
	Type           string          `json:"type"`
	Target         string          `json:"target,omitempty"`
	Args           json.RawMessage `json:"args,omitempty"`
	Rationale      string          `json:"rationale,omitempty"`
	BaseRevision   int64           `json:"baseRevision"`
	ResultRevision int64           `json:"resultRevision"`
	CreatedAt      string          `json:"createdAt"`
	Owner          string          `json:"owner,omitempty"`
}

const (
	defaultTimelinePage = 100
	maxTimelinePage     = 500
)

// getTimeline pages through the op log, oldest first. Query: after (op id,
// default 0), limit (default 100, at most 500). Response: items, next (the id
// to pass as after for the next page), more. Exclusive before mode returns
// the latest page (before=0) or an older page (before=<oldest returned id>).
func (s *server) getTimeline(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	after, limit := int64(0), defaultTimelinePage
	before, backwards := int64(0), r.URL.Query().Has("before")
	if backwards {
		n, err := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		if err != nil || n < 0 || r.URL.Query().Has("after") {
			writeCoded(w, http.StatusBadRequest, "invalid", "before must be non-negative and cannot accompany after", nil)
			return
		}
		before = n
	}
	if v := r.URL.Query().Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeCoded(w, http.StatusBadRequest, "invalid", "after must be a non-negative integer", nil)
			return
		}
		after = n
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeCoded(w, http.StatusBadRequest, "invalid", "limit must be a positive integer", nil)
			return
		}
		limit = min(n, maxTimelinePage)
	}
	var recs []model.OpRecord
	var err error
	if backwards {
		recs, err = s.cfg.Model.TimelineBefore(r.Context(), p.ID, before, limit+1)
	} else {
		recs, err = s.cfg.Model.Timeline(r.Context(), p.ID, after, limit+1)
	}
	if err != nil {
		s.writeModelError(w, err)
		return
	}
	more := len(recs) > limit
	if more {
		if backwards {
			recs = recs[1:]
		} else {
			recs = recs[:limit]
		}
	}
	items := make([]timelineItem, 0, len(recs))
	next := after
	for _, rec := range recs {
		var pl opPayload
		if err := json.Unmarshal(rec.Payload, &pl); err != nil {
			s.log.Error("timeline payload", "op", rec.ID, "err", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		items = append(items, timelineItem{rec.ID, rec.ChangeID, rec.Actor, rec.Type, pl.Target, pl.Args, pl.Rationale,
			rec.BaseRevision, rec.ResultRevision, rec.CreatedAt, pl.Owner})
		next = rec.ID
	}
	if backwards {
		next = before
		if len(recs) > 0 {
			next = recs[0].ID
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next": next, "more": more})
}

const writeTimeout = 10 * time.Second

// events is the SSE stream of one project. Every accepted change is an event
// named "change" whose id is the server-wide event sequence. Resume with the
// Last-Event-ID header (or ?after=<seq> for a first connection, for example
// the snapshot's seq). When the events after that id are no longer kept, or
// the id is unknown, the server sends one "resync" event whose id is the
// current sequence; the client refetches the snapshot. Without an id the
// stream starts at the present. Idle streams get a ": ping" comment.
func (s *server) events(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	live := s.cfg.Live
	select {
	case <-live.done:
		writeError(w, http.StatusServiceUnavailable, "shutting down")
		return
	default:
	}
	idText := r.Header.Get("Last-Event-ID")
	if idText == "" {
		idText = r.URL.Query().Get("after")
	}

	sub, cur := live.subscribe(p.ID)
	defer live.unsubscribe(sub)

	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{}) // the server's ReadTimeout is for requests, not for a stream
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	// no-transform and the buffering hint keep proxies from compressing or
	// holding the stream; this route never goes through the static handler.
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("X-Accel-Buffering", "no")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	send := func(format string, args ...any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send("retry: 3000\n\n") {
		return
	}

	sent := cur
	if idText != "" {
		after, err := strconv.ParseInt(idText, 10, 64)
		var evs []Event
		resync := err != nil || after < 0
		if !resync {
			if evs, resync, err = live.backlog(r.Context(), p.ID, after, cur); err != nil {
				s.log.Error("event backlog", "err", err)
				return
			}
		}
		if resync {
			if !send("id: %d\nevent: resync\ndata: {\"seq\":%d}\n\n", cur, cur) {
				return
			}
		} else {
			for _, ev := range evs {
				if !send("id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, ev.Data) {
					return
				}
			}
		}
	}

	tick := time.NewTicker(live.heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-live.done:
			return
		case ev, ok := <-sub.ch:
			if !ok {
				return // dropped as too slow; the client reconnects with Last-Event-ID
			}
			if ev.Seq == 0 { // ephemeral: no id, so Last-Event-ID stays put
				if !send("event: %s\ndata: %s\n\n", ev.Type, ev.Data) {
					return
				}
				continue
			}
			if ev.Seq <= sent {
				continue
			}
			if !send("id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, ev.Data) {
				return
			}
			sent = ev.Seq
		case <-tick.C:
			if !send(": ping\n\n") {
				return
			}
		}
	}
}
