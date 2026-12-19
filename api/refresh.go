package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/lawzava/schematic/model"
)

// DraftDataSource refreshes the draft's app data from prod (M5.4,
// docs/block-catalog-and-model.md section 8: env.refreshDraftData()). When
// Config.DraftData is set, GET and POST
// /api/projects/{p}/environments/draft/refresh exist for DefaultProject.
type DraftDataSource interface {
	// ProdGeneration is the generation prod runs; ok is false before the
	// first promote.
	ProdGeneration(ctx context.Context) (seq int64, ok bool, err error)
	// RefreshDraftData replaces the draft data with a copy of prod, which must
	// still run generation seq, and re-plans the draft on top of it. It
	// returns ErrNoProdData, ErrRefreshStale or ErrRefreshBusy for the cases
	// the user can act on.
	RefreshDraftData(ctx context.Context, seq int64) error
}

var (
	// ErrNoProdData: prod has no data before its first promote.
	ErrNoProdData = errors.New("api: prod has no data yet")
	// ErrRefreshStale: prod runs another generation than the one confirmed,
	// or moved to one during the copy.
	ErrRefreshStale = errors.New("api: prod moved to another generation")
	// ErrRefreshBusy: a promotion or another refresh is running.
	ErrRefreshBusy = errors.New("api: a promotion or a refresh is running")
)

// noProdDataText is the refusal before the first promote.
const noProdDataText = "Promote first; draft data starts empty."

// DraftRefresh is what a draft data refresh would do, in words.
type DraftRefresh struct {
	// Available is false before the first promote; Text then says why.
	Available  bool   `json:"available"`
	Generation int64  `json:"generation,omitempty"`
	Title      string `json:"title"`
	Text       string `json:"text"`
	// Notes say what is kept and what happens next.
	Notes []string `json:"notes"`
}

// draftRefresh words the refresh from prod's generation.
func draftRefresh(seq int64, ok bool) DraftRefresh {
	r := DraftRefresh{Title: "Refresh draft data from prod", Notes: []string{}}
	if !ok {
		r.Text = noProdDataText
		return r
	}
	r.Available, r.Generation = true, seq
	r.Text = fmt.Sprintf("Replaces draft data with a copy of prod generation %d; draft changes to data are lost.", seq)
	r.Notes = []string{
		"Draft users are kept: users are not copied, so rows that prod users own belong to no draft user.",
		"Prod values and secrets are never copied; the draft keeps its own.",
		"Prod is not changed.",
		"The draft then applies its own schema changes on top of the copy. A step that removes data waits for your confirmation.",
	}
	return r
}

func (s *server) routeDraftData(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/projects/{project}/environments/draft/refresh", s.getDraftRefresh)
	mux.HandleFunc("POST /api/projects/{project}/environments/draft/refresh", s.postDraftRefresh)
}

func (s *server) draftDataProject(w http.ResponseWriter, r *http.Request) bool {
	if r.PathValue("project") != s.cfg.DefaultProject {
		writeCoded(w, http.StatusNotFound, "not_found", "no draft environment for this project", nil)
		return false
	}
	return true
}

func (s *server) refreshPreview(ctx context.Context) (DraftRefresh, error) {
	seq, ok, err := s.cfg.DraftData.ProdGeneration(ctx)
	if err != nil {
		return DraftRefresh{}, err
	}
	return draftRefresh(seq, ok), nil
}

// getDraftRefresh says what a refresh would do. It changes nothing.
func (s *server) getDraftRefresh(w http.ResponseWriter, r *http.Request) {
	if !s.draftDataProject(w, r) {
		return
	}
	p, err := s.refreshPreview(r.Context())
	if err != nil {
		s.log.Error("draft refresh preview", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// postDraftRefresh replaces the draft data with a copy of prod. The body is
// {"actor", "generation", "confirm": true}: only a user actor with a session
// may refresh, confirm must be true (draft data is lost), and generation is
// the one the preview named; another one answers 409 stale_refresh with the
// current preview. The answer is {"generation", "plan"}, the draft plan status
// after the re-plan.
func (s *server) postDraftRefresh(w http.ResponseWriter, r *http.Request) {
	if !s.draftDataProject(w, r) {
		return
	}
	var req struct {
		Actor      model.Actor `json:"actor"`
		Generation int64       `json:"generation"`
		Confirm    bool        `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBodyBytes)).Decode(&req); err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", "invalid request: "+err.Error(), nil)
		return
	}
	switch req.Actor.Type {
	case model.ActorLLM, model.ActorSystem, model.ActorAgent:
		writeCoded(w, http.StatusForbidden, "forbidden_actor", "only the user actor can refresh draft data", nil)
		return
	case model.ActorUser:
		if req.Actor.Session == "" {
			writeCoded(w, http.StatusBadRequest, "invalid", "a user actor needs a session", nil)
			return
		}
	default:
		writeCoded(w, http.StatusBadRequest, "invalid", "a refresh needs a user actor", nil)
		return
	}
	if !req.Confirm || req.Generation < 1 {
		writeCoded(w, http.StatusBadRequest, "invalid", `a refresh needs {"confirm": true, "generation": n}: draft changes to data are lost`, nil)
		return
	}
	switch err := s.cfg.DraftData.RefreshDraftData(r.Context(), req.Generation); {
	case errors.Is(err, ErrNoProdData):
		writeCoded(w, http.StatusConflict, "no_prod_data", noProdDataText, nil)
	case errors.Is(err, ErrRefreshStale):
		extra := map[string]any{}
		if p, perr := s.refreshPreview(r.Context()); perr == nil {
			extra["refresh"] = p
		}
		writeCoded(w, http.StatusConflict, "stale_refresh", "prod changed since you reviewed the refresh; review it again", extra)
	case errors.Is(err, ErrRefreshBusy):
		writeCoded(w, http.StatusConflict, "busy", "a promotion or a refresh is running; try again when it is done", nil)
	case err != nil:
		s.log.Error("draft refresh", "err", err)
		writeCoded(w, http.StatusInternalServerError, "refresh_failed", "cannot refresh draft data: "+err.Error(), nil)
	default:
		out := map[string]any{"generation": req.Generation}
		if s.cfg.Plan != nil {
			out["plan"] = s.cfg.Plan.Status()
		}
		writeJSON(w, http.StatusOK, out)
	}
}
