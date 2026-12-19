package runtime_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile/caddy"
	adapter "github.com/lawzava/schematic/reconcile/sqlite"
	"github.com/lawzava/schematic/runtime"
)

const (
	ordersSpec = `{"id":"t-orders","name":"orders","columns":[
		{"id":"c-id","name":"id","type":"INTEGER","nullable":false,"primary":true},
		{"id":"c-item","name":"item","type":"TEXT","nullable":false},
		{"id":"c-qty","name":"qty","type":"INTEGER","nullable":true},
		{"id":"c-price","name":"price","type":"REAL","nullable":true},
		{"id":"c-blob","name":"raw","type":"BLOB","nullable":true}],
		"indexes":[],"access":{"read":"public","write":"public"}}`
	secretsSpec = `{"id":"t-secrets","name":"secrets","columns":[
		{"id":"s-id","name":"id","type":"TEXT","nullable":false,"primary":true},
		{"id":"s-val","name":"val","type":"TEXT","nullable":false}],"indexes":[]}`
	logsSpec = `{"id":"t-logs","name":"logs","columns":[
		{"id":"l-msg","name":"msg","type":"TEXT","nullable":false}],"indexes":[]}`
	vaultSpec = `{"id":"t-vault","name":"vault","columns":[
		{"id":"v-id","name":"id","type":"INTEGER","nullable":false,"primary":true},
		{"id":"v-val","name":"val","type":"TEXT","nullable":false}],
		"indexes":[],"access":{"read":"logic-only","write":"public"}}`
	notesSpec = `{"id":"t-notes","name":"notes","columns":[
		{"id":"n-id","name":"id","type":"INTEGER","nullable":false,"primary":true},
		{"id":"n-body","name":"body","type":"TEXT","nullable":false}],
		"indexes":[],"access":{"read":"public","write":"logic-only"}}`
)

func tableRes(id, spec string) compile.Resource {
	return compile.Resource{Key: "data1/table." + id, Kind: "sqlite.table", Owner: "data1", Spec: json.RawMessage(spec)}
}

func policyRes(edge, consumer, mode string, tables ...string) compile.Resource {
	spec, _ := json.Marshal(map[string]any{"consumer": consumer, "data": "data1", "tables": tables, "mode": mode})
	return compile.Resource{Key: consumer + "/access." + edge, Kind: "access.policy", Owner: consumer, Spec: spec}
}

// fixture creates a real draft app database through reconcile/sqlite and returns
// a handler over it. The consumers:
//
//	reader: orders, notes (read)
//	writer: orders (readwrite)
//	blind:  orders (write)
//	other:  secrets (readwrite)
//	(none): no edge
type fixture struct {
	api   *runtime.DataAPI
	files *runtime.Files
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tables := []compile.Resource{tableRes("t-orders", ordersSpec), tableRes("t-secrets", secretsSpec), tableRes("t-notes", notesSpec), tableRes("t-logs", logsSpec), tableRes("t-vault", vaultSpec)}
	p, err := a.Plan(context.Background(), "draft", tables)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Apply(context.Background(), "draft", p, true); err != nil {
		t.Fatal(err)
	}
	g := compile.ResourceGraph{Environment: "draft", Resources: append(tables,
		policyRes("e1", "reader", "read", "t-orders", "t-notes"),
		policyRes("e2", "writer", "readwrite", "t-orders", "t-logs"),
		policyRes("e5", "vaulter", "readwrite", "t-vault"),
		policyRes("e3", "blind", "write", "t-orders"),
		policyRes("e4", "other", "readwrite", "t-secrets"),
	)}
	pol, tabs, err := runtime.ParseGraph(g)
	if err != nil {
		t.Fatal(err)
	}
	files := runtime.NewFiles(a.DBPath)
	t.Cleanup(func() { files.Close() })
	return &fixture{api: runtime.Handler(pol, tabs, files.Open), files: files}
}

func (f *fixture) do(t *testing.T, env, consumer, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if env != "" {
		req.Header.Set(runtime.HeaderEnvironment, env)
	}
	if consumer != "" {
		req.Header.Set(runtime.HeaderConsumer, consumer)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, req)
	return w
}

