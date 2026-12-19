package logic

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/lawzava/schematic/runtime/code"
)

// Code node states, as CodeStatus reports them.
const (
	CodeBuilding = "building"
	CodeReady    = "ready"
	CodeFailed   = "error"
)

// CodeStatus is the build state of one code node of a logic block: the status
// the block shows. A failed build carries the compiler's messages with file and
// line of the node's source and never a path of this machine.
type CodeStatus struct {
	Block string `json:"block"`
	Node  string `json:"node"`
	Slug  string `json:"slug,omitempty"`
	State string `json:"state"`
	Class string `json:"class,omitempty"`
	Error string `json:"error,omitempty"`
	// Note says why a node that reads building waits: its last attempt
	// failed for a reason of the server and it is retried.
	Note        string            `json:"note,omitempty"`
	Diagnostics []code.Diagnostic `json:"diagnostics,omitempty"`
}

// classedError carries the error class of a failed code step into its record.
type classedError struct {
	class string
	err   error
}

func (e *classedError) Error() string { return e.err.Error() }
func (e *classedError) Unwrap() error { return e.err }

func classed(err error) error {
	if c := code.ClassOf(err); c != "" {
		return &classedError{class: c, err: err}
	}
	return err
}

// codeState keeps the latest CodeStatus per node of the current model.
type codeState struct {
	mu      sync.Mutex
	model   *Model
	status  map[string]CodeStatus // by block \x00 node
	prepare sync.WaitGroup
	// cancel ends the preparation of model: a newer model replaces it.
	cancel context.CancelFunc
}

// CodeStatus lists the code nodes of a logic block with their build state,
// ordered by node ID.
func (e *Executor) CodeStatus(block string) []CodeStatus {
	e.code.mu.Lock()
	defer e.code.mu.Unlock()
	out := []CodeStatus{}
	for _, s := range e.code.status {
		if s.Block == block {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b CodeStatus) int { return cmp.Compare(a.Node, b.Node) })
	return out
}

// CodeStatuses lists the code nodes of every logic block of the current model
// with their build state, ordered by block and node ID. A node reads building
// from the Swap that brought its source until its background build ends.
func (e *Executor) CodeStatuses() []CodeStatus {
	e.code.mu.Lock()
	defer e.code.mu.Unlock()
	out := make([]CodeStatus, 0, len(e.code.status))
	for _, s := range e.code.status {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b CodeStatus) int {
		return cmp.Or(cmp.Compare(a.Block, b.Block), cmp.Compare(a.Node, b.Node))
	})
	return out
}

// WaitCode blocks until the background builds that Swap started have finished.
func (e *Executor) WaitCode() { e.code.prepare.Wait() }

// BuildCode builds every code node of m now and reports each one, ordered by
// block and node ID. It loads nothing: promote uses it to refuse a model whose
// code does not build. A nil engine reports every node as unavailable.
func BuildCode(ctx context.Context, eng *code.Engine, m *Model) []CodeStatus {
	var out []CodeStatus
	for _, cs := range codeSteps(m) {
		_, err := buildStep(ctx, eng, cs.step)
		out = append(out, codeStatusOf(nil, cs, err))
	}
	return out
}

// errNoEngine is the build error of every code node on a server without a
// code engine.
var errNoEngine = &code.BuildError{Class: code.ClassUnavailable, Msg: "code nodes are not available: this server has no code engine"}

// buildStep builds the source of a step.code (a cache hit unless it changed).
func buildStep(ctx context.Context, eng *code.Engine, s *Step) (*code.Module, error) {
	if eng == nil {
		return nil, errNoEngine
	}
	src, err := codeSource(s)
	if err != nil {
		return nil, err
	}
	return eng.Build(ctx, src)
}

// codeNode is a step.code with the block that owns it.
type codeNode struct {
	block *Block
	step  *Step
}

func codeSteps(m *Model) []codeNode {
	var out []codeNode
	for _, id := range sortedKeys(m.Logics) {
		b := m.Logics[id]
		for _, sid := range sortedKeys(b.Steps) {
			if b.Steps[sid].Kind == "step.code" {
				out = append(out, codeNode{b, b.Steps[sid]})
			}
		}
	}
	return out
}

// BusyNote is the note of a code node whose last build attempt failed for a
// reason of the server and that is retried.
const BusyNote = "The build service is busy; retrying."

// Defaults of the retry after a temporary build failure (Config.CodeRetry*).
const (
	defaultCodeRetryBase   = time.Second
	defaultCodeRetryMax    = 15 * time.Second
	defaultCodeRetryBudget = 3 * time.Minute
)

