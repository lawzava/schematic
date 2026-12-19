package kinds_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

func httpTrigger(i, parent int, method, path string) model.NodeAdd {
	cfg, _ := json.Marshal(map[string]string{"method": method, "path": path})
	return node(i, "trigger.http", parent, string(cfg))
}

// Issue #78: trigger.http paths take {name} segments. A malformed pattern is a
// validation problem on /path, never a panic, and two triggers of one logic
// block with the same method that can match the same path are refused.
func TestM42HTTPTriggerPathPatternsValidatedAtEditTime(t *testing.T) {
	const (
		segment  = "/path: A path parameter must be a whole segment written {name}."
		name     = "/path: A path parameter name must be a letter or _ followed by letters, digits or _."
		overlaps = "two HTTP triggers of one logic block with the same method cannot match the same path."
	)
	f := graph(t)
	f.ok(node(1, "logic", 0, `{}`), node(2, "logic", 0, `{}`))
	for path, want := range map[string]string{
		"/orders/{id":       segment,
		"/orders/x{id}":     segment,
		"/orders/{}":        name,
		"/orders/{1d}":      name,
		"/orders/{id}/{id}": `/path: Path parameter "id" appears twice.`,
		"/files/{rest...}":  "/path: {name...} is not supported: a parameter matches one segment.",
		"/orders/{$}":       "/path: {$} is not supported: a trigger path always matches exactly.",
		"/orders/*":         "/path: HTTP trigger path cannot contain *, [, ] or %; use {name} for a segment that varies.",
		"/orders/{id}/":     "/path: HTTP trigger path must be a clean absolute path.",
	} {
		f.invalid("node "+gid(10)+" "+want, httpTrigger(10, 1, "GET", path))
	}
	f.ok(httpTrigger(10, 1, "GET", "/orders/{id}"))
	// The same method on an overlapping pattern is refused, whichever segment
	// is the parameter, and so is a literal that a parameter also matches.
	f.invalid("node "+gid(11)+" /path: GET /orders/{key} overlaps trigger n10 (GET /orders/{id}): "+overlaps, httpTrigger(11, 1, "GET", "/orders/{key}"))
	f.invalid("/path: GET /orders/new overlaps trigger n10", httpTrigger(11, 1, "GET", "/orders/new"))
	f.invalid("/path: GET /{kind}/{id} overlaps trigger n10", httpTrigger(11, 1, "GET", "/{kind}/{id}"))
	f.invalid("/path: GET /Orders/{id} overlaps trigger n10", httpTrigger(11, 1, "GET", "/Orders/{id}"))
	// Another method, another shape, or another block is fine.
	f.ok(httpTrigger(11, 1, "DELETE", "/orders/{id}"),
		httpTrigger(12, 1, "GET", "/orders/{id}/items"),
		httpTrigger(13, 1, "GET", "/orders"),
		httpTrigger(14, 2, "GET", "/orders/{id}"))
	// Moving a trigger onto another's pattern is refused too.
	f.invalid("node "+gid(12)+" /path: GET /orders/{order} overlaps", model.NodeConfigure{ID: gid(12), Patch: json.RawMessage(`{"path":"/orders/{order}"}`)})
	f.invalid("node "+gid(11)+" /path: GET /orders/{id} overlaps", model.NodeConfigure{ID: gid(11), Patch: json.RawMessage(`{"method":"GET"}`)})
}

// Issue #78: a model stored before the check, with two triggers on one route,
// keeps loading, and an edit that leaves their method and path alone is fine.
func TestM42ExistingOverlappingTriggersStillLoad(t *testing.T) {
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
		Ops: []model.Op{node(1, "logic", 0, `{}`), httpTrigger(2, 1, "GET", "/orders"), httpTrigger(3, 1, "GET", "/orders")}}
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
	f := &graphFixture{t: t, s: s, project: p.ID, rev: 1, seq: 1}
	f.ok(model.NodeRename{ID: gid(2), Slug: "first"}, httpTrigger(4, 1, "POST", "/orders"))
	f.invalid("node "+gid(3)+" /path: GET /Orders overlaps trigger first", model.NodeConfigure{ID: gid(3), Patch: json.RawMessage(`{"path":"/Orders"}`)})
}

// Issue #78: the compiled route keeps the pattern; the compiler refuses a
// malformed one instead of emitting a route that cannot match.
func TestM42HTTPTriggerPatternCompiles(t *testing.T) {
	n := func(id, kind, parent, slug, cfg string) compile.Node {
		return compile.Node{ID: id, Kind: kind, KindVersion: 1, ParentID: parent, Slug: slug, Config: json.RawMessage(cfg)}
	}
	build := func(path string) (compile.ResourceGraph, []compile.Problem) {
		return compile.Compile(compile.Snapshot{ProjectID: "p", Registry: kinds.New(), Nodes: []compile.Node{
			n("api", "logic", "", "api", `{}`),
			n("get", "trigger.http", "api", "get", `{"method":"GET","path":"`+path+`"}`),
		}}, compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft"})
	}
	g, problems := build("/orders/{id}")
	if len(problems) != 0 {
		t.Fatalf("problems = %+v", problems)
	}
	var spec struct{ PathPrefix string }
	for _, r := range g.Resources {
		if r.Key == "api/http.get" {
			_ = json.Unmarshal(r.Spec, &spec)
		}
	}
	if spec.PathPrefix != "/draft/api/orders/{id}" {
		t.Fatalf("pathPrefix = %q", spec.PathPrefix)
	}
	if _, problems := build("/orders/{id"); len(problems) == 0 {
		t.Fatal("a malformed pattern compiled")
	}
}