func (f *fixture) as(t *testing.T, consumer, method, target, body string) *httptest.ResponseRecorder {
	return f.do(t, "draft", consumer, method, target, body)
}

func status(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body)
	}
}

func decode(t *testing.T, w *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
		t.Fatalf("body %q: %v", w.Body, err)
	}
}

func TestCountQueryValidation(t *testing.T) {
	f := newFixture(t)
	for _, query := range []string{"count", "count=", "count=TRUE", "count=1", "count=no", "count=%zz", "count=true&count=false", "count=false&count=false"} {
		w := f.as(t, "reader", "GET", "/tables/orders?"+query, "")
		if w.Code != 400 {
			t.Errorf("%s: got %d, want 400", query, w.Code)
		}
	}
	w := f.as(t, "reader", "GET", "/tables/orders?count=false", "")
	status(t, w, 200)
	if !strings.Contains(w.Body.String(), `"rows":[]`) {
		t.Errorf("count=false: expected a list, got %s", w.Body)
	}
}

func TestM41CountScopesFiltersAndIgnoresPagination(t *testing.T) {
	f := newM41Fixture(t)
	for _, cookie := range []string{f.ada, f.ada, f.bob} {
		status(t, f.call(t, "fe1", cookie, "POST", "/tables/notes", `{"body":"yes"}`), 201)
	}
	status(t, f.call(t, "fe1", f.ada, "POST", "/tables/notes", `{"body":"no"}`), 201)
	for query, want := range map[string]string{
		"":                                     `{"count":3}`,
		"&where=body:eq:yes&limit=1&after=999": `{"count":2}`,
		"&where=owner_id:eq:" + f.bobID:        `{"count":0}`,
	} {
		w := f.call(t, "fe1", f.ada, "GET", "/tables/notes?count=true"+query, "")
		status(t, w, 200)
		if got := strings.TrimSpace(w.Body.String()); got != want {
			t.Errorf("%s: got %s, want %s", query, got, want)
		}
	}
	status(t, f.call(t, "fe1", f.ada, "GET", "/tables/notes?count=true&where=unknown:eq:x", ""), 400)
}

func reason(w *httptest.ResponseRecorder) string {
	var e struct{ Error string }
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	return e.Error
}

// M6 (data side): with no edge there is no authorized Data API path.
func TestM6DataMissingEdgeDenied(t *testing.T) {
	f := newFixture(t)
	for _, c := range []string{"", "ghost"} {
		for _, m := range []string{"GET", "POST", "PATCH", "DELETE"} {
			target := "/tables/orders"
			if m == "PATCH" || m == "DELETE" {
				target += "/1"
			}
			body := ""
			if m == "POST" || m == "PATCH" {
				body = `{"item":"x"}`
			}
			w := f.as(t, c, m, target, body)
			status(t, w, 403)
			if !strings.Contains(reason(w), "edge") {
				t.Fatalf("%s %q: reason %q should mention the missing edge", m, c, reason(w))
			}
		}
	}
	// A table that does not exist is also 403 for a consumer without any edge.
	status(t, f.as(t, "ghost", "GET", "/tables/nope", ""), 403)
}

