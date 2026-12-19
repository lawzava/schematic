package logic_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/runtime/code"
	"github.com/lawzava/schematic/runtime/logic"
)

// codeEngine returns an interpreter-mode engine that shares one Go build cache
// with the other tests of this package, so only the first build is slow.
func codeEngine(t *testing.T) *code.Engine {
	t.Helper()
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	e, err := code.New(code.Config{
		Dir: t.TempDir(), GoCache: filepath.Join(base, "schematic-code-test", "gocache"),
		Mode: code.ModeInterpreted, MemoryLimitBytes: 32 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func withCode(t *testing.T) rigOptions {
	return rigOptions{cfg: func(c *logic.Config) { c.Code = codeEngine(t) }}
}

func codeCfg(t *testing.T, src string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"language": "go", "source": src})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const sumNode = `package main

import "github.com/lawzava/schematic/sdk/schematic"

type In struct {
	Items []struct{ Qty float64 }
}

type Out struct {
	Total float64 ` + "`json:\"total\"`" + `
}

func Run(ctx schematic.Ctx, in In) (Out, error) {
	var t float64
	for _, it := range in.Items {
		t += it.Qty
	}
	return Out{Total: t}, nil
}
`

// codeGraph is trigger -> map -> code -> respond, with the code source given.
func codeGraph(t *testing.T, src string, extra ...compile.Node) ([]compile.Node, []compile.Edge) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{"timeoutSeconds":20}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("shape", "step.map", "api", "shape", `{"fields":{"items":"trigger.body.items"}}`),
		node("calc", "step.code", "api", "calc", codeCfg(t, src)),
		node("reply", "step.respond", "api", "reply", `{}`),
	}
	return append(nodes, extra...), []compile.Edge{
		flow("f1", "shape", "hook", "out"), flow("f2", "calc", "shape", "out"), flow("f3", "reply", "calc", "out"),
	}
}

func TestM44CodeNodeRunsBetweenOtherSteps(t *testing.T) {
	nodes, edges := codeGraph(t, sumNode)
	r := newRig(t, nodes, edges, withCode(t))
	r.exec.WaitCode()
	st := r.exec.CodeStatus("api")
	if len(st) != 1 || st[0].State != logic.CodeReady || st[0].Node != "calc" {
		t.Fatalf("status = %+v", st)
	}
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"items":[{"Qty":4242.5},{"Qty":1}]}`, "Content-Type", "application/json")
	if w.Code != 200 || decode(t, w)["total"] != 4243.5 {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	run := r.exec.Runs("api")[0]
	if run.Status != logic.StatusOK || len(run.Steps) != 3 {
		t.Fatalf("run = %+v", run)
	}
	var codeStep logic.StepRun
	for _, s := range run.Steps {
		if s.Kind == "step.code" {
			codeStep = s
		}
	}
	if codeStep.Status != logic.StatusOK || codeStep.ErrorClass != "" || codeStep.Attempts != 1 {
		t.Fatalf("code step = %+v", codeStep)
	}
	// The record holds timings and status, never the payload.
	rec, _ := json.Marshal(run)
	if strings.Contains(string(rec), "4242.5") || strings.Contains(string(rec), "Qty") {
		t.Fatalf("run record carries payload: %s", rec)
	}
}

func TestM44CodeBuildErrorReachesRunRecordAndStatus(t *testing.T) {
	src := "package main\n\nimport \"github.com/lawzava/schematic/sdk/schematic\"\n\nfunc Run(ctx schematic.Ctx, in struct{}) (int, error) {\n\treturn nope, nil\n}\n"
	nodes, edges := codeGraph(t, src)
	r := newRig(t, nodes, edges, withCode(t))
	r.exec.WaitCode()

	st := r.exec.CodeStatus("api")
	if len(st) != 1 || st[0].State != logic.CodeFailed || st[0].Class != code.ClassBuild ||
		!strings.Contains(st[0].Error, "node.go:6:9: undefined: nope") || len(st[0].Diagnostics) != 1 || st[0].Diagnostics[0].Line != 6 {
		t.Fatalf("status = %+v", st)
	}

	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"items":[]}`, "Content-Type", "application/json")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "node.go:6:9") {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	run := r.exec.Runs("api")[0]
	last := run.Steps[len(run.Steps)-1]
	if run.Status != logic.StatusError || last.Kind != "step.code" || last.ErrorClass != code.ClassBuild || !strings.Contains(last.Error, "node.go:6:9") {
		t.Fatalf("run = %+v", run)
	}
	for _, leak := range []string{"/home", "/var/", "/tmp"} {
		if strings.Contains(last.Error, leak) || strings.Contains(w.Body.String(), leak) {
			t.Fatalf("a host path leaks: %s", last.Error)
		}
	}
}

