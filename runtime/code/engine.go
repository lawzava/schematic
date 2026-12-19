// Package code builds and runs Go code nodes (decisions #24 and #41,
// docs/block-catalog-and-model.md section 9.1).
//
// A code node is Go source with a function Run. Build compiles it with the
// bundled Go toolchain for GOOS=wasip1 into a module that is cached by content
// (source, SDK and toolchain). Run executes the module in wazero, in process,
// with no file system, no network and no environment. The only thing a guest
// can call besides WASI is the set of host functions the caller grants for the
// edges of its logic block; a function that is not granted does not exist in
// the host module, so a guest that imports it fails to start.
//
// One module runs in two modes of one runtime: the interpreter, which loads in
// a fraction of a second, and the compiler, which takes seconds to load but
// then runs much faster. A fresh build runs interpreted while a background
// compile fills wazero's on-disk compilation cache; later runs use the
// compiled code. Every run is a fresh instance: a Go wasip1 module is a
// command that cannot be re-entered, so there is no state to leak between
// runs.
//
// The package never imports model, llm or the logic executor; the executor
// hands it plain bytes and callbacks.
package code

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

// Mode selects how modules run.
type Mode int

const (
	// ModeAuto runs interpreted until the compiled code is ready (draft).
	ModeAuto Mode = iota
	// ModeCompiled waits for the compiled code and always uses it (prod).
	ModeCompiled
	// ModeInterpreted never compiles; for tests and for platforms without a
	// compiler.
	ModeInterpreted
)

// Defaults for the Config fields.
const (
	DefaultBuildTimeout    = 2 * time.Minute
	DefaultProbeTimeout    = 30 * time.Second
	DefaultRunTimeout      = 30 * time.Second
	DefaultMaxSource       = 256 << 10
	DefaultMaxInput        = 1 << 20
	DefaultMaxOutput       = 1 << 20
	DefaultMaxCall         = 1 << 20
	DefaultMaxHostCalls    = 100
	DefaultMemoryLimit     = 64 << 20
	DefaultMaxCacheBytes   = 512 << 20
	DefaultMaxLoaded       = 32
	DefaultBuildQueue      = 32
	DefaultPruneEvery      = 8
	DefaultMaxNesting      = 8
	DefaultMaxGoCacheBytes = 2 << 30

	maxStderr = 4 << 10
	// envelopeSlack is room in the output cap for {"ok":true,"result":...}.
	envelopeSlack = 64
	maxMsg        = 300
)

// Config configures an Engine. Only Dir is required.
type Config struct {
	// Dir holds the module cache, build directories and wazero's compilation
	// cache. It is created when missing.
	Dir string
	// GoBin is the go command. Default: $GOROOT/bin/go, then go on PATH.
	GoBin string
	// GoCache is the Go build cache that builds share. Default Dir/gocache.
	GoCache string

	BuildTimeout time.Duration
	// ProbeTimeout bounds the run of "go env" that finds the toolchain's
	// version before the first build (default 30 s).
	ProbeTimeout     time.Duration
	BuildConcurrency int // default half the CPUs, at least 1
	// MaxSourceBytes caps the source of one node.
	MaxSourceBytes int
	// BuildQueue caps the distinct sources that are building or waiting to
	// build at once; a build beyond it is refused at once (class unavailable).
	BuildQueue int
	// MaxCacheBytes caps the built modules kept on disk. The oldest go first.
	MaxCacheBytes int64
	// MaxWazeroCacheBytes caps wazero's on-disk compilation cache.
	MaxWazeroCacheBytes int64
	// MaxGoCacheBytes caps the Go build cache. It is checked every PruneEvery
	// builds and trimmed oldest file first, while no build runs.
	MaxGoCacheBytes int64
	PruneEvery      int
	// MaxNesting bounds how deep a code node may run another code node from a
	// host call.
	MaxNesting int

	// RunTimeout applies to a run whose context has no deadline.
	RunTimeout time.Duration
	// MaxRuns bounds the runs that execute at once (default twice the CPUs).
	MaxRuns int
	// MemoryLimitBytes caps the linear memory of one run.
	MemoryLimitBytes int
	MaxInputBytes    int
	MaxOutputBytes   int
	// MaxCallBytes caps one host request and one host answer.
	MaxCallBytes int
	// MaxHostCalls caps the host calls of one run.
	MaxHostCalls int
	// MaxLoaded caps the modules each wazero runtime keeps loaded.
	MaxLoaded int

	Mode   Mode
	Logger *slog.Logger
}