// M6 (data side): connected table and mode scope is enforced on every call.
func TestM6DataTableAndModeScope(t *testing.T) {
	f := newFixture(t)
	// A read-only consumer cannot write.
	for _, c := range []struct{ m, target, body string }{
		{"POST", "/tables/orders", `{"item":"x"}`},
		{"PATCH", "/tables/orders/1", `{"item":"x"}`},
		{"DELETE", "/tables/orders/1", ""},
	} {
		w := f.as(t, "reader", c.m, c.target, c.body)
		status(t, w, 403)
		if !strings.Contains(reason(w), "mode") {
			t.Fatalf("%s: reason %q should mention the mode", c.m, reason(w))
		}
	}
	// A write-only consumer cannot read.
	status(t, f.as(t, "blind", "GET", "/tables/orders", ""), 403)
	status(t, f.as(t, "blind", "GET", "/tables/orders/1", ""), 403)
	// Tables outside the grant are 403 for reads and writes.
	for _, c := range []struct{ who, m, target, body string }{
		{"reader", "GET", "/tables/secrets", ""},
		{"writer", "GET", "/tables/secrets", ""},
		{"writer", "POST", "/tables/secrets", `{"id":"a","val":"b"}`},
		{"other", "GET", "/tables/orders", ""},
		{"other", "GET", "/tables/notes", ""},
	} {
		w := f.as(t, c.who, c.m, c.target, c.body)
		status(t, w, 403)
		if !strings.Contains(reason(w), "table") {
			t.Fatalf("%s %s: reason %q should mention the table", c.who, c.target, reason(w))
		}
	}
	// Granted calls work.
	status(t, f.as(t, "reader", "GET", "/tables/orders", ""), 200)
	status(t, f.as(t, "reader", "GET", "/tables/notes", ""), 200)
	status(t, f.as(t, "other", "GET", "/tables/secrets", ""), 200)
	// Unknown table is 404 for a consumer that has an edge.
	status(t, f.as(t, "reader", "GET", "/tables/nope", ""), 404)
	// Unsupported method.
	status(t, f.as(t, "writer", "PUT", "/tables/orders/1", `{}`), 405)
}

func TestDataLogicOnlyTableDeniedOverHTTP(t *testing.T) {
	f := newFixture(t)
	g := compile.ResourceGraph{Environment: "draft", Resources: []compile.Resource{
		tableRes("t-notes", notesSpec), policyRes("e1", "fe", "readwrite", "t-notes")}}
	pol, tabs, _ := runtime.ParseGraph(g)
	f.api.Swap(pol, tabs)
	status(t, f.as(t, "fe", "GET", "/tables/notes", ""), 200)
	w := f.as(t, "fe", "POST", "/tables/notes", `{"body":"hi"}`)
	status(t, w, 403)
	if !strings.Contains(reason(w), "logic-only") {
		t.Fatalf("reason %q", reason(w))
	}
}

func TestDataCRUDRoundTrip(t *testing.T) {
	f := newFixture(t)
	w := f.as(t, "writer", "POST", "/tables/orders", `{"item":"pen","qty":3,"price":1.5,"raw":"aGk="}`)
	status(t, w, 201)
	var row map[string]any
	decode(t, w, &row)
	if row["id"] != float64(1) || row["item"] != "pen" || row["qty"] != float64(3) || row["price"] != 1.5 || row["raw"] != "aGk=" {
		t.Fatalf("created row %v", row)
	}
	status(t, f.as(t, "writer", "POST", "/tables/orders", `{"item":"ink","qty":null}`), 201)

	w = f.as(t, "reader", "GET", "/tables/orders/1", "")
	status(t, w, 200)
	decode(t, w, &row)
	if row["item"] != "pen" {
		t.Fatalf("got %v", row)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("content type %q", w.Header().Get("Content-Type"))
	}

	w = f.as(t, "writer", "PATCH", "/tables/orders/1", `{"qty":4}`)
	status(t, w, 200)
	decode(t, w, &row)
	if row["qty"] != float64(4) || row["item"] != "pen" {
		t.Fatalf("patched %v", row)
	}

	var list struct {
		Rows []map[string]any
		Next any
	}
	w = f.as(t, "reader", "GET", "/tables/orders", "")
	status(t, w, 200)
	decode(t, w, &list)
	if len(list.Rows) != 2 || list.Rows[1]["qty"] != nil {
		t.Fatalf("list %v", list)
	}

	status(t, f.as(t, "writer", "DELETE", "/tables/orders/1", ""), 204)
	status(t, f.as(t, "writer", "GET", "/tables/orders/1", ""), 404)
	status(t, f.as(t, "writer", "DELETE", "/tables/orders/1", ""), 404)
	status(t, f.as(t, "writer", "PATCH", "/tables/orders/99", `{"qty":1}`), 404)

	w = f.as(t, "reader", "GET", "/tables/orders", "")
	decode(t, w, &list)
	if len(list.Rows) != 1 || list.Rows[0]["item"] != "ink" {
		t.Fatalf("after delete %v", list)
	}
}

