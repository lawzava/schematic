// Package logic runs logic graphs (docs/block-catalog-and-model.md section 3.1)
// in-process: a trigger starts a run, the run follows flow edges between steps,
// and a step may call a data block through the edge-enforced Data API or
// another logic block. It consumes compiled resources only and never imports
// model or llm.
//
// # Execution model
//
// A run starts at one trigger with a payload. The steps whose in-port is wired
// to the trigger's out port run first, each with the payload as input; a step's
// output becomes the input of the steps wired to the port it leaves by (out, or
// true/false for a condition). Steps run one after another in ID order within a
// run. A step that fails stops the run. A run has a deadline of the block's
// timeoutSeconds, and a failed step with a transient error (a Data API 5xx) is
// retried up to the block's retries times with a growing pause (decision #15:
// per-graph defaults).
//
// Expressions are described in expression.go. Run records are kept in a bounded
// in-memory ring (runs.go).
package logic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	appruntime "github.com/lawzava/schematic/runtime"
	"github.com/lawzava/schematic/runtime/code"
	"github.com/lawzava/schematic/runtime/egress"
	"github.com/lawzava/schematic/runtime/integration"
)

// Header names the executor trusts, set by the embedded Caddy on every route
// that forwards here (reconcile/caddy overwrites client values).
const (
	HeaderEnvironment = appruntime.HeaderEnvironment
	HeaderRoute       = "X-Schematic-Route"
)

// Defaults, used when a Config field is zero.
const (
	DefaultTimeoutSeconds = 30
	DefaultRunsPerBlock   = 100
	DefaultMaxSteps       = 200
	DefaultMaxBody        = 1 << 20
	DefaultRetryBackoff   = 200 * time.Millisecond
	DefaultMaxCallDepth   = 8
	DefaultMaxEventDepth  = 3
	DefaultMaxEventRuns   = 16
	DefaultMaxEventQueue  = 64

	maxErrorText = 300
)

// Config wires an Executor.
type Config struct {
	// Data is the Data API, called in-process with the logic block as the
	// consumer. It is never reached over the network.
	Data http.Handler
	// Env is the environment this executor serves. Default "draft".
	Env    string
	Logger *slog.Logger
	// Now stamps run records. Default time.Now.
	Now func() time.Time
	// TimeoutUnit is the unit of timeoutSeconds. Default one second; tests
	// shorten it.
	TimeoutUnit time.Duration
	// RetryBackoff is the pause before the first retry; it doubles each time.
	RetryBackoff time.Duration
	// MaxEventRuns bounds the event-triggered runs that execute at once
	// (default DefaultMaxEventRuns). MaxEventQueue bounds how many more may
	// wait for a slot (default DefaultMaxEventQueue). An event beyond both is
	// dropped and recorded as rejected.
	MaxEventRuns  int
	MaxEventQueue int
	RunsPerBlock  int
	// MaxSteps bounds the steps one run may execute, which stops a cycle.
	MaxSteps int
	// MaxBody bounds an HTTP trigger's request body.
	MaxBody int64
	// Code builds and runs step.code nodes (runtime/code). Nil leaves them
	// unavailable: a code step then fails with a clear message.
	Code *code.Engine
	// Egress is the one outbound path (runtime/egress): email and HTTP over
	// an outbound edge to an integration block, from step.call and from code
	// nodes. Nil leaves them unavailable.
	Egress egress.Outbound
	// Credentials resolves the credential names of integration presets (the
	// environment values and secrets). The cmd layer fills it; the executor
	// never sees how the values are stored. Nil leaves every credential
	// missing, which stubs the integration.
	Credentials Credentials
	// OnRun, when set, hears every run record the executor keeps, right
	// after it is kept, on the goroutine that ran it. It must not block: the
	// cmd layer uses it to tell the UI that runs finished.
	OnRun func(Run)
	// OnCode, when set, hears that the build state of a code node of the
	// current model changed (see CodeStatuses), after the change is visible.
	// It must not block: the cmd layer uses it to tell the draft loop that a
	// build ended.
	OnCode func()
	// CodeRetryBase and CodeRetryMax bound the backoff between attempts to
	// build a code node after a temporary failure of the server (a full
	// build queue, a toolchain that did not answer, a file it could not
	// write); CodeRetryBudget bounds the time from the first attempt after
	// which the node fails instead. Defaults 1 s, 15 s and 3 minutes.
	CodeRetryBase, CodeRetryMax, CodeRetryBudget time.Duration
}

