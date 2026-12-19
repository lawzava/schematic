package kinds_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

// Issue #77: a logic expression that does not compile is a validation problem
// on its field when the block is saved, not a failure when the step runs. The
// problem names the field and a position, never the expression text.
func TestM42ExpressionValidatedAtEditTime(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "logic", 0, `{}`))
	f.invalid(`node `+gid(2)+` /fields/total: invalid expression at 1:6`,
		node(2, "step.map", 1, `{"fields":{"total":"input.("}}`))
	f.invalid(`/expression: invalid expression`, node(3, "step.condition", 1, `{"expression":"input.qty >"}`))
	f.invalid(`/input/values/name: invalid expression`, node(4, "step.call", 1, `{"input":{"values":{"name":"=upper(input.name"}}}`))
	f.invalid(`/headers/X-Total: invalid expression`, node(5, "step.respond", 1, `{"headers":{"X-Total":"=len(input"}}`))
	f.invalid(`/body/items/1: invalid expression`, node(5, "step.respond", 1, `{"body":{"items":["ok","=input.)"]}}`))
	// A builtin outside the allowlist, the clock for example, is refused too.
	f.invalid(`/fields/at: invalid expression`, node(2, "step.map", 1, `{"fields":{"at":"now()"}}`))
	// A pattern taken from data is refused, as the runtime would.
	f.invalid(`/expression: invalid expression: matches needs a pattern written in the expression`,
		node(3, "step.condition", 1, `{"expression":"input.name matches input.pattern"}`))

	// Valid expressions pass, with the variables, guarded builtins and "="
	// escapes the runtime uses; "==" is a literal, not an expression.
	f.ok(
		node(2, "step.map", 1, `{"fields":{"total":"input.qty * 2","name":"upper(trigger.body.name) + \"!\"","id":"trigger.params.id","n":"len(steps.load.rows)"}}`),
		node(3, "step.condition", 1, `{"expression":"input.name matches \"^a\" && any(input.tags, # == \"x\")"}`),
		node(4, "step.call", 1, `{"input":{"values":{"name":"=join(split(input.name, \" \"), \"-\")","note":"==(not an expression"},"limit":10}}`),
		node(5, "step.respond", 1, `{"headers":{"X-Total":"=string(len(input))"},"body":{"items":["ok","=input.items"]}}`),
	)
	// The message never repeats the expression.
	err := f.apply(model.ActorUser, model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(`{"fields":{"secret":"input.(\"s3cret-value\""}}`)})
	if err == nil || strings.Contains(err.Error(), "s3cret-value") {
		t.Fatalf("error = %v; want a problem without the source text", err)
	}
}

// Issue #77: a model stored before the check keeps loading and compiling, and an
// edit that leaves an old bad expression as it was stays allowed, so the rest
// of the step can still change. Validation applies to what an edit writes.
func TestM42ExistingBadExpressionStillLoads(t *testing.T) {
	const bad = `{"fields":{"total":"input.(","name":"input.name"}}`
	path := filepath.Join(t.TempDir(), "model.db")
	raw, err := model.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := raw.CreateProject(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	seed := model.Change{ProjectID: p.ID, IdempotencyKey: "seed", Actor: model.Actor{Type: model.ActorUser},
		Ops: []model.Op{node(1, "logic", 0, `{}`), node(2, "step.map", 1, bad)}}
	if _, err := raw.Apply(context.Background(), seed); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := model.Open(path, model.WithValidator(kinds.NewValidator(kinds.New())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	snap, err := s.Snapshot(context.Background(), p.ID)
	if err != nil || len(snap.Nodes) != 2 {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
	nodes := make([]compile.Node, len(snap.Nodes))
	for i, n := range snap.Nodes {
		nodes[i] = compile.Node{ID: n.ID, Kind: n.Kind, KindVersion: n.KindVersion, ParentID: n.ParentID, Slug: n.Slug, Config: n.Config}
	}
	if _, problems := compile.Compile(compile.Snapshot{ProjectID: p.ID, Registry: kinds.New(), Nodes: nodes},
		compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft"}); len(problems) != 0 {
		t.Fatalf("a stored bad expression stops compilation: %+v", problems)
	}
	f := &graphFixture{t: t, s: s, project: p.ID, rev: 1, seq: 1}
	f.ok(model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(`{"fields":{"total":"input.(","name":"upper(input.name)"}}`)})
	f.ok(model.NodeRename{ID: gid(2), Slug: "shape"})
	// A changed expression is checked again.
	f.invalid(`/fields/total: invalid expression`, model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(`{"fields":{"total":"input.((","name":"input.name"}}`)})
}
