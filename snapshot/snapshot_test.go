package snapshot_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/snapshot"
)

var (
	user  = model.Actor{Type: model.ActorUser, ID: "founder", Session: "tab-1"}
	inApp = model.Actor{Type: model.ActorLLM, ID: "fake-model", Session: "tab-1"}
)

// env is one model store with a project.
type env struct {
	t       *testing.T
	store   *model.Store
	project string
	key     int
}

func newEnv(t *testing.T, v model.Validator) *env {
	t.Helper()
	opts := []model.Option{}
	if v != nil {
		opts = append(opts, model.WithValidator(v))
	}
	s, err := model.Open(filepath.Join(t.TempDir(), "model.db"), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	p, err := s.CreateProject(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, store: s, project: p.ID}
}

func catalogEnv(t *testing.T) *env { return newEnv(t, kinds.NewValidator(kinds.New())) }

func (e *env) head() int64 {
	e.t.Helper()
	p, err := e.store.GetProject(context.Background(), e.project)
	if err != nil {
		e.t.Fatal(err)
	}
	return p.HeadRevision
}

func (e *env) applyAs(a model.Actor, rationale string, ops ...model.Op) model.Result {
	e.t.Helper()
	e.key++
	res, err := e.store.Apply(context.Background(), model.Change{
		ProjectID: e.project, BaseRevision: e.head(), IdempotencyKey: fmt.Sprintf("k%d", e.key), Actor: a, Rationale: rationale, Ops: ops,
	})
	if err != nil {
		e.t.Fatalf("apply: %v", err)
	}
	return res
}

func (e *env) apply(ops ...model.Op) model.Result { return e.applyAs(user, "", ops...) }

const buildReport = "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"report\")\n}\n"

// system builds the week-one story: users, data with a table, and a nightly
// logic block with a schedule, a call and a Go code node.
func (e *env) system() {
	e.t.Helper()
	res := e.apply(
		model.NodeAdd{Kind: "users", Slug: "users"},
		model.NodeAdd{Kind: "data", Slug: "data", DisplayName: "Shop data", Config: json.RawMessage(`{"tables":[{"id":"t-orders","name":"orders","columns":[{"id":"c-amount","name":"amount","type":"integer","nullable":true}],"access":{"read":"owner","write":"logic-only"}}]}`)},
		model.NodeAdd{Kind: "logic", Slug: "nightly-report"},
	)
	users, data, logic := res.IDs[0], res.IDs[1], res.IDs[2]
	// The edge comes first: a step that calls a block without one is refused (M6).
	e.apply(model.EdgeConnect{From: logic, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"read"}`)})
	child := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: logic, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	every := child("trigger.schedule", "every-night", `{"cron":"0 2 * * *"}`)
	load := child("step.call", "yesterdays-orders", `{"target":"data","action":"list","table":"orders"}`)
	src, _ := json.Marshal(buildReport)
	code := child("step.code", "build-report", `{"source":`+string(src)+`}`)
	e.apply(
		model.EdgeConnect{From: load, FromPort: "in", To: every, ToPort: "out"},
		model.EdgeConnect{From: code, FromPort: "in", To: load, ToPort: "out"},
		model.EdgeConnect{From: data, FromPort: "identity", To: users, ToPort: "identity"},
		model.NodeSetIntent{ID: data, Text: "Store customers and orders.\nOrders belong to a customer."},
		model.NodeSetIntent{ID: logic, Text: "Mail yesterday's orders every night."},
		model.LayoutSet{NodeID: data, X: 120, Y: 40.5, W: 200, H: 120},
		model.LayoutSet{NodeID: logic, X: -10, Y: 300, W: 240, H: 160, Collapsed: true},
	)
	// An LLM-set field, for the provenance comments.
	e.applyAs(inApp, "Nightly runs need time for the report.", model.NodeConfigure{ID: logic, Patch: json.RawMessage(`{"timeoutSeconds":120}`)})
}

// generation records an applied generation of the head, like the draft pin.
func (e *env) generation(envName string) model.Generation {
	e.t.Helper()
	ctx := context.Background()
	s, err := e.store.Snapshot(ctx, e.project)
	if err != nil {
		e.t.Fatal(err)
	}
	raw, err := s.CanonicalJSON()
	if err != nil {
		e.t.Fatal(err)
	}
	g, err := e.store.CreateGeneration(ctx, model.NewGeneration{
		ProjectID: e.project, Env: envName, Revision: s.Revision, SemanticHash: s.Hash(), Model: raw,
		StackVersion: "mvp5-v1", Plan: "test", Status: model.GenerationApplying,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.FinishGeneration(ctx, g.ID, model.GenerationApplied, "applied"); err != nil {
		e.t.Fatal(err)
	}
	g, err = e.store.GetGeneration(ctx, e.project, envName, g.Seq)
	if err != nil {
		e.t.Fatal(err)
	}
	return g
}

// input is what the server hands Export for a generation.
func (e *env) input(g model.Generation) snapshot.Input {
	e.t.Helper()
	ctx := context.Background()
	var m model.Snapshot
	if err := json.Unmarshal(g.Model, &m); err != nil {
		e.t.Fatal(err)
	}
	layout, err := e.store.Layouts(ctx, e.project)
	if err != nil {
		e.t.Fatal(err)
	}
	var prov []model.FieldSource
	owners := []string{}
	for _, n := range m.Nodes {
		owners = append(owners, n.ID)
	}
	for _, ed := range m.Edges {
		owners = append(owners, ed.ID)
	}
	for _, o := range owners {
		rows, err := e.store.FieldSources(ctx, o)
		if err != nil {
			e.t.Fatal(err)
		}
		prov = append(prov, rows...)
	}
	return snapshot.Input{
		Generation: snapshot.Meta{Env: g.Env, Seq: g.Seq, Revision: g.Revision, SemanticHash: g.SemanticHash, StackVersion: g.StackVersion},
		Model:      m, Layout: layout, Provenance: prov,
	}
}

func (e *env) export(g model.Generation) snapshot.Tree {
	e.t.Helper()
	tree, err := snapshot.Export(e.input(g))
	if err != nil {
		e.t.Fatal(err)
	}
	return tree
}

func writeTree(t *testing.T, tree snapshot.Tree) string {
	t.Helper()
	dir := t.TempDir()
	for p, b := range tree {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func (e *env) hash() string {
	e.t.Helper()
	h, err := e.store.SemanticHash(context.Background(), e.project)
	if err != nil {
		e.t.Fatal(err)
	}
	return h
}

func restoreDir(t *testing.T, into *env, dir string) (snapshot.Result, error) {
	t.Helper()
	tree, err := snapshot.ReadDir(dir)
	if err != nil {
		return snapshot.Result{}, err
	}
	return snapshot.Restore(context.Background(), into.store, into.project, tree)
}

// M8: restoring the snapshot of generation N gives a model whose semantic hash
// equals generation N's, as one change by the system actor.
func TestM8SnapshotRoundTrips(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	g := src.generation("draft")
	dir := writeTree(t, src.export(g))

	fresh := catalogEnv(t)
	res, err := restoreDir(t, fresh, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fresh.hash(); got != g.SemanticHash || res.Hash != g.SemanticHash {
		t.Fatalf("restored hash = %s (result %s), generation %d has %s", got, res.Hash, g.Seq, g.SemanticHash)
	}
	if res.Generation.Seq != g.Seq || res.Generation.Env != "draft" {
		t.Fatalf("result = %+v", res)
	}
	recs, err := fresh.store.Timeline(context.Background(), fresh.project, 0, 1000)
	if err != nil || len(recs) == 0 {
		t.Fatalf("timeline = %v %v", recs, err)
	}
	for _, r := range recs {
		if r.ChangeID != recs[0].ChangeID || r.Actor.Type != model.ActorSystem {
			t.Fatalf("restore is not one system change: %+v", r)
		}
	}
	// Layout comes back too, keyed by node.
	want, _ := src.store.Layouts(context.Background(), src.project)
	got, _ := fresh.store.Layouts(context.Background(), fresh.project)
	if fmt.Sprint(want) != fmt.Sprint(got) {
		t.Fatalf("layout = %v, want %v", got, want)
	}

	// Restore replaces whatever model the store holds.
	src.apply(model.NodeAdd{Kind: "data", Slug: "scratch"})
	if src.hash() == g.SemanticHash {
		t.Fatal("the edit did not change the hash")
	}
	if _, err := restoreDir(t, src, dir); err != nil {
		t.Fatal(err)
	}
	if src.hash() != g.SemanticHash {
		t.Fatal("restoring over a changed model did not give generation N")
	}
}

// M8: any edit, deletion or addition in the tree is rejected with the file's
// name, and nothing is written.
func TestM8PartialEditIsRejected(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	g := src.generation("draft")
	tree := src.export(g)

	cases := []struct {
		name, file string
		change     func(snapshot.Tree)
	}{
		{"one-line edit", ".schematic/blocks/data.yaml", func(tr snapshot.Tree) {
			p := ".schematic/blocks/data.yaml"
			tr[p] = bytes.Replace(tr[p], []byte("name: orders"), []byte("name: invoices"), 1)
		}},
		{"comment edit", ".schematic/blocks/nightly-report.yaml", func(tr snapshot.Tree) {
			p := ".schematic/blocks/nightly-report.yaml"
			tr[p] = append([]byte("# my note\n"), tr[p]...)
		}},
		{"code edit", ".schematic/blocks/nightly-report/build-report.go", func(tr snapshot.Tree) {
			p := ".schematic/blocks/nightly-report/build-report.go"
			tr[p] = bytes.Replace(tr[p], []byte(`"report"`), []byte(`"hacked"`), 1)
		}},
		{"deleted file", ".schematic/blocks/users.yaml", func(tr snapshot.Tree) { delete(tr, ".schematic/blocks/users.yaml") }},
		{"deleted code file", ".schematic/blocks/nightly-report/build-report.go", func(tr snapshot.Tree) {
			delete(tr, ".schematic/blocks/nightly-report/build-report.go")
		}},
		{"extra file", ".schematic/blocks/extra.yaml", func(tr snapshot.Tree) {
			tr[".schematic/blocks/extra.yaml"] = []byte("kind: data\nslug: extra\n")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr := snapshot.Tree{}
			for k, v := range tree {
				tr[k] = slices.Clone(v)
			}
			c.change(tr)
			into := catalogEnv(t)
			into.apply(model.NodeAdd{Kind: "data", Slug: "keep"})
			before := into.hash()
			_, err := restoreDir(t, into, writeTree(t, tr))
			if err == nil || !strings.Contains(err.Error(), c.file) {
				t.Fatalf("err = %v, want one naming %s", err, c.file)
			}
			if into.hash() != before {
				t.Fatal("a rejected restore changed the model")
			}
		})
	}

	// An edit with a matching file digest still fails the semantic hash.
	t.Run("forged digest", func(t *testing.T) {
		tr := snapshot.Tree{}
		for k, v := range tree {
			tr[k] = slices.Clone(v)
		}
		p := ".schematic/blocks/data.yaml"
		old := snapshot.Digest(tr[p])
		tr[p] = bytes.Replace(tr[p], []byte("name: orders"), []byte("name: invoices"), 1)
		gp := ".schematic/generation.yaml"
		tr[gp] = bytes.Replace(tr[gp], []byte(old), []byte(snapshot.Digest(tr[p])), 1)
		_, err := snapshot.Parse(tr)
		if err == nil || !strings.Contains(err.Error(), "semantic hash") {
			t.Fatalf("err = %v", err)
		}
	})
}

// The export is a pure function: equal input gives equal bytes, whatever the
// order of nodes, edges, layout, provenance and config keys.
func TestSnapshotIsDeterministic(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	g := src.generation("draft")
	in := src.input(g)
	a, err := snapshot.Export(in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := snapshot.Export(src.input(g))
	if err != nil {
		t.Fatal(err)
	}
	if !treesEqual(a, b) {
		t.Fatal("two exports of one generation differ")
	}

	// The same input built in another order, with config objects whose keys
	// come in another order.
	shuffled := in
	shuffled.Model.Nodes = slices.Clone(in.Model.Nodes)
	slices.Reverse(shuffled.Model.Nodes)
	shuffled.Model.Edges = slices.Clone(in.Model.Edges)
	slices.Reverse(shuffled.Model.Edges)
	shuffled.Layout = slices.Clone(in.Layout)
	slices.Reverse(shuffled.Layout)
	shuffled.Provenance = slices.Clone(in.Provenance)
	slices.Reverse(shuffled.Provenance)
	for i, n := range shuffled.Model.Nodes {
		shuffled.Model.Nodes[i].Config = reorderKeys(t, n.Config)
	}
	c, err := snapshot.Export(shuffled)
	if err != nil {
		t.Fatal(err)
	}
	if !treesEqual(a, c) {
		t.Fatal("insertion order changed the export")
	}
	for p, body := range a {
		if bytes.Contains(body, []byte("\r")) || !bytes.HasSuffix(body, []byte("\n")) && !strings.HasSuffix(p, ".go") {
			t.Errorf("%s: not LF-terminated text", p)
		}
		if bytes.Contains(body, []byte("2026-")) {
			t.Errorf("%s holds a timestamp:\n%s", p, body)
		}
	}
}

// reorderKeys writes a JSON object with its keys in reverse order.
func reorderKeys(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	slices.Reverse(keys)
	var b strings.Builder
	b.WriteString("{ ")
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteString(": ")
		b.Write(m[k])
	}
	b.WriteString(" }")
	return json.RawMessage(b.String())
}

func treesEqual(a, b snapshot.Tree) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !bytes.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

// Code node sources are separate .go files, so a diff shows real code; the
// block file points at them and holds no source.
func TestSnapshotCodeNodesAreSeparateGoFiles(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	tree := src.export(src.generation("draft"))
	if got := string(tree[".schematic/blocks/nightly-report/build-report.go"]); got != buildReport {
		t.Fatalf("code file = %q", got)
	}
	block := string(tree[".schematic/blocks/nightly-report.yaml"])
	if strings.Contains(block, "fmt.Println") || !strings.Contains(block, "sourceFile: nightly-report/build-report.go") {
		t.Fatalf("block file:\n%s", block)
	}
	// The layout of section 11, and provenance as comments.
	for _, p := range []string{".schematic/generation.yaml", ".schematic/blocks/data.yaml", ".schematic/blocks/users.yaml", ".schematic/overrides.yaml", ".schematic/layout.yaml"} {
		if _, ok := tree[p]; !ok {
			t.Errorf("missing %s; tree has %v", p, keys(tree))
		}
	}
	if !strings.Contains(block, "timeoutSeconds: 120 # source: llm (Nightly runs need time for the report.)") {
		t.Errorf("no provenance comment:\n%s", block)
	}
	gen := string(tree[".schematic/generation.yaml"])
	for _, want := range []string{"env: draft", "seq: 1", "stackVersion: mvp5-v1", "semanticHash: "} {
		if !strings.Contains(gen, want) {
			t.Errorf("generation.yaml lacks %q:\n%s", want, gen)
		}
	}
}

func keys(t snapshot.Tree) []string {
	out := make([]string, 0, len(t))
	for k := range t {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// M11: the snapshot takes any registered kind; a new kind needs no snapshot
// code.
func TestM11SnapshotSchemaComesFromTheRegistry(t *testing.T) {
	reg := kinds.New()
	gauge := kinds.Definition{
		KindID: "test.gauge", KindVersion: 3, Name: "Gauge", KindLayer: kinds.System, Parents: []string{""},
		PortDefinitions: []kinds.Port{{ID: "data-api", Capability: "data-api", Direction: kinds.Consume}},
		ConfigSchema: &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
			"unit": {Type: "string", Default: json.RawMessage(`"celsius"`)}, "max": {Type: "number"},
		}},
	}
	if err := reg.Register(gauge); err != nil {
		t.Fatal(err)
	}
	src := newEnv(t, kinds.NewValidator(reg))
	src.apply(model.NodeAdd{Kind: "test.gauge", KindVersion: 3, Slug: "boiler", Config: json.RawMessage(`{"max":92.5}`)})
	g := src.generation("prod")
	tree := src.export(g)
	body := string(tree[".schematic/blocks/boiler.yaml"])
	for _, want := range []string{"kind: test.gauge", "kindVersion: 3", "max: 92.5", "unit: celsius"} {
		if !strings.Contains(body, want) {
			t.Errorf("boiler.yaml lacks %q:\n%s", want, body)
		}
	}
	fresh := newEnv(t, kinds.NewValidator(reg))
	if _, err := restoreDir(t, fresh, writeTree(t, tree)); err != nil {
		t.Fatal(err)
	}
	if fresh.hash() != g.SemanticHash {
		t.Fatal("hash differs after restore")
	}
}

// Values YAML could misread round-trip exactly: numbers stay JSON numbers,
// strings that look like other types stay strings.
func TestSnapshotRoundTripsAwkwardValues(t *testing.T) {
	src := newEnv(t, nil)
	cfg := `{"":"empty key","<<":"merge key","a: b":"colon","n":12345678901234567890,"f":-1.5e-3,"z":-0,"t":"true","num":"123","nil":null,` +
		`"nul":"null","e":{},"l":[],"ml":"line one\nline two\n","ml2":"keep\n\n","lead":"  spaced  ","tab":"\tx","hash":"#x","dash":"- x","u":"✓ \u2028 <b>&</b>",` +
		`"nested":[{"b":[1,2.5,true,false,null]},[[]],"x"]}`
	id := src.apply(model.NodeAdd{Kind: "anything", Slug: "odd", DisplayName: "yes", Config: json.RawMessage(cfg)}).IDs[0]
	src.apply(model.NodeSetIntent{ID: id, Text: "multi\n  indented\nlast line without newline"})
	src.apply(model.NodeAdd{Kind: "anything", Slug: "plain", DisplayName: "123"})
	g := src.generation("draft")
	fresh := newEnv(t, nil)
	if _, err := restoreDir(t, fresh, writeTree(t, src.export(g))); err != nil {
		t.Fatal(err)
	}
	if fresh.hash() != g.SemanticHash {
		a, _ := src.store.Snapshot(context.Background(), src.project)
		b, _ := fresh.store.Snapshot(context.Background(), fresh.project)
		ja, _ := a.CanonicalJSON()
		jb, _ := b.CanonicalJSON()
		t.Fatalf("hash differs:\n%s\n%s", ja, jb)
	}
}

// The writer keeps a normal git repository with one commit per generation,
// authored by schematic at the generation's applied time; the worktree
// matches the newest commit and any commit reads back as a tree.
func TestSnapshotGitHistoryHasOneCommitPerGeneration(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	g1 := src.generation("draft")
	t1 := src.export(g1)
	src.apply(model.NodeRemove{ID: nodeID(t, src, "users")})
	g2 := src.generation("prod")
	t2 := src.export(g2)

	dir := filepath.Join(t.TempDir(), "history")
	repo, err := snapshot.OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	when1 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	when2 := when1.Add(time.Hour)
	c1, err := repo.Commit(t1, snapshot.Message(snapshot.Meta{Env: "draft", Seq: 1, Revision: g1.Revision}), when1)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := repo.Commit(t2, snapshot.Message(snapshot.Meta{Env: "prod", Seq: 1, Revision: g2.Revision}), when2)
	if err != nil {
		t.Fatal(err)
	}
	if len(c1) != 40 || len(c2) != 40 || c1 == c2 {
		t.Fatalf("commits %q %q", c1, c2)
	}
	st, err := os.Stat(dir)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("history dir mode = %v %v", st.Mode(), err)
	}
	log, err := snapshot.Log(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != 2 || log[0].Hash != c2 || log[1].Hash != c1 {
		t.Fatalf("log = %+v", log)
	}
	if log[0].Author != "schematic" || !log[0].When.Equal(when2) || !log[1].When.Equal(when1) || !strings.HasPrefix(log[0].Message, "prod generation 1") {
		t.Fatalf("log = %+v", log)
	}
	// The worktree is the newest tree: the removed block's file is gone.
	if _, err := os.Stat(filepath.Join(dir, ".schematic", "blocks", "users.yaml")); !os.IsNotExist(err) {
		t.Fatalf("users.yaml still in the worktree: %v", err)
	}
	clean, err := snapshot.Clean(dir)
	if err != nil || !clean {
		t.Fatalf("worktree clean = %v %v", clean, err)
	}
	wt, err := snapshot.ReadDir(dir)
	if err != nil || !treesEqual(wt, t2) {
		t.Fatalf("worktree differs from the newest tree: %v", err)
	}
	// Old commits read back whole, by full or short hash.
	old, err := repo.Read(c1[:10])
	if err != nil || !treesEqual(old, t1) {
		t.Fatalf("read %s: %v", c1[:10], err)
	}
	if _, err := snapshot.Parse(old); err != nil {
		t.Fatal(err)
	}
	// Reopening the repository continues the history.
	again, err := snapshot.OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	c3, err := again.Commit(t1, snapshot.Message(snapshot.Meta{Env: "draft", Seq: 2}), when2.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if log, _ := snapshot.Log(dir); len(log) != 3 || log[0].Hash != c3 {
		t.Fatalf("log after reopen = %+v", log)
	}
}

func nodeID(t *testing.T, e *env, slug string) string {
	t.Helper()
	s, err := e.store.Snapshot(context.Background(), e.project)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range s.Nodes {
		if n.Slug == slug && n.ParentID == "" {
			return n.ID
		}
	}
	t.Fatalf("no block %s", slug)
	return ""
}
