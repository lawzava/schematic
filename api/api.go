// Package api is the HTTP surface: the JSON API and the static UI. It holds
// no state of its own; everything it needs arrives through Config.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/lawzava/schematic/feedback"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

// MaxBodyBytes is the largest request body the API reads.
const MaxBodyBytes = 10 << 20

// Config wires the handlers to their dependencies.
type Config struct {
	// Version is reported by /api/health.
	Version string
	// Feedback stores feedback bundles.
	Feedback feedback.Store
	// UI is the root of the static UI files: index.html, main.wasm,
	// wasm.js and optional precompressed .br/.gz siblings. May be nil.
	UI fs.FS
	// Logger receives server-side errors. Defaults to slog.Default().
	Logger *slog.Logger
	// Model is the model store behind the project endpoints. When nil those
	// endpoints are not served.
	Model *model.Store
	// Live is the event log; required when Model is set.
	Live *Live
	// DefaultProject is the project GET /api/project reports. Optional.
	DefaultProject string
	// Registry is the kind registry that GET /api/kinds publishes, for the
	// inspector's generated forms. It must be the registry that validates
	// Model. When nil the endpoint is not served.
	Registry *kinds.Registry
	// Plan serves GET /api/projects/{p}/plan and the confirmation endpoint
	// for the project it reports. When nil those endpoints are not served.
	Plan PlanSource
	// LLM wires the edit-time prompt loop: operator status, the prompt bar's
	// endpoint and proposals (M3.3). It needs Model, Live and Registry. When
	// nil those endpoints are not served.
	LLM *LLMConfig
	// Runs serves GET /api/projects/{p}/environments/draft/blocks/{b}/runs,
	// the recent draft runs of a logic block of DefaultProject (M4.2), and
	// GET /api/projects/{p}/environments/draft/runs/latest, the newest
	// outcome of every logic block; also without /environments/draft. When
	// nil the endpoints are not served.
	Runs RunSource
	// ProdRuns serves the same endpoints for /environments/prod. Optional;
	// it needs Runs.
	ProdRuns RunSource
	// Captures are the capture inboxes by environment: what draft would have
	// sent (email, outbound requests). The endpoints under
	// /api/projects/{p}/environments/{env}/captures serve them for
	// DefaultProject. When empty they are not served (M4.5).
	Captures map[string]CaptureSource
	// Promote serves the promotion endpoints under
	// /api/projects/{p}/promote and the generation list for DefaultProject
	// (M5.1). When nil they are not served.
	Promote PromoteSource
	// ProdEgress lists what prod sent (metadata only). Optional.
	ProdEgress EgressLog
	// DraftData serves the draft data refresh from prod for DefaultProject
	// (M5.4). When nil it is not served.
	DraftData DraftDataSource
	// Artifacts stores uploaded frontend zips for DefaultProject (issue
	// #64): POST /api/projects/{p}/artifacts. When nil it is not served.
	Artifacts ArtifactStore
}

type server struct {
	cfg    Config
	log    *slog.Logger
	assets *assets
	llm    *llmRuntime
}

// New returns the handler for the whole server.
func New(cfg Config) http.Handler {
	s := &server{cfg: cfg, log: cfg.Logger, assets: newAssets(cfg.UI)}
	if s.log == nil {
		s.log = slog.Default()
	}
	if cfg.Model != nil && cfg.Live == nil {
		panic("api: Config.Model needs Config.Live")
	}
	if cfg.LLM != nil && (cfg.Model == nil || cfg.Registry == nil) {
		panic("api: Config.LLM needs Config.Model and Config.Registry")
	}
	mux := http.NewServeMux()
	if cfg.Model != nil {
		s.routeProject(mux)
		s.routeEnv(mux)
	}
	if cfg.LLM != nil {
		s.llm = newLLMRuntime(cfg.LLM)
		s.routeLLM(mux)
	}
	if cfg.Registry != nil {
		mux.HandleFunc("GET /api/kinds", s.getKinds)
	}
	if cfg.Runs != nil {
		s.routeRuns(mux)
	}
	if len(cfg.Captures) > 0 {
		s.routeCaptures(mux)
	}
	if cfg.DraftData != nil {
		s.routeDraftData(mux)
	}
	if cfg.Artifacts != nil {
		s.routeArtifacts(mux)
	}
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("POST /api/feedback", s.createFeedback)
	mux.HandleFunc("GET /api/feedback", s.listFeedback)
	mux.HandleFunc("GET /api/feedback/{id}", s.getFeedback)
	mux.HandleFunc("GET /api/feedback/{id}/screenshot.png", s.getScreenshot)
	mux.HandleFunc("GET /api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	mux.Handle("GET /", s.assets)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.cfg.Version})
}

func (s *server) createFeedback(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > MaxBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "body is too large")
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
	var sub feedback.Submission
	if err := json.Unmarshal(body, &sub); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	b, err := s.cfg.Feedback.Save(r.Context(), sub)
	switch {
	case errors.Is(err, feedback.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		s.log.Error("save feedback", "err", err)
		writeError(w, http.StatusInternalServerError, "cannot store feedback")
	default:
		writeJSON(w, http.StatusCreated, map[string]string{"id": b.ID})
	}
}

func (s *server) listFeedback(w http.ResponseWriter, r *http.Request) {
	list, err := s.cfg.Feedback.List(r.Context())
	if err != nil {
		s.log.Error("list feedback", "err", err)
		writeError(w, http.StatusInternalServerError, "cannot list feedback")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *server) getFeedback(w http.ResponseWriter, r *http.Request) {
	b, err := s.cfg.Feedback.Get(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, feedback.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case err != nil:
		s.log.Error("get feedback", "err", err)
		writeError(w, http.StatusInternalServerError, "cannot read feedback")
	default:
		writeJSON(w, http.StatusOK, b)
	}
}

func (s *server) getScreenshot(w http.ResponseWriter, r *http.Request) {
	png, err := s.cfg.Feedback.Screenshot(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, feedback.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case err != nil:
		s.log.Error("get screenshot", "err", err)
		writeError(w, http.StatusInternalServerError, "cannot read screenshot")
	default:
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(png)
	}
}
