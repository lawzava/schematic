package logic

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/expr-lang/expr/vm"
	"github.com/lawzava/schematic/internal/logicexpr"
)

// Expressions use github.com/expr-lang/expr, a pure-Go expression language
// with no reflection into the host: the environment is a plain map of data, so
// there are no methods to call, and nothing can be assigned. The variables, the
// builtin allowlist, the size limits and the budget rewrite are the shared
// configuration in internal/logicexpr, which kinds also uses to check an
// expression when a block is saved.
//
// An evaluation is bounded four ways (see expression_guard.go for the last
// two): the VM memory budget; an operation budget that every predicate
// iteration and every string builtin spends from; a byte budget for the
// strings it builds, with a cap on any single value; and the run's context,
// which is checked on every operation. Error messages never repeat the
// expression or the values in it, because run records keep them: they name the
// failure and its position.

const (
	// exprMemoryBudget bounds what one evaluation may allocate, in the VM's
	// own unit (elements of arrays, maps and strings).
	exprMemoryBudget = 100_000
	// exprOpBudget bounds the operations of one evaluation. A million is
	// about a tenth of a second of work.
	exprOpBudget = 1_000_000
)

type program struct {
	p *vm.Program
}

// failure describes a run error without the expression text.
func failure(what string, err error) error { return logicexpr.Failure(what, err) }

func compileExpr(src string) (*program, error) {
	p, err := logicexpr.Compile(src, guardedFunctions())
	if err != nil {
		return nil, err
	}
	return &program{p: p}, nil
}

// eval runs the program over env, which holds the three roots.
func (p *program) eval(env map[string]any) (any, error) {
	return p.evalContext(context.Background(), env)
}

// evalContext is eval that also stops when ctx ends. A panic inside the VM
// becomes an error.
func (p *program) evalContext(ctx context.Context, env map[string]any) (out any, err error) {
	b := &budget{ctx: ctx, left: exprOpBudget, bytes: exprByteBudget}
	full := make(map[string]any, len(env)+1)
	for k, v := range env {
		full[k] = v
	}
	full[budgetVar] = b
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, errors.New("expression failed")
		}
		if b.err != nil {
			out, err = nil, b.err
		}
	}()
	machine := vm.VM{MemoryBudget: exprMemoryBudget}
	out, err = machine.Run(p.p, full)
	if err != nil && strings.Contains(err.Error(), "memory budget exceeded") {
		return nil, errors.New("expression used more than its memory budget")
	}
	if err != nil {
		return nil, failure("expression failed", err)
	}
	return out, nil
}

// exprCache compiles each distinct source once.
type exprCache struct {
	mu sync.Mutex
	m  map[string]*cached
}

type cached struct {
	p   *program
	err error
}

func (c *exprCache) get(src string) (*program, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*cached{}
	}
	e := c.m[src]
	if e == nil {
		e = &cached{}
		e.p, e.err = compileExpr(src)
		c.m[src] = e
	}
	return e.p, e.err
}
