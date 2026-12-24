package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile/promote"
	"github.com/lawzava/schematic/runtime/egress"
)

// PromoteSource is the promotion service as the API sees it (M5.1).
// *promote.Service is one.
type PromoteSource interface {
	Status(ctx context.Context) (promote.Status, error)
	Plan(ctx context.Context) (promote.Plan, error)
	Confirm(ctx context.Context, planID string, confirmDestructive bool) (promote.Gen, error)
	// PlanRollback and ConfirmRollback roll prod back to an earlier generation
	// (M5.2): a new generation whose model equals it.
	PlanRollback(ctx context.Context, seq int64) (promote.Plan, error)
	ConfirmRollback(ctx context.Context, seq int64, planID string, confirmDestructive bool) (promote.Gen, error)
}

// EgressLog lists what prod sent: metadata only, newest first.
type EgressLog interface{ List() []egress.Meta }

// routePromote registers the promotion and generation endpoints.
func (s *server) routePromote(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/projects/{project}/promote", s.getPromote)
	mux.HandleFunc("POST /api/projects/{project}/promote/plan", s.postPromotePlan)
	mux.HandleFunc("POST /api/projects/{project}/promote/confirm", s.postPromoteConfirm)
	mux.HandleFunc("POST /api/projects/{project}/rollback/plan", s.postRollbackPlan)
	mux.HandleFunc("POST /api/projects/{project}/rollback/confirm", s.postRollbackConfirm)
	mux.HandleFunc("GET /api/projects/{project}/generations", s.listGenerations)
	if s.cfg.ProdEgress != nil {
		mux.HandleFunc("GET /api/projects/{project}/environments/prod/egress", s.getProdEgress)
	}
}

// promoteProject answers 404 unless the path names the project the promotion
// service serves.
func (s *server) promoteProject(w http.ResponseWriter, r *http.Request) bool {
	if r.PathValue("project") != s.cfg.DefaultProject {
		writeCoded(w, http.StatusNotFound, "not_found", "no prod environment for this project", nil)
		return false
	}
	return true
}

