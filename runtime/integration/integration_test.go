package integration_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/internal/calllink"
	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
	"github.com/lawzava/schematic/runtime/integration"
)

// Fake credentials, built from pieces so no scanner mistakes them for keys.
const (
	fakeToken = "tok_te" + "st_0123456789abcdef"
	fakePass  = "pw_te" + "st_fedcba9876543210"
)

// creds is an in-memory Credentials.
type creds struct {
	mu     sync.Mutex
	values map[string]string
	asked  []string
	err    error
}

func (c *creds) Lookup(_ context.Context, env, name string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, env+"/"+name)
	if c.err != nil {
		return "", false, c.err
	}
	v, ok := c.values[name]
	return v, ok, nil
}

type rig struct {
	run   *integration.Runner
	store *capture.Store
	creds *creds
}

func newRig(t *testing.T, env string, values map[string]string, allow ...string) *rig {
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
	c := &creds{values: values}
	return &rig{run: &integration.Runner{Out: eg, Creds: c, Env: env}, store: store, creds: c}
}

func (r *rig) items(t *testing.T, kind string) []capture.Item {
	t.Helper()
	p, err := r.store.List(context.Background(), capture.Query{Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	var out []capture.Item
	for _, it := range p.Items {
		full, err := r.store.Get(context.Background(), it.ID)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, full)
	}
	return out
}

func emailPreset() integration.Preset {
	return integration.Preset{ID: "mail", Slug: "mail", Kind: integration.Email, From: "App <app@example.test>",
		Credentials: map[string]string{"apiKey": "MAIL_KEY"}}
}

func apiPreset(auth string, creds map[string]string) integration.Preset {
	return integration.Preset{ID: "api", Slug: "api", Kind: integration.HTTPAPI, BaseURL: "https://api.example.test/v1",
		Auth: auth, Credentials: creds, Headers: map[string]string{"Accept": "application/json"}}
}

func do(t *testing.T, r *rig, p integration.Preset, action, input string) (map[string]any, error) {
	t.Helper()
	out, err := r.run.Do(context.Background(), p, action, []byte(input), "test:"+p.Slug)
	if err != nil {
		return nil, err
	}
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("result = %T", out)
	}
	return m, nil
}

func TestEmailPresetCapturesAndNeverDelivers(t *testing.T) {
	// A fake SMTP server and a fake provider API: neither may see anything.
	var hits int
	api := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer api.Close()
	r := newRig(t, "draft", map[string]string{"MAIL_KEY": fakeToken})
	out, err := do(t, r, emailPreset(), "send", `{"to":["ann@example.test"],"subject":"Hi","text":"Hello"}`)
	if err != nil {
		t.Fatal(err)
	}
	if out["captured"] != true || out["stubbed"] != false {
		t.Fatalf("result = %v", out)
	}
	got := r.items(t, capture.KindEmail)
	if len(got) != 1 || got[0].Email.From != "App <app@example.test>" || got[0].Email.To[0] != "ann@example.test" || got[0].Source != "test:mail" {
		t.Fatalf("captured = %+v", got)
	}
	if hits != 0 {
		t.Fatalf("the provider saw %d requests", hits)
	}
	if strings.Contains(string(mustJSON(got[0])), fakeToken) {
		t.Fatal("the key reached the inbox")
	}
}

func TestEmailPresetWithoutDraftKeyStubsButStillCaptures(t *testing.T) {
	r := newRig(t, "draft", nil)
	out, err := do(t, r, emailPreset(), "send", `{"to":"ann@example.test","subject":"Hi","text":"x"}`)
	if err != nil || out["captured"] != true || out["stubbed"] != true {
		t.Fatalf("result = %v, err = %v", out, err)
	}
	if len(r.items(t, capture.KindEmail)) != 1 {
		t.Fatal("the stubbed send was not captured")
	}
	// A preset that names no key at all is a stub too.
	p := emailPreset()
	p.Credentials = nil
	out, err = do(t, r, p, "send", `{"to":"ann@example.test","subject":"Hi","text":"x"}`)
	if err != nil || out["stubbed"] != true {
		t.Fatalf("result = %v, err = %v", out, err)
	}
}