// prepareCode builds and loads every code node of a freshly swapped model in
// the background, so the first run does not wait for the compiler. A build
// that fails for a reason of the server (code.Temporary: a full build queue, a
// toolchain that did not answer or did not start, a file it could not write)
// is tried again with backoff while the node reads building with BusyNote,
// until it builds or fails for a reason of its source. CodeRetryBudget is one
// deadline for the whole preparation of a node: every attempt and every wait
// runs under it, so a long attempt is cut off when it ends. A newer model
// and Close end it at once, and leave the status to whoever replaced it.
func (e *Executor) prepareCode(m *Model) {
	e.code.mu.Lock()
	e.code.model = m
	e.code.status = map[string]CodeStatus{}
	if e.code.cancel != nil {
		e.code.cancel() // the preparation of the model this one replaces ends
	}
	modelCtx, cancel := context.WithCancel(e.root)
	e.code.cancel = cancel
	eng := e.cfg.Code
	steps := codeSteps(m)
	for _, cs := range steps {
		st := CodeStatus{Block: cs.block.ID, Node: cs.step.ID, Slug: cs.step.Slug, State: CodeBuilding}
		e.code.status[statusKey(cs.block.ID, cs.step.ID)] = st
	}
	e.code.mu.Unlock()
	if eng == nil {
		for _, cs := range steps {
			e.setCodeStatus(m, cs, errNoEngine)
		}
		return
	}
	base := cmp.Or(e.cfg.CodeRetryBase, defaultCodeRetryBase)
	most := cmp.Or(e.cfg.CodeRetryMax, defaultCodeRetryMax)
	budget := cmp.Or(e.cfg.CodeRetryBudget, defaultCodeRetryBudget)
	for _, cs := range steps {
		e.code.prepare.Add(1)
		go func() {
			defer e.code.prepare.Done()
			ctx, cancel := context.WithTimeout(modelCtx, budget)
			defer cancel()
			wait := base
			for {
				err := prepareStep(ctx, eng, cs)
				if modelCtx.Err() != nil {
					return // a newer model or Close: this status is no longer shown
				}
				if err == nil || !code.Temporary(err) || ctx.Err() != nil {
					e.setCodeStatus(m, cs, err)
					return
				}
				e.log.Info("code: build failed for a reason of the server; retrying", "block", cs.block.ID, "node", cs.step.ID, "in", wait, "err", err)
				e.setCodeNote(m, cs, BusyNote)
				t := time.NewTimer(wait)
				select {
				case <-t.C:
				case <-ctx.Done():
					t.Stop()
					if modelCtx.Err() == nil {
						e.setCodeStatus(m, cs, err) // the budget ended while it waited
					}
					return
				}
				wait = min(wait*2, most)
			}
		}()
	}
}

// prepareStep is one attempt to build and load a code node, under the
// preparation's deadline.
func prepareStep(ctx context.Context, eng *code.Engine, cs codeNode) error {
	mod, err := buildStep(ctx, eng, cs.step)
	if err == nil {
		err = eng.Prepare(ctx, mod, capsOf(cs.block))
	}
	return err
}
func statusKey(block, node string) string { return block + "\x00" + node }

// codeStatusOf is the status of a code node after its build (and load) ended
// with err. The status is shown to people and to the model: an error that is
// not the engine's own (which names no host path) is replaced by a plain
// sentence, and the original goes to log.
func codeStatusOf(log *slog.Logger, cs codeNode, err error) CodeStatus {
	st := CodeStatus{Block: cs.block.ID, Node: cs.step.ID, Slug: cs.step.Slug, State: CodeReady}
	if err == nil {
		return st
	}
	var be *code.BuildError
	switch {
	case errors.As(err, &be):
	case errors.Is(err, context.DeadlineExceeded):
		be = &code.BuildError{Class: code.ClassTimeout, Msg: "the build did not finish in time"}
	case errors.Is(err, context.Canceled):
		be = &code.BuildError{Class: code.ClassUnavailable, Msg: "the build was cancelled"}
	default:
		if log != nil {
			log.Warn("code: prepare a code node", "block", cs.block.ID, "node", cs.step.ID, "err", err)
		}
		be = &code.BuildError{Class: code.ClassUnavailable, Msg: "the server could not prepare the code"}
	}
	st.State, st.Class, st.Error, st.Diagnostics = CodeFailed, be.Class, clip(be.Msg, 2000), be.Diagnostics
	return st
}

// setCodeStatus records how the build of a node of m ended, unless a newer
// model replaced m, and tells OnCode when the state changed.
func (e *Executor) setCodeStatus(m *Model, cs codeNode, err error) {
	e.putCodeStatus(m, codeStatusOf(e.log, cs, err))
}

// setCodeNote shows that a node of m still builds, and why it waits.
func (e *Executor) setCodeNote(m *Model, cs codeNode, note string) {
	e.putCodeStatus(m, CodeStatus{Block: cs.block.ID, Node: cs.step.ID, Slug: cs.step.Slug, State: CodeBuilding, Note: note})
}

func (e *Executor) putCodeStatus(m *Model, st CodeStatus) {
	e.code.mu.Lock()
	key := statusKey(st.Block, st.Node)
	old, had := e.code.status[key]
	if e.code.model != m || had && old.State == st.State && old.Error == st.Error && old.Note == st.Note {
		e.code.mu.Unlock()
		return // a newer model replaced this one, or nothing changed
	}
	e.code.status[key] = st
	e.code.mu.Unlock()
	if e.cfg.OnCode != nil {
		e.cfg.OnCode()
	}
}