// Credentials resolves integration credential names (runtime/integration).
type Credentials = integration.Credentials

// Executor runs logic graphs. Replace its model with Swap whenever a new
// resource graph is applied.
type Executor struct {
	cfg    Config
	log    *slog.Logger
	model  atomic.Pointer[Model]
	swapMu sync.Mutex
	runs   *runLog
	seq    atomic.Int64
	integ  *integration.Runner
	data   http.Handler  // the tapped Data API
	sem    chan struct{} // slots for running event runs
	admit  chan struct{} // running plus waiting event runs
	wg     sync.WaitGroup
	code   codeState
	// root is the parent of every code preparation; Close cancels it.
	root      context.Context
	closeRoot context.CancelFunc
}

// New returns an executor with an empty model.
func New(cfg Config) *Executor {
	if cfg.Env == "" {
		cfg.Env = "draft"
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.TimeoutUnit <= 0 {
		cfg.TimeoutUnit = time.Second
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = DefaultRetryBackoff
	}
	if cfg.MaxEventRuns <= 0 {
		cfg.MaxEventRuns = DefaultMaxEventRuns
	}
	if cfg.MaxEventQueue <= 0 {
		cfg.MaxEventQueue = DefaultMaxEventQueue
	}
	if cfg.RunsPerBlock <= 0 {
		cfg.RunsPerBlock = DefaultRunsPerBlock
	}
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = DefaultMaxSteps
	}
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = DefaultMaxBody
	}
	e := &Executor{cfg: cfg, log: cfg.Logger, runs: newRunLog(cfg.RunsPerBlock), sem: make(chan struct{}, cfg.MaxEventRuns), admit: make(chan struct{}, cfg.MaxEventRuns+cfg.MaxEventQueue)}
	if e.log == nil {
		e.log = slog.Default()
	}
	e.root, e.closeRoot = context.WithCancel(context.Background())
	e.model.Store(&Model{Logics: map[string]*Block{}, routes: map[string]*Trigger{}, tables: map[string]string{}, exprs: &exprCache{}, Integrations: map[string]integration.Preset{}})
	e.data = e.tap(cfg.Data)
	e.integ = &integration.Runner{Out: cfg.Egress, Creds: cfg.Credentials, Env: cfg.Env}
	return e
}

// Swap atomically replaces the model. A run in flight keeps the model it
// started with.
func (e *Executor) Swap(m *Model) {
	if m == nil {
		m = &Model{Logics: map[string]*Block{}, routes: map[string]*Trigger{}, tables: map[string]string{}, exprs: &exprCache{}, Integrations: map[string]integration.Preset{}}
	}
	e.swapMu.Lock()
	defer e.swapMu.Unlock()
	m.generation = e.model.Load().generation + 1
	e.model.Store(m)
	// The run records of blocks the new model no longer has go, so the log
	// holds the current blocks only (issue #114).
	blocks := make(map[string]bool, len(m.Logics))
	for id := range m.Logics {
		blocks[id] = true
	}
	e.runs.retain(blocks)
	e.prepareCode(m)
}

// Generation numbers the published model: every Swap gives the model a new one,
// counting up from 1. The model the executor starts with has generation 0.
func (e *Executor) Generation() uint64 { return e.model.Load().generation }

// Runs returns the recent runs of a logic block, the last finished first.
func (e *Executor) Runs(block string) []Run { return e.runs.list(block) }

// Latest returns the latest outcome of every block that has one, ordered by
// block ID: the run that finished last, skipped schedule fires aside (they ran
// nothing). It is kept apart from the ring, so it outlives it. The UI marks a
// block whose last run failed from it.
func (e *Executor) Latest() []Run { return e.runs.latest() }

// record keeps a run record and tells OnRun.
func (e *Executor) record(r Run) {
	e.runs.add(r)
	if e.cfg.OnRun != nil {
		e.cfg.OnRun(r)
	}
}

// Wait blocks until every run started by an event or a schedule has finished.
func (e *Executor) Wait() { e.wg.Wait() }