// Caps are the host functions a run is granted, one per kind of edge.
type Caps struct {
	Data  bool
	Logic bool
	// Outbound is the edge to an integration block: email and HTTP that leave
	// through runtime/egress.
	Outbound bool
}

// Host implements the host functions of one run. A nil field means the logic
// block has no such edge and the host function does not exist. Requests and
// answers are JSON; an error becomes the guest's error with the same text, so
// it must not carry payloads.
type Host struct {
	Data  func(ctx context.Context, req []byte) ([]byte, error)
	Logic func(ctx context.Context, req []byte) ([]byte, error)
	// Outbound sends email or an HTTP request through the egress path. It is
	// the only way out of a code node, and in draft it records instead of
	// sending.
	Outbound func(ctx context.Context, req []byte) ([]byte, error)
}

// Caps returns the capabilities the host grants.
func (h Host) Caps() Caps {
	return Caps{Data: h.Data != nil, Logic: h.Logic != nil, Outbound: h.Outbound != nil}
}

// Result is the outcome of a run.
type Result struct {
	// Output is the JSON the node returned.
	Output []byte
	// Mode is "interpreter" or "compiled".
	Mode      string
	Duration  time.Duration
	HostCalls int
}

// Engine builds and runs code nodes.
type Engine struct {
	cfg     Config
	log     *slog.Logger
	b       *builder
	runs    chan struct{}
	compile chan struct{} // one compile to machine code at a time
	loads   chan struct{} // load slots: bounds the loads in flight
	bg      context.Context
	stop    context.CancelFunc
	cache   wazero.CompilationCache

	mu     sync.Mutex
	rts    map[rtKey]*rtState
	closed bool
	wg     sync.WaitGroup
}

type rtKey struct {
	compiled bool
	caps     Caps
}