// mainNode is what a model wrote in the walkthrough of issue #126: a program
// with func main instead of func Run.
const mainNode = "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"report\")\n}\n"

// Issue #126: the build state of every code node is exposed after a Swap,
// building until the background build ends, and OnCode hears each change, so
// the draft loop can fail the draft without polling.
func TestM44BuildFailureIsRecordedAndReported(t *testing.T) {
	changed := make(chan struct{}, 16)
	opts := withCode(t)
	inner := opts.cfg
	opts.cfg = func(c *logic.Config) {
		inner(c)
		c.OnCode = func() { changed <- struct{}{} }
	}
	nodes, edges := codeGraph(t, mainNode)
	r := newRig(t, nodes, edges, opts)
	if st := r.exec.CodeStatuses(); len(st) != 1 || st[0].State != logic.CodeBuilding || st[0].Block != "api" || st[0].Slug != "calc" {
		t.Fatalf("right after the swap: %+v", st)
	}
	select {
	case <-changed:
	case <-time.After(2 * time.Minute):
		t.Fatal("OnCode was not called")
	}
	r.exec.WaitCode()
	st := r.exec.CodeStatuses()
	if len(st) != 1 || st[0].State != logic.CodeFailed || st[0].Class != code.ClassBuild {
		t.Fatalf("status = %+v", st)
	}
	if !strings.Contains(st[0].Error, "func main is not allowed") || !strings.Contains(st[0].Error, "node.go:5:6") || strings.Contains(st[0].Error, "undefined: Run") {
		t.Fatalf("error = %q", st[0].Error)
	}
	for _, leak := range []string{"/home", "/var/", "/tmp", "\t"} {
		if strings.Contains(st[0].Error, leak) {
			t.Fatalf("error leaks %q: %q", leak, st[0].Error)
		}
	}
}

