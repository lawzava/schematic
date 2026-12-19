package kinds_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

type graphFixture struct {
	t       *testing.T
	s       *model.Store
	project string
	rev     int64
	seq     int
}

func graph(t *testing.T) *graphFixture {
	t.Helper()
	s, err := model.Open(filepath.Join(t.TempDir(), "model.db"), model.WithValidator(kinds.NewValidator(kinds.New())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	p, err := s.CreateProject(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return &graphFixture{t: t, s: s, project: p.ID}
}
func gid(i int) string { return fmt.Sprintf("%026d", i) }
func node(i int, kind string, parent int, config string) model.NodeAdd {
	p := ""
	if parent != 0 {
		p = gid(parent)
	}
	return model.NodeAdd{ID: gid(i), Kind: kind, Slug: fmt.Sprintf("n%d", i), Parent: p, Config: json.RawMessage(config)}
}
func edge(i, from int, fp string, to int, tp, config string) model.EdgeConnect {
	return model.EdgeConnect{ID: gid(i), From: gid(from), FromPort: fp, To: gid(to), ToPort: tp, Config: json.RawMessage(config)}
}
func (f *graphFixture) apply(actor model.ActorType, ops ...model.Op) error {
	f.seq++
	r, err := f.s.Apply(context.Background(), model.Change{ProjectID: f.project, BaseRevision: f.rev, IdempotencyKey: fmt.Sprint(f.seq), Actor: model.Actor{Type: actor, Session: "test"}, Ops: ops})
	if err == nil {
		f.rev = r.Revision
	}
	return err
}
func (f *graphFixture) ok(ops ...model.Op) {
	f.t.Helper()
	if err := f.apply(model.ActorUser, ops...); err != nil {
		f.t.Fatal(err)
	}
}
func (f *graphFixture) invalid(message string, ops ...model.Op) {
	f.t.Helper()
	before, err := f.s.SemanticHash(context.Background(), f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	err = f.apply(model.ActorUser, ops...)
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), message) {
		f.t.Fatalf("got %v, want invalid containing %q", err, message)
	}
	after, err := f.s.SemanticHash(context.Background(), f.project)
	if err != nil || before != after {
		f.t.Fatalf("rejection changed graph: %s -> %s (%v)", before, after, err)
	}
}
func TestM11GraphValidation(t *testing.T) {
	for _, tt := range []struct {
		name, message string
		ops           []model.Op
	}{
		{"self", "itself", []model.Op{edge(10, 1, "call", 1, "invoke", `{}`)}},
		{"duplicate", "already", []model.Op{edge(10, 1, "call", 2, "invoke", `{}`), edge(11, 1, "call", 2, "invoke", `{}`)}},
		{"cross-parent", "same parent", []model.Op{edge(10, 3, "in", 4, "out", `{}`)}},
		{"content-root", "placed", []model.Op{node(10, "step.map", 0, `{}`)}},
		{"block-child", "placed", []model.Op{node(10, "data", 1, `{}`)}},
		{"wrong-parent", "placed", []model.Op{node(10, "step.map", 5, `{}`)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := graph(t)
			f.ok(node(1, "logic", 0, `{}`), node(2, "logic", 0, `{}`), node(3, "step.map", 1, `{}`), node(4, "step.map", 2, `{}`), node(5, "data", 0, `{}`))
			f.invalid(tt.message, tt.ops...)
		})
	}
	f := graph(t)
	f.ok(node(1, "logic", 0, `{}`), node(2, "trigger.http", 1, `{}`), node(3, "step.map", 1, `{}`), edge(10, 3, "in", 2, "out", `{}`))
	f.ok(model.EdgeConfigure{ID: gid(10), Patch: json.RawMessage(`{}`)}) // does not duplicate itself
}
func TestM11EdgeConfig(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "frontend", 0, `{}`), node(2, "data", 0, `{"tables":[{"id":"t1","name":"orders"}]}`), node(3, "users", 0, `{}`))
	for _, tt := range []struct{ cfg, message string }{
		{`{"mode":"admin"}`, "/mode"}, {`{"tables":[42]}`, "/tables/0"}, {`{"tables":["missing"]}`, "missing"}, {`{"extra":true}`, "/extra"},
	} {
		f.invalid(tt.message, edge(10, 1, "data-api", 2, "data-api", tt.cfg))
	}
	f.invalid("/mode", edge(10, 1, "identity", 3, "identity", `{"mode":"read"}`))
	f.ok(edge(10, 1, "data-api", 2, "data-api", `{"tables":["orders"],"mode":"readwrite"}`))
	f.invalid("missing", model.EdgeConfigure{ID: gid(10), Patch: json.RawMessage(`{"tables":["missing"]}`)})
	exports, ok := any(kinds.New()).(interface{ EdgeSchemas() []kinds.SchemaExport })
	if !ok {
		t.Fatal("edge schemas are not exported")
	}
	schemas := exports.EdgeSchemas()
	if len(schemas) != 8 {
		t.Fatalf("edge schemas = %d", len(schemas))
	}
	var data map[string]any
	for _, s := range schemas {
		if s.ID == "data-api" {
			if err := json.Unmarshal(s.Schema, &data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if data == nil {
		t.Fatal("missing data-api schema")
	}
	properties := data["properties"].(map[string]any)
	if properties["tables"] == nil || properties["mode"] == nil {
		t.Fatalf("schema missing scope: %v", data)
	}
}
func TestM3RegistryDefaults(t *testing.T) {
	for _, actor := range []model.ActorType{model.ActorUser, model.ActorAgent, model.ActorLLM} {
		t.Run(string(actor), func(t *testing.T) {
			f := graph(t)
			if err := f.apply(actor, node(1, "logic", 0, `{"retries":7}`)); err != nil {
				t.Fatal(err)
			}
			snap, err := f.s.Snapshot(context.Background(), f.project)
			if err != nil {
				t.Fatal(err)
			}
			if string(snap.Nodes[0].Config) != `{"retries":7,"timeoutSeconds":30}` {
				t.Fatalf("stored config=%s", snap.Nodes[0].Config)
			}
			rows, err := f.s.FieldSources(context.Background(), gid(1))
			if err != nil {
				t.Fatal(err)
			}
			sources := map[string]model.Source{}
			for _, r := range rows {
				sources[r.Path] = r.Source
				if r.OpID == 0 {
					t.Fatal("default has no operation")
				}
			}
			if !reflect.DeepEqual(sources, map[string]model.Source{"/retries": model.Source(actor), "/timeoutSeconds": model.SourceDefault}) {
				t.Fatalf("sources=%v", sources)
			}
			f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(`{"timeoutSeconds":60}`)})
			f.ok(model.FieldReset{OwnerID: gid(1), Path: "/timeoutSeconds"})
			snap, err = f.s.Snapshot(context.Background(), f.project)
			if err != nil || !strings.Contains(string(snap.Nodes[0].Config), `"timeoutSeconds":30`) {
				t.Fatalf("reset=%+v %v", snap, err)
			}
			f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(`{"retries":null}`)})
			rows, err = f.s.FieldSources(context.Background(), gid(1))
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.Path == "/retries" && r.Source != model.SourceUser {
					t.Fatalf("explicit deletion source=%s", r.Source)
				}
			}
		})
	}
}
func TestM11SchemaProblemPaths(t *testing.T) {
	r := kinds.New()
	n := model.Node{ID: "n", Kind: "data", KindVersion: 1, Config: json.RawMessage(`{"tables":[{"id":42,"columns":[{"id":"c","name":false,"type":"bad"}]}],"z/extra":true}`)}
	var before string
	for range 20 {
		problems := r.Validate(n, nil)
		raw, _ := json.Marshal(problems)
		var fields []struct{ Path, Message string }
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		paths := []string{}
		for _, p := range fields {
			if p.Message == "" {
				t.Fatal("empty message")
			}
			paths = append(paths, p.Path)
		}
		want := []string{"/tables/0/columns/0/name", "/tables/0/columns/0/type", "/tables/0/id", "/tables/0/name", "/z~1extra"}
		if !reflect.DeepEqual(paths, want) {
			t.Fatalf("paths=%v want=%v problems=%s", paths, want, raw)
		}
		if before != "" && before != string(raw) {
			t.Fatalf("unstable diagnostics: %s / %s", before, raw)
		}
		before = string(raw)
	}
}
func TestM11EventSource(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "logic", 0, `{}`), node(2, "data", 0, `{}`), node(3, "users", 0, `{}`))
	f.invalid("connected", node(4, "trigger.event", 1, fmt.Sprintf(`{"source":%q}`, gid(2))))
	f.ok(edge(10, 1, "events", 2, "events", `{}`), node(4, "trigger.event", 1, fmt.Sprintf(`{"source":%q}`, gid(2))))
	f.invalid("connected", model.NodeConfigure{ID: gid(4), Patch: json.RawMessage(fmt.Sprintf(`{"source":%q}`, gid(3)))})
}