// New returns an engine. A missing Go toolchain is not an error here: it shows
// up as a build error of class unavailable.
func New(cfg Config) (*Engine, error) {
	if cfg.Dir == "" {
		return nil, errors.New("code: Config.Dir is required")
	}
	cfg.Dir, _ = filepath.Abs(cfg.Dir)
	if cfg.GoCache == "" {
		cfg.GoCache = filepath.Join(cfg.Dir, "gocache")
	}
	cfg.GoCache, _ = filepath.Abs(cfg.GoCache)
	setDefault := func(p *int, v int) {
		if *p <= 0 {
			*p = v
		}
	}
	if cfg.BuildTimeout <= 0 {
		cfg.BuildTimeout = DefaultBuildTimeout
	}
	if cfg.RunTimeout <= 0 {
		cfg.RunTimeout = DefaultRunTimeout
	}
	if cfg.ProbeTimeout <= 0 {
		cfg.ProbeTimeout = DefaultProbeTimeout
	}
	if cfg.MaxCacheBytes <= 0 {
		cfg.MaxCacheBytes = DefaultMaxCacheBytes
	}
	setDefault(&cfg.BuildConcurrency, max(1, runtime.NumCPU()/2))
	setDefault(&cfg.MaxRuns, 2*runtime.NumCPU())
	setDefault(&cfg.MaxSourceBytes, DefaultMaxSource)
	setDefault(&cfg.MemoryLimitBytes, DefaultMemoryLimit)
	setDefault(&cfg.MaxInputBytes, DefaultMaxInput)
	setDefault(&cfg.MaxOutputBytes, DefaultMaxOutput)
	setDefault(&cfg.MaxCallBytes, DefaultMaxCall)
	setDefault(&cfg.MaxHostCalls, DefaultMaxHostCalls)
	setDefault(&cfg.MaxLoaded, DefaultMaxLoaded)
	setDefault(&cfg.BuildQueue, DefaultBuildQueue)
	setDefault(&cfg.PruneEvery, DefaultPruneEvery)
	setDefault(&cfg.MaxNesting, DefaultMaxNesting)
	if cfg.MaxWazeroCacheBytes <= 0 {
		cfg.MaxWazeroCacheBytes = DefaultMaxCacheBytes
	}
	if cfg.MaxGoCacheBytes <= 0 {
		cfg.MaxGoCacheBytes = DefaultMaxGoCacheBytes
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	for _, d := range []string{"modules", "work", "wazero", "gopath", "tmp"} {
		if err := os.MkdirAll(filepath.Join(cfg.Dir, d), 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(cfg.GoCache, 0o755); err != nil {
		return nil, err
	}
	cache, err := wazero.NewCompilationCacheWithDir(filepath.Join(cfg.Dir, "wazero"))
	if err != nil {
		return nil, err
	}
	e := &Engine{
		cfg: cfg, log: cfg.Logger, b: newBuilder(cfg), cache: cache,
		runs:    make(chan struct{}, cfg.MaxRuns),
		compile: make(chan struct{}, 1),
		loads:   make(chan struct{}, cfg.MaxLoaded),
		rts:     map[rtKey]*rtState{},
	}
	e.bg, e.stop = context.WithCancel(context.Background())
	e.b.sweep()
	return e, nil
}

// Close stops background work and frees the runtimes.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	e.mu.Unlock()
	e.b.close()
	e.stop()
	e.wg.Wait()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, rs := range e.rts {
		_ = rs.rt.Close(context.Background())
	}
	e.rts = map[rtKey]*rtState{}
	return e.cache.Close(context.Background())
}

// Build returns the module for source, building it unless the content-addressed
// cache has it. The error is a *BuildError for a problem in the source.
func (e *Engine) Build(ctx context.Context, source string) (*Module, error) {
	if len(source) > e.cfg.MaxSourceBytes {
		return nil, &BuildError{Class: ClassBuild, Msg: fmt.Sprintf("the source is larger than %d bytes", e.cfg.MaxSourceBytes)}
	}
	if strings.TrimSpace(source) == "" {
		return nil, &BuildError{Class: ClassBuild, Msg: "the code node has no source yet"}
	}
	return e.b.build(ctx, source)
}

// compilerSupported reports whether wazero can compile to machine code here.
func compilerSupported() bool {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		return false
	}
	switch runtime.GOOS {
	case "linux", "darwin", "freebsd", "netbsd", "windows":
		return true
	}
	return false
}

// rtState is one wazero runtime: one mode and one set of host functions.
type rtState struct {
	rt   wazero.Runtime
	mu   sync.Mutex
	mods map[string]*entry
	tick uint64
}

// entry is a module compiled in one runtime. It is shared by the runs that use
// it. Only a finished entry that no run holds can be evicted, least recently
// used first.
type entry struct {
	done chan struct{}
	cm   wazero.CompiledModule
	err  error
	refs int
	used uint64
}

func (e *Engine) runtimeFor(compiled bool, caps Caps) (*rtState, error) {
	k := rtKey{compiled, caps}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, ErrClosed
	}
	if rs := e.rts[k]; rs != nil {
		return rs, nil
	}
	var rc wazero.RuntimeConfig
	if compiled {
		rc = wazero.NewRuntimeConfigCompiler().WithCompilationCache(e.cache)
	} else {
		rc = wazero.NewRuntimeConfigInterpreter()
	}
	rc = rc.WithCloseOnContextDone(true).WithMemoryLimitPages(uint32(e.cfg.MemoryLimitBytes >> 16))
	rt := wazero.NewRuntimeWithConfig(e.bg, rc)
	wasi_snapshot_preview1.MustInstantiate(e.bg, rt)
	if caps.Data || caps.Logic || caps.Outbound {
		hb := rt.NewHostModuleBuilder("schematic")
		if caps.Data {
			hb.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(hostCall(kindData)), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{api.ValueTypeI32}).Export("call_data")
		}
		if caps.Logic {
			hb.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(hostCall(kindLogic)), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{api.ValueTypeI32}).Export("call_logic")
		}
		if caps.Outbound {
			hb.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(hostCall(kindOutbound)), []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{api.ValueTypeI32}).Export("call_outbound")
		}
		hb.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(hostTake), []api.ValueType{api.ValueTypeI32}, nil).Export("take")
		if _, err := hb.Instantiate(e.bg); err != nil {
			_ = rt.Close(e.bg)
			return nil, err
		}
	}
	rs := &rtState{rt: rt, mods: map[string]*entry{}}
	e.rts[k] = rs
	return rs, nil
}

