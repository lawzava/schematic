package logic_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	adapter "github.com/lawzava/schematic/reconcile/sqlite"
	appruntime "github.com/lawzava/schematic/runtime"
	"github.com/lawzava/schematic/runtime/logic"
)

const ordersTable = `{"id":"t-orders","name":"orders","columns":[
	{"id":"c-id","name":"id","type":"integer","primary":true},
	{"id":"c-item","name":"item","type":"text"},
	{"id":"c-qty","name":"qty","type":"integer","nullable":true}]}`

const notesTable = `{"id":"t-notes","name":"notes","columns":[
	{"id":"n-id","name":"id","type":"integer","primary":true},
	{"id":"n-body","name":"body","type":"text"}]}`

func node(id, kind, parent, slug, cfg string) compile.Node {
	return compile.Node{ID: id, Kind: kind, KindVersion: 1, ParentID: parent, Slug: slug, Config: json.RawMessage(cfg)}
}

func edge(id, from, fromPort, to, toPort, cfg string) compile.Edge {
	if cfg == "" {
		cfg = `{}`
	}
	return compile.Edge{ID: id, FromNode: from, FromPort: fromPort, ToNode: to, ToPort: toPort, Config: json.RawMessage(cfg)}
}

// flow wires step "to" behind output port "port" of node "from".
func flow(id, to, from, port string) compile.Edge { return edge(id, to, "in", from, port, "") }

type rig struct {
	t     *testing.T
	exec  *logic.Executor
	graph compile.ResourceGraph
	api   *appruntime.DataAPI
}

type rigOptions struct {
	data     http.Handler // replaces the real Data API
	cfg      func(*logic.Config)
	noTables bool
}

// newRig compiles nodes and edges for real, applies the tables to a real draft
// database and builds an executor over the Data API.
func newRig(t *testing.T, nodes []compile.Node, edges []compile.Edge, opts ...rigOptions) *rig {
	t.Helper()
	var o rigOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	nodes = append([]compile.Node{node("data", "data", "", "shop", `{"tables":[`+ordersTable+`,`+notesTable+`]}`)}, nodes...)
	graph, problems := compile.Compile(compile.Snapshot{ProjectID: "p", Registry: kinds.New(), Nodes: nodes, Edges: edges},
		compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft"})
	if len(problems) != 0 {
		t.Fatalf("compile: %+v", problems)
	}
	sq, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var tables []compile.Resource
	for _, r := range graph.Resources {
		if r.Kind == "sqlite.table" {
			tables = append(tables, r)
		}
	}
	plan, err := sq.Plan(context.Background(), "draft", tables)
	if err != nil {
		t.Fatal(err)
	}
	if err := sq.Apply(context.Background(), "draft", plan, true); err != nil {
		t.Fatal(err)
	}
	files := appruntime.NewFiles(sq.DBPath)
	t.Cleanup(func() { files.Close() })
	policies, tabs, err := appruntime.ParseGraph(graph)
	if err != nil {
		t.Fatal(err)
	}
	api := appruntime.Handler(policies, tabs, files.Open)
	cfg := logic.Config{Data: api, TimeoutUnit: 100 * time.Millisecond, RetryBackoff: time.Millisecond}
	if o.data != nil {
		cfg.Data = o.data
	}
	if o.cfg != nil {
		o.cfg(&cfg)
	}
	exec := logic.New(cfg)
	model, err := logic.ParseGraph(graph)
	if err != nil {
		t.Fatal(err)
	}
	exec.Swap(model)
	return &rig{t: t, exec: exec, graph: graph, api: api}
}

// do sends a request to an HTTP trigger as Caddy would: the route key and the
// environment arrive in trusted headers.
func (r *rig) do(routeKey, method, target, body string, headers ...string) *httptest.ResponseRecorder {
	r.t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set(logic.HeaderEnvironment, "draft")
	req.Header.Set(logic.HeaderRoute, routeKey)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	r.exec.ServeHTTP(w, req)
	return w
}

func (r *rig) seed(rows ...string) {
	r.t.Helper()
	for _, body := range rows {
		req := httptest.NewRequest("POST", "/tables/orders", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(appruntime.HeaderEnvironment, "draft")
		req.Header.Set(appruntime.HeaderConsumer, "seeder")
		w := httptest.NewRecorder()
		// A throwaway writer edge for the fixture only.
		pol, tabs, _ := appruntime.ParseGraph(r.graph)
		pol = append(pol, appruntime.Policy{Consumer: "seeder", Data: "data", Tables: []string{"t-orders"}, Mode: "readwrite"})
		r.api.Swap(pol, tabs)
		r.api.ServeHTTP(w, req)
		if w.Code != 201 {
			r.t.Fatalf("seed %s = %d %s", body, w.Code, w.Body)
		}
	}
	pol, tabs, _ := appruntime.ParseGraph(r.graph)
	r.api.Swap(pol, tabs)
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %q is not a JSON object: %v", w.Body, err)
	}
	return out
}

// listOrders is the standard graph: GET /orders lists the orders table through
// a data-api edge and responds with a shaped body.
func listOrders(edgeCfg string) ([]compile.Node, []compile.Edge) {
	return []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "list", `{"method":"GET","path":"/orders"}`),
		node("load", "step.call", "api", "load", `{"target":"shop","action":"list","table":"orders","input":{"limit":"=int(trigger.query.limit ?? '10')"}}`),
		node("shape", "step.map", "api", "shape", `{"fields":{"count":"len(input.rows)","items":"map(input.rows, #.item)"}}`),
		node("reply", "step.respond", "api", "reply", `{"status":200,"headers":{"X-Count":"=string(input.count)"}}`),
	}, []compile.Edge{
		edge("api-data", "api", "data-api", "data", "data-api", edgeCfg),
		flow("f1", "load", "hook", "out"),
		flow("f2", "shape", "load", "out"),
		flow("f3", "reply", "shape", "out"),
	}
}

