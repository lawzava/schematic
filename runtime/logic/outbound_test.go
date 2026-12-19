package logic_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
	"github.com/lawzava/schematic/runtime/logic"
)

// egressRig wires a real capture inbox and a real egress into the executor.
func egressRig(t *testing.T, allow ...string) (rigOptions, *capture.Store) {
	t.Helper()
	store, err := capture.Open(filepath.Join(t.TempDir(), "cap"), "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	eg, err := egress.New(egress.Config{Store: store, AllowHosts: allow})
	if err != nil {
		t.Fatal(err)
	}
	return rigOptions{cfg: func(c *logic.Config) { c.Egress = eg }}, store
}

// fakeCreds resolves credential names for the executor, keyed "env/NAME".
type fakeCreds map[string]string

func (f fakeCreds) Lookup(_ context.Context, env, name string) (string, bool, error) {
	v, ok := f[env+"/"+name]
	return v, ok, nil
}

func withCreds(c fakeCreds) rigOptions {
	return rigOptions{cfg: func(cfg *logic.Config) { cfg.Credentials = c }}
}

func withEgress(t *testing.T, o rigOptions, eg rigOptions) rigOptions {
	prev := o.cfg
	o.cfg = func(c *logic.Config) {
		if prev != nil {
			prev(c)
		}
		eg.cfg(c)
	}
	return o
}

func items(t *testing.T, s *capture.Store, kind string) []capture.Item {
	t.Helper()
	p, err := s.List(context.Background(), capture.Query{Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	var out []capture.Item
	for _, it := range p.Items {
		full, err := s.Get(context.Background(), it.ID)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, full)
	}
	return out
}

// outboundGraph is trigger -> call(integration) -> respond. The integration
// block is wired through an outbound edge.
func outboundGraph(callCfg string, withEdge bool) ([]compile.Node, []compile.Edge) {
	return outboundGraphWith(callCfg, `{"preset":"email"}`, withEdge)
}

// outboundGraphWith sets the config of the integration block as well.
func outboundGraphWith(callCfg, mailCfg string, withEdge bool) ([]compile.Node, []compile.Edge) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{"timeoutSeconds":20}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("out", "step.call", "api", "out", callCfg),
		node("reply", "step.respond", "api", "reply", `{}`),
		node("mail", "integration", "", "mail", mailCfg),
	}
	edges := []compile.Edge{flow("f1", "out", "hook", "out"), flow("f2", "reply", "out", "out")}
	if withEdge {
		edges = append(edges, edge("api-mail", "api", "outbound", "mail", "outbound", ""))
	}
	return nodes, edges
}

func TestM45StepCallSendsEmailToTheCaptureInbox(t *testing.T) {
	eg, store := egressRig(t)
	nodes, edges := outboundGraph(`{"target":"mail","port":"outbound","action":"send","input":{
		"from":"app@example.test","to":["=trigger.body.email"],"subject":"=\"Hello \" + trigger.body.name","text":"Welcome aboard"}}`, true)
	r := newRig(t, nodes, edges, eg)
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"email":"ann@example.test","name":"Ann"}`, "Content-Type", "application/json")
	if w.Code != 200 || decode(t, w)["captured"] != true {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	got := items(t, store, capture.KindEmail)
	if len(got) != 1 || got[0].Email.Subject != "Hello Ann" || got[0].Email.To[0] != "ann@example.test" || got[0].Source != "logic:api/mail" {
		t.Fatalf("captured = %+v", got)
	}
}

func TestM45StepCallRequestIsRecordedAndNotSent(t *testing.T) {
	eg, store := egressRig(t)
	nodes, edges := outboundGraphWith(`{"target":"mail","action":"request","input":{
		"method":"POST","path":"/notify?api_key=`+"k-1234"+`","headers":{"X-Request-Id":"r-1"},"body":{"order":"=trigger.body.name"}}}`,
		`{"preset":"http-api","baseURL":"https://hooks.example.test","auth":"bearer","credentials":{"token":"HOOK_TOKEN"}}`, true)
	r := newRig(t, nodes, edges, withEgress(t, withCreds(fakeCreds{"draft/HOOK_TOKEN": "tok-9"}), eg))
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"name":"o-1"}`, "Content-Type", "application/json")
	body := decode(t, w)
	if w.Code != 200 || body["captured"] != true || body["status"] != 202.0 {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	got := items(t, store, capture.KindRequest)
	if len(got) != 1 {
		t.Fatalf("captured = %+v", got)
	}
	q := got[0].Request
	if q.Method != "POST" || q.Outcome != capture.OutcomeCaptured || !strings.Contains(q.Body, `"order":"o-1"`) ||
		strings.Contains(q.URL, "k-1234") || q.Headers["Authorization"][0] != "[redacted]" || q.Headers["Content-Type"][0] != "application/json" {
		t.Fatalf("record = %+v", q)
	}
	// The run record never holds the payload.
	if run := r.exec.Runs("api")[0]; strings.Contains(run.Steps[1].Error, "tok-9") {
		t.Fatalf("run = %+v", run)
	}
}