func goroot() string { return runtime.GOROOT() }

// acquire returns the entry for mod in rs with a reference held, starting its
// load when it is new. A new load takes one of MaxLoaded load slots, so loads
// in flight are bounded: with block it waits for a slot (or ctx), without it
// returns nil when none is free.
func (e *Engine) acquire(ctx context.Context, rs *rtState, mod *Module, compiled, block bool) (*entry, error) {
	if en := e.lookup(rs, mod.Key); en != nil {
		return en, nil
	}
	if block {
		select {
		case e.loads <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.bg.Done():
			return nil, ErrClosed
		}
	} else {
		select {
		case e.loads <- struct{}{}:
		default:
			return nil, nil
		}
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		<-e.loads
		return nil, ErrClosed
	}
	e.wg.Add(1)
	e.mu.Unlock()
	rs.mu.Lock()
	if en := rs.mods[mod.Key]; en != nil { // another caller got there first
		en.refs++
		rs.tick++
		en.used = rs.tick
		rs.mu.Unlock()
		<-e.loads
		e.wg.Done()
		return en, nil
	}
	rs.tick++
	en := &entry{done: make(chan struct{}), refs: 1, used: rs.tick}
	rs.mods[mod.Key] = en
	rs.mu.Unlock()
	go e.load(rs, en, mod, compiled)
	return en, nil
}

func (e *Engine) lookup(rs *rtState, key string) *entry {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	en := rs.mods[key]
	if en != nil && en.finished() && en.err != nil {
		// A failed load is not kept: the cause (a pruned file, a closed
		// engine) may be gone by the next try.
		delete(rs.mods, key)
		return nil
	}
	if en != nil {
		en.refs++
		rs.tick++
		en.used = rs.tick
	}
	return en
}

// load compiles the module of an entry. Compiling to machine code runs one at
// a time and trims wazero's on-disk cache afterwards.
func (e *Engine) load(rs *rtState, en *entry, mod *Module, compiled bool) {
	defer e.wg.Done()
	defer func() { <-e.loads }()
	defer func() {
		close(en.done)
		rs.mu.Lock()
		e.enforceLocked(rs)
		rs.mu.Unlock()
	}()
	if compiled {
		select {
		case e.compile <- struct{}{}:
			defer func() { <-e.compile }()
		case <-e.bg.Done():
			en.err = e.bg.Err()
			return
		}
	}
	wasm, err := os.ReadFile(mod.Path)
	if err != nil {
		// The error names the module's path: it goes to the log only, since
		// a run error reaches the run records of both environments.
		en.err = internalError(e.log, "the server could not read the built code node", err)
		return
	}
	start := time.Now()
	en.cm, en.err = rs.rt.CompileModule(e.bg, wasm)
	e.log.Debug("code: module loaded", "compiled", compiled, "ms", time.Since(start).Milliseconds())
	if compiled {
		pruneDir(filepath.Join(e.cfg.Dir, "wazero"), e.cfg.MaxWazeroCacheBytes, "")
	}
}