func TestEmailPresetFromAndReplyTo(t *testing.T) {
	r := newRig(t, "draft", nil)
	p := emailPreset()
	p.ReplyTo = "help@example.test"
	if _, err := do(t, r, p, "send", `{"to":"a@example.test","subject":"s","text":"t"}`); err != nil {
		t.Fatal(err)
	}
	if got := r.items(t, capture.KindEmail); got[0].Email.ReplyTo != "help@example.test" {
		t.Fatalf("reply-to = %q", got[0].Email.ReplyTo)
	}
	// The block owns the sender: an input cannot spoof another one.
	if _, err := do(t, r, p, "send", `{"from":"boss@example.test","to":"a@example.test","subject":"s","text":"t"}`); err == nil || !strings.Contains(err.Error(), "from") {
		t.Fatalf("spoofed from = %v", err)
	}
	// Naming the same sender is fine.
	if _, err := do(t, r, p, "send", `{"from":"App <app@example.test>","to":"a@example.test","subject":"s","text":"t"}`); err != nil {
		t.Fatal(err)
	}
	// No sender anywhere is an error that says where to set it.
	p.From = ""
	if _, err := do(t, r, p, "send", `{"to":"a@example.test","subject":"s","text":"t"}`); err == nil || !strings.Contains(err.Error(), "from address") {
		t.Fatalf("no from = %v", err)
	}
	// Without a block sender the input may name one.
	if _, err := do(t, r, p, "send", `{"from":"x@example.test","to":"a@example.test","subject":"s","text":"t"}`); err != nil {
		t.Fatal(err)
	}
}

func TestPresetsOnlyAnswerTheirOwnAction(t *testing.T) {
	r := newRig(t, "draft", nil)
	// The action of each preset is the one kinds checks at edit time
	// (internal/calllink, issue #126).
	if _, err := do(t, r, emailPreset(), "request", `{"path":"/x"}`); err == nil || !strings.Contains(err.Error(), "is an email integration: use "+calllink.PresetAction("email")+", not request") {
		t.Fatalf("request on email = %v", err)
	}
	if _, err := do(t, r, apiPreset("none", nil), "send", `{"to":"a@example.test"}`); err == nil || !strings.Contains(err.Error(), "is a http-api integration: use "+calllink.PresetAction("http-api")+", not send") {
		t.Fatalf("send on http-api = %v", err)
	}
	if _, err := do(t, r, apiPreset("none", nil), "fax", `{}`); err == nil || !strings.Contains(err.Error(), "unknown outbound action") {
		t.Fatalf("fax = %v", err)
	}
	if _, err := do(t, r, emailPreset(), "send", `{"to":"a@example.test","subject":"s","bcc2":"x"}`); err == nil {
		t.Fatal("an unknown field was accepted")
	}
	if _, err := do(t, r, apiPreset("none", nil), "request", `{"url":"https://evil.example.test/x"}`); err == nil {
		t.Fatal("a url field was accepted: requests take a path")
	}
}

func TestHTTPAPIBearerRequestIsRelativeToBaseAndTokenIsRedactedInTheRecord(t *testing.T) {
	r := newRig(t, "draft", map[string]string{"API_TOKEN": fakeToken})
	p := apiPreset("bearer", map[string]string{"token": "API_TOKEN"})
	out, err := do(t, r, p, "request", `{"method":"POST","path":"/charges?expand=customer","query":{"limit":5},"headers":{"X-Request-Id":"r-1"},"body":{"amount":100}}`)
	if err != nil {
		t.Fatal(err)
	}
	if out["captured"] != true || out["status"] != 202 || out["stubbed"] != false {
		t.Fatalf("result = %v", out)
	}
	got := r.items(t, capture.KindRequest)
	if len(got) != 1 {
		t.Fatalf("captured = %+v", got)
	}
	q := got[0].Request
	if q.Method != "POST" || q.URL != "https://api.example.test/v1/charges?expand=customer&limit=5" || q.Body != `{"amount":100}` {
		t.Fatalf("record = %+v", q)
	}
	if q.Headers["Authorization"][0] != "[redacted]" || q.Headers["Accept"][0] != "application/json" || q.Headers["X-Request-Id"][0] != "r-1" || q.Headers["Content-Type"][0] != "application/json" {
		t.Fatalf("headers = %v", q.Headers)
	}
	if strings.Contains(string(mustJSON(got[0])), fakeToken) {
		t.Fatal("the token reached the inbox")
	}
}