func TestM45AllowlistedHostIsReachedAndRecorded(t *testing.T) {
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Method + " " + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"charge":"ch_test_1"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	eg, store := egressRig(t, u.Host)
	nodes, edges := outboundGraphWith(`{"target":"mail","action":"request","input":{"method":"GET","path":"/charges"}}`,
		`{"preset":"http-api","baseURL":"`+srv.URL+`/v1"}`, true)
	r := newRig(t, nodes, edges, eg)
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{}`, "Content-Type", "application/json")
	body := decode(t, w)
	if w.Code != 200 || body["captured"] != false || body["status"] != 200.0 || body["body"].(map[string]any)["charge"] != "ch_test_1" {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	got := items(t, store, capture.KindRequest)
	if seen != "GET /v1/charges" || len(got) != 1 || got[0].Request.Outcome != capture.OutcomePassed {
		t.Fatalf("seen=%q captured=%+v", seen, got)
	}
}

func TestM45CallNeedsTheOutboundEdge(t *testing.T) {
	eg, store := egressRig(t)
	nodes, edges := outboundGraph(`{"target":"mail","action":"send","input":{"from":"a@example.test","to":["b@example.test"],"subject":"s"}}`, false)
	r := newRig(t, nodes, edges, eg)
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{}`, "Content-Type", "application/json")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "no edge") {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if n := len(items(t, store, "")); n != 0 {
		t.Fatalf("captured without an edge: %d", n)
	}
}

func TestM45OutboundErrorsReachTheRunRecord(t *testing.T) {
	eg, _ := egressRig(t)
	nodes, edges := outboundGraph(`{"target":"mail","action":"send","input":{"from":"nope","to":["b@example.test"],"subject":"s"}}`, true)
	r := newRig(t, nodes, edges, eg)
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{}`, "Content-Type", "application/json")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "from is not an email address") {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	nodes, edges = outboundGraph(`{"target":"mail","action":"fax","input":{}}`, true)
	r = newRig(t, nodes, edges, eg)
	w = r.do("api/http.hook", "POST", "/draft/api/go", `{}`, "Content-Type", "application/json")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "unknown outbound action") {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
}

func TestM45WithoutEgressCallsAreUnavailable(t *testing.T) {
	nodes, edges := outboundGraph(`{"target":"mail","action":"send","input":{"from":"a@example.test","to":["b@example.test"],"subject":"s"}}`, true)
	r := newRig(t, nodes, edges)
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{}`, "Content-Type", "application/json")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "no egress") {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
}

// M9: a draft code node cannot reach the network by itself, and what it sends
// through its outbound host function goes through egress and is recorded.
const outboundNode = `package main

import (
	"encoding/json"
	"net"
	"time"

	"github.com/lawzava/schematic/sdk/schematic"
)

type In struct{ Body struct{ Addr string } }

type Out struct {
	DialFailed bool
	Answer     json.RawMessage
}

func Run(ctx schematic.Ctx, in In) (Out, error) {
	var out Out
	if c, err := net.DialTimeout("tcp", in.Body.Addr, time.Second); err != nil {
		out.DialFailed = true
	} else {
		c.Close()
	}
	ans, err := ctx.Request("mail", map[string]any{"method": "POST", "path": "/hook", "body": map[string]any{"msg": "ping"}})
	out.Answer = ans
	return out, err
}
`

func TestM9DraftCodeNodeHasNoDirectNetworkAndOutboundIsRecorded(t *testing.T) {
	// A server on loopback: the guest must not reach it by itself, and egress
	// must not send to it because it is not on the allowlist.
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	eg, store := egressRig(t)
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{"timeoutSeconds":20}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("calc", "step.code", "api", "calc", codeCfg(t, outboundNode)),
		node("reply", "step.respond", "api", "reply", `{}`),
		node("mail", "integration", "", "mail", `{"preset":"http-api","baseURL":"http://`+u.Host+`"}`),
	}
	edges := []compile.Edge{flow("f1", "calc", "hook", "out"), flow("f2", "reply", "calc", "out"), edge("api-mail", "api", "outbound", "mail", "outbound", "")}
	r := newRig(t, nodes, edges, withEgress(t, withCode(t), eg))
	r.exec.WaitCode()
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"Addr":"`+u.Host+`"}`, "Content-Type", "application/json")
	if w.Code != 200 {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	out := decode(t, w)
	if out["DialFailed"] != true {
		t.Fatalf("the guest reached the network: %v", out)
	}
	if hits != 0 {
		t.Fatalf("the server saw %d requests", hits)
	}
	got := items(t, store, capture.KindRequest)
	if len(got) != 1 || got[0].Request.Outcome != capture.OutcomeCaptured || got[0].Request.Body != `{"msg":"ping"}` || got[0].Source != "logic:api/mail" {
		t.Fatalf("captured = %+v", got)
	}

	// Without the edge there is no outbound host function at all.
	r = newRig(t, nodes, edges[:2], withEgress(t, withCode(t), eg))
	r.exec.WaitCode()
	w = r.do("api/http.hook", "POST", "/draft/api/go", `{"Addr":"`+u.Host+`"}`, "Content-Type", "application/json")
	if w.Code != 500 || lastStep(r.exec.Runs("api")[0]).ErrorClass != "host" {
		t.Fatalf("no edge = %d %s", w.Code, w.Body)
	}
	if n := len(items(t, store, "")); n != 1 {
		t.Fatalf("a run without an edge added captures: %d", n)
	}
}

func TestM45ProdExecutorCannotSend(t *testing.T) {
	eg, store := egressRig(t)
	nodes, edges := outboundGraph(`{"target":"mail","action":"send","input":{"from":"a@example.test","to":["b@example.test"],"subject":"s"}}`, true)
	r := newRig(t, nodes, edges, withEgress(t, rigOptions{cfg: func(c *logic.Config) { c.Env = "prod" }}, eg))
	req := httptest.NewRequest("POST", "/draft/api/go", strings.NewReader(`{}`))
	req.Header.Set(logic.HeaderEnvironment, "prod")
	req.Header.Set(logic.HeaderRoute, "api/http.hook")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.exec.ServeHTTP(w, req)
	if w.Code != 500 || !strings.Contains(w.Body.String(), "prod") {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if n := len(items(t, store, "")); n != 0 {
		t.Fatalf("prod run captured %d items", n)
	}
}