// enforceLocked evicts the least recently used finished entries that no run
// holds until at most MaxLoaded remain. Entries that are loading or in use
// stay, so the limit holds again as soon as they finish or are released.
func (e *Engine) enforceLocked(rs *rtState) {
	for len(rs.mods) > e.cfg.MaxLoaded {
		var victim *entry
		var key string
		for k, en := range rs.mods {
			if en.refs > 0 || !en.finished() {
				continue
			}
			if victim == nil || en.used < victim.used {
				victim, key = en, k
			}
		}
		if victim == nil {
			return
		}
		delete(rs.mods, key)
		if victim.cm != nil {
			_ = victim.cm.Close(e.bg)
		}
	}
}

func (e *Engine) release(rs *rtState, en *entry) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	en.refs--
	e.enforceLocked(rs)
}

func (en *entry) finished() bool {
	select {
	case <-en.done:
		return true
	default:
		return false
	}
}

// ready reports whether the entry finished compiling without error.
func (en *entry) ready() bool {
	select {
	case <-en.done:
		return en.err == nil
	default:
		return false
	}
}

// Prepare loads mod so the first Run is fast: it interprets-compiles it now
// and, outside ModeInterpreted, starts the compile that makes later runs fast.
// A failure of the server (a module file that went missing, a load that
// failed) is a *BuildError of class unavailable that names no host path; the
// cause goes to the log.
func (e *Engine) Prepare(ctx context.Context, mod *Module, caps Caps) error {
	err := e.prepare(ctx, mod, caps)
	switch {
	case err == nil, ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return err
	case e.bg.Err() != nil:
		return ErrClosed
	}
	return internalError(e.log, "the server could not load the built module", err)
}

