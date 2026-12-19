// Package logicexpr is the one configuration of logic expressions
// (docs/block-catalog-and-model.md section 3.1): the variables an expression
// sees, the builtins it may call, its size limits and the tree rewrite that
// charges the runtime budget. runtime/logic compiles with it to run
// expressions, and kinds compiles with it to check them when a block is saved,
// so the two cannot drift. The package does no I/O and depends on nothing in
// this module.
//
// Error messages never repeat the expression or the values in it, because run
// records and validation problems keep them: they name the failure and its
// position.
package logicexpr

import (
	"errors"
	"fmt"
	"slices"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/file"
	"github.com/expr-lang/expr/types"
	"github.com/expr-lang/expr/vm"
)

// Roots are the only variables an expression can name: input (the data that
// reached the step), trigger (the payload that started the run) and steps
// (outputs of finished steps by slug).
var Roots = []string{"input", "trigger", "steps"}

// Builtins are the builtins an expression may call. Every other builtin is
// switched off. The clock, the file system, the network, JSON helpers and
// repeat are not on the list.
var Builtins = []string{
	"len", "string", "int", "float", "abs", "ceil", "floor", "round", "min", "max", "sum", "mean", "median",
	"upper", "lower", "trim", "trimPrefix", "trimSuffix", "split", "join", "replace", "indexOf", "lastIndexOf",
	"hasPrefix", "hasSuffix", "first", "last", "take", "keys", "values", "sort", "sortBy", "reverse", "uniq", "concat", "flatten",
	"filter", "map", "all", "any", "none", "one", "count", "find", "findIndex", "findLast", "findLastIndex", "groupBy", "reduce",
}

const (
	// MaxNodes bounds the size of one expression.
	MaxNodes = 400
	// MaxSource bounds the text of one expression.
	MaxSource = 4096

	// BudgetVar is the hidden variable that holds the evaluation's budget,
	// BudgetFunc the function every predicate calls to spend from it, and
	// AddFunc the function that replaces the + operator.
	BudgetVar  = "__budget"
	BudgetFunc = "__spend"
	AddFunc    = "__add"
)

// Guarded are the functions the runtime implements with the budget as their
// first argument. A function of a builtin's name takes the place of that
// builtin; the rewrite passes the budget to every call of one.
var Guarded = []string{
	AddFunc, "replace", "join", "split", "string", "flatten",
	"upper", "lower", "trim", "trimPrefix", "trimSuffix", "indexOf", "lastIndexOf", "hasPrefix", "hasSuffix",
}

// Func is the implementation of a guarded function or of BudgetFunc.
type Func = func(params ...any) (any, error)

// Compile compiles src with the shared configuration. impl gives BudgetFunc and
// every Guarded function; with a nil impl they are stubs that fail when run,
// which is enough to check an expression.
func Compile(src string, impl map[string]Func) (*vm.Program, error) {
	if len(src) > MaxSource {
		return nil, fmt.Errorf("expression is longer than %d characters", MaxSource)
	}
	env := make(types.Map, len(Roots)+1)
	for _, k := range Roots {
		env[k] = types.Any
	}
	env[BudgetVar] = types.Any
	fn := func(name string) (Func, error) {
		if impl == nil {
			return stub, nil
		}
		f := impl[name]
		if f == nil {
			return nil, fmt.Errorf("logic expressions: no implementation of %s", name)
		}
		return f, nil
	}
	spend, err := fn(BudgetFunc)
	if err != nil {
		return nil, err
	}
	m := &meter{}
	opts := []expr.Option{expr.Env(env), expr.MaxNodes(MaxNodes), expr.DisableAllBuiltins(), expr.Function(BudgetFunc, spend), expr.Patch(m)}
	for _, b := range Builtins {
		opts = append(opts, expr.EnableBuiltin(b))
	}
	for _, name := range Guarded {
		f, err := fn(name)
		if err != nil {
			return nil, err
		}
		opts = append(opts, expr.Function(name, f))
	}
	p, err := expr.Compile(src, opts...)
	if err != nil {
		return nil, Failure("invalid expression", err)
	}
	if m.dynamicPattern {
		return nil, errors.New("invalid expression: matches needs a pattern written in the expression")
	}
	return p, nil
}

// Check reports whether src compiles, with the error Compile would give.
func Check(src string) error {
	_, err := Compile(src, nil)
	return err
}

func stub(...any) (any, error) { return nil, errors.New("expression failed") }

// Failure describes a compile or run error without the expression text. A
// *file.Error carries the position; its message may quote the source.
func Failure(what string, err error) error {
	var fe *file.Error
	if errors.As(err, &fe) && fe.Line > 0 {
		return fmt.Errorf("%s at %d:%d", what, fe.Line, fe.Column)
	}
	return errors.New(what)
}

// meter rewrites the tree so that the budget is charged. It wraps the body of
// every predicate in `__spend(__budget) ?? body`, turns each + into __add, and
// passes the budget to every guarded call.
type meter struct{ dynamicPattern bool }

func budgetArg() ast.Node { return &ast.IdentifierNode{Value: BudgetVar} }

func (m *meter) Visit(node *ast.Node) {
	switch n := (*node).(type) {
	case *ast.PredicateNode:
		n.Node = &ast.BinaryNode{
			Operator: "??",
			Left:     &ast.CallNode{Callee: &ast.IdentifierNode{Value: BudgetFunc}, Arguments: []ast.Node{budgetArg()}},
			Right:    n.Node,
		}
	case *ast.BinaryNode:
		switch n.Operator {
		case "+":
			ast.Patch(node, &ast.CallNode{Callee: &ast.IdentifierNode{Value: AddFunc}, Arguments: []ast.Node{budgetArg(), n.Left, n.Right}})
		case "matches":
			// A pattern taken from data would be compiled on every run.
			if _, literal := n.Right.(*ast.StringNode); !literal {
				m.dynamicPattern = true
			}
		}
	case *ast.CallNode:
		id, ok := n.Callee.(*ast.IdentifierNode)
		if !ok || id.Value == AddFunc || !slices.Contains(Guarded, id.Value) {
			return
		}
		if first, ok := firstArg(n); ok && first == BudgetVar {
			return
		}
		n.Arguments = append([]ast.Node{budgetArg()}, n.Arguments...)
	}
}

func firstArg(n *ast.CallNode) (string, bool) {
	if len(n.Arguments) == 0 {
		return "", false
	}
	id, ok := n.Arguments[0].(*ast.IdentifierNode)
	if !ok {
		return "", false
	}
	return id.Value, true
}
