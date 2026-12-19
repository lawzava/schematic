package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile/loop"
	"github.com/lawzava/schematic/runtime/code"
	"github.com/lawzava/schematic/runtime/logic"
)

// stalledGo builds the fake go command of runtime/code's tests in a mode
// whose toolchain probe never answers, and returns its path.
func stalledGo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "go")
	if out, err := exec.Command("go", "build", "-o", bin, "../../runtime/code/testdata/fakego").CombinedOutput(); err != nil {
		t.Fatalf("build the fake go: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte("stallprobe"), 0o644); err != nil {
		t.Fatal(err)
	}
	return bin
}

// codeBlock adds a logic block "report" with an HTTP trigger, a code step
// with src and a respond step, and returns the IDs of the block and the step.
func (e *draftEnv) codeBlock(src string) (block, step string) {
	e.t.Helper()
	block = e.apply(model.NodeAdd{Kind: "logic", Slug: "report"}).IDs[0]
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: block, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	cfg, _ := json.Marshal(map[string]string{"language": "go", "source": src})
	hook := node("trigger.http", "go", `{"method":"GET","path":"/go"}`)
	step = node("step.code", "build-report", string(cfg))
	reply := node("step.respond", "reply", `{}`)
	e.apply(
		model.EdgeConnect{From: step, FromPort: "in", To: hook, ToPort: "out"},
		model.EdgeConnect{From: reply, FromPort: "in", To: step, ToPort: "out"},
	)
	return block, step
}

// Review of #126 (F3): a Go command whose toolchain probe never answers keeps
// the code block pending, but the draft loop stays responsive (another block
// applies), a promote plan returns when its request is cancelled, and the
// server shuts down.
func TestM44StalledToolchainKeepsTheDraftResponsive(t *testing.T) {
	dir := t.TempDir()
	addr := freePort(t)
	opts := defaultRunOptions()
	withDraftDebounce(30 * time.Millisecond)(&opts)
	a, err := newApp(context.Background(), config{DataDir: dir, AppsAddr: addr, GoCache: sharedGoCache(), GoBin: stalledGo(t)}, "test", nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := &draftEnv{t: t, app: a, dir: dir, apps: "http://" + addr}
	e.ui = httptest.NewServer(a.handler)
	closed := false
	t.Cleanup(func() {
		e.ui.Close()
		if !closed {
			a.close()
		}
	})

	api, _ := e.codeBlock(sumNodeSource)
	e.waitFor("the code block to build", 10*time.Second, func() bool {
		st := a.draft.loop.Status()
		for _, b := range st.Blocks {
			if b.ID == api && b.State == "pending" && strings.Contains(b.Message, "Building step build-report") {
				return st.Revision == e.head()
			}
		}
		return false
	})

	// The loop still applies another block while the build hangs.
	data := e.apply(model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)}).IDs[0]
	e.waitFor("the data block to apply", 5*time.Second, func() bool {
		st := a.draft.loop.Status()
		for _, b := range st.Blocks {
			if b.ID == data && b.State == "applied" {
				return st.Revision == e.head()
			}
		}
		return false
	})
	if len(e.columns("orders")) != 1 {
		t.Fatal("the data block did not apply while the code build hung")
	}

	// A promote plan returns once its request is cancelled.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	planned := make(chan error, 1)
	go func() { _, err := a.draft.prod.Load().svc.Plan(ctx); planned <- err }()
	select {
	case <-planned:
	case <-time.After(10 * time.Second):
		t.Fatal("the promote plan did not return after its context ended")
	}

	// Shutdown returns.
	done := make(chan struct{})
	go func() { a.close(); close(done) }()
	select {
	case <-done:
		closed = true
	case <-time.After(20 * time.Second):
		t.Fatal("the server did not shut down while the toolchain probe hung")
	}
}