func TestHTTPAPIAllowlistedHostGetsTheCredentialAndEchoIsScrubbed(t *testing.T) {
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotAuth, gotPath = req.Header.Get("Authorization"), req.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Echo", gotAuth)
		_, _ = io.WriteString(w, `{"echo":"`+gotAuth+`"}`)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	r := newRig(t, "draft", map[string]string{"API_TOKEN": fakeToken}, u.Host)
	p := apiPreset("bearer", map[string]string{"token": "API_TOKEN"})
	p.BaseURL = srv.URL + "/v1"
	out, err := do(t, r, p, "request", `{"method":"GET","path":"items"}`)
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer "+fakeToken || gotPath != "/v1/items" || out["captured"] != false || out["status"] != 200 {
		t.Fatalf("auth=%q path=%q result=%v", gotAuth, gotPath, out)
	}
	// What the server echoed back never carries the credential into the
	// result, and so never into a run record.
	if s := string(mustJSON(out)); strings.Contains(s, fakeToken) {
		t.Fatalf("result holds the token: %s", s)
	}
	for _, it := range r.items(t, capture.KindRequest) {
		if strings.Contains(string(mustJSON(it)), fakeToken) {
			t.Fatal("the record holds the token")
		}
	}
}

func TestHTTPAPIMissingCredentialStubsAndNeverSends(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	// The host is allowlisted, so only the stub keeps the request home.
	r := newRig(t, "draft", nil, u.Host)
	p := apiPreset("bearer", map[string]string{"token": "API_TOKEN"})
	p.BaseURL = srv.URL
	out, err := do(t, r, p, "request", `{"method":"GET","path":"/me"}`)
	if err != nil || out["captured"] != true || out["stubbed"] != true {
		t.Fatalf("result = %v, err = %v", out, err)
	}
	if hits != 0 {
		t.Fatalf("a stubbed request reached the server %d times", hits)
	}
	if got := r.items(t, capture.KindRequest); len(got) != 1 || got[0].Request.Headers["Authorization"] != nil {
		t.Fatalf("captured = %+v", got)
	}
	// A preset that names no credential for its style stubs too.
	p.Credentials = nil
	if out, err = do(t, r, p, "request", `{"path":"/me"}`); err != nil || out["stubbed"] != true {
		t.Fatalf("unnamed credential: %v, %v", out, err)
	}
	// And so does a credential that is set to nothing.
	r.creds.values = map[string]string{"API_TOKEN": ""}
	p.Credentials = map[string]string{"token": "API_TOKEN"}
	if out, err = do(t, r, p, "request", `{"path":"/me"}`); err != nil || out["stubbed"] != true {
		t.Fatalf("empty credential: %v, %v", out, err)
	}
	if hits != 0 {
		t.Fatalf("server hits = %d", hits)
	}
}