func TestM3NestedDefaultsAndExplicitValues(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "data", 0, `{"tables":[{"id":"t","name":"orders","columns":[{"id":"c","name":"value","type":"text","nullable":true,"default":null}]}]}`))
	snap, err := f.s.Snapshot(context.Background(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(snap.Nodes[0].Config), `"unique":false`) || !strings.Contains(string(snap.Nodes[0].Config), `"default":null`) || !strings.Contains(string(snap.Nodes[0].Config), `"nullable":true`) {
		t.Fatalf("config=%s", snap.Nodes[0].Config)
	}
	rows, err := f.s.FieldSources(context.Background(), gid(1))
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]model.Source{}
	for _, r := range rows {
		sources[r.Path] = r.Source
	}
	for p, s := range sources {
		if s != model.SourceUser {
			t.Fatalf("%s source = %s: an explicit item write owns its leaves and their defaults (%v)", p, s, sources)
		}
	}
	if sources["/tables/~[t]/columns/~[c]/nullable"] != model.SourceUser || sources["/tables/~[t]/columns/~[c]/unique"] != model.SourceUser {
		t.Fatalf("explicit nested field reattributed: %v", sources)
	}
}

func TestM3DefaultRefillKeepsExplicitChoice(t *testing.T) {
	f := graph(t)
	if err := f.apply(model.ActorLLM, node(1, "logic", 0, `{"timeoutSeconds":90}`)); err != nil {
		t.Fatal(err)
	}
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(`{"timeoutSeconds":null}`)})
	rows, err := f.s.FieldSources(context.Background(), gid(1))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Path == "/timeoutSeconds" {
			if r.Source != model.SourceUser || r.Replaced == nil || string(r.Replaced.Value) != "90" {
				t.Fatalf("explicit deletion lost pin/replaced value: %+v", r)
			}
		}
	}
	err = f.apply(model.ActorLLM, model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(`{"timeoutSeconds":60}`)})
	if !errors.Is(err, model.ErrPinned) {
		t.Fatalf("LLM over explicit deletion=%v", err)
	}
	f.ok(model.FieldReset{OwnerID: gid(1), Path: "/timeoutSeconds"})
	snap, err := f.s.Snapshot(context.Background(), f.project)
	if err != nil || !strings.Contains(string(snap.Nodes[0].Config), `"timeoutSeconds":90`) {
		t.Fatalf("reset=%+v, %v", snap, err)
	}
}