// M4.2 oracle: an HTTP trigger queries the data and responds, through the
// compiled graph, the real Data API and a real database.
func TestM42HTTPTriggerQueriesDataAndResponds(t *testing.T) {
	nodes, edges := listOrders("")
	r := newRig(t, nodes, edges)
	r.seed(`{"item":"pen","qty":2}`, `{"item":"ink","qty":5}`)
	w := r.do("api/http.hook", "GET", "/draft/api/orders?limit=10", "")
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	body := decode(t, w)
	items, _ := body["items"].([]any)
	if body["count"] != 2.0 || len(items) != 2 || items[0] != "pen" || items[1] != "ink" {
		t.Fatalf("body = %v", body)
	}
	if w.Header().Get("X-Count") != "2" || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("headers = %v", w.Header())
	}
}

func TestM42RespondStatusHeadersBodyAndDefaults(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "ping", `{"method":"POST","path":"/ping"}`),
		node("reply", "step.respond", "api", "reply", `{"status":418,"headers":{"X-Tea":"pot","X-Echo":"=trigger.body.name"},"body":{"hello":"=upper(trigger.body.name)","n":[1,"=1+1"]}}`),
		node("text", "trigger.http", "api", "text", `{"method":"GET","path":"/text"}`),
		node("say", "step.respond", "api", "say", `{"body":"plain words"}`),
		node("quiet", "trigger.http", "api", "quiet", `{"method":"GET","path":"/quiet"}`),
	}
	edges := []compile.Edge{flow("f1", "reply", "hook", "out"), flow("f2", "say", "text", "out")}
	r := newRig(t, nodes, edges)
	w := r.do("api/http.hook", "POST", "/draft/api/ping", `{"name":"ada"}`, "Content-Type", "application/json")
	if w.Code != 418 || w.Header().Get("X-Tea") != "pot" || w.Header().Get("X-Echo") != "ada" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if got := w.Body.String(); got != `{"hello":"ADA","n":[1,2]}` {
		t.Fatalf("body = %s", got)
	}
	w = r.do("api/http.text", "GET", "/draft/api/text", "")
	if w.Code != 200 || w.Body.String() != "plain words" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("text = %d %q %v", w.Code, w.Body, w.Header())
	}
	// A graph without a respond step answers 204.
	if w = r.do("api/http.quiet", "GET", "/draft/api/quiet", ""); w.Code != 204 {
		t.Fatalf("no respond = %d", w.Code)
	}
}

