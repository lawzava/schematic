package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/snapshot"
)

const itemsTable = `{"id":"t-items","name":"items","columns":[{"id":"c-id","name":"id","type":"integer","primary":true},{"id":"c-name","name":"name","type":"text"}]}`

// logicBlocks adds a data block and a logic block whose GET /items trigger
// lists the table and responds, wired by a data-api edge. It returns the IDs.
func (e *draftEnv) logicBlocks() (data, api, edge string) {
	e.t.Helper()
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(itemsTable)},
		model.NodeAdd{Kind: "logic", Slug: "api"},
	)
	data, api = res.IDs[0], res.IDs[1]
	// The edge comes first: a step that calls a block without one is refused (M6).
	edge = e.apply(model.EdgeConnect{From: api, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"read"}`)}).IDs[0]
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: api, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	hook := node("trigger.http", "list", `{"method":"GET","path":"/items"}`)
	call := node("step.call", "load", `{"target":"shop","action":"list","table":"items"}`)
	reply := node("step.respond", "reply", `{"status":200,"headers":{"X-Rows":"=string(len(input.rows))"},"body":{"names":"=map(input.rows, #.name)"}}`)
	e.apply(
		model.EdgeConnect{From: call, FromPort: "in", To: hook, ToPort: "out"},
		model.EdgeConnect{From: reply, FromPort: "in", To: call, ToPort: "out"},
	)
	return data, api, edge
}

func (e *draftEnv) waitApplied() {
	e.t.Helper()
	rev := e.head()
	e.waitFor("applied", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "applied" && st.Revision == rev
	})
}

// M4.2 end to end: an HTTP trigger queries a data block and responds through
// Caddy on the apps address; the edge is the permission; the run is recorded
// and listed by the API.
func TestM42HTTPTriggerThroughCaddy(t *testing.T) {
	e := newDraftEnv(t)
	_, api, edge := e.logicBlocks()
	e.waitApplied()
	e.waitFor("the items table", 3*time.Second, func() bool { return len(e.columns("items")) == 2 })
	db := e.draftDB()
	for _, name := range []string{"pen", "ink"} {
		if _, err := db.Exec(`INSERT INTO items (name) VALUES (?)`, name); err != nil {
			t.Fatal(err)
		}
	}

	code, body, h := e.get(e.apps + "/draft/api/items")
	if code != 200 || body != `{"names":["pen","ink"]}` || h.Get("X-Rows") != "2" || h.Get("X-Schematic-Run") == "" {
		t.Fatalf("GET /draft/api/items = %d %q %v", code, body, h)
	}
	// A client cannot pick the route or the environment.
	if code, _, _ := e.get(e.apps+"/draft/api/items", "X-Schematic-Route", "other/http.x", "X-Schematic-Environment", "prod"); code != 200 {
		t.Fatalf("spoofed headers changed the route: %d", code)
	}
	if code, _, _ := e.get(e.apps + "/draft/api/unknown"); code != 404 {
		t.Fatalf("unknown path = %d", code)
	}

	code, body, _ = e.get(e.ui.URL + "/api/projects/" + e.app.project + "/blocks/" + api + "/runs?limit=1")
	var runs struct {
		Runs []struct {
			Status string `json:"status"`
			Steps  []struct{ Slug string }
		}
	}
	if code != 200 || json.Unmarshal([]byte(body), &runs) != nil || len(runs.Runs) != 1 || runs.Runs[0].Status != "ok" || len(runs.Runs[0].Steps) != 2 {
		t.Fatalf("GET runs = %d %s", code, body)
	}
	if strings.Contains(body, "pen") {
		t.Fatalf("row data reached the run record: %s", body)
	}

	// The edge is the permission. A step still calls through it, so removing
	// it is refused when the change is made (M6), and the route keeps
	// working.
	_, err := e.app.live.Apply(context.Background(), model.Change{ProjectID: e.app.project, BaseRevision: e.head(),
		IdempotencyKey: "disconnect", Actor: testUser, Ops: []model.Op{model.EdgeDisconnect{ID: edge}}})
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), `This change breaks step "load" of logic block "api"`) {
		t.Fatalf("disconnect = %v, want refused", err)
	}
	if code, body, _ = e.get(e.apps + "/draft/api/items"); code != 200 {
		t.Fatalf("after the refused disconnect = %d %s", code, body)
	}

	// The runtime enforces the edge too. A restore stands on its own graph,
	// so a snapshot of a model stored before the edit-time check can bring
	// back the step without its edge. Once restored, the same request is
	// denied through Caddy.
	e = e.restoreWithout(edge)
	e.waitApplied()
	code, body, _ = e.get(e.apps + "/draft/api/items")
	if code != 500 || !strings.Contains(body, "no edge") {
		t.Fatalf("after a restore without the edge = %d %s", code, body)
	}
}

// restoreWithout stops the server, restores its own model without the edge
// through `schematic restore` (offline, as a person would), and starts it
// again on the same data directory.
func (e *draftEnv) restoreWithout(edge string) *draftEnv {
	e.t.Helper()
	return e.restoreEdited(func(snap *model.Snapshot) {
		snap.Edges = slices.DeleteFunc(snap.Edges, func(x model.Edge) bool { return x.ID == edge })
	})
}

// restoreEdited is restoreWithout with any edit of the model.
func (e *draftEnv) restoreEdited(edit func(*model.Snapshot)) *draftEnv {
	e.t.Helper()
	snap, err := e.app.store.Snapshot(context.Background(), e.app.project)
	if err != nil {
		e.t.Fatal(err)
	}
	edit(snap)
	tree, err := snapshot.Export(snapshot.Input{Model: *snap, Generation: snapshot.Meta{
		Env: "draft", Seq: 1, Revision: snap.Revision, SemanticHash: snap.Hash(), StackVersion: compile.StackVersion}})
	if err != nil {
		e.t.Fatal(err)
	}
	dir := e.t.TempDir()
	for p, b := range tree {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(full, b, 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
	e.ui.Close()
	e.app.close()
	if err := runRestore(context.Background(), []string{"-from", dir, "-data", e.dir}, func(string) string { return "" }, io.Discard); err != nil {
		e.t.Fatalf("restore: %v", err)
	}
	addr := freePort(e.t)
	opts := defaultRunOptions()
	withDraftDebounce(30 * time.Millisecond)(&opts)
	a, err := newApp(context.Background(), config{DataDir: e.dir, AppsAddr: addr, GoCache: sharedGoCache()}, "test", nil, opts)
	if err != nil {
		e.t.Fatal(err)
	}
	n := &draftEnv{t: e.t, app: a, dir: e.dir, apps: "http://" + addr, ui: httptest.NewServer(a.handler)}
	e.t.Cleanup(func() { n.ui.Close(); a.close() })
	return n
}

// M4.2: a schedule trigger reaches the cron adapter within the draft loop's
// debounce, and removing it unregisters the job.
func TestM42ScheduleReachesCronAdapter(t *testing.T) {
	e := newDraftEnv(t)
	api := e.apply(model.NodeAdd{Kind: "logic", Slug: "nightly"}).IDs[0]
	tick := e.apply(model.NodeAdd{Kind: "trigger.schedule", Parent: api, Slug: "tick", Config: json.RawMessage(`{"cron":"0 3 * * *","timezone":"Europe/Berlin"}`)}).IDs[0]
	registered := func() int {
		got, err := e.app.draft.cron.Observe(context.Background(), "draft")
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}
	e.waitFor("the schedule to register", 3*time.Second, func() bool { return registered() == 1 })
	e.apply(model.NodeRemove{ID: tick})
	e.waitFor("the schedule to unregister", 3*time.Second, func() bool { return registered() == 0 })
}
