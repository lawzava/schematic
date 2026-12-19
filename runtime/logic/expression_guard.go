package logic

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/expr-lang/expr/builtin"
	"github.com/expr-lang/expr/vm/runtime"
	"github.com/lawzava/schematic/internal/logicexpr"
)

// Guarded builtins and operators.
//
// The VM's memory budget counts array and map elements, not the bytes of a
// string, and it checks a builtin's output after the builtin allocated it. So
// the operations that can build a value larger than their inputs are replaced
// by versions that compute the result size first and fail with a budget error
// before allocating:
//
//	+ (strings)     both lengths added, against maxValueBytes
//	replace         occurrences x replacement length, against maxValueBytes
//	join            elements plus separators, against maxValueBytes
//	split           piece count, against maxValueItems
//	string, flatten walk a whole value (expression_walk.go): bounded JSON
//	                text, and a charged, capped walk
//
// A value can also be small in memory and enormous when serialized, because
// lists share references. Everything that leaves the evaluator goes through
// encodeJSON (encode.go), which has a byte cap and checks the context.
//
// Each of them, and the string builtins that only read or copy their input
// (upper, lower, trim, trimPrefix, trimSuffix, indexOf, lastIndexOf, hasPrefix,
// hasSuffix), spends operations in proportion to the input length. The bytes a
// guarded builtin builds are also charged to one byte budget per evaluation,
// so a loop cannot make many big values either.
//
// repeat is not in the allowlist. The remaining allowed builtins build nothing
// larger than their input: len, string, int, float, abs, ceil, floor, round,
// min, max, sum, mean, median, first, last, take, keys, values, sort, sortBy,
// reverse, uniq, flatten, filter, map, all, any, none, one, count, find,
// findIndex, findLast, findLastIndex, groupBy and reduce. concat builds at
// most the sum of its inputs and the VM charges its elements to the memory
// budget. Their inputs are bounded by the request body limit, every predicate
// iteration spends an operation, and the context is checked on each.

const (
	// maxValueBytes caps one string an expression builds.
	maxValueBytes = 1 << 20
	// maxValueItems caps one list an expression builds.
	maxValueItems = 1 << 20
	// exprByteBudget caps all the bytes the guarded builtins build in one
	// evaluation.
	exprByteBudget = 16 << 20
	// bytesPerOp is how many bytes of input one operation pays for.
	bytesPerOp = 256

	budgetVar = logicexpr.BudgetVar
	addFunc   = logicexpr.AddFunc
)

// budget counts what one evaluation spends. Its fields are unexported and it
// has no exported methods, so an expression that names it can do nothing with
// it.
type budget struct {
	ctx   context.Context
	left  int // operations
	bytes int // bytes the guarded builtins may still build
	err   error
}

var (
	errBudget = errors.New("expression used more than its operation budget")
	errSize   = errors.New("expression built more than its size budget allows")
)

// spend charges n operations and checks the context.
func (b *budget) spend(n int) error {
	if b.err != nil {
		return b.err
	}
	b.left -= n
	if b.left < 0 {
		b.err = errBudget
	} else if err := b.ctx.Err(); err != nil {
		b.err = fmt.Errorf("expression stopped: %w", err)
	}
	return b.err
}

// scan charges for reading n bytes or elements.
func (b *budget) scan(n int) error { return b.spend(1 + n/bytesPerOp) }

// build charges for building n bytes: operations, the byte budget, and the
// per-value cap. It must be called before the allocation.
func (b *budget) build(n int64) error {
	if b.err != nil {
		return b.err
	}
	if n > maxValueBytes || n > int64(b.bytes) {
		b.err = errSize
		return b.err
	}
	b.bytes -= int(n)
	return b.scan(int(n))
}

// spendOps is the function injected into every predicate.
func spendOps(params ...any) (any, error) {
	b, ok := params[0].(*budget)
	if !ok {
		return nil, errors.New("expression failed")
	}
	return nil, b.spend(1)
}

// guard is a function that gets the evaluation's budget first.
type guard func(b *budget, args []any) (any, error)

var guards = map[string]guard{
	addFunc:   guardAdd,
	"replace": guardReplace,
	"join":    guardJoin,
	"split":   guardSplit,
	"string":  guardString,
	"flatten": guardFlatten,
}

func init() {
	// String builtins that only read or copy: delegate to the stock builtin
	// after charging for the input.
	for _, name := range []string{"upper", "lower"} {
		guards[name] = delegate(name, true)
	}
	for _, name := range []string{"trim", "trimPrefix", "trimSuffix", "indexOf", "lastIndexOf", "hasPrefix", "hasSuffix"} {
		guards[name] = delegate(name, false)
	}
}

