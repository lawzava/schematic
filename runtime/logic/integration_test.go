package logic_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/logic"
)

// Fake credential, built from pieces so no scanner mistakes it for a key.
const presetToken = "tok_te" + "st_m46_0123456789"

// countingCreds records every lookup, so a test can show that a call without
// an edge never even asked for a credential.
type countingCreds struct {
	mu     sync.Mutex
	values map[string]string
	asked  []string
}

func (c *countingCreds) Lookup(_ context.Context, env, name string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, env+"/"+name)
	v, ok := c.values[env+"/"+name]
	return v, ok, nil
}

func (c *countingCreds) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.asked)
}

func withCredsAndLogs(c logic.Credentials, logs *bytes.Buffer) rigOptions {
	return rigOptions{cfg: func(cfg *logic.Config) {
		cfg.Credentials = c
		if logs != nil {
			cfg.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		}
	}}
}

// M4.6: a step.call send over an email preset takes the sender from the block,
// lands in the capture inbox, and neither a fake SMTP nor a fake provider API
// sees anything.
func TestM46StepCallSendUsesTheEmailPreset(t *testing.T) {
	var providerHits int
	provider := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { providerHits++ }))
	defer provider.Close()
	eg, store := egressRig(t)
	nodes, edges := outboundGraphWith(`{"target":"mail","action":"send","input":{
		"to":["=trigger.body.email"],"subject":"Welcome","text":"Hello"}}`,
		`{"preset":"email","from":"Shop <shop@example.test>","replyTo":"help@example.test","credentials":{"apiKey":"MAIL_KEY"}}`, true)
	creds := &countingCreds{values: map[string]string{"draft/MAIL_KEY": presetToken}}
	r := newRig(t, nodes, edges, withEgress(t, withCredsAndLogs(creds, nil), eg))
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"email":"ann@example.test"}`, "Content-Type", "application/json")
	body := decode(t, w)
	if w.Code != 200 || body["captured"] != true || body["stubbed"] != false {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	got := items(t, store, capture.KindEmail)
	if len(got) != 1 || got[0].Email.From != "Shop <shop@example.test>" || got[0].Email.ReplyTo != "help@example.test" || got[0].Email.To[0] != "ann@example.test" {
		t.Fatalf("captured = %+v", got)
	}
	if providerHits != 0 {
		t.Fatalf("the provider saw %d requests", providerHits)
	}
}

// A missing draft key stubs the integration: the message is still captured.
func TestM46MissingDraftKeyStillCapturesEmail(t *testing.T) {
	eg, store := egressRig(t)
	nodes, edges := outboundGraphWith(`{"target":"mail","action":"send","input":{"to":["ann@example.test"],"subject":"s","text":"t"}}`,
		`{"preset":"email","from":"shop@example.test","credentials":{"apiKey":"MAIL_KEY"}}`, true)
	r := newRig(t, nodes, edges, withEgress(t, withCredsAndLogs(&countingCreds{}, nil), eg))
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{}`, "Content-Type", "application/json")
	if body := decode(t, w); w.Code != 200 || body["captured"] != true || body["stubbed"] != true {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if n := len(items(t, store, capture.KindEmail)); n != 1 {
		t.Fatalf("captured = %d", n)
	}
}

const presetEmailNode = `package main

import (
	"encoding/json"

	"github.com/lawzava/schematic/sdk/schematic"
)

type In struct{ Body struct{ To string } }

func Run(ctx schematic.Ctx, in In) (json.RawMessage, error) {
	return ctx.Send("mail", map[string]any{"to": []string{in.Body.To}, "subject": "From code", "text": "hi"})
}
`

const presetRequestNode = `package main

import (
	"encoding/json"

	"github.com/lawzava/schematic/sdk/schematic"
)

type In struct{ Body struct{ Item string } }

func Run(ctx schematic.Ctx, in In) (json.RawMessage, error) {
	return ctx.Request("mail", map[string]any{"method": "POST", "path": "/items", "body": map[string]any{"item": in.Body.Item}})
}
`