func TestDataWriteOnlyConsumerGetsNoRowBack(t *testing.T) {
	f := newFixture(t)
	w := f.as(t, "blind", "POST", "/tables/orders", `{"item":"secret-ish"}`)
	status(t, w, 201)
	if strings.Contains(w.Body.String(), "secret-ish") {
		t.Fatalf("write-only consumer read the row back: %s", w.Body)
	}
	w = f.as(t, "blind", "PATCH", "/tables/orders/1", `{"item":"again"}`)
	status(t, w, 204)
}

func TestDataBadInput(t *testing.T) {
	f := newFixture(t)
	for name, c := range map[string]struct{ m, target, body string }{
		"unknown column":    {"POST", "/tables/orders", `{"nope":1}`},
		"wrong type":        {"POST", "/tables/orders", `{"item":5}`},
		"fractional int":    {"POST", "/tables/orders", `{"item":"a","qty":1.5}`},
		"null not nullable": {"POST", "/tables/orders", `{"item":null}`},
		"missing required":  {"POST", "/tables/orders", `{"qty":1}`},
		"bad base64":        {"POST", "/tables/orders", `{"item":"a","raw":"!!"}`},
		"not an object":     {"POST", "/tables/orders", `[1]`},
		"bad json":          {"POST", "/tables/orders", `{`},
		"trailing data":     {"POST", "/tables/orders", `{"item":"a"}{"item":"b"}`},
		"empty patch":       {"PATCH", "/tables/orders/1", `{}`},
		"patch pk":          {"PATCH", "/tables/orders/1", `{"id":9}`},
		"bad id":            {"GET", "/tables/orders/abc", ""},
		"limit zero":        {"GET", "/tables/orders?limit=0", ""},
		"limit too big":     {"GET", "/tables/orders?limit=501", ""},
		"limit text":        {"GET", "/tables/orders?limit=x", ""},
		"bad after":         {"GET", "/tables/orders?after=x", ""},
		"where no op":       {"GET", "/tables/orders?where=qty", ""},
		"where bad op":      {"GET", "/tables/orders?where=qty:ne:1", ""},
		"where bad column":  {"GET", "/tables/orders?where=nope:eq:1", ""},
		"where bad value":   {"GET", "/tables/orders?where=qty:eq:abc", ""},
		"like on integer":   {"GET", "/tables/orders?where=qty:like:1", ""},
	} {
		w := f.as(t, "writer", c.m, c.target, c.body)
		if w.Code != 400 {
			t.Errorf("%s: status %d, want 400: %s", name, w.Code, w.Body)
		}
		if reason(w) == "" {
			t.Errorf("%s: no reason in %s", name, w.Body)
		}
	}
	// Writes need a JSON content type (blocks cross-site simple requests).
	req := httptest.NewRequest("POST", "/tables/orders", strings.NewReader(`{"item":"a"}`))
	req.Header.Set(runtime.HeaderEnvironment, "draft")
	req.Header.Set(runtime.HeaderConsumer, "writer")
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, req)
	status(t, w, 415)
	// Oversized bodies are refused.
	status(t, f.as(t, "writer", "POST", "/tables/orders", `{"item":"`+strings.Repeat("a", 2<<20)+`"}`), 413)
}