// Close ends the background preparation of code nodes (builds and their
// retries) and waits for it. Runs are not affected; Wait waits for those.
func (e *Executor) Close() {
	e.closeRoot()
	e.code.prepare.Wait()
}

// Data returns the Data API handler that raises row events. Mount it where the
// Data API is served so writes from the frontend reach event triggers.
func (e *Executor) Data() http.Handler { return e.data }

type ctxKey int

const (
	keyCallDepth ctxKey = iota
	keyEventDepth
)

// Response is what a step.respond produced.
type Response struct {
	Status  int
	Headers map[string]string
	Body    any
	// encoded is Body as JSON, produced under the run's deadline and a byte cap.
	encoded []byte
}

// Result is the outcome of a run.
type Result struct {
	Run      Run
	Response *Response
	// Output is the output of the last step that ran.
	Output any
}

// Execute runs the graph of a logic block from one of its triggers.
func (e *Executor) Execute(ctx context.Context, block, trigger string, payload map[string]any) (Result, error) {
	m := e.model.Load()
	b := m.Logics[block]
	if b == nil {
		return Result{}, fmt.Errorf("unknown logic block %q", block)
	}
	t := b.Triggers[trigger]
	if t == nil {
		return Result{}, fmt.Errorf("logic block %q has no trigger %q", block, trigger)
	}
	return e.run(ctx, m, b, t, payload, false)
}

// Fire runs a schedule trigger. It is the callback of the cron adapter, which
// passes the generation of the model its jobs were activated with. A fire from
// another generation is an old job running between a Swap and the Activate
// that follows it: it is recorded as skipped and nothing runs.
func (e *Executor) Fire(ctx context.Context, block, trigger string, generation uint64) {
	m := e.model.Load()
	if generation != m.generation {
		now := e.cfg.Now().UTC()
		e.record(Run{
			ID: "r" + strconv.FormatInt(e.seq.Add(1), 10), Block: block, Trigger: trigger, TriggerKind: TriggerSchedule,
			Status: StatusSkipped, Error: fmt.Sprintf("the schedule was set up for model %d and model %d is current", generation, m.generation),
			StartedAt: now, EndedAt: now, Steps: []StepRun{},
		})
		return
	}
	b := m.Logics[block]
	if b == nil || b.Triggers[trigger] == nil || b.Triggers[trigger].Kind != TriggerSchedule {
		e.log.Warn("logic: schedule fired for an unknown trigger", "block", block, "trigger", trigger)
		return
	}
	payload := map[string]any{"time": e.cfg.Now().UTC().Format(time.RFC3339), "trigger": b.Triggers[trigger].Slug}
	_, _ = e.run(ctx, m, b, b.Triggers[trigger], payload, false)
}

type runState struct {
	ctx     context.Context
	e       *Executor
	m       *Model
	b       *Block
	t       *Trigger
	payload map[string]any
	steps   map[string]any
	rec     *Run
	resp    *Response
	last    any
	count   int
	invoked bool
}

// runTimeout is the deadline of one run of the block.
func (e *Executor) runTimeout(b *Block) time.Duration {
	secs := b.TimeoutSeconds
	if secs <= 0 {
		secs = DefaultTimeoutSeconds
	}
	return time.Duration(secs) * e.cfg.TimeoutUnit
}

// run executes one run. A deadline already on ctx (an event's, set when it was
// admitted) is kept when it is earlier than the block's timeout.
func (e *Executor) run(ctx context.Context, m *Model, b *Block, t *Trigger, payload map[string]any, invoked bool) (Result, error) {
	secs := b.TimeoutSeconds
	if secs <= 0 {
		secs = DefaultTimeoutSeconds
	}
	ctx, cancel := context.WithTimeout(ctx, e.runTimeout(b))
	defer cancel()
	rec := Run{
		ID: "r" + strconv.FormatInt(e.seq.Add(1), 10), Block: b.ID, Trigger: t.ID, TriggerKind: t.Kind,
		StartedAt: e.cfg.Now().UTC(), Steps: []StepRun{},
	}
	rs := &runState{e: e, m: m, b: b, t: t, payload: payload, steps: map[string]any{}, rec: &rec, invoked: invoked}
	err := rs.execute(ctx)
	rec.EndedAt = e.cfg.Now().UTC()
	rec.DurationMS = rec.EndedAt.Sub(rec.StartedAt).Milliseconds()
	switch {
	case err == nil:
		rec.Status = StatusOK
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		rec.Status, rec.Error = StatusTimeout, fmt.Sprintf("the run took longer than %d s", secs)
		err = fmt.Errorf("%w: %s", context.DeadlineExceeded, rec.Error)
	default:
		rec.Status, rec.Error = StatusError, clip(err.Error(), maxErrorText)
	}
	e.record(rec)
	// Only identifiers and timings reach the log: never payloads or outputs.
	e.log.Debug("logic run", "block", b.ID, "run", rec.ID, "trigger", t.ID, "status", rec.Status, "ms", rec.DurationMS)
	return Result{Run: rec, Response: rs.resp, Output: rs.last}, err
}