func m46CodeGraph(t *testing.T, src, integrationCfg string, withEdge bool) ([]compile.Node, []compile.Edge) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{"timeoutSeconds":20}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("calc", "step.code", "api", "calc", codeCfg(t, src)),
		node("reply", "step.respond", "api", "reply", `{}`),
		node("mail", "integration", "", "mail", integrationCfg),
	}
	edges := []compile.Edge{flow("f1", "calc", "hook", "out"), flow("f2", "reply", "calc", "out")}
	if withEdge {
		edges = append(edges, edge("api-mail", "api", "outbound", "mail", "outbound", ""))
	}
	return nodes, edges
}

// M4.6: a code node's ctx.Send is bound to the preset of the edge's block.
func TestM46CodeNodeSendUsesTheEmailPresetAndLandsInTheInbox(t *testing.T) {
	var providerHits int
	provider := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { providerHits++ }))
	defer provider.Close()
	eg, store := egressRig(t)
	nodes, edges := m46CodeGraph(t, presetEmailNode, `{"preset":"email","from":"shop@example.test"}`, true)
	r := newRig(t, nodes, edges, withEgress(t, withCode(t), eg))
	r.exec.WaitCode()
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"To":"ann@example.test"}`, "Content-Type", "application/json")
	if w.Code != 200 {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	got := items(t, store, capture.KindEmail)
	if len(got) != 1 || got[0].Email.From != "shop@example.test" || got[0].Email.Subject != "From code" || got[0].Source != "logic:api/mail" {
		t.Fatalf("captured = %+v", got)
	}
	if providerHits != 0 {
		t.Fatalf("the provider saw %d requests", providerHits)
	}
}

// M4.6: ctx.Request over an http-api preset is relative to the base URL, carries
// the bearer token, and is recorded with the token hidden. The token is in no
// run record and no log line.
func TestM46CodeNodeRequestIsRelativeAuthenticatedAndTheTokenStaysOut(t *testing.T) {
	eg, store := egressRig(t)
	nodes, edges := m46CodeGraph(t, presetRequestNode,
		`{"preset":"http-api","baseURL":"https://api.example.test/v1","auth":"bearer","credentials":{"token":"API_TOKEN"}}`, true)
	creds := &countingCreds{values: map[string]string{"draft/API_TOKEN": presetToken}}
	var logs bytes.Buffer
	r := newRig(t, nodes, edges, withEgress(t, withEgress(t, withCode(t), withCredsAndLogs(creds, &logs)), eg))
	r.exec.WaitCode()
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"Item":"widget"}`, "Content-Type", "application/json")
	if w.Code != 200 {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	got := items(t, store, capture.KindRequest)
	if len(got) != 1 {
		t.Fatalf("captured = %+v", got)
	}
	q := got[0].Request
	if q.URL != "https://api.example.test/v1/items" || q.Headers["Authorization"][0] != "[redacted]" || q.Body != `{"item":"widget"}` {
		t.Fatalf("record = %+v", q)
	}
	runs, _ := json.Marshal(r.exec.Runs("api"))
	for what, text := range map[string]string{
		"capture": string(mustMarshal(got[0])), "run records": string(runs), "response": w.Body.String(), "logs": logs.String(),
	} {
		if strings.Contains(text, presetToken) {
			t.Errorf("the token is in the %s", what)
		}
	}
}

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// A step.call request over an http-api preset with a missing credential stubs:
// recorded, never sent, even to an allowlisted host.
func TestM46MissingCredentialStubsAStepCallRequest(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	eg, store := egressRig(t, u.Host)
	nodes, edges := outboundGraphWith(`{"target":"mail","action":"request","input":{"method":"GET","path":"/me"}}`,
		`{"preset":"http-api","baseURL":"`+srv.URL+`","auth":"bearer","credentials":{"token":"API_TOKEN"}}`, true)
	r := newRig(t, nodes, edges, withEgress(t, withCredsAndLogs(&countingCreds{}, nil), eg))
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{}`, "Content-Type", "application/json")
	body := decode(t, w)
	if w.Code != 200 || body["captured"] != true || body["stubbed"] != true || body["status"] != 202.0 {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if hits != 0 {
		t.Fatalf("the server saw %d requests", hits)
	}
	if n := len(items(t, store, capture.KindRequest)); n != 1 {
		t.Fatalf("captured = %d", n)
	}
}

// M6: no edge, no access. Neither a step nor a code node reaches the preset,
// and no credential is even looked up.
func TestM46NoEdgeNoAccessAndNoCredentialLookup(t *testing.T) {
	eg, store := egressRig(t)
	creds := &countingCreds{values: map[string]string{"draft/API_TOKEN": presetToken}}
	cfg := `{"preset":"http-api","baseURL":"https://api.example.test","auth":"bearer","credentials":{"token":"API_TOKEN"}}`

	nodes, edges := outboundGraphWith(`{"target":"mail","action":"request","input":{"path":"/x"}}`, cfg, false)
	r := newRig(t, nodes, edges, withEgress(t, withCredsAndLogs(creds, nil), eg))
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{}`, "Content-Type", "application/json")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "no edge") {
		t.Fatalf("step without an edge = %d %s", w.Code, w.Body)
	}

	nodes, edges = m46CodeGraph(t, presetRequestNode, cfg, false)
	r = newRig(t, nodes, edges, withEgress(t, withEgress(t, withCode(t), withCredsAndLogs(creds, nil)), eg))
	r.exec.WaitCode()
	w = r.do("api/http.hook", "POST", "/draft/api/go", `{"Item":"x"}`, "Content-Type", "application/json")
	if w.Code != 500 || lastStep(r.exec.Runs("api")[0]).ErrorClass != "host" {
		t.Fatalf("code without an edge = %d %s", w.Code, w.Body)
	}
	if n := len(items(t, store, "")); n != 0 {
		t.Fatalf("captured %d items without an edge", n)
	}
	if creds.count() != 0 {
		t.Fatalf("credentials were looked up without an edge: %v", creds.asked)
	}
}

