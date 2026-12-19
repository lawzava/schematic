package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lawzava/schematic/api"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile"
	"github.com/lawzava/schematic/reconcile/caddy"
	"github.com/lawzava/schematic/reconcile/cron"
	"github.com/lawzava/schematic/reconcile/promote"
	"github.com/lawzava/schematic/reconcile/sqlite"
	appruntime "github.com/lawzava/schematic/runtime"
	"github.com/lawzava/schematic/runtime/auth"
	"github.com/lawzava/schematic/runtime/egress"
	"github.com/lawzava/schematic/runtime/logic"
)

// prod is the prod environment of the default project (M5.1): its own SQLite
// file, users, Data API, logic executor and schedules, on the same adapters,
// code engine, egress and embedded Caddy as the draft. Nothing applies to it
// on its own: the promotion service applies a plan the user confirmed.
type prod struct {
	d       *draft
	log     *slog.Logger
	svc     *promote.Service
	dataAPI *appruntime.DataAPI
	logic   *logic.Executor
	// runNotice tells the event stream that prod runs finished. The records
	// stay in memory, like the draft's: 100 per block, gone on restart.
	runNotice *api.RunNotice
	cron      *cron.Adapter
	auth      *auth.Service
	// ready is closed when the start-up restore of the current generation
	// has finished; restoreErr says how it went.
	ready         chan struct{}
	restoreErr    error
	cancelRestore context.CancelFunc
	published     atomic.Bool // a successful publication can recover a failed restore

	mu sync.Mutex // serializes publish
}

// prodMail is the prod mail transport, or nil when none is configured.
func prodMail(cfg config) egress.MailSender {
	if cfg.ProdSMTP == "" {
		return nil
	}
	return &egress.SMTP{Addr: cfg.ProdSMTP, Username: cfg.ProdSMTPUser}
}

// genRecords keeps the prod generations in the model store.
type genRecords struct {
	store   *model.Store
	project string
}

func toGen(g model.Generation) promote.Gen {
	return promote.Gen{
		ID: g.ID, Seq: g.Seq, Revision: g.Revision, Hash: g.SemanticHash, StackVersion: g.StackVersion,
		Status: string(g.Status), Result: g.Result, CreatedAt: g.CreatedAt, AppliedAt: g.AppliedAt, SnapshotRef: g.SnapshotRef,
	}
}

func (r genRecords) SetSnapshot(ctx context.Context, id int64, ref string) error {
	return r.store.SetGenerationSnapshot(ctx, id, ref)
}

func (r genRecords) Get(ctx context.Context, seq int64) (promote.Gen, json.RawMessage, bool, error) {
	g, err := r.store.GetGeneration(ctx, r.project, envProd, seq)
	if errors.Is(err, model.ErrNotFound) {
		return promote.Gen{}, nil, false, nil
	}
	if err != nil {
		return promote.Gen{}, nil, false, err
	}
	return toGen(g), g.Model, true, nil
}

// prodSnapshots takes the pre-promote snapshots of prod's app databases
// (M5.2): consistent copies under the SQLite adapter's data directory.
type prodSnapshots struct{ sq *sqlite.Adapter }

func (p prodSnapshots) Snapshot(ctx context.Context, label string) (string, error) {
	return p.sq.Snapshot(ctx, envProd, label)
}

func (p prodSnapshots) Prune(_ context.Context, keep int, protect []string) (promote.SnapshotUse, error) {
	u, err := p.sq.PruneSnapshots(envProd, keep, protect...)
	return promote.SnapshotUse{Count: u.Count, Bytes: u.Bytes, Removed: u.Removed, Keep: u.Keep}, err
}

func (r genRecords) Begin(ctx context.Context, n promote.NewGen) (promote.Gen, error) {
	g, err := r.store.CreateGeneration(ctx, model.NewGeneration{
		ProjectID: r.project, Env: envProd, Revision: n.Revision, SemanticHash: n.Hash, Model: n.Model,
		StackVersion: n.StackVersion, Plan: n.Plan, Status: model.GenerationApplying,
	})
	if err != nil {
		return promote.Gen{}, err
	}
	return toGen(g), nil
}

func (r genRecords) Finish(ctx context.Context, id int64, applied bool, result string) error {
	status := model.GenerationFailed
	if applied {
		status = model.GenerationApplied
	}
	return r.store.FinishGeneration(ctx, id, status, result)
}

func (r genRecords) Next(ctx context.Context) (int64, error) {
	list, err := r.store.ListGenerations(ctx, r.project, envProd, 1)
	if err != nil || len(list) == 0 {
		return 1, err
	}
	return list[0].Seq + 1, nil
}

func (r genRecords) Current(ctx context.Context) (promote.Gen, json.RawMessage, bool, error) {
	g, ok, err := r.store.CurrentGeneration(ctx, r.project, envProd)
	if err != nil || !ok {
		return promote.Gen{}, nil, false, err
	}
	return toGen(g), g.Model, true, nil
}