func TestDataQueryPaginationAndWhere(t *testing.T) {
	f := newFixture(t)
	for i := 1; i <= 7; i++ {
		body := `{"item":"item` + strconv.Itoa(i) + `","qty":` + strconv.Itoa(i) + `,"price":` + strconv.Itoa(i) + `.5}`
		status(t, f.as(t, "writer", "POST", "/tables/orders", body), 201)
	}
	type page struct {
		Rows []map[string]any
		Next any
	}
	get := func(q string) page {
		w := f.as(t, "reader", "GET", "/tables/orders?"+q, "")
		status(t, w, 200)
		var p page
		decode(t, w, &p)
		return p
	}
	p := get("limit=3")
	if len(p.Rows) != 3 || p.Next != float64(3) {
		t.Fatalf("page 1 %v", p)
	}
	p = get("limit=3&after=3")
	if len(p.Rows) != 3 || p.Rows[0]["id"] != float64(4) || p.Next != float64(6) {
		t.Fatalf("page 2 %v", p)
	}
	p = get("limit=3&after=6")
	if len(p.Rows) != 1 || p.Next != nil {
		t.Fatalf("last page %v", p)
	}
	if got := len(get("limit=500").Rows); got != 7 {
		t.Fatalf("limit 500 returned %d", got)
	}
	for q, want := range map[string]int{
		"where=qty:eq:3":                            1,
		"where=qty:lt:3":                            2,
		"where=qty:gt:5":                            2,
		"where=item:like:item%25":                   7,
		"where=item:like:%254":                      1,
		"where=price:gt:2.5&where=qty:lt:5":         2,
		"where=item:eq:item1:with:colons":           0,
		"where=" + url.QueryEscape("item:eq:item1"): 1,
	} {
		if got := len(get(q).Rows); got != want {
			t.Errorf("%s: %d rows, want %d", q, got, want)
		}
	}
}

func TestDataSQLInjectionRejectedOrParameterized(t *testing.T) {
	f := newFixture(t)
	status(t, f.as(t, "writer", "POST", "/tables/orders", `{"item":"keep"}`), 201)
	status(t, f.as(t, "other", "POST", "/tables/secrets", `{"id":"k","val":"v"}`), 201)

	// Table name and path segments never reach SQL: unknown or ungranted.
	for _, tbl := range []string{
		"orders;DROP TABLE orders", `orders"`, `orders";--`, "sqlite_master", "_schematic_owned",
		"orders UNION SELECT * FROM secrets", "../secrets", "ORDERS\x00", "secrets", "orders/1/2", "",
	} {
		w := f.as(t, "writer", "GET", "/tables/"+url.PathEscape(tbl), "")
		if w.Code != 404 && w.Code != 403 && w.Code != 400 {
			t.Errorf("table %q: status %d: %s", tbl, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), `"v"`) {
			t.Errorf("table %q leaked secrets", tbl)
		}
	}
	// Row id.
	for _, id := range []string{`1%20OR%201%3D1`, `1;DROP%20TABLE%20orders`, `-1%20UNION%20SELECT%201`} {
		status(t, f.as(t, "writer", "GET", "/tables/orders/"+id, ""), 400)
		status(t, f.as(t, "writer", "DELETE", "/tables/orders/"+id, ""), 400)
	}
	// Column names in where and bodies are matched against the schema only.
	for _, col := range []string{`item"`, `1=1) OR (1`, `item;DROP TABLE orders`, `sqlite_master`, `rowid`} {
		q := url.Values{"where": {col + ":eq:x"}}.Encode()
		status(t, f.as(t, "writer", "GET", "/tables/orders?"+q, ""), 400)
		body, _ := json.Marshal(map[string]any{col: "x"})
		status(t, f.as(t, "writer", "POST", "/tables/orders", string(body)), 400)
	}
	// Values are bound parameters: the payload is data, matches nothing, and
	// does not change the statement.
	for _, v := range []string{`' OR '1'='1`, `x' OR 1=1 --`, `'; DROP TABLE orders; --`} {
		q := url.Values{"where": {"item:eq:" + v}}.Encode()
		w := f.as(t, "writer", "GET", "/tables/orders?"+q, "")
		status(t, w, 200)
		var p struct{ Rows []map[string]any }
		decode(t, w, &p)
		if len(p.Rows) != 0 {
			t.Errorf("value %q matched rows: %v", v, p.Rows)
		}
		q = url.Values{"where": {"item:like:" + v}}.Encode()
		status(t, f.as(t, "writer", "GET", "/tables/orders?"+q, ""), 200)
	}
	// Injection payload stored verbatim as a value.
	payload := `Robert'); DROP TABLE orders;--`
	body, _ := json.Marshal(map[string]any{"item": payload})
	w := f.as(t, "writer", "POST", "/tables/orders", string(body))
	status(t, w, 201)
	var row map[string]any
	decode(t, w, &row)
	if row["item"] != payload {
		t.Fatalf("stored %v", row)
	}
	// after cursor is typed, not interpolated.
	status(t, f.as(t, "writer", "GET", "/tables/orders?after=1%20OR%201%3D1", ""), 400)
	// Everything is still there.
	w = f.as(t, "writer", "GET", "/tables/orders", "")
	var p struct{ Rows []map[string]any }
	decode(t, w, &p)
	if len(p.Rows) != 2 {
		t.Fatalf("rows after attacks: %v", p.Rows)
	}
}