// codeSource reads a step.code's config. Its errors are errors of the source.
func codeSource(s *Step) (string, error) {
	var cfg struct{ Language, Source string }
	if err := json.Unmarshal(s.Config, &cfg); err != nil {
		return "", &code.BuildError{Class: code.ClassBuild, Msg: "the step's config is not valid: " + err.Error()}
	}
	if cfg.Language != "" && cfg.Language != "go" {
		return "", &code.BuildError{Class: code.ClassBuild, Msg: fmt.Sprintf("code nodes are written in Go, not %q", cfg.Language)}
	}
	return cfg.Source, nil
}

// capsOf is the set of host functions a logic block's edges grant.
func capsOf(b *Block) code.Caps {
	var c code.Caps
	for _, l := range b.Links {
		switch l.Kind {
		case "data":
			c.Data = true
		case "logic":
			c.Logic = true
		case "integration":
			c.Outbound = true
		}
	}
	return c
}

// codeStep runs a step.code: it builds the node's source (a cache hit unless it
// changed) and runs it with the host functions of the block's edges.
func (rs *runState) codeStep(ctx context.Context, s *Step, input any) (any, error) {
	eng := rs.e.cfg.Code
	if eng == nil {
		return nil, classed(errNoEngine)
	}
	src, err := codeSource(s)
	if err != nil {
		return nil, err
	}
	cs := codeNode{rs.b, s}
	mod, err := eng.Build(ctx, src)
	if ctx.Err() == nil && !code.Temporary(err) {
		// A run that ended while it waited for the build, or a failure of
		// the server that the background build retries, says nothing about
		// the source.
		rs.e.setCodeStatus(rs.m, cs, err)
	}
	if err != nil {
		return nil, classed(err)
	}
	// The input is bounded like any payload that leaves the evaluator.
	raw, err := encodeJSON(ctx, input, maxEncodeBytes)
	if err != nil {
		return nil, fmt.Errorf("input for the code node: %w", err)
	}
	res, err := eng.Run(ctx, mod, raw, rs.codeHost())
	if err != nil {
		return nil, classed(err)
	}
	var out any
	if err := json.Unmarshal(res.Output, &out); err != nil {
		return nil, classed(&code.RunError{Class: code.ClassCode, Msg: "the code node returned something that is not JSON"})
	}
	return out, nil
}

// codeHost builds the host functions of a run: one per kind of edge the logic
// block has. Without an edge of a kind the field stays nil and the engine
// creates no such function at all.
func (rs *runState) codeHost() code.Host {
	var h code.Host
	caps := capsOf(rs.b)
	if caps.Data {
		h.Data = func(ctx context.Context, req []byte) ([]byte, error) {
			var r struct {
				Action, Table string
				Input         map[string]any
			}
			if err := json.Unmarshal(req, &r); err != nil {
				return nil, errors.New("the request is not valid JSON")
			}
			owner, ok := rs.m.tables[r.Table]
			if !ok {
				return nil, fmt.Errorf("unknown table %q", r.Table)
			}
			link, err := rs.b.link("", owner)
			if err != nil {
				return nil, err
			}
			if r.Input == nil {
				r.Input = map[string]any{}
			}
			out, err := rs.callData(ctx, link, r.Action, r.Table, r.Input)
			if err != nil {
				return nil, err
			}
			return encodeJSON(ctx, out, maxEncodeBytes)
		}
	}
	if caps.Logic {
		h.Logic = func(ctx context.Context, req []byte) ([]byte, error) {
			var r struct {
				Target, Action string
				Input          map[string]any
			}
			if err := json.Unmarshal(req, &r); err != nil {
				return nil, errors.New("the request is not valid JSON")
			}
			link, err := rs.b.link("", r.Target)
			if err != nil {
				return nil, err
			}
			if link.Kind != "logic" {
				return nil, fmt.Errorf("%s is not a logic block", link.Slug)
			}
			if r.Input == nil {
				r.Input = map[string]any{}
			}
			out, err := rs.callLogic(ctx, link, r.Action, r.Input)
			if err != nil {
				return nil, err
			}
			return encodeJSON(ctx, out, maxEncodeBytes)
		}
	}
	if caps.Outbound {
		h.Outbound = func(ctx context.Context, req []byte) ([]byte, error) {
			var r struct {
				Target, Action string
				Input          map[string]any
			}
			if err := json.Unmarshal(req, &r); err != nil {
				return nil, errors.New("the request is not valid JSON")
			}
			link, err := rs.b.link("outbound", r.Target)
			if err != nil {
				return nil, err
			}
			if r.Input == nil {
				r.Input = map[string]any{}
			}
			out, err := rs.callOutbound(ctx, link, r.Action, r.Input)
			if err != nil {
				return nil, err
			}
			return encodeJSON(ctx, out, maxEncodeBytes)
		}
	}
	return h
}