func TestM42ConditionBranches(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "check", `{"method":"GET","path":"/check"}`),
		node("cond", "step.condition", "api", "big", `{"expression":"int(trigger.query.n ?? \"0\") > 10"}`),
		node("yes", "step.respond", "api", "yes", `{"status":201,"body":"big"}`),
		node("no", "step.respond", "api", "no", `{"status":202,"body":"small"}`),
		node("bad", "trigger.http", "api", "bad", `{"method":"GET","path":"/bad"}`),
		node("cond2", "step.condition", "api", "notbool", `{"expression":"1 + 1"}`),
	}
	edges := []compile.Edge{
		flow("f1", "cond", "hook", "out"), flow("f2", "yes", "cond", "true"), flow("f3", "no", "cond", "false"),
		flow("f4", "cond2", "bad", "out"),
	}
	r := newRig(t, nodes, edges)
	for target, want := range map[string]struct {
		code int
		body string
	}{"/draft/api/check?n=11": {201, "big"}, "/draft/api/check?n=3": {202, "small"}} {
		if w := r.do("api/http.hook", "GET", target, ""); w.Code != want.code || w.Body.String() != want.body {
			t.Errorf("%s = %d %q", target, w.Code, w.Body)
		}
	}
	if w := r.do("api/http.bad", "GET", "/draft/api/bad", ""); w.Code != 500 || !strings.Contains(w.Body.String(), "true or false") {
		t.Errorf("non-boolean condition = %d %s", w.Code, w.Body)
	}
}

func TestM42MapShapes(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "m", `{"method":"POST","path":"/m"}`),
		node("first", "step.map", "api", "first", `{"fields":{"name":"upper(input.body.name)","total":"input.body.qty * input.body.price","tags":"split(input.body.tags, \",\")","method":"trigger.method"}}`),
		node("second", "step.map", "api", "second", `{"fields":{"summary":"input.name + \":\" + string(input.total)","earlier":"steps[\"first\"].method","count":"len(input.tags)"}}`),
		node("reply", "step.respond", "api", "reply", `{}`),
	}
	edges := []compile.Edge{flow("f1", "first", "hook", "out"), flow("f2", "second", "first", "out"), flow("f3", "reply", "second", "out")}
	r := newRig(t, nodes, edges)
	w := r.do("api/http.hook", "POST", "/draft/api/m", `{"name":"ada","qty":3,"price":2.5,"tags":"a,b,c"}`, "Content-Type", "application/json")
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := decode(t, w)
	if got["summary"] != "ADA:7.5" || got["earlier"] != "POST" || got["count"] != 3.0 || len(got) != 3 {
		t.Fatalf("got %v", got)
	}
}