func TestDataProdAndUnroutedEnvironmentRejected(t *testing.T) {
	f := newFixture(t)
	for _, env := range []string{"prod", "", "staging", "Draft", "draft, prod"} {
		w := f.do(t, env, "reader", "GET", "/tables/orders", "")
		status(t, w, 403)
		if !strings.Contains(reason(w), "draft") {
			t.Fatalf("env %q: reason %q should say the Data API is draft-only", env, reason(w))
		}
	}
}

func TestDataHeaderNamesMatchCaddy(t *testing.T) {
	if runtime.HeaderEnvironment != caddy.HeaderEnvironment {
		t.Fatalf("environment header %q != caddy %q", runtime.HeaderEnvironment, caddy.HeaderEnvironment)
	}
}

func TestDataParseGraph(t *testing.T) {
	g := compile.ResourceGraph{Resources: []compile.Resource{
		tableRes("t-orders", ordersSpec), policyRes("e1", "fe", "read", "t-orders"),
		{Key: "x", Kind: "route", Owner: "x", Spec: json.RawMessage(`{}`)}}}
	pol, tabs, err := runtime.ParseGraph(g)
	if err != nil || len(pol) != 1 || len(tabs) != 1 {
		t.Fatalf("%v %v %v", pol, tabs, err)
	}
	if pol[0].Consumer != "fe" || pol[0].Mode != "read" || tabs[0].Name != "orders" || tabs[0].Data != "data1" || len(tabs[0].Columns) != 5 {
		t.Fatalf("%+v %+v", pol[0], tabs[0])
	}
	// Issue #126 item 1: two data blocks with one table name (a model from
	// before the edit-time check). The SQLite plan fails both blocks; the
	// Data API serves neither table and everything else, so the rest of the
	// draft still publishes.
	other := compile.Resource{Key: "data2/table.t-o2", Kind: "sqlite.table", Owner: "data2", Spec: json.RawMessage(strings.Replace(strings.Replace(ordersSpec, `"t-orders"`, `"t-o2"`, 1), `"orders"`, `"Orders"`, 1))}
	pol, tabs, err = runtime.ParseGraph(compile.ResourceGraph{Resources: []compile.Resource{tableRes("t-orders", ordersSpec), other, tableRes("t-secrets", secretsSpec)}})
	if err != nil || len(tabs) != 1 || tabs[0].Name != "secrets" {
		t.Fatalf("clashing names: %+v %v, want only secrets served", tabs, err)
	}
	bad := compile.ResourceGraph{Resources: []compile.Resource{{Key: "p", Kind: "access.policy", Owner: "fe", Spec: json.RawMessage(`{`)}}}
	if _, _, err = runtime.ParseGraph(bad); err == nil {
		t.Fatal("malformed policy accepted")
	}
}

// Swap replaces the whole scope atomically; run with -race.
func TestDataSwapIsRaceFree(t *testing.T) {
	f := newFixture(t)
	g := func(mode string) ([]runtime.Policy, []runtime.Table) {
		pol, tabs, err := runtime.ParseGraph(compile.ResourceGraph{Resources: []compile.Resource{
			tableRes("t-orders", ordersSpec), policyRes("e1", "reader", mode, "t-orders")}})
		if err != nil {
			t.Error(err)
		}
		return pol, tabs
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				w := f.as(t, "reader", "GET", "/tables/orders", "")
				if w.Code != 200 && w.Code != 403 {
					t.Errorf("status %d: %s", w.Code, w.Body)
					return
				}
				io.Copy(io.Discard, w.Body)
			}
		}()
	}
	for i := 0; i < 200; i++ {
		mode := "read"
		if i%2 == 1 {
			mode = "none"
		}
		f.api.Swap(g(mode))
	}
	close(stop)
	wg.Wait()
	// The last Swap (i=199) was "none": reads are denied; swapping back allows them.
	status(t, f.as(t, "reader", "GET", "/tables/orders", ""), 403)
	f.api.Swap(g("read"))
	status(t, f.as(t, "reader", "GET", "/tables/orders", ""), 200)
}