func TestHTTPAPIHeaderAndBasicAuth(t *testing.T) {
	var gotHeader, gotBasic string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		gotHeader, gotBasic = req.Header.Get("X-Api-Key"), req.Header.Get("Authorization")
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	r := newRig(t, "draft", map[string]string{"API_TOKEN": fakeToken, "API_USER": "svc", "API_PASS": fakePass}, u.Host)

	p := apiPreset("header", map[string]string{"token": "API_TOKEN"})
	p.BaseURL, p.AuthHeader = srv.URL, "X-Api-Key"
	if _, err := do(t, r, p, "request", `{"path":"/a"}`); err != nil || gotHeader != fakeToken {
		t.Fatalf("header = %q, err = %v", gotHeader, err)
	}
	// A header name egress would not hide is refused: the inbox would show it.
	p.AuthHeader = "X-Plain"
	if _, err := do(t, r, p, "request", `{"path":"/a"}`); err == nil || !strings.Contains(err.Error(), "X-Plain") {
		t.Fatalf("plain auth header = %v", err)
	}
	p.AuthHeader = ""
	if _, err := do(t, r, p, "request", `{"path":"/a"}`); err == nil {
		t.Fatal("header style without a header name was accepted")
	}

	p = apiPreset("basic", map[string]string{"username": "API_USER", "password": "API_PASS"})
	p.BaseURL = srv.URL
	if _, err := do(t, r, p, "request", `{"path":"/a"}`); err != nil {
		t.Fatal(err)
	}
	if want := "Basic " + base64.StdEncoding.EncodeToString([]byte("svc:"+fakePass)); gotBasic != want {
		t.Fatalf("basic = %q", gotBasic)
	}
	for _, it := range r.items(t, capture.KindRequest) {
		s := string(mustJSON(it))
		if strings.Contains(s, fakeToken) || strings.Contains(s, fakePass) || strings.Contains(s, base64.StdEncoding.EncodeToString([]byte("svc:"+fakePass))) {
			t.Fatalf("the record holds a credential: %s", s)
		}
	}
}

func TestHTTPAPIInputCannotReplaceTheAuthentication(t *testing.T) {
	r := newRig(t, "draft", map[string]string{"API_TOKEN": fakeToken})
	p := apiPreset("bearer", map[string]string{"token": "API_TOKEN"})
	for _, h := range []string{"Authorization", "authorization", "Proxy-Authorization", "Host", "Content-Length", "Transfer-Encoding"} {
		if _, err := do(t, r, p, "request", `{"path":"/a","headers":{"`+h+`":"x"}}`); err == nil {
			t.Errorf("header %q was accepted", h)
		}
	}
	p.Auth, p.AuthHeader = "header", "X-Api-Key"
	if _, err := do(t, r, p, "request", `{"path":"/a","headers":{"x-api-key":"x"}}`); err == nil {
		t.Error("the authentication header was accepted from the input")
	}
}

func TestHTTPAPIPathCannotLeaveTheBaseURL(t *testing.T) {
	r := newRig(t, "draft", nil)
	p := apiPreset("none", nil)
	for _, path := range []string{
		"//evil.example.test/x", "http://evil.example.test/x", "https://evil.example.test", "/..", "/a/../../b", "../x", "/%2e%2e/x",
		"/a/%2E%2E/%2e%2e/b", `/a\..\b`, "/a b", "/a\r\nHost: evil.example.test", ":80/x", "/a#frag",
	} {
		raw, _ := json.Marshal(map[string]any{"path": path})
		if _, err := do(t, r, p, "request", string(raw)); err == nil {
			t.Errorf("path %q was accepted", path)
		}
	}
	if n := len(r.items(t, "")); n != 0 {
		t.Fatalf("a refused path was recorded %d times", n)
	}
	for path, want := range map[string]string{
		"/": "https://api.example.test/v1/", "": "https://api.example.test/v1", "x/y": "https://api.example.test/v1/x/y",
		"/a%20b?q=1": "https://api.example.test/v1/a%20b?q=1", "/a:b": "https://api.example.test/v1/a:b",
	} {
		raw, _ := json.Marshal(map[string]any{"path": path})
		if _, err := do(t, r, p, "request", string(raw)); err != nil {
			t.Fatalf("path %q: %v", path, err)
		}
		items := r.items(t, capture.KindRequest)
		if got := items[0].Request.URL; got != want {
			t.Errorf("path %q = %q, want %q", path, got, want)
		}
	}
	// A base URL with a trailing slash joins the same way.
	p.BaseURL = "https://api.example.test/v1/"
	if _, err := do(t, r, p, "request", `{"path":"/x"}`); err != nil {
		t.Fatal(err)
	}
	if got := r.items(t, capture.KindRequest)[0].Request.URL; got != "https://api.example.test/v1/x" {
		t.Errorf("trailing slash base = %q", got)
	}
}