// Review of #126 (F1): a full build queue is not an error in the code. The
// refused builds read building, with a note, and are retried with backoff
// until they build: the model does not change.
func TestM44QueueSaturationRecoversWithoutAModelEdit(t *testing.T) {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	eng, err := code.New(code.Config{
		Dir: t.TempDir(), GoCache: filepath.Join(base, "schematic-code-test", "gocache"),
		Mode: code.ModeInterpreted, MemoryLimitBytes: 32 << 20, BuildQueue: 1, BuildConcurrency: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	opts := rigOptions{cfg: func(c *logic.Config) {
		c.Code = eng
		c.CodeRetryBase, c.CodeRetryMax, c.CodeRetryBudget = 20*time.Millisecond, 200*time.Millisecond, 2*time.Minute
	}}
	// Three distinct sources in one block: the queue admits one at a time.
	src := func(i int) string { return fmt.Sprintf("%s\n// variant %d %d\n", sumNode, i, time.Now().UnixNano()) }
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{"timeoutSeconds":20}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("c1", "step.code", "api", "c1", codeCfg(t, src(1))),
		node("c2", "step.code", "api", "c2", codeCfg(t, src(2))),
		node("c3", "step.code", "api", "c3", codeCfg(t, src(3))),
		node("reply", "step.respond", "api", "reply", `{}`),
	}
	edges := []compile.Edge{flow("f1", "c1", "hook", "out"), flow("f2", "c2", "c1", "out"), flow("f3", "c3", "c2", "out"), flow("f4", "reply", "c3", "out")}
	r := newRig(t, nodes, edges, opts)
	// Sample the statuses while the builds run: a refused build waits at
	// least as long as the admitted one compiles.
	var mu sync.Mutex
	var notes []string
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			for _, st := range r.exec.CodeStatuses() {
				if st.Note != "" {
					mu.Lock()
					notes = append(notes, st.State+": "+st.Note)
					mu.Unlock()
				}
			}
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	r.exec.WaitCode()
	close(stop)
	<-sampled
	for _, st := range r.exec.CodeStatuses() {
		if st.State != logic.CodeReady {
			t.Fatalf("after the queue cleared: %+v", r.exec.CodeStatuses())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	busy := false
	for _, n := range notes {
		busy = busy || n == "building: The build service is busy; retrying."
	}
	if !busy {
		t.Fatalf("no step read busy while it waited: %q", notes)
	}
}

// Review of #126 (F1, F2): a failure of the server's own files is retried
// within a budget, then the step fails as unavailable, with a message that
// names no host path and does not blame the code.
func TestM44InfrastructureFailureEndsUnavailableWithoutHostPaths(t *testing.T) {
	dir := t.TempDir()
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	eng, err := code.New(code.Config{Dir: dir, GoCache: filepath.Join(base, "schematic-code-test", "gocache"), Mode: code.ModeInterpreted})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	work := filepath.Join(dir, "work")
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(work, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	nodes, edges := codeGraph(t, sumNode+"\n// infra\n")
	r := newRig(t, nodes, edges, rigOptions{cfg: func(c *logic.Config) {
		c.Code = eng
		c.CodeRetryBase, c.CodeRetryMax, c.CodeRetryBudget = 20*time.Millisecond, 50*time.Millisecond, 300*time.Millisecond
	}})
	r.exec.WaitCode()
	st := r.exec.CodeStatuses()
	if len(st) != 1 || st[0].State != logic.CodeFailed || st[0].Class != code.ClassUnavailable || st[0].Error != "the server could not write the build files" {
		t.Fatalf("status = %+v", st)
	}
	for _, leak := range []string{dir, os.TempDir(), "build-", "/home", "/var/", "/tmp"} {
		if strings.Contains(st[0].Error+st[0].Note, leak) {
			t.Fatalf("status names %q: %+v", leak, st[0])
		}
	}
	m, _ := logic.ParseGraph(r.graph)
	if b := logic.BuildCode(context.Background(), eng, m); len(b) != 1 || b[0].Class != code.ClassUnavailable || strings.Contains(b[0].Error, dir) {
		t.Fatalf("BuildCode = %+v", b)
	}
}

// fakeGoEngine builds runtime/code's fake go command in mode ("ok": builds
// succeed with an empty module; "sleep": a build never ends) and returns an
// engine that uses it, and the command's path.
func fakeGoEngine(t *testing.T, mode string) (*code.Engine, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "go")
	if out, err := exec.Command("go", "build", "-o", bin, "../code/testdata/fakego").CombinedOutput(); err != nil {
		t.Fatalf("build the fake go: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte(mode), 0o644); err != nil {
		t.Fatal(err)
	}
	eng, err := code.New(code.Config{Dir: t.TempDir(), GoCache: filepath.Join(t.TempDir(), "gocache"), GoBin: bin, Mode: code.ModeInterpreted})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng, bin
}

// Review of #126 (F1, second round): a go command that stops starting after
// the probe is a failure of the server: the step reads building with the busy
// note while it is retried, and builds once the command is back, without a
// model edit.
func TestM44CompilerThatCannotStartRecoversWithoutAModelEdit(t *testing.T) {
	eng, bin := fakeGoEngine(t, "ok")
	if _, err := eng.Build(context.Background(), "package main\n// probe\n"); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if err := os.Chmod(bin, 0o644); err != nil {
		t.Fatal(err)
	}
	nodes, edges := codeGraph(t, sumNode+"\n// cannot start\n")
	r := newRig(t, nodes, edges, rigOptions{cfg: func(c *logic.Config) {
		c.Code = eng
		c.CodeRetryBase, c.CodeRetryMax, c.CodeRetryBudget = 20*time.Millisecond, 50*time.Millisecond, time.Minute
	}})
	deadline := time.Now().Add(20 * time.Second)
	for {
		st := r.exec.CodeStatuses()
		if len(st) == 1 && st[0].State == logic.CodeBuilding && st[0].Note == logic.BusyNote {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the step does not read busy: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	r.exec.WaitCode()
	if st := r.exec.CodeStatuses(); len(st) != 1 || st[0].State != logic.CodeReady {
		t.Fatalf("after the go command came back: %+v", st)
	}
}

// Review of #126 (F4): CodeRetryBudget bounds the whole preparation, the
// attempt that runs when it ends included: a build that never finishes ends
// at the budget with the safe timeout message.
func TestM44RetryBudgetBoundsALongAttempt(t *testing.T) {
	eng, _ := fakeGoEngine(t, "sleep")
	nodes, edges := codeGraph(t, sumNode+"\n// never ends\n")
	const budget = 700 * time.Millisecond
	start := time.Now()
	r := newRig(t, nodes, edges, rigOptions{cfg: func(c *logic.Config) {
		c.Code = eng
		c.CodeRetryBase, c.CodeRetryMax, c.CodeRetryBudget = 20*time.Millisecond, 50*time.Millisecond, budget
	}})
	done := make(chan struct{})
	go func() { r.exec.WaitCode(); close(done) }()
	select {
	case <-done:
	case <-time.After(budget + 5*time.Second):
		t.Fatalf("the preparation ran %v past a budget of %v", time.Since(start), budget)
	}
	st := r.exec.CodeStatuses()
	if len(st) != 1 || st[0].State != logic.CodeFailed || st[0].Class != code.ClassTimeout || st[0].Error != "the build did not finish in time" {
		t.Fatalf("status = %+v", st)
	}
}

// Review of #126 (F4): a newer model and Close end a preparation at once,
// whatever its budget.
func TestM44ReplacementAndCloseEndThePreparation(t *testing.T) {
	eng, _ := fakeGoEngine(t, "sleep")
	nodes, edges := codeGraph(t, sumNode+"\n// replaced\n")
	r := newRig(t, nodes, edges, rigOptions{cfg: func(c *logic.Config) {
		c.Code = eng
		c.CodeRetryBudget = time.Hour
	}})
	within := func(what string, fn func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { fn(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not end the preparation", what)
		}
	}
	m, err := logic.ParseGraph(r.graph)
	if err != nil {
		t.Fatal(err)
	}
	r.exec.Swap(m) // the same graph again: the first preparation ends
	within("Close", r.exec.Close)
	within("WaitCode", r.exec.WaitCode)
}

// Promote checks code nodes before prod gets them: BuildCode builds each one
// and reports the failures, without loading anything.
func TestM44BuildCodeReportsEveryStep(t *testing.T) {
	nodes, edges := codeGraph(t, mainNode)
	r := newRig(t, nodes, edges, withCode(t))
	r.exec.WaitCode()
	m, err := logic.ParseGraph(r.graph)
	if err != nil {
		t.Fatal(err)
	}
	st := logic.BuildCode(context.Background(), codeEngine(t), m)
	if len(st) != 1 || st[0].State != logic.CodeFailed || !strings.Contains(st[0].Error, "node.go:5:6") {
		t.Fatalf("status = %+v", st)
	}
	good, edges := codeGraph(t, sumNode)
	r = newRig(t, good, edges, withCode(t))
	m, _ = logic.ParseGraph(r.graph)
	if st := logic.BuildCode(context.Background(), codeEngine(t), m); len(st) != 1 || st[0].State != logic.CodeReady {
		t.Fatalf("good status = %+v", st)
	}
	if st := logic.BuildCode(context.Background(), nil, m); len(st) != 1 || st[0].State != logic.CodeFailed {
		t.Fatalf("no engine = %+v", st)
	}
}

// Issue #126: the schema text the model reads states the signature, forbids
// func main, and its example builds and runs.
func TestM44CodeStepDescriptionExampleBuilds(t *testing.T) {
	var desc string
	for _, s := range kinds.New().Schemas() {
		if s.ID != "step.code" {
			continue
		}
		var sch struct {
			Properties map[string]struct{ Description string }
		}
		if err := json.Unmarshal(s.Schema, &sch); err != nil {
			t.Fatal(err)
		}
		desc = sch.Properties["source"].Description
	}
	for _, want := range []string{"func Run(ctx schematic.Ctx, in In) (Out, error)", "Do not declare func main"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("description %q lacks %q", desc, want)
		}
	}
	_, example, ok := strings.Cut(desc, "Example:\n")
	if !ok {
		t.Fatalf("no example in %q", desc)
	}
	nodes, edges := codeGraph(t, example)
	r := newRig(t, nodes, edges, withCode(t))
	r.exec.WaitCode()
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"items":[{"Qty":2},{"Qty":3}]}`, "Content-Type", "application/json")
	if w.Code != 200 || decode(t, w)["Total"] != 5.0 {
		t.Fatalf("example = %d %s (%+v)", w.Code, w.Body, r.exec.CodeStatuses())
	}
}

func TestM44CodeNodeWithoutEngineIsUnavailable(t *testing.T) {
	nodes, edges := codeGraph(t, sumNode)
	r := newRig(t, nodes, edges)
	r.exec.WaitCode()
	if st := r.exec.CodeStatus("api"); len(st) != 1 || st[0].State != logic.CodeFailed || st[0].Class != "" && st[0].Class != code.ClassUnavailable {
		t.Fatalf("status = %+v", st)
	}
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"items":[]}`, "Content-Type", "application/json")
	if w.Code != 500 || lastStep(r.exec.Runs("api")[0]).ErrorClass != code.ClassUnavailable {
		t.Fatalf("response = %d %s, run = %+v", w.Code, w.Body, r.exec.Runs("api")[0])
	}
}

func TestM44CodeInfiniteLoopEndsTheRunAtItsTimeout(t *testing.T) {
	src := "package main\n\nimport \"github.com/lawzava/schematic/sdk/schematic\"\n\nfunc Run(ctx schematic.Ctx, in struct{}) (int, error) {\n\tfor {\n\t}\n}\n"
	nodes, edges := codeGraph(t, src)
	nodes[0] = node("api", "logic", "", "api", `{"timeoutSeconds":3}`) // 300 ms in this rig
	r := newRig(t, nodes, edges, withCode(t))
	r.exec.WaitCode()
	start := time.Now()
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"items":[]}`, "Content-Type", "application/json")
	if w.Code != 504 || time.Since(start) > 5*time.Second {
		t.Fatalf("response = %d %s after %v", w.Code, w.Body, time.Since(start))
	}
	run := r.exec.Runs("api")[0]
	if run.Status != logic.StatusTimeout || run.Steps[len(run.Steps)-1].ErrorClass != code.ClassTimeout {
		t.Fatalf("run = %+v", run)
	}
}

const dataNode = `package main

import (
	"encoding/json"

	"github.com/lawzava/schematic/sdk/schematic"
)

type In struct {
	Action string
	Table  string
	Values map[string]any
}

func Run(ctx schematic.Ctx, in In) (json.RawMessage, error) {
	input := map[string]any{"limit": 10}
	if in.Values != nil {
		input["values"] = in.Values
	}
	return ctx.Data(in.Action, in.Table, input)
}
`

// dataCodeGraph is a code node that forwards its request to ctx.Data.
func dataCodeGraph(t *testing.T) []compile.Node {
	return []compile.Node{
		node("api", "logic", "", "api", `{"timeoutSeconds":20}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("shape", "step.map", "api", "shape", `{"fields":{"Action":"trigger.body.action","Table":"trigger.body.table","Values":"trigger.body.values"}}`),
		node("calc", "step.code", "api", "calc", codeCfg(t, dataNode)),
		node("reply", "step.respond", "api", "reply", `{}`),
	}
}

func dataFlow() []compile.Edge {
	return []compile.Edge{flow("f1", "shape", "hook", "out"), flow("f2", "calc", "shape", "out"), flow("f3", "reply", "calc", "out")}
}

// M6 for code nodes: with no edge to data the node has no data host function at
// all; with an edge, access is scoped by the edge's tables and mode.
func TestM6CodeNodeDataAccessFollowsTheEdges(t *testing.T) {
	post := func(r *rig, body string) (int, string) {
		w := r.do("api/http.hook", "POST", "/draft/api/go", body, "Content-Type", "application/json")
		return w.Code, w.Body.String()
	}

	// No edge: the node cannot start its data call.
	r := newRig(t, dataCodeGraph(t), dataFlow(), withCode(t))
	r.exec.WaitCode()
	if code, body := post(r, `{"action":"list","table":"orders"}`); code != 500 || !strings.Contains(body, "no edge") {
		t.Fatalf("no edge = %d %s", code, body)
	}
	if s := lastStep(r.exec.Runs("api")[0]); s.ErrorClass != "host" {
		t.Fatalf("step = %+v", s)
	}

	// A read edge scoped to orders: reading works, writing and other tables do not.
	edges := append(dataFlow(), edge("api-data", "api", "data-api", "data", "data-api", `{"tables":["orders"],"mode":"read"}`))
	r = newRig(t, dataCodeGraph(t), edges, withCode(t))
	r.exec.WaitCode()
	r.seed(`{"item":"pen","qty":2}`, `{"item":"ink","qty":5}`)
	code200, body := post(r, `{"action":"list","table":"orders"}`)
	if code200 != 200 || !strings.Contains(body, `"pen"`) || !strings.Contains(body, `"ink"`) {
		t.Fatalf("scoped read = %d %s", code200, body)
	}
	if c, body := post(r, `{"action":"create","table":"orders","values":{"item":"cap","qty":1}}`); c != 500 || !strings.Contains(body, "refused") {
		t.Fatalf("write through a read edge = %d %s", c, body)
	}
	if c, body := post(r, `{"action":"list","table":"notes"}`); c != 500 || !strings.Contains(body, "refused") {
		t.Fatalf("a table outside the edge = %d %s", c, body)
	}
	if c, body := post(r, `{"action":"list","table":"missing"}`); c != 500 || !strings.Contains(body, "unknown table") {
		t.Fatalf("unknown table = %d %s", c, body)
	}

	// A readwrite edge lets the node write.
	edges = append(dataFlow(), edge("api-data", "api", "data-api", "data", "data-api", `{"mode":"readwrite"}`))
	r = newRig(t, dataCodeGraph(t), edges, withCode(t))
	r.exec.WaitCode()
	if c, body := post(r, `{"action":"create","table":"orders","values":{"item":"cap","qty":1}}`); c != 200 {
		t.Fatalf("write through a readwrite edge = %d %s", c, body)
	}
}

func TestM6CodeNodeCallsOnlyConnectedLogicBlocks(t *testing.T) {
	callSrc := `package main

import (
	"encoding/json"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{ Body struct{ N int } }) (json.RawMessage, error) {
	return ctx.Call("helper", "double", map[string]any{"n": in.Body.N})
}
`
	nodes := []compile.Node{
		node("front", "logic", "", "front", `{"timeoutSeconds":20}`),
		node("hook", "trigger.http", "front", "go", `{"method":"POST","path":"/go"}`),
		node("calc", "step.code", "front", "calc", codeCfg(t, callSrc)),
		node("reply", "step.respond", "front", "reply", `{}`),
		node("helper", "logic", "", "helper", `{}`),
		node("entry", "trigger.http", "helper", "double", `{"method":"POST","path":"/double"}`),
		node("twice", "step.map", "helper", "twice", `{"fields":{"twice":"input.n * 2"}}`),
		node("answer", "step.respond", "helper", "answer", `{}`),
	}
	flows := []compile.Edge{
		flow("f1", "calc", "hook", "out"), flow("f2", "reply", "calc", "out"),
		flow("h1", "twice", "entry", "out"), flow("h2", "answer", "twice", "out"),
	}
	// Without the invoke edge the node has no logic host function.
	r := newRig(t, nodes, flows, withCode(t))
	r.exec.WaitCode()
	w := r.do("front/http.hook", "POST", "/draft/front/go", `{"n":4}`, "Content-Type", "application/json")
	if w.Code != 500 || lastStep(r.exec.Runs("front")[0]).ErrorClass != "host" {
		t.Fatalf("no edge = %d %s", w.Code, w.Body)
	}
	if len(r.exec.Runs("helper")) != 0 {
		t.Fatal("the helper ran without an edge")
	}

	// With it, the call goes through the executor and is recorded there.
	r = newRig(t, nodes, append(flows, edge("front-helper", "front", "call", "helper", "invoke", "")), withCode(t))
	r.exec.WaitCode()
	w = r.do("front/http.hook", "POST", "/draft/front/go", `{"n":4}`, "Content-Type", "application/json")
	if w.Code != 200 || decode(t, w)["twice"] != 8.0 {
		t.Fatalf("with edge = %d %s", w.Code, w.Body)
	}
	if len(r.exec.Runs("helper")) != 1 {
		t.Fatalf("helper runs = %+v", r.exec.Runs("helper"))
	}
}

func lastStep(r logic.Run) logic.StepRun { return r.Steps[len(r.Steps)-1] }