// M4.2: a step.call reaches only blocks the logic block has an edge to, and an
// edge reaches only the tables and the mode it grants.
func TestM42CallDeniedWithoutEdgeAllowedWithOne(t *testing.T) {
	callNodes := func(action, table, input string) []compile.Node {
		return []compile.Node{
			node("api", "logic", "", "api", `{}`),
			node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
			node("call", "step.call", "api", "call", fmt.Sprintf(`{"target":"shop","action":%q,"table":%q,"input":%s}`, action, table, input)),
			node("reply", "step.respond", "api", "reply", `{}`),
		}
	}
	steps := []compile.Edge{flow("f1", "call", "hook", "out"), flow("f2", "reply", "call", "out")}

	// No edge to the data block: refused before any request.
	var calls atomic.Int32
	counting := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1) })
	r := newRig(t, callNodes("list", "orders", `{}`), steps, rigOptions{data: counting})
	w := r.do("api/http.hook", "POST", "/draft/api/go", "")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "no edge") || calls.Load() != 0 {
		t.Fatalf("no edge: %d %s (data calls %d)", w.Code, w.Body, calls.Load())
	}

	// A read edge allows a read.
	withEdge := func(cfg string) []compile.Edge {
		return append([]compile.Edge{edge("api-data", "api", "data-api", "data", "data-api", cfg)}, steps...)
	}
	r = newRig(t, callNodes("list", "orders", `{}`), withEdge(`{"mode":"read"}`))
	if w = r.do("api/http.hook", "POST", "/draft/api/go", ""); w.Code != 200 {
		t.Fatalf("read with read edge = %d %s", w.Code, w.Body)
	}
	r = newRig(t, callNodes("count", "orders", `{"where":{"item":"=trigger.body.vote"},"limit":1,"after":999}`), withEdge(`{"mode":"read"}`))
	r.seed(`{"item":"yes"}`, `{"item":"no"}`, `{"item":"yes"}`)
	if w = r.do("api/http.hook", "POST", "/draft/api/go", `{"vote":"yes"}`, "Content-Type", "application/json"); w.Code != 200 || w.Body.String() != `{"count":2}` {
		t.Fatalf("count with read edge = %d %s", w.Code, w.Body)
	}
	r = newRig(t, callNodes("count", "orders", `{}`), withEdge(`{"mode":"write"}`))
	if w = r.do("api/http.hook", "POST", "/draft/api/go", ""); w.Code != 500 || !strings.Contains(w.Body.String(), "403") {
		t.Fatalf("count with write edge = %d %s", w.Code, w.Body)
	}
	// A read edge refuses a write: the Data API says so.
	r = newRig(t, callNodes("create", "orders", `{"values":{"item":"x"}}`), withEdge(`{"mode":"read"}`))
	if w = r.do("api/http.hook", "POST", "/draft/api/go", ""); w.Code != 500 || !strings.Contains(w.Body.String(), "403") {
		t.Fatalf("write with read edge = %d %s", w.Code, w.Body)
	}
	// A readwrite edge allows it, and the row is really written.
	r = newRig(t, callNodes("create", "orders", `{"values":{"item":"=upper(trigger.body.item)","qty":4}}`), withEdge(`{"mode":"readwrite"}`))
	if w = r.do("api/http.hook", "POST", "/draft/api/go", `{"item":"pen"}`, "Content-Type", "application/json"); w.Code != 200 || decode(t, w)["item"] != "PEN" {
		t.Fatalf("write with readwrite edge = %d %s", w.Code, w.Body)
	}
	// An edge scoped to one table refuses another.
	r = newRig(t, callNodes("list", "notes", `{}`), withEdge(`{"tables":["orders"],"mode":"read"}`))
	if w = r.do("api/http.hook", "POST", "/draft/api/go", ""); w.Code != 500 || !strings.Contains(w.Body.String(), "403") {
		t.Fatalf("table outside the edge = %d %s", w.Code, w.Body)
	}
}

func TestM42CallDataActions(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("make", "step.call", "api", "make", `{"target":"shop","action":"create","table":"orders","input":{"values":{"item":"a","qty":1}}}`),
		node("change", "step.call", "api", "change", `{"target":"shop","action":"update","table":"orders","input":{"id":"=steps[\"make\"].id","values":{"qty":9}}}`),
		node("read", "step.call", "api", "read", `{"target":"shop","action":"get","table":"orders","input":{"id":"=steps[\"make\"].id"}}`),
		node("find", "step.call", "api", "find", `{"target":"shop","action":"list","table":"orders","input":{"where":{"item":"a"},"limit":5}}`),
		node("drop", "step.call", "api", "drop", `{"target":"shop","action":"delete","table":"orders","input":{"id":"=steps[\"make\"].id"}}`),
		node("reply", "step.respond", "api", "reply", `{"body":{"got":"=steps[\"read\"].qty","found":"=len(steps[\"find\"].rows)"}}`),
	}
	edges := []compile.Edge{
		edge("api-data", "api", "data-api", "data", "data-api", `{"mode":"readwrite"}`),
		flow("f1", "make", "hook", "out"), flow("f2", "change", "make", "out"), flow("f3", "read", "change", "out"),
		flow("f4", "find", "read", "out"), flow("f5", "drop", "find", "out"), flow("f6", "reply", "drop", "out"),
	}
	r := newRig(t, nodes, edges)
	w := r.do("api/http.hook", "POST", "/draft/api/go", "")
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := decode(t, w); got["got"] != 9.0 || got["found"] != 1.0 {
		t.Fatalf("got %v", got)
	}
}