// getPromote reports what prod runs, what the last promotion did, and whether
// the draft head differs from prod.
func (s *server) getPromote(w http.ResponseWriter, r *http.Request) {
	if !s.promoteProject(w, r) {
		return
	}
	st, err := s.cfg.Promote.Status(r.Context())
	if err != nil {
		s.log.Error("promote status", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// postPromotePlan computes the readable plan for promoting the draft head. It
// changes nothing.
func (s *server) postPromotePlan(w http.ResponseWriter, r *http.Request) {
	if !s.promoteProject(w, r) {
		return
	}
	if s.promoteUpgradePlan(w, r) {
		return
	}
	plan, err := s.cfg.Promote.Plan(r.Context())
	switch {
	case errors.Is(err, promote.ErrBusy):
		writeCoded(w, http.StatusConflict, "busy", "a promotion is already running", nil)
	case err != nil:
		s.log.Error("promote plan", "err", err)
		writeCoded(w, http.StatusInternalServerError, "plan_failed", "cannot plan the promotion: "+err.Error(), nil)
	default:
		writeJSON(w, http.StatusOK, plan)
	}
}

// postPromoteConfirm approves one plan by its ID and applies it. The body is
// {"planId", "confirmDestructive", "actor"}. Only a user actor with a session
// may promote, as with the draft's destructive confirm. A plan with destructive
// steps also needs confirmDestructive true. The request answers when the apply
// is over: 200 with the generation when it applied, 500 apply_failed with the
// failed generation when it did not.
func (s *server) postPromoteConfirm(w http.ResponseWriter, r *http.Request) {
	s.confirmPromotion(w, r, false)
}

// postRollbackPlan computes the plan that rolls prod back to an earlier
// generation. The body is {"generation": n}. It changes nothing.
func (s *server) postRollbackPlan(w http.ResponseWriter, r *http.Request) {
	if !s.promoteProject(w, r) {
		return
	}
	var req struct {
		Generation int64 `json:"generation"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBodyBytes)).Decode(&req); err != nil || req.Generation < 1 {
		writeCoded(w, http.StatusBadRequest, "invalid", `a rollback plan needs {"generation": n}`, nil)
		return
	}
	plan, err := s.cfg.Promote.PlanRollback(r.Context(), req.Generation)
	if s.writeRollbackError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

// postRollbackConfirm approves one rollback plan by its ID and applies it. The
// body is {"generation", "planId", "confirmDestructive", "actor"} and the rules
// are those of the promote confirmation.
func (s *server) postRollbackConfirm(w http.ResponseWriter, r *http.Request) {
	s.confirmPromotion(w, r, true)
}

// writeRollbackError answers the errors only a rollback has, and a failed
// plan. It reports whether it wrote.
func (s *server) writeRollbackError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, promote.ErrBusy):
		writeCoded(w, http.StatusConflict, "busy", "a promotion is already running", nil)
	case errors.Is(err, promote.ErrNoGeneration):
		writeCoded(w, http.StatusNotFound, "not_found", "there is no such generation", nil)
	case errors.Is(err, promote.ErrNotRollbackable):
		writeCoded(w, http.StatusConflict, "not_rollbackable", err.Error(), nil)
	default:
		s.log.Error("rollback plan", "err", err)
		writeCoded(w, http.StatusInternalServerError, "plan_failed", "cannot plan the rollback: "+err.Error(), nil)
	}
	return true
}

// confirmPromotion is the shared body of the promote and rollback confirmations.
func (s *server) confirmPromotion(w http.ResponseWriter, r *http.Request, rollback bool) {
	if !s.promoteProject(w, r) {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", "cannot read body", nil)
		return
	}
	var req struct {
		PlanID             string      `json:"planId"`
		ConfirmDestructive bool        `json:"confirmDestructive"`
		Actor              model.Actor `json:"actor"`
		Generation         int64       `json:"generation"`
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&req); err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", "invalid confirmation: "+err.Error(), nil)
		return
	}
	switch req.Actor.Type {
	case model.ActorLLM, model.ActorSystem, model.ActorAgent:
		writeCoded(w, http.StatusForbidden, "forbidden_actor", "only the user actor can promote to prod", nil)
		return
	case model.ActorUser:
		if req.Actor.Session == "" {
			writeCoded(w, http.StatusBadRequest, "invalid", "a user actor needs a session", nil)
			return
		}
	default:
		writeCoded(w, http.StatusBadRequest, "invalid", "a promotion needs a user actor", nil)
		return
	}
	if req.PlanID == "" {
		writeCoded(w, http.StatusBadRequest, "invalid", "a promotion needs a planId", nil)
		return
	}
	if rollback && req.Generation < 1 {
		writeCoded(w, http.StatusBadRequest, "invalid", "a rollback needs the generation to roll back to", nil)
		return
	}
	var g promote.Gen
	if rollback {
		g, err = s.cfg.Promote.ConfirmRollback(r.Context(), req.Generation, req.PlanID, req.ConfirmDestructive)
	} else {
		g, err = s.cfg.Promote.Confirm(r.Context(), req.PlanID, req.ConfirmDestructive)
	}
	switch {
	case errors.Is(err, promote.ErrNoGeneration), errors.Is(err, promote.ErrNotRollbackable):
		s.writeRollbackError(w, err)
	case errors.Is(err, promote.ErrStale):
		extra := map[string]any{}
		var plan promote.Plan
		var perr error
		if rollback {
			plan, perr = s.cfg.Promote.PlanRollback(r.Context(), req.Generation)
		} else if promote.IsUpgradeID(req.PlanID) {
			if src, ok := s.cfg.Promote.(PromoteUpgradeSource); ok {
				var available bool
				plan, available, perr = src.PlanUpgrade(r.Context())
				if !available {
					plan = promote.Plan{}
				}
			}
		} else {
			plan, perr = s.cfg.Promote.Plan(r.Context())
		}
		if perr == nil && plan.ID != "" {
			extra["plan"] = plan
		}
		writeCoded(w, http.StatusConflict, "stale_plan", "that plan is no longer current; review the new plan", extra)
	case errors.Is(err, promote.ErrDestructiveUnconfirmed):
		writeCoded(w, http.StatusBadRequest, "destructive_unconfirmed", "the plan has destructive steps; confirm them explicitly", nil)
	case errors.Is(err, promote.ErrBusy):
		writeCoded(w, http.StatusConflict, "busy", "a promotion is already running", nil)
	case errors.Is(err, promote.ErrNotPromotable):
		writeCoded(w, http.StatusUnprocessableEntity, "not_promotable", "the model does not compile for prod; fix it first", nil)
	case err != nil:
		s.log.Error("promote confirm", "err", err)
		writeCoded(w, http.StatusInternalServerError, "promote_failed", "cannot promote: "+err.Error(), nil)
	default:
		st, _ := s.cfg.Promote.Status(r.Context())
		out := map[string]any{"generation": g, "status": st}
		if g.Status != string(model.GenerationApplied) {
			out["error"], out["code"] = g.Result, "apply_failed"
			writeJSON(w, http.StatusInternalServerError, out)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// listGenerations lists an environment's generations, newest first, without
// their models: ?env=prod (the default) or draft, ?limit=n.
func (s *server) listGenerations(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	env := r.URL.Query().Get("env")
	if env == "" {
		env = "prod"
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			writeCoded(w, http.StatusBadRequest, "invalid", "limit must be 1 to 200", nil)
			return
		}
		limit = n
	}
	list, err := s.cfg.Model.ListGenerations(r.Context(), p.ID, env, limit)
	if err != nil {
		s.writeModelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"env": env, "generations": list})
}

// getProdEgress lists what prod sent: time, source, destination host and status
// of each call. Prod keeps no capture inbox, so there is nothing more.
func (s *server) getProdEgress(w http.ResponseWriter, r *http.Request) {
	if !s.promoteProject(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"env": "prod", "calls": s.cfg.ProdEgress.List()})
}
