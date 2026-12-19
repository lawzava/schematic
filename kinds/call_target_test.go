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

const m6Archive = `{"tables":[{"id":"t-archive","name":"archive","columns":[{"id":"c-aid","name":"id","type":"text"}]}]}`

// callConfig is the stored config of node i, decoded.
func (f *graphFixture) callConfig(i int) map[string]any {
	f.t.Helper()
	var cfg map[string]any
	if err := json.Unmarshal([]byte(f.nodeConfig(i)), &cfg); err != nil {
		f.t.Fatal(err)
	}
	return cfg
}

func (f *graphFixture) wantCall(i int, target, targetID string) {
	f.t.Helper()
	cfg := f.callConfig(i)
	got, has := cfg["targetId"]
	if name, _ := cfg["target"].(string); name != target || (targetID == "" && has) || (targetID != "" && got != targetID) {
		f.t.Fatalf("node %d target = %v, targetId = %v; want %q, %q", i, cfg["target"], got, target, targetID)
	}
}

// M6 (step targets follow renames): every write of a step.call stores the ID
// of the block that target names in targetId, whoever writes it. The step
// then keeps reaching that block after a rename of its slug: a later edit of
// the call is checked against the block by ID and passes, the stored target
// follows the new slug on that write, and the edge stays protected.
func TestM6StepCallTargetFollowsRename(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "data", 0, m6Data), node(2, "logic", 0, `{}`), edge(20, 2, "data-api", 1, "data-api", `{"mode":"readwrite"}`))
	// Each actor's write stores the ID.
	actors := []model.ActorType{model.ActorUser, model.ActorLLM, model.ActorAgent}
	for i, a := range actors {
		if err := f.apply(a, node(10+i, "step.call", 2, `{"target":"n1","action":"list","table":"orders"}`)); err != nil {
			t.Fatalf("%s: %v", a, err)
		}
		f.wantCall(10+i, "n1", gid(1))
	}
	// The ID form of target stores the same ID and keeps target as written.
	f.ok(node(13, "step.call", 2, `{"target":"`+gid(1)+`","action":"list","table":"orders"}`))
	f.wantCall(13, gid(1), gid(1))

	f.ok(model.NodeRename{ID: gid(1), Slug: "shop"})
	// A rename does not rewrite the steps: their target is a label until
	// they are next written.
	f.wantCall(10, "n1", gid(1))
	// A write of the call after the rename is checked against the block by
	// ID, and the stored target follows the new slug.
	if err := f.apply(model.ActorLLM, model.NodeConfigure{ID: gid(11), Patch: json.RawMessage(`{"table":"customers"}`)}); err != nil {
		t.Fatal(err)
	}
	f.wantCall(11, "shop", gid(1))
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"input":{"limit":5}}`)})
	f.wantCall(10, "shop", gid(1))
	// The edge the renamed block is reached through is still protected.
	f.invalid(`This change breaks step "n10" of logic block "n2"`, model.EdgeDisconnect{ID: gid(20)})

	// A write that changes target re-resolves it, also when the old
	// targetId is sent along with it: the written target wins.
	f.ok(node(3, "data", 0, m6Archive), edge(21, 2, "data-api", 3, "data-api", `{"mode":"readwrite"}`))
	f.ok(model.NodeConfigure{ID: gid(12), Patch: json.RawMessage(`{"target":"n3","targetId":"` + gid(1) + `","table":"archive"}`)})
	f.wantCall(12, "n3", gid(3))
	// A write of targetId alone points the step at that block; target
	// follows it.
	f.ok(model.NodeConfigure{ID: gid(12), Patch: json.RawMessage(`{"targetId":"` + gid(1) + `","table":"orders"}`)})
	f.wantCall(12, "shop", gid(1))
	// A target that names no block stores no ID (and is refused as before).
	f.invalid(`Step "n12" calls "nope", which is not a block`, model.NodeConfigure{ID: gid(12), Patch: json.RawMessage(`{"target":"nope"}`)})
	// A call without a target names no block: no ID either.
	f.ok(node(30, "logic", 0, `{}`), edge(22, 30, "data-api", 1, "data-api", `{}`), node(31, "step.call", 30, `{"action":"list","table":"orders"}`))
	f.wantCall(31, "", "")
	// A step written before its edge, in the same change, gets the ID too.
	f.ok(node(40, "logic", 0, `{}`))
	f.ok(node(32, "step.call", 40, `{"target":"n3","action":"list","table":"archive"}`), edge(23, 40, "data-api", 3, "data-api", `{}`))
	f.wantCall(32, "n3", gid(3))
}

// M6: a step.call to a logic block also stores the trigger it runs by ID in
// actionId, so a rename of the trigger does not break it either.
func TestM6StepCallActionFollowsTriggerRename(t *testing.T) {
	f := graph(t)
	run := node(6, "trigger.http", 5, `{"method":"POST","path":"/run"}`)
	run.Slug = "run"
	f.ok(node(2, "logic", 0, `{}`), node(5, "logic", 0, `{}`), run, edge(22, 2, "call", 5, "invoke", `{}`))
	f.ok(node(10, "step.call", 2, `{"target":"n5","action":"run"}`))
	if cfg := f.callConfig(10); cfg["actionId"] != gid(6) || cfg["targetId"] != gid(5) {
		t.Fatalf("config = %v", cfg)
	}
	f.ok(model.NodeRename{ID: gid(6), Slug: "start"}, model.NodeRename{ID: gid(5), Slug: "jobs"})
	// A later write of the call is checked by ID and follows both names.
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"input":{"x":1}}`)})
	if cfg := f.callConfig(10); cfg["action"] != "start" || cfg["target"] != "jobs" || cfg["actionId"] != gid(6) {
		t.Fatalf("config = %v", cfg)
	}
	// A data call has no trigger: no actionId.
	f.ok(node(1, "data", 0, m6Data), edge(20, 2, "data-api", 1, "data-api", `{}`))
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"target":"n1","action":"list","table":"orders"}`)})
	if cfg := f.callConfig(10); cfg["actionId"] != nil || cfg["targetId"] != gid(1) {
		t.Fatalf("config = %v", cfg)
	}
}

// M6: a step stored before targetId existed still resolves by its slug, and
// its next write stores the ID. A config the write leaves as it was is kept
// byte for byte, so a restore keeps its semantic hash.
func TestM6LegacyStepCallResolvesBySlug(t *testing.T) {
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
		Ops: []model.Op{node(1, "data", 0, m6Data), node(2, "logic", 0, `{}`), edge(20, 2, "data-api", 1, "data-api", `{}`),
			node(3, "step.call", 2, `{"target":"n1","action":"list","table":"orders"}`)}}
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
	// Unrelated edits keep the stored step as it was.
	f.ok(model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(`{"retries":1}`)})
	f.wantCall(3, "n1", "")
	// The edge is protected by the slug, as before.
	f.invalid(`This change breaks step "n3"`, model.EdgeDisconnect{ID: gid(20)})
	// The next write of the step stores the ID.
	f.ok(model.NodeConfigure{ID: gid(3), Patch: json.RawMessage(`{"input":{"limit":5}}`)})
	f.wantCall(3, "n1", gid(1))
}

// M4: the compiled step carries the current slug of the block that targetId
// names, so the runtime and anyone reading the resources see the name the
// block has now. A targetId that names no block is dropped, and the call falls
// back to its target. A step without targetId compiles as it did.
func TestM4StepCallCompilesTheCurrentTarget(t *testing.T) {
	steps := map[string]string{}
	for _, c := range []struct{ id, cfg, want string }{
		{"renamed", `{"target":"old","targetId":"data","action":"list","table":"orders"}`, `{"action":"list","table":"orders","target":"shop","targetId":"data"}`},
		{"dangling", `{"target":"shop","targetId":"gone","action":"list","table":"orders"}`, `{"action":"list","table":"orders","target":"shop"}`},
		{"legacy", `{"target":"shop","action":"list","table":"orders"}`, `{"action":"list","table":"orders","target":"shop"}`},
		{"logic", `{"target":"x","targetId":"api","action":"y","actionId":"hook"}`, `{"action":"list","actionId":"hook","target":"api","targetId":"api"}`},
	} {
		snap := logicSnapshot()
		snap.Nodes = append(snap.Nodes, compile.Node{ID: c.id, Kind: "step.call", KindVersion: 1, ParentID: "api", Slug: c.id, Config: json.RawMessage(c.cfg)})
		g, problems := compile.Compile(snap, compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft"})
		if len(problems) != 0 {
			t.Fatalf("problems = %+v", problems)
		}
		for _, r := range g.Resources {
			if r.Key == "api/step."+c.id {
				var spec struct{ Config json.RawMessage }
				if err := json.Unmarshal(r.Spec, &spec); err != nil {
					t.Fatal(err)
				}
				steps[c.id] = string(spec.Config)
			}
		}
		if steps[c.id] != c.want {
			t.Errorf("%s: config = %s, want %s", c.id, steps[c.id], c.want)
		}
	}
}

// The prompt context and read_model show a step's current target: the slug
// of the block its targetId names.
func TestCurrentCallTargets(t *testing.T) {
	nodes := []model.Node{
		{ID: "data", Kind: "data", Slug: "shop"},
		{ID: "api", Kind: "logic", Slug: "api"},
		{ID: "hook", Kind: "trigger.http", ParentID: "api", Slug: "list"},
		{ID: "s1", Kind: "step.call", ParentID: "api", Config: json.RawMessage(`{"target":"old","targetId":"data"}`)},
		{ID: "s2", Kind: "step.call", ParentID: "api", Config: json.RawMessage(`{"target":"shop"}`)},
		{ID: "s3", Kind: "step.call", ParentID: "api", Config: json.RawMessage(`{"target":"x","targetId":"api","action":"y","actionId":"hook"}`)},
	}
	got := kinds.CurrentCallTargets(nodes)
	want := []string{`{"target":"shop","targetId":"data"}`, `{"target":"shop"}`, `{"action":"list","actionId":"hook","target":"api","targetId":"api"}`}
	for i, w := range want {
		if string(got[3+i].Config) != w {
			t.Errorf("%s = %s, want %s", got[3+i].ID, got[3+i].Config, w)
		}
	}
	if string(nodes[3].Config) != `{"target":"old","targetId":"data"}` {
		t.Fatal("the input was changed")
	}
}