func TestM42TimeoutAndRetryDefaults(t *testing.T) {
	var calls atomic.Int32
	// Fails with a transient 503 twice, then answers.
	flaky := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) <= 2 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(503)
			io.WriteString(w, `{"error":"try later"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"rows":[]}`)
	})
	build := func(blockCfg string) ([]compile.Node, []compile.Edge) {
		return []compile.Node{
			node("api", "logic", "", "api", blockCfg),
			node("hook", "trigger.http", "api", "go", `{"method":"GET","path":"/go"}`),
			node("call", "step.call", "api", "call", `{"target":"shop","action":"list","table":"orders"}`),
			node("reply", "step.respond", "api", "reply", `{}`),
		}, []compile.Edge{
			edge("api-data", "api", "data-api", "data", "data-api", ""),
			flow("f1", "call", "hook", "out"), flow("f2", "reply", "call", "out"),
		}
	}
	// The default is no retries.
	nodes, edges := build(`{}`)
	r := newRig(t, nodes, edges, rigOptions{data: flaky})
	if w := r.do("api/http.hook", "GET", "/draft/api/go", ""); w.Code != 500 || calls.Load() != 1 {
		t.Fatalf("default retries: %d after %d calls", w.Code, calls.Load())
	}
	// retries: 2 recovers on the third attempt, and the run records it.
	calls.Store(0)
	nodes, edges = build(`{"retries":2}`)
	r = newRig(t, nodes, edges, rigOptions{data: flaky})
	if w := r.do("api/http.hook", "GET", "/draft/api/go", ""); w.Code != 200 || calls.Load() != 3 {
		t.Fatalf("retries 2: %d after %d calls", w.Code, calls.Load())
	}
	run := r.exec.Runs("api")[0]
	if run.Status != logic.StatusOK || run.Steps[0].Attempts != 3 {
		t.Fatalf("run = %+v", run)
	}
	// A client error is never retried.
	calls.Store(0)
	notFound := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(404) })
	r = newRig(t, nodes, edges, rigOptions{data: notFound})
	if w := r.do("api/http.hook", "GET", "/draft/api/go", ""); w.Code != 500 || calls.Load() != 1 {
		t.Fatalf("4xx retried: %d after %d calls", w.Code, calls.Load())
	}
	// timeoutSeconds bounds the run: a data call that hangs ends in 504.
	hang := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	nodes, edges = build(`{"timeoutSeconds":1}`) // 1 s is 100 ms in this rig
	r = newRig(t, nodes, edges, rigOptions{data: hang})
	start := time.Now()
	w := r.do("api/http.hook", "GET", "/draft/api/go", "")
	if w.Code != 504 || time.Since(start) > 3*time.Second {
		t.Fatalf("timeout: %d %s after %v", w.Code, w.Body, time.Since(start))
	}
	if run = r.exec.Runs("api")[0]; run.Status != logic.StatusTimeout {
		t.Fatalf("run = %+v", run)
	}
}

func TestM42CodeNodesAndRespondOutsideHTTP(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "go", `{"method":"GET","path":"/go"}`),
		node("code", "step.code", "api", "code", `{"source":"package main"}`),
		node("tick", "trigger.schedule", "api", "tick", `{"cron":"* * * * *"}`),
		node("reply", "step.respond", "api", "reply", `{}`),
	}
	edges := []compile.Edge{flow("f1", "code", "hook", "out"), flow("f2", "reply", "tick", "out")}
	r := newRig(t, nodes, edges)
	if w := r.do("api/http.hook", "GET", "/draft/api/go", ""); w.Code != 500 || !strings.Contains(w.Body.String(), "no code engine") {
		t.Fatalf("code node = %d %s", w.Code, w.Body)
	}
	if _, err := r.exec.Execute(context.Background(), "api", "tick", map[string]any{}); err == nil || !strings.Contains(err.Error(), "HTTP trigger") {
		t.Fatalf("respond in a schedule graph: %v", err)
	}
}