func TestM46PresetActionMismatchIsAnError(t *testing.T) {
	eg, store := egressRig(t)
	nodes, edges := outboundGraphWith(`{"target":"mail","action":"request","input":{"path":"/x"}}`, `{"preset":"email","from":"a@example.test"}`, true)
	r := newRig(t, nodes, edges, withEgress(t, withCredsAndLogs(&countingCreds{}, nil), eg))
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{}`, "Content-Type", "application/json")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "email integration") {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if n := len(items(t, store, "")); n != 0 {
		t.Fatalf("captured %d items", n)
	}
}

// Prod stays refused, and a prod run reads no credential.
func TestM46ProdRefusedWithoutReadingCredentials(t *testing.T) {
	eg, store := egressRig(t)
	creds := &countingCreds{values: map[string]string{"prod/API_TOKEN": presetToken}}
	nodes, edges := outboundGraphWith(`{"target":"mail","action":"request","input":{"path":"/x"}}`,
		`{"preset":"http-api","baseURL":"https://api.example.test","auth":"bearer","credentials":{"token":"API_TOKEN"}}`, true)
	opts := withEgress(t, withCredsAndLogs(creds, nil), eg)
	prev := opts.cfg
	opts.cfg = func(c *logic.Config) { prev(c); c.Env = "prod" }
	r := newRig(t, nodes, edges, opts)
	req := httptest.NewRequest("POST", "/draft/api/go", strings.NewReader(`{}`))
	req.Header.Set(logic.HeaderEnvironment, "prod")
	req.Header.Set(logic.HeaderRoute, "api/http.hook")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.exec.ServeHTTP(w, req)
	if w.Code != 500 || !strings.Contains(w.Body.String(), "prod") {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if creds.count() != 0 || len(items(t, store, "")) != 0 {
		t.Fatalf("lookups = %v, captured = %d", creds.asked, len(items(t, store, "")))
	}
}
