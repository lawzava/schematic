package runtime_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	adapter "github.com/lawzava/schematic/reconcile/sqlite"
	"github.com/lawzava/schematic/runtime"
)

type envSessions struct{ envs []string }

func (s *envSessions) Session(env, _, _ string, _ *http.Request) (string, bool) {
	s.envs = append(s.envs, env)
	return "u1", true
}

// M5.1: a Data API built for prod serves the prod header from the prod file
// only, asks prod sessions, and refuses the draft header; the default stays
// draft-only.
func TestM51DataAPIForProdServesProdOnly(t *testing.T) {
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tables := []compile.Resource{tableRes("t-orders", `{"id":"t-orders","name":"orders","columns":[
		{"id":"c-id","name":"id","type":"INTEGER","nullable":false,"primary":true},
		{"id":"c-item","name":"item","type":"TEXT","nullable":true}],"indexes":[],"access":{"read":"authenticated","write":"authenticated"}}`)}
	for _, env := range []string{"draft", "prod"} {
		p, err := a.Plan(context.Background(), env, tables)
		if err != nil {
			t.Fatal(err)
		}
		if err = a.Apply(context.Background(), env, p, true); err != nil {
			t.Fatal(err)
		}
	}
	pol, tabs, err := runtime.ParseGraph(compile.ResourceGraph{Environment: "prod", Resources: append(tables, policyRes("e1", "web", "readwrite", "t-orders"))})
	if err != nil {
		t.Fatal(err)
	}
	pol[0].Users = "users1"
	files := runtime.NewFiles(a.DBPath)
	t.Cleanup(func() { files.Close() })
	sess := &envSessions{}
	prod := runtime.HandlerFor("prod", pol, tabs, files.Open)
	prod.SetSessions(sess)

	do := func(h http.Handler, env, method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(runtime.HeaderEnvironment, env)
		req.Header.Set(runtime.HeaderConsumer, "web")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := do(prod, "prod", "POST", "/tables/orders", `{"item":"book"}`); w.Code != 201 {
		t.Fatalf("prod create = %d %s", w.Code, w.Body)
	}
	if w := do(prod, "draft", "GET", "/tables/orders", ""); w.Code != 403 {
		t.Fatalf("draft header on the prod API = %d, want 403", w.Code)
	}
	if len(sess.envs) == 0 || sess.envs[0] != "prod" {
		t.Fatalf("sessions were asked for %v, want prod", sess.envs)
	}

	// The row is in the prod file and not in the draft file.
	dbProd, err := files.Open("prod")
	if err != nil {
		t.Fatal(err)
	}
	dbDraft, err := files.Open("draft")
	if err != nil {
		t.Fatal(err)
	}
	var np, nd int
	_ = dbProd.QueryRow(`SELECT count(*) FROM orders`).Scan(&np)
	_ = dbDraft.QueryRow(`SELECT count(*) FROM orders`).Scan(&nd)
	if np != 1 || nd != 0 {
		t.Fatalf("rows: prod %d draft %d, want 1 and 0 (separate files)", np, nd)
	}

	// The default handler is still draft-only.
	draftOnly := runtime.Handler(pol, tabs, files.Open)
	if w := do(draftOnly, "prod", "GET", "/tables/orders", ""); w.Code != 403 {
		t.Fatalf("default handler served prod: %d", w.Code)
	}
}