func TestM42CallAnotherLogicBlock(t *testing.T) {
	nodes := []compile.Node{
		node("front", "logic", "", "front", `{}`),
		node("hook", "trigger.http", "front", "go", `{"method":"GET","path":"/go"}`),
		node("call", "step.call", "front", "call", `{"target":"helper","action":"double","input":{"n":"=int(trigger.query.n)"}}`),
		node("reply", "step.respond", "front", "reply", `{"body":{"result":"=input"}}`),
		node("helper", "logic", "", "helper", `{}`),
		node("entry", "trigger.http", "helper", "double", `{"method":"POST","path":"/double"}`),
		node("calc", "step.map", "helper", "calc", `{"fields":{"twice":"input.n * 2"}}`),
		node("answer", "step.respond", "helper", "answer", `{"body":"=input.twice"}`),
		node("stranger", "logic", "", "stranger", `{}`),
		node("shook", "trigger.http", "stranger", "go", `{"method":"GET","path":"/go"}`),
		node("scall", "step.call", "stranger", "call", `{"target":"helper","action":"double"}`),
	}
	edges := []compile.Edge{
		edge("front-helper", "front", "call", "helper", "invoke", ""),
		flow("f1", "call", "hook", "out"), flow("f2", "reply", "call", "out"),
		flow("h1", "calc", "entry", "out"), flow("h2", "answer", "calc", "out"),
		flow("s1", "scall", "shook", "out"),
	}
	r := newRig(t, nodes, edges)
	w := r.do("front/http.hook", "GET", "/draft/front/go?n=21", "")
	if w.Code != 200 || decode(t, w)["result"] != 42.0 {
		t.Fatalf("call logic = %d %s", w.Code, w.Body)
	}
	if len(r.exec.Runs("helper")) != 1 {
		t.Fatalf("the called block has no run record: %+v", r.exec.Runs("helper"))
	}
	// A logic block without an edge cannot call the helper.
	if w = r.do("stranger/http.shook", "GET", "/draft/stranger/go", ""); w.Code != 500 || !strings.Contains(w.Body.String(), "no edge") {
		t.Fatalf("stranger = %d %s", w.Code, w.Body)
	}
}

func TestM42UnsupportedCallPorts(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "go", `{"method":"GET","path":"/go"}`),
		node("call", "step.call", "api", "call", `{"target":"x","port":"objects","action":"get"}`),
	}
	// The outbound port is supported since M4.5 (see outbound_test.go).
	r := newRig(t, nodes, []compile.Edge{flow("f1", "call", "hook", "out")})
	if w := r.do("api/http.hook", "GET", "/draft/api/go", ""); w.Code != 500 || !strings.Contains(w.Body.String(), "not supported yet") {
		t.Fatalf("objects = %d %s", w.Code, w.Body)
	}
}

func TestM42LoopingGraphStops(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "go", `{"method":"GET","path":"/go"}`),
		node("a", "step.map", "api", "a", `{"fields":{"n":"1"}}`),
		node("b", "step.map", "api", "b", `{"fields":{"n":"2"}}`),
	}
	edges := []compile.Edge{flow("f1", "a", "hook", "out"), flow("f2", "b", "a", "out"), flow("f3", "a", "b", "out")}
	r := newRig(t, nodes, edges, rigOptions{cfg: func(c *logic.Config) { c.MaxSteps = 20 }})
	if w := r.do("api/http.hook", "GET", "/draft/api/go", ""); w.Code != 500 || !strings.Contains(w.Body.String(), "loops") {
		t.Fatalf("loop = %d %s", w.Code, w.Body)
	}
}