var _ http.Handler = (*runtime.DataAPI)(nil)

// A write must not return what the table's read rule refuses to GET.
func TestDataWriteDoesNotLeakRowsPastReadRule(t *testing.T) {
	f := newFixture(t)
	status(t, f.as(t, "vaulter", "GET", "/tables/vault", ""), 403)
	status(t, f.as(t, "vaulter", "GET", "/tables/vault/1", ""), 403)
	w := f.as(t, "vaulter", "POST", "/tables/vault", `{"val":"top-secret"}`)
	status(t, w, 201)
	if strings.Contains(w.Body.String(), "top-secret") {
		t.Fatalf("POST leaked the row: %s", w.Body)
	}
	var key map[string]any
	decode(t, w, &key)
	if key["id"] != float64(1) || len(key) != 1 {
		t.Fatalf("POST should return only the key, got %v", key)
	}
	w = f.as(t, "vaulter", "PATCH", "/tables/vault/1", `{"val":"changed"}`)
	status(t, w, 204)
	if w.Body.Len() != 0 {
		t.Fatalf("PATCH leaked: %s", w.Body)
	}
	status(t, f.as(t, "vaulter", "PATCH", "/tables/vault/99", `{"val":"x"}`), 404)
	status(t, f.as(t, "vaulter", "DELETE", "/tables/vault/1", ""), 204)
}

// The caller's slices are copied: changing them later must not change scope.
func TestDataSwapCopiesItsInputs(t *testing.T) {
	f := newFixture(t)
	graph := compile.ResourceGraph{Resources: []compile.Resource{
		tableRes("t-orders", ordersSpec), policyRes("e1", "reader", "read", "t-orders")}}
	pol, tabs, err := runtime.ParseGraph(graph)
	if err != nil {
		t.Fatal(err)
	}
	f.api.Swap(pol, tabs)
	// Hostile mutation after Swap.
	pol[0].Tables[0] = "t-secrets"
	pol[0].Mode = "readwrite"
	pol[0].Consumer = "ghost"
	tabs[0].Columns[0].Primary = false
	tabs[0].Columns[1].Name = "renamed"
	tabs[0].Name = "other"
	tabs[0].Read = "logic-only"
	status(t, f.as(t, "reader", "GET", "/tables/orders", ""), 200)
	status(t, f.as(t, "reader", "POST", "/tables/orders", `{"item":"x"}`), 403)
	status(t, f.as(t, "reader", "GET", "/tables/other", ""), 404)
	status(t, f.as(t, "ghost", "GET", "/tables/orders", ""), 403)
	// Same for Handler.
	pol, tabs, _ = runtime.ParseGraph(graph)
	h := runtime.Handler(pol, tabs, f.files.Open)
	pol[0].Mode = "readwrite"
	tabs[0].Columns = tabs[0].Columns[:0]
	req := httptest.NewRequest("POST", "/tables/orders", strings.NewReader(`{"item":"x"}`))
	req.Header.Set(runtime.HeaderEnvironment, "draft")
	req.Header.Set(runtime.HeaderConsumer, "reader")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	status(t, w, 403)
}

// Keys with "/" or other escaped bytes are addressed by their escaped form.
func TestDataEscapedKeys(t *testing.T) {
	f := newFixture(t)
	for _, key := range []string{"a/b", "a b", "100%", "x?y#z", "é"} {
		body, _ := json.Marshal(map[string]any{"id": key, "val": "v"})
		status(t, f.as(t, "other", "POST", "/tables/secrets", string(body)), 201)
		target := "/tables/secrets/" + url.PathEscape(key)
		w := f.as(t, "other", "GET", target, "")
		status(t, w, 200)
		var row map[string]any
		decode(t, w, &row)
		if row["id"] != key {
			t.Fatalf("key %q: got %v", key, row)
		}
		status(t, f.as(t, "other", "PATCH", target, `{"val":"w"}`), 200)
		status(t, f.as(t, "other", "DELETE", target, ""), 204)
		status(t, f.as(t, "other", "GET", target, ""), 404)
	}
	// An unescaped slash is still a path separator.
	status(t, f.as(t, "other", "GET", "/tables/secrets/a/b", ""), 404)
}

