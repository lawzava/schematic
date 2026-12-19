package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/lawzava/schematic/api"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/feedback"
	"github.com/lawzava/schematic/internal/agentkit"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/runtime/egress"
)

const (
	// modelFile is the model store inside the data directory.
	modelFile = "schematic.db"
	// eventsFile is the live-sync event log (api.Live) inside the data directory.
	eventsFile = "events.db"
	// defaultProjectName names the project created on first start.
	defaultProjectName = "My system"
	// secretKeyFile is the 0600 key that encrypts environment secrets.
	secretKeyFile = "secret.key"
)

// runOptions are the seams the wiring leaves open for later tasks.
type runOptions struct {
	// validator checks node and edge configs; the kind registry by default.
	validator model.Validator
	registry  *kinds.Registry
	logger    *slog.Logger
	// draftDebounce is the draft loop's debounce; zero means loop.DefaultDebounce.
	draftDebounce time.Duration
	// environ supplies operator configuration and the prompt guard.
	environ func() []string
	// stack is the newest stack this binary defines; the zero value means
	// compile.Current(). Environments keep the stack they are pinned to.
	stack compile.Stack
}

func defaultRunOptions() runOptions {
	registry := kinds.New()
	return runOptions{validator: kinds.NewValidator(registry), registry: registry, logger: slog.Default(), environ: os.Environ}
}

// runOption changes runOptions.
type runOption func(*runOptions)

// withDraftDebounce sets how long the draft loop waits after the last change.
func withDraftDebounce(d time.Duration) runOption {
	return func(o *runOptions) { o.draftDebounce = d }
}

// withValidator plugs in the kind registry.
func withValidator(v model.Validator) runOption {
	return func(o *runOptions) { o.validator = v }
}

// app is the wired server: model store, event log, HTTP handler and the draft
// environment (loop, adapters, embedded Caddy on the apps address).
type app struct {
	handler http.Handler
	live    *api.Live
	store   *model.Store
	project string
	draft   *draft
	prod    *prod
	unlock  func() // releases the data directory lock
}

// newApp opens the stores under cfg.DataDir, creates the default project on
// first start and builds the handler. The caller closes it with close.
func newApp(ctx context.Context, cfg config, version string, ui fs.FS, opts runOptions) (_ *app, err error) {
	log := opts.logger
	if log == nil {
		log = slog.Default()
	}
	// The server holds its data directory for its lifetime, so a restore or
	// a second server cannot change the model under it (M5.6).
	unlock, err := lockDataDir(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			unlock()
		}
	}()
	fb, err := feedback.NewFileStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	// Environment secrets are encrypted with a per-install key that lives in
	// the data directory, created on first start (M4.6). Rotating it is out of
	// scope: a replaced key leaves the stored secrets unreadable until they are
	// set again.
	sealer, err := model.OpenKeyFile(filepath.Join(cfg.DataDir, secretKeyFile))
	if err != nil {
		return nil, err
	}
	store, err := model.Open(filepath.Join(cfg.DataDir, modelFile), model.WithValidator(opts.validator), model.WithSealer(sealer))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			store.Close()
		}
	}()
	projects, err := loadProjects(ctx, store, cfg.ProjectName)
	if err != nil {
		return nil, err
	}
	if (cfg.Hosted || cfg.Pilot != nil) && (len(projects) != 1 || projects[0].Name != cfg.ProjectName) {
		return nil, fmt.Errorf("workspace requires exactly one project matching -project-name in -data")
	}
	project := projects[0].ID
	ids := make([]string, len(projects))
	for i, p := range projects {
		ids[i] = p.ID
	}
	live, err := api.OpenLive(filepath.Join(cfg.DataDir, eventsFile), store, api.WithLiveLogger(log))
	if err != nil {
		return nil, err
	}
	// Publish anything the model committed that the event log never saw, for
	// every project.
	if err := live.Recover(ctx, ids...); err != nil {
		live.Close()
		return nil, err
	}
	registry := opts.registry
	if registry == nil {
		registry = kinds.New()
	}
	stack := opts.stack
	if stack.Version == "" {
		stack = compile.Current()
	}
	dr, err := newDraft(cfg, store, live, project, registry, stack, opts.draftDebounce, log)
	if err != nil {
		live.Close()
		return nil, err
	}
	pr, err := newProd(cfg, dr, store, live, project, registry, log)
	if err != nil {
		dr.close()
		live.Close()
		return nil, err
	}
	h := api.New(api.Config{
		Version: version, Feedback: fb, UI: ui, Logger: log,
		Model: store, Live: live, DefaultProject: project, Registry: registry,
		Plan: dr.loop, Runs: dr.logic, ProdRuns: pr.logic, Captures: map[string]api.CaptureSource{egress.DraftEnv: dr.captures}, Promote: pr.svc, ProdEgress: dr.ledger, DraftData: dr, LLM: llmConfig(cfg, opts.environ),
		// Zip uploads go to the editor listener only, never the apps one.
		Artifacts: dr.static,
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/links", appLinks(cfg, dr.edge))
	setup := agentkit.Setup{Mode: "local"}
	if cfg.Pilot != nil || cfg.Hosted {
		setup.Mode = "hosted"
	}
	mux.HandleFunc("GET /api/agents", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(setup)
	})
	mux.HandleFunc("/api/rows", editorRows(dr.dataAPI, pr.dataAPI))
	mux.HandleFunc("GET /api/ready", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !pr.isReady() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/mcp", api.NewMCP(api.MCPConfig{
		Model: store, Live: live, Registry: registry, DefaultProject: project,
		Version: version, Logger: log,
	}))
	mux.Handle("/", h)
	dr.hist.start()
	return &app{handler: mux, live: live, store: store, project: project, draft: dr, prod: pr, unlock: unlock}, nil
}

func (a *app) close() {
	a.prod.close()
	a.draft.close()
	a.draft.hist.close() // after both environments: nothing enqueues any more
	a.live.Close()
	a.store.Close()
	a.unlock()
}

// listProjects returns every project, creating the default one on first
// start. The default project is the first one created, so start-up stays
// deterministic: it is listed first.
func listProjects(ctx context.Context, store *model.Store) ([]model.Project, error) {
	return loadProjects(ctx, store, defaultProjectName)
}

func loadProjects(ctx context.Context, store *model.Store, name string) ([]model.Project, error) {
	ps, err := store.ListProjects(ctx)
	if err != nil || len(ps) > 0 {
		return ps, err
	}
	if name == "" {
		name = defaultProjectName
	}
	p, err := store.CreateProject(ctx, name)
	if err != nil {
		return nil, err
	}
	return []model.Project{p}, nil
}