type item struct {
	step  *Step
	input any
}

func (rs *runState) execute(ctx context.Context) error {
	rs.ctx = ctx
	var queue []item
	for _, s := range rs.b.next[rs.t.ID+"\x00out"] {
		queue = append(queue, item{s, rs.payload})
	}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		it := queue[0]
		queue = queue[1:]
		rs.count++
		if rs.count > rs.e.cfg.MaxSteps {
			return fmt.Errorf("the run executed more than %d steps; the graph probably loops", rs.e.cfg.MaxSteps)
		}
		out, ports, err := rs.runStep(ctx, it.step, it.input)
		if err != nil {
			return fmt.Errorf("step %s: %w", it.step.label(), err)
		}
		rs.steps[it.step.Slug] = out
		rs.last = out
		for _, port := range ports {
			for _, next := range rs.b.next[it.step.ID+"\x00"+port] {
				queue = append(queue, item{next, out})
			}
		}
	}
	return nil
}

// runStep runs one step, retrying transient failures, and records it.
func (rs *runState) runStep(ctx context.Context, s *Step, input any) (out any, ports []string, err error) {
	start := time.Now()
	sr := StepRun{Node: s.ID, Slug: s.Slug, Kind: s.Kind}
	backoff := rs.e.cfg.RetryBackoff
	for {
		sr.Attempts++
		out, ports, err = rs.stepOnce(ctx, s, input)
		var ce *callError
		if err == nil || !errors.As(err, &ce) || !ce.Transient || sr.Attempts > rs.b.Retries || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff *= 2
	}
	sr.DurationMS = time.Since(start).Milliseconds()
	sr.Status = StatusOK
	if err != nil {
		sr.Status, sr.Error = StatusError, clip(err.Error(), maxErrorText)
		var ce *classedError
		if errors.As(err, &ce) {
			sr.ErrorClass = ce.class
		}
	}
	rs.rec.Steps = append(rs.rec.Steps, sr)
	return out, ports, err
}

// clip shortens s to at most n bytes, cut on a rune boundary, and marks the
// cut with "…".
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func (rs *runState) env(input any) map[string]any {
	return map[string]any{"input": input, "trigger": rs.payload, "steps": rs.steps}
}

func (rs *runState) eval(src string, input any) (any, error) {
	p, err := rs.m.exprs.get(src)
	if err != nil {
		return nil, err
	}
	return p.evalContext(rs.ctx, rs.env(input))
}

// template evaluates the "=" strings inside a literal JSON-like value.
func (rs *runState) template(v any, input any) (any, error) {
	switch v := v.(type) {
	case string:
		if rest, ok := strings.CutPrefix(v, "=="); ok {
			return "=" + rest, nil // "==x" is the literal "=x"
		}
		if src, ok := strings.CutPrefix(v, "="); ok {
			return rs.eval(src, input)
		}
		return v, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			r, err := rs.template(item, input)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			r, err := rs.template(item, input)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	}
	return v, nil
}

