package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lawzava/schematic/api"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile"
	"github.com/lawzava/schematic/reconcile/caddy"
	"github.com/lawzava/schematic/reconcile/cron"
	"github.com/lawzava/schematic/reconcile/loop"
	"github.com/lawzava/schematic/reconcile/sqlite"
	"github.com/lawzava/schematic/reconcile/static"
	appruntime "github.com/lawzava/schematic/runtime"
	"github.com/lawzava/schematic/runtime/auth"
	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/code"
	"github.com/lawzava/schematic/runtime/egress"
	"github.com/lawzava/schematic/runtime/logic"
)

// Directories of the draft system inside the data directory.
const (
	appDataDir   = "app"       // SQLite app databases (reconcile/sqlite)
	sitesDir     = "sites"     // activated static sites (reconcile/static)
	artifactsDir = "artifacts" // uploaded zip artifacts, named by SHA-256
	caddyDir     = "caddy"     // Caddy storage
	authDir      = "auth"      // users databases, <env>/<users block>.sqlite (runtime/auth)
	codeDir      = "code"      // built code nodes, build cache, wazero cache (runtime/code)
	captureDir   = "capture"   // capture inbox, <env>.sqlite (runtime/capture)

	// The two environments of the system.
	envDraft = "draft"
	envProd  = "prod"

	// barrierWait bounds how long the loop waits for in-flight model writes
	// before it pauses them for a destructive apply.
	barrierWait = 30 * time.Second

	// runNoticeEvery bounds how often the event stream says runs finished.
	runNoticeEvery = time.Second

	// dataAPISegment is the path segment of a frontend's Data API under its
	// mount: /draft/<slug>/data/tables/{table}.
	dataAPISegment = "data"
	// authSegment is the path segment of a frontend's sign-up, sign-in,
	// sign-out and me endpoints: /draft/<slug>/auth/signin.
	authSegment = "auth"
	// configKeyDataAPI is the /config.json key with the Data API base path.
	configKeyDataAPI = "dataApiBase"
)

// envCredentials gives the logic runtime the environment values and secrets of
// the project, by name. The runtime never imports the model store, so this is
// the only place the two meet. A value goes to the one call that uses it.
type envCredentials struct {
	store   *model.Store
	project string
}

func (c envCredentials) Lookup(ctx context.Context, env, name string) (string, bool, error) {
	v, _, found, err := c.store.EnvValue(ctx, c.project, env, name)
	return v, found, err
}

// draft is the draft environment of the default project: the loop, the
// adapters, embedded Caddy on the apps address, and the Data API behind an
// internal loopback listener that only Caddy reaches.
type draft struct {
	// stack is the newest stack this binary defines (see withStack).
	stack   compile.Stack
	loop    *loop.Loop
	log     *slog.Logger
	caddy   *caddy.Server // nil when no apps address is configured
	opts    caddy.Options
	static  *static.Adapter
	files   *appruntime.Files
	dataAPI *appruntime.DataAPI
	logic   *logic.Executor
	// runNotice tells the event stream that draft runs finished.
	runNotice *api.RunNotice
	code      *code.Engine
	// captures is the draft's capture inbox; egress is the only way out of the
	// draft runtime and writes to it.
	captures *capture.Store
	egress   *egress.Egress
	cron     *cron.Adapter
	auth     *auth.Service
	// sqlite owns the app database files of both environments; the prod
	// environment (prod.go) reuses it, the static adapter and the code engine.
	sqlite *sqlite.Adapter
	// ledger keeps the metadata of what prod sent (no capture inbox in prod).
	ledger *egress.Ledger
	// edge is the shared Caddy view of both environments; prod is set by
	// newProd once the draft stands.
	edge *edge
	prod atomic.Pointer[prod]

	upstream     *http.Server
	authUpstream *http.Server // the auth endpoints, also loopback only
	cancel       context.CancelFunc
	done         chan struct{}
	mu           sync.Mutex // serializes publish; guards load
	// refreshing is held by a draft data refresh (refresh.go).
	refreshing sync.Mutex
	// load replaces the running Caddy config; tests swap it.
	load func(cfg []byte) error
	// adapters apply in this order.
	adapters []reconcile.Adapter
	// hist commits the text snapshot of every draft and prod generation.
	hist *history
}