func (e *Engine) prepare(ctx context.Context, mod *Module, caps Caps) error {
	if e.cfg.Mode != ModeCompiled || !compilerSupported() {
		rs, err := e.runtimeFor(false, caps)
		if err != nil {
			return err
		}
		en, err := e.acquire(ctx, rs, mod, false, true)
		if err != nil {
			return err
		}
		defer e.release(rs, en)
		select {
		case <-en.done:
			if en.err != nil {
				return en.err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if e.cfg.Mode != ModeInterpreted && compilerSupported() {
		crs, err := e.runtimeFor(true, caps)
		if err != nil {
			return err
		}
		// Without a free load slot the compile starts with a later run.
		en, err := e.acquire(ctx, crs, mod, true, e.cfg.Mode == ModeCompiled)
		if err != nil {
			return err
		}
		if en != nil {
			e.release(crs, en)
		}
	}
	return nil
}

// WaitCompiled blocks until the compiled code of mod is ready. It is how
// ModeCompiled waits and how tests observe the swap.
func (e *Engine) WaitCompiled(ctx context.Context, mod *Module, caps Caps) error {
	if !compilerSupported() {
		return errors.New("this platform has no wazero compiler")
	}
	crs, err := e.runtimeFor(true, caps)
	if err != nil {
		return err
	}
	en, err := e.acquire(ctx, crs, mod, true, true)
	if err != nil {
		return err
	}
	defer e.release(crs, en)
	select {
	case <-en.done:
		return en.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run executes mod once with input (JSON) and returns the JSON it produced. The
// error is a *RunError, or the context's error when ctx ended before the run
// started.
func (e *Engine) Run(ctx context.Context, mod *Module, input []byte, host Host) (Result, error) {
	if len(input) > e.cfg.MaxInputBytes {
		return Result{}, runErrorf(ClassInput, nil, "the input is larger than %d bytes", e.cfg.MaxInputBytes)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, e.cfg.RunTimeout)
		defer cancel()
	}
	// A run started from a host call of another run (a code node calling a
	// logic block that has a code node) runs on the slot of the run above it:
	// waiting for a second slot while holding the first would deadlock when
	// every slot is held by such a parent. Instead, all instances live under
	// one root run, nested or side by side, are counted and capped.
	root, nested := ctx.Value(slotKey{}).(*rootRun)
	if nested {
		if root.live.Add(1) > int32(e.cfg.MaxNesting) {
			root.live.Add(-1)
			return Result{}, runErrorf(ClassHost, nil, "code nodes are nested more than %d deep or wide under one run", e.cfg.MaxNesting)
		}
		defer root.live.Add(-1)
	} else {
		select {
		case e.runs <- struct{}{}:
			defer func() { <-e.runs }()
		case <-ctx.Done():
			return Result{}, timeoutError(ctx)
		}
		root = &rootRun{}
		root.live.Store(1)
		ctx = context.WithValue(ctx, slotKey{}, root)
	}
	caps := host.Caps()

	rs, en, mode, err := e.pick(ctx, mod, caps)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, timeoutError(ctx)
		}
		var be *BuildError
		if errors.As(err, &be) {
			// A fault of this server, not of the code: its class says so.
			return Result{}, runErrorf(be.Class, err, "the code node cannot be loaded: %s", be.Msg)
		}
		return Result{}, runErrorf(ClassCode, err, "the code node cannot be loaded: %v", err)
	}
	defer e.release(rs, en)

	start := time.Now()
	cs := &callState{host: host, maxBytes: e.cfg.MaxCallBytes, maxCalls: e.cfg.MaxHostCalls}
	stdout := &boundedBuffer{max: e.cfg.MaxOutputBytes + envelopeSlack}
	stderr := &boundedBuffer{max: maxStderr, truncate: true}
	cfg := wazero.NewModuleConfig().
		WithName("").
		WithStdin(bytes.NewReader(input)).
		WithStdout(stdout).
		WithStderr(stderr).
		WithRandSource(rand.Reader).
		// Deliberate: the guest sees the real clock so time.Now works. The
		// Go runtime needs a monotonic clock anyway.
		WithSysWalltime().
		WithSysNanotime()
	ictx := context.WithValue(ctx, callKey{}, cs)
	m, err := rs.rt.InstantiateModule(ictx, en.cm, cfg)
	if m != nil {
		_ = m.Close(context.Background())
	}
	res := Result{Mode: mode, Duration: time.Since(start), HostCalls: cs.calls}
	if err := e.classify(ctx, err, stdout, stderr, missingHostFunc(en.cm, caps)); err != nil {
		return res, err
	}
	out, err := decodeEnvelope(stdout.Bytes(), e.cfg.MaxOutputBytes)
	if err != nil {
		return res, err
	}
	res.Output = out
	return res, nil
}

// pick chooses the runtime and the compiled module for a run.
func (e *Engine) pick(ctx context.Context, mod *Module, caps Caps) (*rtState, *entry, string, error) {
	useCompiled := e.cfg.Mode == ModeCompiled && compilerSupported()
	if e.cfg.Mode == ModeAuto && compilerSupported() {
		// Start (or find) the compile; use it only when it has finished.
		crs, err := e.runtimeFor(true, caps)
		if err != nil {
			return nil, nil, "", err
		}
		en, err := e.acquire(ctx, crs, mod, true, false)
		if err != nil {
			return nil, nil, "", err
		}
		if en != nil {
			if en.ready() {
				return crs, en, "compiled", nil
			}
			e.release(crs, en)
		}
	}
	rs, err := e.runtimeFor(useCompiled, caps)
	if err != nil {
		return nil, nil, "", err
	}
	en, err := e.acquire(ctx, rs, mod, useCompiled, true)
	if err != nil {
		return nil, nil, "", err
	}
	select {
	case <-en.done:
	case <-ctx.Done():
		e.release(rs, en)
		return nil, nil, "", ctx.Err()
	}
	if en.err != nil {
		e.release(rs, en)
		return nil, nil, "", en.err
	}
	mode := "interpreter"
	if useCompiled {
		mode = "compiled"
	}
	return rs, en, mode, nil
}

func timeoutError(ctx context.Context) *RunError {
	return runErrorf(ClassTimeout, ctx.Err(), "the code node was stopped: %v", ctxText(ctx.Err()))
}

func ctxText(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "the run took too long"
	}
	return "the run was cancelled"
}

// classify turns the end of the guest into an error, or nil when it exited
// cleanly.
func (e *Engine) classify(ctx context.Context, err error, stdout, stderr *boundedBuffer, missing string) error {
	if stdout.over {
		return runErrorf(ClassOutput, nil, "the result is larger than %d bytes", e.cfg.MaxOutputBytes)
	}
	if err == nil {
		return nil
	}
	var exit *sys.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 0:
			return nil
		case sys.ExitCodeContextCanceled, sys.ExitCodeDeadlineExceeded:
			return timeoutError(ctx)
		}
		return guestFailure(exit.ExitCode(), stderr.String())
	}
	if ctx.Err() != nil {
		return timeoutError(ctx)
	}
	// The start error names only one of the imports that are missing, and
	// not always the one that matters; the module's own import list is exact.
	text := err.Error()
	if missing != "" {
		text = missing
	}
	switch {
	case strings.Contains(text, "call_data"):
		return runErrorf(ClassHost, nil, "the code node uses the Data API, but its logic block has no edge to a data block, so the platform grants no such function")
	case strings.Contains(text, "call_logic"):
		return runErrorf(ClassHost, nil, "the code node calls another logic block, but its logic block has no edge to one, so the platform grants no such function")
	case strings.Contains(text, "call_outbound"):
		return runErrorf(ClassHost, nil, "the code node sends email or requests, but its logic block has no edge to an integration block, so the platform grants no such function")
	case strings.Contains(text, "schematic"):
		return runErrorf(ClassHost, nil, "the code node uses a host function that its logic block has no edge for")
	}
	return runErrorf(ClassCode, err, "the code node cannot start: %s", clip(text, maxMsg))
}