func TestHTTPAPIInputIsBounded(t *testing.T) {
	r := newRig(t, "draft", nil)
	p := apiPreset("none", nil)
	long, _ := json.Marshal(map[string]any{"path": "/" + strings.Repeat("a", 3000)})
	if _, err := do(t, r, p, "request", string(long)); err == nil {
		t.Error("a 3000 byte path was accepted")
	}
	hs := map[string]string{}
	for i := 0; i < 40; i++ {
		hs["X-H"+strings.Repeat("a", i)] = "v"
	}
	raw, _ := json.Marshal(map[string]any{"path": "/x", "headers": hs})
	if _, err := do(t, r, p, "request", string(raw)); err == nil {
		t.Error("40 headers were accepted")
	}
	if _, err := do(t, r, p, "request", `{"path":"/x","method":"TRACE"}`); err == nil {
		t.Error("TRACE was accepted")
	}
	if _, err := do(t, r, p, "request", `{"path":"/x","query":{"a":{"nested":1}}}`); err == nil {
		t.Error("a nested query value was accepted")
	}
}

func TestProdIsRefusedBeforeAnyCredentialIsRead(t *testing.T) {
	r := newRig(t, "prod", map[string]string{"API_TOKEN": fakeToken, "MAIL_KEY": fakeToken})
	_, err := do(t, r, apiPreset("bearer", map[string]string{"token": "API_TOKEN"}), "request", `{"path":"/x"}`)
	if !errors.Is(err, egress.ErrProdRefused) {
		t.Fatalf("prod request = %v", err)
	}
	_, err = do(t, r, emailPreset(), "send", `{"to":"a@example.test","subject":"s","text":"t"}`)
	if !errors.Is(err, egress.ErrProdRefused) {
		t.Fatalf("prod send = %v", err)
	}
	if len(r.creds.asked) != 0 {
		t.Fatalf("credentials were read for prod: %v", r.creds.asked)
	}
	if n := len(r.items(t, "")); n != 0 {
		t.Fatalf("prod captured %d items", n)
	}
}

func TestCredentialLookupFailureIsAnErrorWithoutTheValue(t *testing.T) {
	r := newRig(t, "draft", nil)
	r.creds.err = errors.New("cannot decrypt the secret with this key")
	_, err := do(t, r, apiPreset("bearer", map[string]string{"token": "API_TOKEN"}), "request", `{"path":"/x"}`)
	if err == nil || !strings.Contains(err.Error(), "API_TOKEN") || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("err = %v", err)
	}
	if n := len(r.items(t, "")); n != 0 {
		t.Fatalf("captured %d items", n)
	}
}

func TestLookupUsesTheRunnerEnvironment(t *testing.T) {
	r := newRig(t, "draft", map[string]string{"API_TOKEN": fakeToken})
	if _, err := do(t, r, apiPreset("bearer", map[string]string{"token": "API_TOKEN"}), "request", `{"path":"/x"}`); err != nil {
		t.Fatal(err)
	}
	if len(r.creds.asked) != 1 || r.creds.asked[0] != "draft/API_TOKEN" {
		t.Fatalf("asked = %v", r.creds.asked)
	}
}

func TestParseResource(t *testing.T) {
	spec := `{"integration":"id1","slug":"mail","preset":"email","from":"a@example.test","replyTo":"","baseURL":"","auth":"none","authHeader":"","headers":{},"credentials":{"apiKey":"MAIL_KEY"}}`
	p, err := integration.ParseResource(json.RawMessage(spec))
	if err != nil || p.ID != "id1" || p.Slug != "mail" || p.Kind != integration.Email || p.From != "a@example.test" || p.Credentials["apiKey"] != "MAIL_KEY" {
		t.Fatalf("preset = %+v, err = %v", p, err)
	}
	if _, err := integration.ParseResource(json.RawMessage(`{"integration":"x","preset":"stripe"}`)); err == nil {
		t.Fatal("an unknown preset was accepted")
	}
	if _, err := integration.ParseResource(json.RawMessage(`[]`)); err == nil {
		t.Fatal("garbage was accepted")
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