// newDraft wires the draft loop to the model. It starts the loop and, when
// cfg.AppsAddr is set, Caddy on that address.
func newDraft(cfg config, store *model.Store, live *api.Live, project string, registry *kinds.Registry, stack compile.Stack, debounce time.Duration, log *slog.Logger) (_ *draft, err error) {
	d := &draft{log: log, done: make(chan struct{}), edge: newEdge(), stack: stack, hist: newHistory(cfg, store, project, log)}
	sq, err := sqlite.New(filepath.Join(cfg.DataDir, appDataDir))
	if err != nil {
		return nil, err
	}
	d.static, err = static.New(static.Options{
		RootDir:      filepath.Join(cfg.DataDir, sitesDir),
		ArtifactsDir: filepath.Join(cfg.DataDir, artifactsDir),
		// One limit for uploads and release downloads (-max-upload-mb).
		MaxArchiveBytes: cfg.MaxUploadBytes,
		// Failures with their host paths go to the server log only.
		Logger: log,
	})
	if err != nil {
		return nil, err
	}
	d.files = appruntime.NewFiles(sq.DBPath)
	d.dataAPI = appruntime.Handler(nil, nil, d.files.Open)
	// Logic runs in-process: it calls the Data API as a function, never over
	// HTTP to itself, and the cron adapter fires its schedule triggers.
	// Code nodes compile with the bundled Go toolchain and run in wazero in the
	// same process (decision #41). The draft interprets a fresh build and swaps
	// to compiled code in the background. A missing toolchain does not stop
	// the server: code nodes then report that they are unavailable.
	d.code, err = code.New(code.Config{
		Dir: filepath.Join(cfg.DataDir, codeDir), GoBin: cfg.GoBin, GoCache: cfg.GoCache,
		Mode: code.ModeAuto, Logger: log,
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = d.code.Close()
		}
	}()
	// Everything the draft would send goes through egress into the capture
	// inbox: email is never delivered and requests are recorded (decision #17).
	d.captures, err = capture.Open(filepath.Join(cfg.DataDir, captureDir), egress.DraftEnv, capture.Limits{})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = d.captures.Close()
		}
	}()
	// Prod sends for real through the same egress: its calls leave metadata
	// only (the ledger), never the capture inbox, and email goes to the
	// configured mail transport, if any (M5.1).
	d.ledger = egress.NewLedger(0)
	d.egress, err = egress.New(egress.Config{Store: d.captures, AllowHosts: cfg.DraftEgressAllow, Prod: &egress.ProdConfig{Meta: d.ledger, Mail: prodMail(cfg)}})
	if err != nil {
		return nil, err
	}
	// Finished runs reach the UI as a coalesced "runs" event (issue #114).
	d.runNotice = api.NewRunNotice(live, project, envDraft, runNoticeEvery)
	d.logic = logic.New(logic.Config{Data: d.dataAPI, Logger: log, Code: d.code, Egress: d.egress, Credentials: envCredentials{store: store, project: project},
		OnRun: func(r logic.Run) { d.runNotice.Ran(r.Block) },
		// A code build that ended may finish the draft pass (issue #126).
		// The loop exists before the first Swap, which only its publish makes.
		OnCode: func() {
			if d.loop != nil {
				d.loop.BuildsChanged()
			}
		}})
	d.cron, err = cron.New(cron.Options{Fire: d.logic.Fire, Logger: log})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = d.cron.Close()
		}
	}()

	// The upstream listens on loopback only and trusts the headers Caddy
	// stamps; it is never mounted on the UI listener. It serves the Data API
	// and the HTTP triggers of logic blocks. Any local process can reach a
	// loopback port, so both internal listeners also require the per-boot
	// key that Caddy stamps on every route to them (issue #67).
	upstreamKey, err := newUpstreamKey()
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	d.upstream = &http.Server{Handler: guardUpstream(upstreamKey, http.HandlerFunc(d.serveUpstream)), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = d.upstream.Serve(ln) }()
	defer func() {
		if err != nil {
			d.upstream.Close()
		}
	}()

	// Built-in users (M4.1): sessions for the Data API rules, and the auth
	// endpoints on a second loopback listener that only Caddy reaches.
	d.auth, err = auth.New(auth.Config{Dir: filepath.Join(cfg.DataDir, authDir), Logger: log})
	if err != nil {
		return nil, err
	}
	d.dataAPI.SetSessions(d.auth)
	authLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		d.auth.Close()
		return nil, err
	}
	serveAuth := http.HandlerFunc(d.serveAuth)
	if cfg.ingressKey != "" {
		serveAuth = func(w http.ResponseWriter, r *http.Request) {
			origin := cfg.AppsURL
			if r.Header.Get(caddy.HeaderEnvironment) == envProd {
				origin = cfg.ProdURL
			}
			scheme, _, _ := strings.Cut(origin, ":")
			r.Header.Set(caddy.HeaderScheme, scheme)
			d.serveAuth(w, r)
		}
	}
	d.authUpstream = &http.Server{Handler: guardUpstream(upstreamKey, serveAuth), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = d.authUpstream.Serve(authLn) }()
	defer func() {
		if err != nil {
			d.authUpstream.Close()
			d.auth.Close()
		}
	}()

	d.opts = caddy.Options{
		Listen:          cfg.AppsAddr,
		ProdListen:      cfg.ProdAddr,
		Upstream:        ln.Addr().String(),
		ConsumerDataAPI: dataAPISegment,
		ConsumerAuth:    authSegment,
		AuthUpstream:    authLn.Addr().String(),
		UpstreamKey:     upstreamKey,
		SiteDir:         d.static.SiteDir,
		DataDir:         filepath.Join(cfg.DataDir, caddyDir),
	}
	if cfg.AppsAddr != "" {
		d.caddy = &caddy.Server{}
		d.load = d.caddy.Load
		if cfg.ingressKey != "" {
			d.opts.NoTLS = true
			d.load = privateRoutes(cfg.ingressKey, d.load)
		}
		if err := d.caddy.Start(d.opts); err != nil {
			return nil, fmt.Errorf("apps listener %s: %w", cfg.AppsAddr, err)
		}
		defer func() {
			if err != nil {
				_ = d.caddy.Stop()
			}
		}()
	}

	// The static adapter (fetch and unpack) is likelier to fail than SQLite, so
	// it applies first: a failure of the whole adapter then leaves the app
	// database untouched. A failure of one site fails only that frontend.
	d.sqlite = sq
	d.adapters = []reconcile.Adapter{d.static, sq, d.cron}
	// The pin store also records a draft generation for every pass that
	// applied a changed model; it keeps the model each pass compiled.
	pin := &draftPin{store: store, project: project, hist: d.hist}
	d.loop, err = loop.New(loop.Config{
		Project: project,
		Snapshot: func(ctx context.Context) (compile.Snapshot, error) {
			s, err := pin.snapshot(ctx)
			if err != nil {
				return compile.Snapshot{}, err
			}
			return toCompileSnapshot(s, registry), nil
		},
		Stack:  stack,
		Pin:    pin,
		Record: pin,
		// The key names /config.json's contents; each site's value is its own
		// Data API base path (see publish).
		EnvView:  compile.EnvView{Values: map[string]string{configKeyDataAPI: ""}},
		Adapters: d.adapters,
		Publish:  d.publish,
		// Code steps build in the background after a publish; the pass ends
		// with their builds (issue #126).
		Builds: d.codeBuilds,
		// The head check and a confirmed destructive apply run with every
		// model write (HTTP and MCP) paused; waiting for in-flight writes is
		// bounded so a stuck write cannot wedge the loop.
		Barrier: func(ctx context.Context, fn func() error) error {
			wait, cancel := context.WithTimeout(ctx, barrierWait)
			defer cancel()
			return live.PauseWrites(wait, fn)
		},
		// A draft data refresh swaps the app database and re-plans with every
		// Data API request (HTTP, logic, code nodes) paused, bounded the same.
		DataBarrier: func(ctx context.Context, fn func() error) error {
			wait, cancel := context.WithTimeout(ctx, barrierWait)
			defer cancel()
			return d.dataAPI.Pause(wait, fn)
		},
		Head: func(ctx context.Context) (int64, error) {
			p, err := store.GetProject(ctx, project)
			return p.HeadRevision, err
		},
		Debounce: debounce,
		OnChange: func(s loop.Status) {
			if raw, err := json.Marshal(s); err == nil {
				live.Broadcast(project, "plan", raw)
			}
		},
		Logger: log,
	})
	if err != nil {
		return nil, err
	}
	live.SetOnSemanticChange(func(p string, _ int64) {
		if p == project {
			d.loop.Notify()
		}
	})
	var ctx context.Context
	ctx, d.cancel = context.WithCancel(context.Background())
	go func() { defer close(d.done); d.loop.Run(ctx) }()
	return d, nil
}