// missingHostFunc names the first host function the module imports that caps
// does not grant, or "".
func missingHostFunc(cm wazero.CompiledModule, caps Caps) string {
	if cm == nil {
		return ""
	}
	granted := map[string]bool{"take": true, "call_data": caps.Data, "call_logic": caps.Logic, "call_outbound": caps.Outbound}
	for _, f := range cm.ImportedFunctions() {
		if mod, name, ok := f.Import(); ok && mod == "schematic" && !granted[name] {
			return name
		}
	}
	return ""
}

// guestFailure describes a guest that exited with a failure code. Go prints
// "panic: ..." or "fatal error: ..." first on standard error; later lines hold
// stack traces with source paths and are dropped.
func guestFailure(code uint32, stderr string) error {
	first := ""
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "panic:") || strings.HasPrefix(line, "fatal error:") || strings.Contains(line, "out of memory") {
			first = strings.TrimSpace(line)
			break
		}
	}
	switch {
	case strings.Contains(stderr, "out of memory"):
		return runErrorf(ClassMemory, nil, "the code node ran out of memory (the limit is a fixed size per run)")
	case first != "":
		return runErrorf(ClassPanic, nil, "the code node crashed: %s", clip(first, maxMsg))
	}
	return runErrorf(ClassCode, nil, "the code node exited with code %d", code)
}

