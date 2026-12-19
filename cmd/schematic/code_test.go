package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

// sharedGoCache is the Go build cache that tests share, so only the first code
// node of a test run pays for compiling the standard library.
func sharedGoCache() string {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "schematic-code-test", "gocache")
}

// M4.4 end to end: a Go code node sits between a trigger and a respond step in
// a draft system served through Caddy. A build error shows in the block status
// and in the response, and the fix runs.
func TestM44CodeNodeThroughCaddy(t *testing.T) {
	e := newDraftEnv(t)
	api := e.apply(model.NodeAdd{Kind: "logic", Slug: "api"}).IDs[0]
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: api, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	cfgFor := func(src string) string {
		b, _ := json.Marshal(map[string]string{"language": "go", "source": src})
		return string(b)
	}
	const good = "package main\n\nimport \"github.com/lawzava/schematic/sdk/schematic\"\n\nfunc Run(ctx schematic.Ctx, in struct{ Method string }) (map[string]string, error) {\n\treturn map[string]string{\"hello\": in.Method}, nil\n}\n"
	const broken = "package main\n\nimport \"github.com/lawzava/schematic/sdk/schematic\"\n\nfunc Run(ctx schematic.Ctx, in struct{}) (int, error) {\n\treturn oops, nil\n}\n"
	hook := node("trigger.http", "hi", `{"method":"GET","path":"/hi"}`)
	run := node("step.code", "greet", cfgFor(broken))
	reply := node("step.respond", "reply", `{}`)
	e.apply(
		model.EdgeConnect{From: run, FromPort: "in", To: hook, ToPort: "out"},
		model.EdgeConnect{From: reply, FromPort: "in", To: run, ToPort: "out"},
	)
	// The build error fails the draft (issue #126); the trigger is served
	// and answers with it.
	e.waitBuilt("failed")

	e.waitFor("the build error", 60*time.Second, func() bool {
		st := e.app.draft.logic.CodeStatus(api)
		return len(st) == 1 && st[0].State == "error"
	})
	if st := e.app.draft.logic.CodeStatus(api); !strings.Contains(st[0].Error, "node.go:6:9: undefined: oops") {
		t.Fatalf("status = %+v", st)
	}
	code, body, _ := e.get(e.apps + "/draft/api/hi")
	if code != 500 || !strings.Contains(body, "node.go:6:9") {
		t.Fatalf("broken node = %d %s", code, body)
	}

	e.apply(model.NodeConfigure{ID: run, Patch: json.RawMessage(cfgFor(good))})
	e.waitBuilt("applied")
	e.waitFor("the node to be ready", 60*time.Second, func() bool {
		st := e.app.draft.logic.CodeStatus(api)
		return len(st) == 1 && st[0].State == "ready"
	})
	code, body, _ = e.get(e.apps + "/draft/api/hi")
	if code != 200 || body != `{"hello":"GET"}` {
		t.Fatalf("fixed node = %d %q", code, body)
	}
}

// waitBuilt waits until the draft pass of the head ended in state, code
// builds included. The first build of a test run compiles the standard
// library (about 13 s cold); later ones hit the shared Go cache.
func (e *draftEnv) waitBuilt(state string) {
	e.t.Helper()
	rev := e.head()
	e.waitFor("the draft to be "+state, 2*time.Minute, func() bool {
		st := e.app.draft.loop.Status()
		return string(st.State) == state && st.Revision == rev
	})
}

