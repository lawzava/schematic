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
	"github.com/lawzava/schematic/reconcile/promote"
)

// UpgradeSource is implemented by a plan source that pins the draft's stack
// version (*loop.Loop does, M5.3). When Config.Plan implements it, the stack
// upgrade endpoints exist.
type UpgradeSource interface {
	UpgradePlan(ctx context.Context) (loop.UpgradePlan, error)
	Upgrade(ctx context.Context) error
}

// PromoteUpgradeSource is implemented by a promote source that pins prod's
// stack version (*promote.Service does). POST .../promote/plan with
// {"upgrade":true} then returns the upgrade plan, which promote/confirm
// approves like any plan.
type PromoteUpgradeSource interface {
	PlanUpgrade(ctx context.Context) (promote.Plan, bool, error)
}

// routeUpgrade registers the draft stack upgrade endpoints.
func (s *server) routeUpgrade(mux *http.ServeMux) {
	if _, ok := s.cfg.Plan.(UpgradeSource); ok {
		mux.HandleFunc("GET /api/projects/{project}/plan/upgrade", s.getDraftUpgrade)
		mux.HandleFunc("POST /api/projects/{project}/plan/upgrade", s.postDraftUpgrade)
	}
}

// getDraftUpgrade returns the plan of moving the draft to the binary's newest
// stack. "available" is false when the draft runs it already. It changes
// nothing.
func (s *server) getDraftUpgrade(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.planProject(w, r); !ok {
		return
	}
	plan, err := s.cfg.Plan.(UpgradeSource).UpgradePlan(r.Context())
	if err != nil {
		s.log.Error("draft upgrade plan", "err", err)
		writeCoded(w, http.StatusInternalServerError, "plan_failed", "cannot plan the stack upgrade: "+err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

// postDraftUpgrade moves the draft to the newest stack. The body is
// {"actor"}; only a user actor with a session may upgrade, as with promotes.
// The answer is the draft plan status after the pass.
func (s *server) postDraftUpgrade(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.planProject(w, r); !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", "cannot read body", nil)
		return
	}
	var req struct {
		Actor model.Actor `json:"actor"`
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&req); err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", "invalid request: "+err.Error(), nil)
		return
	}
	switch req.Actor.Type {
	case model.ActorLLM, model.ActorSystem, model.ActorAgent:
		writeCoded(w, http.StatusForbidden, "forbidden_actor", "only the user actor can upgrade the stack", nil)
		return
	case model.ActorUser:
		if req.Actor.Session == "" {
			writeCoded(w, http.StatusBadRequest, "invalid", "a user actor needs a session", nil)
			return
		}
	default:
		writeCoded(w, http.StatusBadRequest, "invalid", "a stack upgrade needs a user actor", nil)
		return
	}
	switch err := s.cfg.Plan.(UpgradeSource).Upgrade(r.Context()); {
	case errors.Is(err, loop.ErrNoUpgrade):
		writeCoded(w, http.StatusConflict, "no_upgrade", "the draft already runs the newest stack", nil)
	case err != nil:
		s.log.Error("draft upgrade", "err", err)
		writeCoded(w, http.StatusInternalServerError, "upgrade_failed", "cannot upgrade the stack: "+err.Error(), nil)
	default:
		writeJSON(w, http.StatusOK, s.cfg.Plan.Status())
	}
}

// wantsUpgrade reports whether a promote plan request asks for the stack
// upgrade plan. An empty or unreadable body asks for the ordinary plan.
func wantsUpgrade(w http.ResponseWriter, r *http.Request) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil || len(body) == 0 {
		return false
	}
	var req struct {
		Upgrade bool `json:"upgrade"`
	}
	return json.Unmarshal(body, &req) == nil && req.Upgrade
}

// promoteUpgradePlan answers a promote plan request for the upgrade plan, and
// reports whether it did.
func (s *server) promoteUpgradePlan(w http.ResponseWriter, r *http.Request) bool {
	if !wantsUpgrade(w, r) {
		return false
	}
	src, ok := s.cfg.Promote.(PromoteUpgradeSource)
	if !ok {
		writeCoded(w, http.StatusConflict, "no_upgrade", "this server pins no stack version", nil)
		return true
	}
	plan, available, err := src.PlanUpgrade(r.Context())
	switch {
	case errors.Is(err, promote.ErrBusy):
		writeCoded(w, http.StatusConflict, "busy", "a promotion is already running", nil)
	case err != nil:
		s.log.Error("promote upgrade plan", "err", err)
		writeCoded(w, http.StatusInternalServerError, "plan_failed", "cannot plan the stack upgrade: "+err.Error(), nil)
	case !available:
		writeCoded(w, http.StatusConflict, "no_upgrade", "prod already runs the newest stack", nil)
	default:
		writeJSON(w, http.StatusOK, plan)
	}
	return true
}