func decodeEnvelope(out []byte, maxResult int) ([]byte, error) {
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, runErrorf(ClassCode, nil, "the code node produced no result")
	}
	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return nil, runErrorf(ClassCode, nil, "the code node wrote something that is not a result")
	}
	if !env.OK {
		return nil, runErrorf(ClassCode, nil, "%s", clip(env.Error, maxMsg))
	}
	if len(env.Result) > maxResult {
		return nil, runErrorf(ClassOutput, nil, "the result is larger than %d bytes", maxResult)
	}
	return env.Result, nil
}

// boundedBuffer keeps at most max bytes. A write past the limit sets over and
// fails (or, with truncate, drops the excess silently).
type boundedBuffer struct {
	buf      bytes.Buffer
	max      int
	over     bool
	truncate bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	room := b.max - b.buf.Len()
	if len(p) <= room {
		return b.buf.Write(p)
	}
	b.buf.Write(p[:max(room, 0)])
	if b.truncate {
		return len(p), nil
	}
	b.over = true
	return max(room, 0), errors.New("output limit reached")
}

func (b *boundedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *boundedBuffer) String() string { return b.buf.String() }

// callState is the per-run state of the host functions, carried in the context
// the guest runs under.
type callState struct {
	host     Host
	maxBytes int
	maxCalls int
	calls    int
	pending  []byte
}

type callKey struct{}

// slotKey marks a context whose run already holds a run slot; its value is the
// *rootRun that counts the live instances under that run.
type slotKey struct{}

type rootRun struct{ live atomic.Int32 }

type hostKind int

const (
	kindData hostKind = iota
	kindLogic
	kindOutbound
)

// hostCall implements call_data, call_logic and call_outbound: it reads the request from
// guest memory, calls the host and keeps the answer for take. It returns the
// answer's size, negated when the answer is an error text.
func hostCall(kind hostKind) func(context.Context, api.Module, []uint64) {
	return func(ctx context.Context, m api.Module, stack []uint64) {
		cs, _ := ctx.Value(callKey{}).(*callState)
		fail := func(msg string) {
			if cs != nil {
				cs.pending = []byte(msg)
			}
			stack[0] = api.EncodeI32(-int32(len(msg)))
		}
		if cs == nil {
			fail("no host call is possible here")
			return
		}
		ptr, n := api.DecodeU32(stack[0]), api.DecodeU32(stack[1])
		cs.calls++
		if cs.calls > cs.maxCalls {
			fail(fmt.Sprintf("a code node may make %d host calls per run", cs.maxCalls))
			return
		}
		if int64(n) > int64(cs.maxBytes) {
			fail(fmt.Sprintf("a request may be %d bytes at most", cs.maxBytes))
			return
		}
		req, ok := m.Memory().Read(ptr, n)
		if !ok {
			fail("the request is outside the guest memory")
			return
		}
		req = append([]byte(nil), req...)
		if err := ctx.Err(); err != nil {
			fail(ctxText(err))
			return
		}
		fn := cs.host.Data
		switch kind {
		case kindLogic:
			fn = cs.host.Logic
		case kindOutbound:
			fn = cs.host.Outbound
		}
		if fn == nil {
			fail("this host function is not granted")
			return
		}
		var out []byte
		var err error
		func() {
			defer func() {
				if recover() != nil {
					err = errors.New("the host call failed")
				}
			}()
			out, err = fn(ctx, req)
		}()
		switch {
		case err != nil:
			fail(clip(err.Error(), maxMsg))
		case len(out) > cs.maxBytes:
			fail(fmt.Sprintf("the answer is larger than %d bytes", cs.maxBytes))
		default:
			cs.pending = out
			stack[0] = api.EncodeI32(int32(len(out)))
		}
	}
}

// hostTake copies the pending answer into guest memory at dst.
func hostTake(ctx context.Context, m api.Module, stack []uint64) {
	cs, _ := ctx.Value(callKey{}).(*callState)
	if cs == nil {
		return
	}
	data := cs.pending
	cs.pending = nil
	if len(data) > 0 {
		m.Memory().Write(api.DecodeU32(stack[0]), data)
	}
}