func TestM42RunRecords(t *testing.T) {
	nodes, edges := listOrders("")
	r := newRig(t, nodes, edges, rigOptions{cfg: func(c *logic.Config) { c.RunsPerBlock = 3 }})
	secret := "sk-" + "live-secret-value"
	for i := 0; i < 5; i++ {
		r.do("api/http.hook", "GET", "/draft/api/orders", "", "Authorization", "Bearer "+secret, "Cookie", "session="+secret)
	}
	runs := r.exec.Runs("api")
	if len(runs) != 3 {
		t.Fatalf("ring kept %d runs, want 3", len(runs))
	}
	if runs[0].ID != "r5" || runs[2].ID != "r3" {
		t.Fatalf("order = %s %s %s, want newest first", runs[0].ID, runs[1].ID, runs[2].ID)
	}
	run := runs[0]
	if run.Status != logic.StatusOK || run.TriggerKind != "trigger.http" || run.StartedAt.IsZero() || run.EndedAt.Before(run.StartedAt) ||
		len(run.Steps) != 3 || run.Steps[0].Slug != "load" || run.Steps[0].Attempts != 1 || run.Steps[2].Kind != "step.respond" {
		t.Fatalf("run = %+v", run)
	}
	raw, _ := json.Marshal(runs)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("a credential reached the run record: %s", raw)
	}
	if got := r.exec.Runs("nobody"); got == nil || len(got) != 0 {
		t.Fatalf("unknown block = %#v", got)
	}
}

func TestM42HTTPPayloadHidesCredentials(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("reply", "step.respond", "api", "reply", `{"body":"=input"}`),
	}
	r := newRig(t, nodes, []compile.Edge{flow("f1", "reply", "hook", "out")})
	w := r.do("api/http.hook", "POST", "/draft/api/go?a=1&b=2&b=3", `{"x":1}`,
		"Content-Type", "application/json", "Authorization", "Bearer x", "Cookie", "c=1", "X-Custom", "yes")
	got := decode(t, w)
	headers := got["headers"].(map[string]any)
	if _, ok := headers["authorization"]; ok {
		t.Error("the Authorization header reached the payload")
	}
	if _, ok := headers["cookie"]; ok {
		t.Error("the Cookie header reached the payload")
	}
	if _, ok := headers["x-schematic-route"]; ok {
		t.Error("a platform header reached the payload")
	}
	q := got["query"].(map[string]any)
	if headers["x-custom"] != "yes" || q["a"] != "1" || len(q["b"].([]any)) != 2 || got["body"].(map[string]any)["x"] != 1.0 {
		t.Fatalf("payload = %v", got)
	}
}

func TestM42HTTPTriggerGuards(t *testing.T) {
	nodes, edges := listOrders("")
	r := newRig(t, nodes, edges)
	req := httptest.NewRequest("GET", "/draft/api/orders", nil)
	req.Header.Set(logic.HeaderRoute, "api/http.hook")
	w := httptest.NewRecorder()
	r.exec.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Errorf("no environment header = %d", w.Code)
	}
	if w = r.do("api/http.nothing", "GET", "/x", ""); w.Code != 404 {
		t.Errorf("unknown route = %d", w.Code)
	}
	if !r.exec.HandlesRoute("api/http.hook") || r.exec.HandlesRoute("data-api") {
		t.Error("HandlesRoute is wrong")
	}
	if w = r.do("api/http.hook", "GET", "/draft/api/orders", strings.Repeat("x", 2<<20)); w.Code != 413 {
		t.Errorf("large body = %d", w.Code)
	}
}