func TestDataTableWithoutPrimaryKeyIsAddressable(t *testing.T) {
	f := newFixture(t)
	var ids []float64
	for _, m := range []string{"one", "two", "three"} {
		w := f.as(t, "writer", "POST", "/tables/logs", `{"msg":"`+m+`"}`)
		status(t, w, 201)
		var row map[string]any
		decode(t, w, &row)
		id, ok := row["_rowid"].(float64)
		if !ok || row["msg"] != m {
			t.Fatalf("created row %v", row)
		}
		ids = append(ids, id)
	}
	target := "/tables/logs/" + strconv.Itoa(int(ids[1]))
	w := f.as(t, "writer", "GET", target, "")
	status(t, w, 200)
	var row map[string]any
	decode(t, w, &row)
	if row["msg"] != "two" || row["_rowid"] != ids[1] {
		t.Fatalf("got %v", row)
	}
	w = f.as(t, "writer", "PATCH", target, `{"msg":"2"}`)
	status(t, w, 200)
	decode(t, w, &row)
	if row["msg"] != "2" || row["_rowid"] != ids[1] {
		t.Fatalf("patched %v", row)
	}
	status(t, f.as(t, "writer", "PATCH", target, `{"_rowid":9}`), 400)
	var page struct {
		Rows []map[string]any
		Next any
	}
	w = f.as(t, "writer", "GET", "/tables/logs?limit=2", "")
	status(t, w, 200)
	decode(t, w, &page)
	if len(page.Rows) != 2 || page.Next != ids[1] {
		t.Fatalf("page %v", page)
	}
	w = f.as(t, "writer", "GET", "/tables/logs?after="+strconv.Itoa(int(page.Rows[1]["_rowid"].(float64))), "")
	decode(t, w, &page)
	if len(page.Rows) != 1 || page.Rows[0]["msg"] != "three" {
		t.Fatalf("after %v", page)
	}
	status(t, f.as(t, "writer", "DELETE", target, ""), 204)
	status(t, f.as(t, "writer", "GET", target, ""), 404)
}

// Review F1 of issue #126: a table ID that two data blocks use fails both
// blocks in the SQLite plan, so the Data API serves neither table, also
// when their names differ and one of them is applied and was served before.
// Every other table is still served.
func TestDataClashingTableIDServedForNeither(t *testing.T) {
	f := newFixture(t)
	status(t, f.as(t, "reader", "GET", "/tables/orders", ""), 200)
	other := compile.Resource{Key: "data2/table.t-orders", Kind: "sqlite.table", Owner: "data2", Spec: json.RawMessage(strings.Replace(ordersSpec, `"orders"`, `"purchases"`, 1))}
	pol, tabs, err := runtime.ParseGraph(compile.ResourceGraph{Resources: []compile.Resource{
		tableRes("t-orders", ordersSpec), other, tableRes("t-notes", notesSpec),
		policyRes("e1", "reader", "read", "t-orders", "t-notes"),
		{Key: "data2/access.e9", Kind: "access.policy", Owner: "reader", Spec: json.RawMessage(`{"consumer":"reader","data":"data2","tables":["t-orders"],"mode":"read"}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tab := range tabs {
		if tab.ID == "t-orders" {
			t.Fatalf("table %s (%s) of a clashing ID is served", tab.Name, tab.Data)
		}
	}
	f.api.Swap(pol, tabs)
	status(t, f.as(t, "reader", "GET", "/tables/orders", ""), 404)
	status(t, f.as(t, "reader", "GET", "/tables/purchases", ""), 404)
	status(t, f.as(t, "reader", "GET", "/tables/notes", ""), 200)
}