// guardedFunctions gives the implementation of every guard and of the budget
// function, by name, for logicexpr.Compile. logicexpr.Guarded lists the names
// its rewrite passes the budget to; Compile fails if one has no guard here.
func guardedFunctions() map[string]logicexpr.Func {
	out := map[string]logicexpr.Func{logicexpr.BudgetFunc: spendOps}
	for name, g := range guards {
		out[name] = func(params ...any) (any, error) {
			if len(params) == 0 {
				return nil, errors.New("expression failed")
			}
			b, ok := params[0].(*budget)
			if !ok {
				return nil, errors.New("expression failed")
			}
			out, err := g(b, params[1:])
			if b.err != nil {
				return nil, b.err
			}
			return out, err
		}
	}
	return out
}

// textSize is the number of bytes in the string arguments.
func textSize(args []any) int {
	n := 0
	for _, a := range args {
		if s, ok := a.(string); ok {
			n += len(s)
		}
	}
	return n
}

func delegate(name string, copies bool) guard {
	return func(b *budget, args []any) (any, error) {
		n := textSize(args)
		var err error
		if copies {
			err = b.build(int64(n))
		} else {
			err = b.scan(n)
		}
		if err != nil {
			return nil, err
		}
		f := builtin.Builtins[builtin.Index[name]]
		switch {
		case f.Func != nil:
			return f.Func(args...)
		case f.Fast != nil && len(args) == 1:
			return f.Fast(args[0]), nil
		}
		return nil, errors.New("expression failed")
	}
}

func guardAdd(b *budget, args []any) (any, error) {
	if len(args) != 2 {
		return nil, errors.New("expression failed")
	}
	l, lok := args[0].(string)
	r, rok := args[1].(string)
	if lok && rok {
		if err := b.build(int64(len(l)) + int64(len(r))); err != nil {
			return nil, err
		}
	} else if err := b.spend(1); err != nil {
		return nil, err
	}
	return runtime.Add(args[0], args[1]), nil
}

func guardReplace(b *budget, args []any) (any, error) {
	if len(args) != 3 && len(args) != 4 {
		return nil, errors.New("expression failed")
	}
	s, ok1 := args[0].(string)
	old, ok2 := args[1].(string)
	repl, ok3 := args[2].(string)
	if !ok1 || !ok2 || !ok3 {
		return nil, errors.New("expression failed")
	}
	limit := -1
	if len(args) == 4 {
		limit = runtime.ToInt(args[3])
	}
	var found int64
	if old == "" {
		found = int64(utf8.RuneCountInString(s)) + 1
	} else {
		found = int64(strings.Count(s, old))
	}
	if limit >= 0 {
		found = min(found, int64(limit))
	}
	size := int64(len(s)) + found*(int64(len(repl))-int64(len(old)))
	if err := b.build(max(size, int64(len(s)))); err != nil {
		return nil, err
	}
	return strings.Replace(s, old, repl, limit), nil
}

func guardJoin(b *budget, args []any) (any, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, errors.New("expression failed")
	}
	glue := ""
	if len(args) == 2 {
		g, ok := args[1].(string)
		if !ok {
			return nil, errors.New("expression failed")
		}
		glue = g
	}
	var parts []string
	switch v := args[0].(type) {
	case []string:
		parts = v
	case []any:
		parts = make([]string, 0, min(len(v), 1024))
		total := int64(0)
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, errors.New("expression failed")
			}
			total += int64(len(s))
			if total > maxValueBytes {
				b.err = errSize
				return nil, b.err
			}
			parts = append(parts, s)
		}
	default:
		return nil, errors.New("expression failed")
	}
	size := int64(len(glue)) * int64(max(len(parts)-1, 0))
	for _, s := range parts {
		size += int64(len(s))
		if size > maxValueBytes {
			b.err = errSize
			return nil, b.err
		}
	}
	if err := b.build(size); err != nil {
		return nil, err
	}
	return strings.Join(parts, glue), nil
}

func guardSplit(b *budget, args []any) (any, error) {
	if len(args) != 2 && len(args) != 3 {
		return nil, errors.New("expression failed")
	}
	s, ok1 := args[0].(string)
	sep, ok2 := args[1].(string)
	if !ok1 || !ok2 {
		return nil, errors.New("expression failed")
	}
	n := -1
	if len(args) == 3 {
		n = runtime.ToInt(args[2])
	}
	var pieces int64
	if sep == "" {
		pieces = int64(utf8.RuneCountInString(s))
	} else {
		pieces = int64(strings.Count(s, sep)) + 1
	}
	if n >= 0 {
		pieces = min(pieces, int64(n))
	}
	if pieces > maxValueItems {
		b.err = errSize
		return nil, b.err
	}
	// The pieces are substrings of s, but each costs a string header.
	if err := b.build(int64(len(s)) + pieces*16); err != nil {
		return nil, err
	}
	parts := strings.SplitN(s, sep, n)
	out := make([]any, len(parts))
	for i, p := range parts {
		out[i] = p
	}
	return out, nil
}