// M4.2: a data row event reaches a trigger.event; a handler that writes the
// table it listens to stops instead of looping.
func TestM42EventTriggerRowCreated(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("evt", "trigger.event", "api", "created", `{"event":"orders.created","source":"data"}`),
		node("audit", "step.call", "api", "audit", `{"target":"shop","action":"create","table":"notes","input":{"values":{"body":"=\"new order \" + trigger.row.item"}}}`),
		node("web", "logic", "", "web", `{}`),
		node("evt2", "trigger.event", "web", "other", `{"event":"notes.created","source":"data"}`),
		node("echo", "step.map", "web", "echo", `{"fields":{"b":"trigger.row.body"}}`),
	}
	edges := []compile.Edge{
		edge("api-data", "api", "data-api", "data", "data-api", `{"mode":"readwrite"}`),
		edge("api-events", "api", "events", "data", "events", ""),
		edge("web-events", "web", "events", "data", "events", ""),
		flow("f1", "audit", "evt", "out"), flow("f2", "echo", "evt2", "out"),
	}
	r := newRig(t, nodes, edges)
	r.seed() // no rows; installs the model
	req := httptest.NewRequest("POST", "/tables/orders", strings.NewReader(`{"item":"pen","qty":1}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(appruntime.HeaderEnvironment, "draft")
	req.Header.Set(appruntime.HeaderConsumer, "api")
	// The tapped handler is what the upstream mounts.
	pol, tabs, _ := appruntime.ParseGraph(r.graph)
	pol = append(pol, appruntime.Policy{Consumer: "outside", Data: "data", Tables: []string{"t-orders"}, Mode: "readwrite"})
	r.api.Swap(pol, tabs)
	req.Header.Set(appruntime.HeaderConsumer, "outside")
	w := httptest.NewRecorder()
	r.exec.Data().ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("write = %d %s", w.Code, w.Body)
	}
	r.exec.Wait()
	runs := r.exec.Runs("api")
	if len(runs) != 1 || runs[0].Status != logic.StatusOK || runs[0].TriggerKind != "trigger.event" {
		t.Fatalf("event run = %+v", runs)
	}
	// The audit note was written through the tapped Data API, so it raised
	// notes.created for the other block in turn.
	r.exec.Wait()
	if runs = r.exec.Runs("web"); len(runs) != 1 || runs[0].Status != logic.StatusOK {
		t.Fatalf("chained event run = %+v", runs)
	}
}

func TestM42EventLoopIsStopped(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("evt", "trigger.event", "api", "created", `{"event":"notes.created","source":"data"}`),
		node("again", "step.call", "api", "again", `{"target":"shop","action":"create","table":"notes","input":{"values":{"body":"loop"}}}`),
	}
	edges := []compile.Edge{
		edge("api-data", "api", "data-api", "data", "data-api", `{"mode":"readwrite"}`),
		edge("api-events", "api", "events", "data", "events", ""),
		flow("f1", "again", "evt", "out"),
	}
	r := newRig(t, nodes, edges)
	r.exec.Publish(logic.Event{Source: "data", Name: "notes.created", Payload: map[string]any{"row": map[string]any{}}, Depth: 1})
	r.exec.Wait()
	for i := 0; i < 5; i++ {
		time.Sleep(10 * time.Millisecond)
		r.exec.Wait()
	}
	if n := len(r.exec.Runs("api")); n < 1 || n > logic.DefaultMaxEventDepth+1 {
		t.Fatalf("a self-triggering handler ran %d times", n)
	}
}

func TestM42EventTriggerNeedsConfiguredSource(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("evt", "trigger.event", "api", "any", `{"event":"*.created"}`),
		node("echo", "step.map", "api", "echo", `{"fields":{"t":"trigger.table"}}`),
	}
	r := newRig(t, nodes, []compile.Edge{flow("f1", "echo", "evt", "out")})
	r.exec.Publish(logic.Event{Source: "data", Name: "orders.created", Payload: map[string]any{"table": "orders"}})
	r.exec.Wait()
	if n := len(r.exec.Runs("api")); n != 0 {
		t.Fatalf("a trigger with no source ran %d times", n)
	}
}

func TestM42ScheduleFireRecordsARun(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("tick", "trigger.schedule", "api", "tick", `{"cron":"* * * * *"}`),
		node("echo", "step.map", "api", "echo", `{"fields":{"t":"trigger.trigger"}}`),
	}
	r := newRig(t, nodes, []compile.Edge{flow("f1", "echo", "tick", "out")})
	r.exec.Fire(context.Background(), "api", "tick", r.exec.Generation())
	runs := r.exec.Runs("api")
	if len(runs) != 1 || runs[0].TriggerKind != "trigger.schedule" || runs[0].Status != logic.StatusOK {
		t.Fatalf("runs = %+v", runs)
	}
	// An unknown trigger is ignored without a record.
	r.exec.Fire(context.Background(), "api", "gone", r.exec.Generation())
	if len(r.exec.Runs("api")) != 1 {
		t.Fatal("a fire for an unknown trigger left a record")
	}
}