// Review of #126 (F1): the block status tells a source error (final until the
// model changes) from a failure of the server (retried, then failed with a
// message that does not blame the code).
func TestM44BuildStatesTellCodeFromServerFailures(t *testing.T) {
	got := buildsOf([]logic.CodeStatus{
		{Block: "a", Node: "1", Slug: "calc", State: logic.CodeBuilding, Note: logic.BusyNote},
		{Block: "b", Node: "1", Slug: "calc", State: logic.CodeFailed, Class: code.ClassBuild, Error: "node.go:5:6: undefined: x"},
		{Block: "c", Node: "1", Slug: "calc", State: logic.CodeFailed, Class: code.ClassUnavailable, Error: "1 code builds are already waiting; try again in a moment"},
		{Block: "d", Node: "1", Slug: "calc", State: logic.CodeBuilding},
	})
	want := []loop.Build{
		{Block: "a", State: loop.Pending, Message: "Building step calc. The build service is busy; retrying."},
		{Block: "b", State: loop.Failed, Message: "Step calc does not build: node.go:5:6: undefined: x"},
		{Block: "c", State: loop.Failed, Message: "Step calc could not be built right now (1 code builds are already waiting; try again in a moment). This is not an error in the code: change anything in the draft to build it again."},
		{Block: "d", State: loop.Pending, Message: "Building step calc."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("builds =\n%+v\nwant\n%+v", got, want)
	}
}

// Review of #126 (F1, F2): when the server cannot write its build files, the
// block reads pending while the build is retried, and promote says the code
// could not be built right now. Neither names a path of this machine.
func TestM44ServerBuildFailureIsRetriedAndNamesNoHostPath(t *testing.T) {
	e := newDraftEnv(t)
	e.draftApplied()
	work := filepath.Join(e.dir, codeDir, "work")
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(work, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	api, _ := e.codeBlock(sumNodeSource + "\n// " + strconv.FormatInt(time.Now().UnixNano(), 10) + "\n")
	var msg string
	e.waitFor("the build to be retried", 30*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		for _, b := range st.Blocks {
			if b.ID == api && b.State == "pending" && strings.Contains(b.Message, logic.BusyNote) {
				msg = b.Message
				return st.Revision == e.head() && st.State == "pending"
			}
		}
		return false
	})
	leaks := []string{e.dir, os.TempDir(), "/build-", "work/", "/home", "/var/", "/tmp"}
	for _, leak := range leaks {
		if strings.Contains(msg, leak) {
			t.Fatalf("block message names %q: %q", leak, msg)
		}
	}
	for _, st := range e.app.draft.logic.CodeStatuses() {
		for _, leak := range leaks {
			if strings.Contains(st.Error+st.Note, leak) {
				t.Fatalf("code status names %q: %+v", leak, st)
			}
		}
	}
	if n := len(e.draftGenerations()); n > 0 && e.draftGenerations()[n-1].Revision == e.head() {
		t.Fatal("a pass whose build is retried recorded a draft generation")
	}

	plan := e.promotePlan()
	problems, _ := plan["problems"].([]any)
	if plan["text"] != "The code could not be built right now. Try again." || len(problems) != 1 {
		t.Fatalf("promote plan = %v", plan)
	}
	p := problems[0].(map[string]any)
	pm, _ := p["message"].(string)
	if p["temporary"] != true || !strings.HasPrefix(pm, `Block "report": Step build-report could not be built right now (the server could not write the build files). Try again.`) {
		t.Fatalf("promote problem = %v", p)
	}
	for _, leak := range leaks {
		if strings.Contains(pm, leak) {
			t.Fatalf("promote problem names %q: %q", leak, pm)
		}
	}
}

const sumNodeSource = "package main\n\nimport \"github.com/lawzava/schematic/sdk/schematic\"\n\nfunc Run(ctx schematic.Ctx, in struct{}) (map[string]string, error) {\n\treturn map[string]string{\"ok\": \"yes\"}, nil\n}\n"
