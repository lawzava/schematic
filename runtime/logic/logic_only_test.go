package logic_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	appruntime "github.com/lawzava/schematic/runtime"
)

// vaultBlock is a second data block: secrets is logic-only for reads and
// writes, open has no rule.
func vaultBlock() compile.Node {
	return node("vault", "data", "", "vault", `{"tables":[
		{"id":"t-secrets","name":"secrets","columns":[{"id":"s-id","name":"id","type":"integer","primary":true},{"id":"s-val","name":"val","type":"text"}],
		 "access":{"read":"logic-only","write":"logic-only"}},
		{"id":"t-open","name":"open","columns":[{"id":"o-id","name":"id","type":"integer","primary":true}]}]}`)
}

func vaultGraph(edgeCfg string, withEdge bool) ([]compile.Node, []compile.Edge) {
	nodes := []compile.Node{
		vaultBlock(),
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "put", `{"method":"POST","path":"/put"}`),
		node("save", "step.call", "api", "save", `{"target":"vault","action":"create","table":"secrets","input":{"values":{"val":"=trigger.body.val"}}}`),
		node("load", "step.call", "api", "load", `{"target":"vault","action":"list","table":"secrets"}`),
		node("reply", "step.respond", "api", "reply", `{"body":"=map(input.rows, #.val)"}`),
	}
	edges := []compile.Edge{flow("f1", "save", "hook", "out"), flow("f2", "load", "save", "out"), flow("f3", "reply", "load", "out")}
	if withEdge {
		edges = append(edges, edge("api-vault", "api", "data-api", "vault", "data-api", edgeCfg))
	}
	return nodes, edges
}

// Issue #75 oracle (M6): a logic block with an edge reads and writes a
// logic-only table through step.call. A caller of the Data API over HTTP gets
// 403 for that table, even with the logic block's ID as its consumer header.
// Without an edge, or with one that does not grant the table, logic stays
// denied too.
func TestM6LogicOnlyTableReachableThroughLogicEdge(t *testing.T) {
	nodes, edges := vaultGraph(`{"mode":"readwrite"}`, true)
	r := newRig(t, nodes, edges)
	w := r.do("api/http.hook", "POST", "/draft/api/put", `{"val":"s1"}`, "Content-Type", "application/json")
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `["s1"]` {
		t.Fatalf("logic write and read = %d %s", w.Code, w.Body)
	}
	// The same table over HTTP, with the logic block's ID as consumer.
	for _, method := range []string{"GET", "POST"} {
		req := httptest.NewRequest(method, "/tables/secrets", strings.NewReader(`{"val":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(appruntime.HeaderEnvironment, "draft")
		req.Header.Set(appruntime.HeaderConsumer, "api")
		w := httptest.NewRecorder()
		r.exec.Data().ServeHTTP(w, req)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "logic-only") {
			t.Fatalf("%s over HTTP as the logic block = %d %s", method, w.Code, w.Body)
		}
	}

	for name, c := range map[string]struct {
		cfg  string
		edge bool
		want string
	}{
		"no edge":         {"", false, "no edge"},
		"other table":     {`{"tables":["open"],"mode":"readwrite"}`, true, "not granted"},
		"read-only edge":  {`{"mode":"read"}`, true, "does not grant write"},
		"write-only edge": {`{"mode":"write"}`, true, "refused"},
	} {
		nodes, edges := vaultGraph(c.cfg, c.edge)
		r := newRig(t, nodes, edges)
		w := r.do("api/http.hook", "POST", "/draft/api/put", `{"val":"s1"}`, "Content-Type", "application/json")
		if w.Code != 500 || !strings.Contains(w.Body.String(), c.want) {
			t.Fatalf("%s = %d %s, want %q", name, w.Code, w.Body, c.want)
		}
	}
}

// Issue #75 for code nodes: the data host function of a code node in a logic
// block with an edge reaches a logic-only table, by the same in-process path
// as step.call.
func TestM6CodeNodeReachesLogicOnlyTableThroughEdge(t *testing.T) {
	nodes := append(dataCodeGraph(t), vaultBlock())
	edges := append(dataFlow(), edge("api-vault", "api", "data-api", "vault", "data-api", `{"tables":["secrets"],"mode":"readwrite"}`))
	r := newRig(t, nodes, edges, withCode(t))
	r.exec.WaitCode()
	post := func(body string) (int, string) {
		w := r.do("api/http.hook", "POST", "/draft/api/go", body, "Content-Type", "application/json")
		return w.Code, w.Body.String()
	}
	if c, body := post(`{"action":"create","table":"secrets","values":{"val":"k1"}}`); c != 200 {
		t.Fatalf("code node write = %d %s", c, body)
	}
	if c, body := post(`{"action":"list","table":"secrets"}`); c != 200 || !strings.Contains(body, `"k1"`) {
		t.Fatalf("code node read = %d %s", c, body)
	}
}