// publish activates what the adapters do not own: the Data API's view of the
// graph and Caddy's routes. The loop calls it after every adapter applied.
func (d *draft) publish(_ context.Context, g compile.ResourceGraph) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	policies, tables, err := appruntime.ParseGraph(g)
	if err != nil {
		return err
	}
	logicModel, err := logic.ParseGraph(g)
	if err != nil {
		return err
	}
	// Auth is prepared first (validated, users databases created) but served
	// only once Caddy has loaded: Build, Load, then commit and Swap. The logic
	// model is parsed here but swapped in with the Data API, after the load.
	// The schedule plan this pass staged is the only one this publish may
	// activate: if another pass replaced it meanwhile, Activate fails.
	cronID := d.cron.Staged()
	authNext, err := d.auth.Prepare(g)
	if err != nil {
		return err
	}
	if d.caddy == nil {
		authNext.Commit()
		d.dataAPI.Swap(policies, tables)
		d.logic.Swap(logicModel)
		return d.cron.Activate(cronID, d.logic.Generation())
	}
	// Caddy first: if the reload fails, the old routes and the old Data API
	// permissions both stay. The Data API view changes only after the new
	// routes are live. The configuration holds the prod routes as well (the
	// edge keeps the other environment's last graph), so a draft publish
	// never drops them.
	if err := d.edge.publish(envDraft, g, d.opts, d.load); err != nil {
		return err
	}
	authNext.Commit()
	d.dataAPI.Swap(policies, tables)
	d.logic.Swap(logicModel)
	// Schedules go live with the routes and the model that serve them.
	return d.cron.Activate(cronID, d.logic.Generation())
}