// M4.4 and issue #126: a Go build error in a code step fails the draft. The
// logic block that owns the step shows failed with the compiler's message,
// file and line, and no path of this machine; the draft records no generation
// for the pass; the other blocks apply. While the build runs the block reads
// pending. The fix applies and records a generation.
func TestM44BuildErrorFailsTheDraftWithFileAndLine(t *testing.T) {
	e := newDraftEnv(t)
	events := e.openEvents()
	data := e.apply(model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)}).IDs[0]
	e.draftApplied()

	api := e.apply(model.NodeAdd{Kind: "logic", Slug: "report"}).IDs[0]
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: api, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	cfgFor := func(src string) string {
		b, _ := json.Marshal(map[string]string{"language": "go", "source": src})
		return string(b)
	}
	// What the real model wrote: a program with func main instead of Run.
	const broken = "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"report\")\n}\n"
	const good = "package main\n\nimport \"github.com/lawzava/schematic/sdk/schematic\"\n\nfunc Run(ctx schematic.Ctx, in struct{}) (map[string]string, error) {\n\treturn map[string]string{\"ok\": \"yes\"}, nil\n}\n"
	hook := node("trigger.http", "go", `{"method":"GET","path":"/go"}`)
	run := node("step.code", "build-report", cfgFor(broken))
	reply := node("step.respond", "reply", `{}`)
	e.apply(
		model.EdgeConnect{From: run, FromPort: "in", To: hook, ToPort: "out"},
		model.EdgeConnect{From: reply, FromPort: "in", To: run, ToPort: "out"},
	)
	e.waitBuilt("failed")
	failedRev := e.head()

	// The plan status, as GET .../plan serves it to the UI.
	st := e.planStatus()
	if st["state"] != "failed" {
		t.Fatalf("plan = %v", st)
	}
	var apiMsg string
	for _, b := range st["blocks"].([]any) {
		b := b.(map[string]any)
		switch b["id"] {
		case api:
			if b["state"] != "failed" {
				t.Fatalf("logic block = %v", b)
			}
			apiMsg, _ = b["message"].(string)
		case data:
			if b["state"] != "applied" {
				t.Fatalf("data block = %v", b)
			}
		}
	}
	for _, want := range []string{"Step build-report does not build", "node.go:5:6", "func main is not allowed", "func Run(ctx schematic.Ctx, in T) (U, error)"} {
		if !strings.Contains(apiMsg, want) {
			t.Fatalf("block message = %q, want %q", apiMsg, want)
		}
	}
	for _, leak := range []string{"/home", "/tmp", "/var", e.dir, "/build-", "work/"} {
		if strings.Contains(apiMsg, leak) {
			t.Fatalf("block message leaks %q: %q", leak, apiMsg)
		}
	}
	for _, g := range e.draftGenerations() {
		if g.Revision == failedRev {
			t.Fatalf("a failed build recorded a draft generation: %+v", g)
		}
	}
	// The status reached the event stream: building first, then the failure.
	events.expect(t, "plan", `Building step build-report`)
	events.expect(t, "plan", `does not build`)
	// The trigger is served and answers with the build error.
	if code, body, _ := e.get(e.apps + "/draft/report/go"); code != 500 || !strings.Contains(body, "node.go:5:6") {
		t.Fatalf("broken node = %d %s", code, body)
	}
	// Promote refuses it, naming the block and the line.
	plan := e.promotePlan()
	problems, _ := plan["problems"].([]any)
	if plan["id"] != nil && plan["id"] != "" || len(problems) != 1 {
		t.Fatalf("promote plan = %v", plan)
	}
	if msg := problems[0].(map[string]any)["message"].(string); !strings.HasPrefix(msg, `Block "report": Step build-report does not build`) || !strings.Contains(msg, "node.go:5:6") {
		t.Fatalf("promote problem = %q", msg)
	}
	if code, out := e.promoteConfirm(map[string]any{"id": "x"}, false); code == 200 {
		t.Fatalf("promote confirm = %d %v", code, out)
	}

	e.apply(model.NodeConfigure{ID: run, Patch: json.RawMessage(cfgFor(good))})
	e.waitBuilt("applied")
	if gens := e.draftGenerations(); gens[len(gens)-1].Revision != e.head() {
		t.Fatalf("the fix recorded no draft generation: %+v", gens[len(gens)-1])
	}
	if code, body, _ := e.get(e.apps + "/draft/report/go"); code != 200 || body != `{"ok":"yes"}` {
		t.Fatalf("fixed node = %d %q", code, body)
	}
}