// newProd builds the prod environment next to the draft and starts restoring
// the generation the prod pointer names, if any.
func newProd(cfg config, d *draft, store *model.Store, live *api.Live, project string, registry *kinds.Registry, log *slog.Logger) (_ *prod, err error) {
	p := &prod{d: d, log: log}
	p.dataAPI = appruntime.HandlerFor(envProd, nil, nil, d.files.Open)
	p.runNotice = api.NewRunNotice(live, project, envProd, runNoticeEvery)
	p.logic = logic.New(logic.Config{
		Data: p.dataAPI, Env: envProd, Logger: log, Code: d.code, Egress: d.egress,
		Credentials: envCredentials{store: store, project: project},
		OnRun:       func(r logic.Run) { p.runNotice.Ran(r.Block) },
	})
	defer func() {
		if err != nil {
			p.runNotice.Stop()
		}
	}()
	p.cron, err = cron.New(cron.Options{Env: envProd, Fire: p.logic.Fire, Logger: log})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = p.cron.Close()
		}
	}()
	p.auth, err = auth.New(auth.Config{Dir: filepath.Join(cfg.DataDir, authDir), Env: envProd, Logger: log})
	if err != nil {
		return nil, err
	}
	p.dataAPI.SetSessions(p.auth)
	// The prod adapters are the draft's, asked about the prod environment; the
	// schedules are the prod scheduler's own. Same order as the draft.
	adapters := []reconcile.Adapter{d.static, d.sqlite, p.cron}
	p.svc, err = promote.New(promote.Config{
		Project: project,
		Head: func(ctx context.Context) (promote.Head, error) {
			s, err := store.Snapshot(ctx, project)
			if err != nil {
				return promote.Head{}, err
			}
			raw, err := s.CanonicalJSON()
			if err != nil {
				return promote.Head{}, err
			}
			return promote.Head{Snapshot: toCompileSnapshot(s, registry), Hash: s.Hash(), Model: raw}, nil
		},
		Decode: func(raw json.RawMessage, revision int64) (compile.Snapshot, error) {
			var s model.Snapshot
			if err := json.Unmarshal(raw, &s); err != nil {
				return compile.Snapshot{}, err
			}
			s.ProjectID, s.Revision = project, revision
			return toCompileSnapshot(&s, registry), nil
		},
		Stack:    d.stack,
		EnvView:  compile.EnvView{Values: map[string]string{configKeyDataAPI: ""}},
		Adapters: adapters,
		Publish:  p.publish,
		Records:  historyRecords{genRecords: genRecords{store: store, project: project}, hist: d.hist},
		// Prod never gets a code step that does not build (issue #126).
		Check: codeProblems(d.code),
		// Every promote and rollback snapshots prod's app database first (#21).
		Snapshots: prodSnapshots{sq: d.sqlite},
		OnChange: func(s promote.Status) {
			if raw, err := json.Marshal(s); err == nil {
				live.Broadcast(project, "promote", raw)
			}
		},
		Logger: log,
	})
	if err != nil {
		return nil, err
	}
	p.startRestore(p.svc.Restore)
	d.prod.Store(p)
	return p, nil
}

func (p *prod) startRestore(restore func(context.Context) error) {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancelRestore = cancel
	p.ready = make(chan struct{})
	go func() {
		defer close(p.ready)
		defer cancel()
		p.restoreErr = restore(ctx)
		if p.restoreErr != nil && ctx.Err() == nil {
			p.log.Warn("prod: restore", "err", p.restoreErr)
		}
	}()
}

func (p *prod) stopRestore() {
	p.cancelRestore()
	<-p.ready
}

func (p *prod) isReady() bool {
	select {
	case <-p.ready:
		return p.restoreErr == nil || p.published.Load()
	default:
		return false
	}
}

// publish activates what the adapters do not own, in the draft's order: users
// are prepared, Caddy loads the routes of both environments, then the users,
// the Data API, the logic model and the schedules go live. A failed Caddy load
// leaves prod's previous routes and permissions in place.
func (p *prod) publish(_ context.Context, g compile.ResourceGraph) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	policies, tables, err := appruntime.ParseGraph(g)
	if err != nil {
		return err
	}
	logicModel, err := logic.ParseGraph(g)
	if err != nil {
		return err
	}
	cronID := p.cron.Staged()
	authNext, err := p.auth.Prepare(g)
	if err != nil {
		return err
	}
	if p.d.caddy != nil {
		p.d.mu.Lock()
		load, opts := p.d.load, p.d.opts
		p.d.mu.Unlock()
		if err := p.d.edge.publish(envProd, g, opts, load); err != nil {
			return err
		}
	}
	authNext.Commit()
	p.dataAPI.Swap(policies, tables)
	p.logic.Swap(logicModel)
	if err := p.cron.Activate(cronID, p.logic.Generation()); err != nil {
		return err
	}
	p.published.Store(true)
	return nil
}

// serveUpstream is the prod counterpart of draft.serveUpstream.
func (p *prod) serveUpstream(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get(caddy.HeaderRoute)
	if key == "data-api" || strings.HasSuffix(key, "/data-api") {
		p.logic.Data().ServeHTTP(w, r)
		return
	}
	p.logic.ServeHTTP(w, r)
}

// close joins restore before closing anything it can still publish to.
// It then stops schedules, waits for runs and builds, and stops run notices.
func (p *prod) close() {
	p.stopRestore()
	_ = p.cron.Close()
	p.logic.Wait()
	p.logic.Close()
	p.runNotice.Stop()
	_ = p.auth.Close()
}