// serveUpstream routes a request that Caddy forwarded: the Data API routes
// (route key "data-api" or ".../data-api") go to the Data API, which raises
// row events; every other route is the HTTP trigger of a logic block.
func (d *draft) serveUpstream(w http.ResponseWriter, r *http.Request) {
	// One upstream serves both environments; Caddy stamps which one a route
	// belongs to. The prod environment has handlers of its own.
	if p := d.prod.Load(); p != nil && r.Header.Get(caddy.HeaderEnvironment) == envProd {
		p.serveUpstream(w, r)
		return
	}
	key := r.Header.Get(caddy.HeaderRoute)
	if key == "data-api" || strings.HasSuffix(key, "/data-api") {
		d.logic.Data().ServeHTTP(w, r)
		return
	}
	d.logic.ServeHTTP(w, r)
}

// serveAuth hands an auth request to the service of the environment Caddy
// stamped on the route; each environment has users of its own.
func (d *draft) serveAuth(w http.ResponseWriter, r *http.Request) {
	if p := d.prod.Load(); p != nil && r.Header.Get(caddy.HeaderEnvironment) == envProd {
		p.auth.ServeHTTP(w, r)
		return
	}
	d.auth.ServeHTTP(w, r)
}

// close stops the loop, Caddy and the Data API.
func (d *draft) close() {
	d.cancel()
	<-d.done
	_ = d.cron.Close()
	d.logic.Wait()
	d.logic.Close() // the code builds end before the engine closes
	d.runNotice.Stop()
	_ = d.code.Close()
	_ = d.captures.Close()
	if d.caddy != nil {
		if err := d.caddy.Stop(); err != nil && !errors.Is(err, caddy.ErrNotOwner) {
			d.log.Warn("stop caddy", "err", err)
		}
	}
	_ = d.upstream.Close()
	_ = d.authUpstream.Close()
	_ = d.auth.Close()
	_ = d.files.Close()
}
