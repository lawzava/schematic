package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile/loop"
)

// PlanSource is the draft loop as the API sees it: the per-block plan status
// and the confirmation of the destructive plan that waits.
type PlanSource interface {
	Status() loop.Status
	Confirm(ctx context.Context, planID string) error
}

// planProject answers 404 unless the path names the project the draft loop
// serves.
func (s *server) planProject(w http.ResponseWriter, r *http.Request) (loop.Status, bool) {
	st := s.cfg.Plan.Status()
	if r.PathValue("project") != st.Project {
		writeCoded(w, http.StatusNotFound, "not_found", "no draft plan for this project", nil)
		return st, false
	}
	return st, true
}

// getPlan returns the draft plan status: the overall state, the status of each
// block, and for a waiting plan its id and destructive steps.
func (s *server) getPlan(w http.ResponseWriter, r *http.Request) {
	if st, ok := s.planProject(w, r); ok {
		writeJSON(w, http.StatusOK, st)
	}
}

// confirmPlan approves the waiting destructive plan. The body is
// {"planId", "actor"}; only a user actor with a session may confirm, as with
// changes. A plan id that is not the waiting one answers 409 stale_plan.
func (s *server) confirmPlan(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.planProject(w, r); !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", "cannot read body", nil)
		return
	}
	var req struct {
		PlanID string      `json:"planId"`
		Actor  model.Actor `json:"actor"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&req); err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", "invalid confirmation: "+err.Error(), nil)
		return
	}
	switch req.Actor.Type {
	case model.ActorLLM, model.ActorSystem, model.ActorAgent:
		writeCoded(w, http.StatusForbidden, "forbidden_actor", "only the user actor can confirm destructive changes", nil)
		return
	case model.ActorUser:
		if req.Actor.Session == "" {
			writeCoded(w, http.StatusBadRequest, "invalid", "a user actor needs a session", nil)
			return
		}
	default:
		writeCoded(w, http.StatusBadRequest, "invalid", "a confirmation needs a user actor", nil)
		return
	}
	if req.PlanID == "" {
		writeCoded(w, http.StatusBadRequest, "invalid", "a confirmation needs a planId", nil)
		return
	}
	switch err := s.cfg.Plan.Confirm(r.Context(), req.PlanID); {
	case errors.Is(err, loop.ErrStale):
		writeCoded(w, http.StatusConflict, "stale_plan", "that plan is no longer waiting; review the current plan", map[string]any{"plan": s.cfg.Plan.Status()})
	case err != nil:
		s.log.Error("confirm plan", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, s.cfg.Plan.Status())
	}
}