func (rs *runState) stepOnce(ctx context.Context, s *Step, input any) (any, []string, error) {
	switch s.Kind {
	case "step.condition":
		var cfg struct{ Expression string }
		if err := json.Unmarshal(s.Config, &cfg); err != nil {
			return nil, nil, err
		}
		v, err := rs.eval(cfg.Expression, input)
		if err != nil {
			return nil, nil, err
		}
		ok, isBool := v.(bool)
		if !isBool {
			return nil, nil, fmt.Errorf("a condition must give true or false, not %T", v)
		}
		if ok {
			return input, []string{"true"}, nil
		}
		return input, []string{"false"}, nil
	case "step.map":
		var cfg struct{ Fields map[string]string }
		if err := json.Unmarshal(s.Config, &cfg); err != nil {
			return nil, nil, err
		}
		out := make(map[string]any, len(cfg.Fields))
		for _, name := range sortedKeys(cfg.Fields) {
			v, err := rs.eval(cfg.Fields[name], input)
			if err != nil {
				return nil, nil, fmt.Errorf("field %s: %w", name, err)
			}
			out[name] = v
		}
		return out, []string{"out"}, nil
	case "step.call":
		out, err := rs.call(ctx, s, input)
		if err != nil {
			return nil, nil, err
		}
		return out, []string{"out"}, nil
	case "step.respond":
		resp, err := rs.respond(s, input)
		if err != nil {
			return nil, nil, err
		}
		if rs.resp == nil {
			rs.resp = resp
		}
		return resp.Body, nil, nil
	case "step.code":
		out, err := rs.codeStep(ctx, s, input)
		if err != nil {
			return nil, nil, err
		}
		return out, []string{"out"}, nil
	}
	return nil, nil, fmt.Errorf("unknown step kind %q", s.Kind)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// deniedHeaders may not be set by a respond step.
var deniedHeaders = map[string]bool{
	"Content-Length": true, "Transfer-Encoding": true, "Connection": true, "Set-Cookie": true,
	"Upgrade": true, "Keep-Alive": true, "Trailer": true, "Te": true,
}

func (rs *runState) respond(s *Step, input any) (*Response, error) {
	if rs.t.Kind != TriggerHTTP && !rs.invoked {
		return nil, errors.New("step.respond works only in graphs started by an HTTP trigger")
	}
	var cfg struct {
		Status  int
		Headers map[string]string
		Body    json.RawMessage
	}
	if err := json.Unmarshal(s.Config, &cfg); err != nil {
		return nil, err
	}
	if cfg.Status == 0 {
		cfg.Status = http.StatusOK
	}
	if cfg.Status < 200 || cfg.Status > 599 {
		return nil, fmt.Errorf("a response status must be 200 to 599, not %d", cfg.Status)
	}
	resp := &Response{Status: cfg.Status, Headers: map[string]string{}}
	for _, name := range sortedKeys(cfg.Headers) {
		canon := http.CanonicalHeaderKey(name)
		if deniedHeaders[canon] || len(canon) >= 12 && canon[:12] == "X-Schematic-" {
			return nil, fmt.Errorf("header %s cannot be set by a response", canon)
		}
		v, err := rs.template(cfg.Headers[name], input)
		if err != nil {
			return nil, fmt.Errorf("header %s: %w", canon, err)
		}
		text, err := headerText(rs.ctx, v)
		if err != nil {
			return nil, fmt.Errorf("header %s: %w", canon, err)
		}
		if containsCRLF(text) {
			return nil, fmt.Errorf("header %s has a line break", canon)
		}
		resp.Headers[canon] = text
	}
	if len(cfg.Body) == 0 {
		resp.Body = input
	} else {
		var body any
		if err := json.Unmarshal(cfg.Body, &body); err != nil {
			return nil, err
		}
		var err error
		if resp.Body, err = rs.template(body, input); err != nil {
			return nil, fmt.Errorf("body: %w", err)
		}
	}
	// Serialize now, under the run's deadline and a byte cap, so the response
	// is already bounded when it is written.
	switch b := resp.Body.(type) {
	case nil:
	case string:
		if len(b) > maxEncodeBytes {
			return nil, fmt.Errorf("body: %w", errTooLarge)
		}
	default:
		enc, err := encodeJSON(rs.ctx, b, maxEncodeBytes)
		if err != nil {
			return nil, fmt.Errorf("body: %w", err)
		}
		resp.encoded = enc
	}
	return resp, nil
}

func containsCRLF(s string) bool {
	for _, r := range s {
		if r == '\r' || r == '\n' {
			return true
		}
	}
	return false
}
