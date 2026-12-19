package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// pEnv is the full edit-time stack on temp files: a model with the kind
// validator, the event log, the API with the prompt endpoints, and a fake
// provider that the test scripts.
type pEnv struct {
	t       *testing.T
	dir     string
	store   *model.Store
	live    *Live
	srv     *httptest.Server
	project string
	prov    *fake.Provider
	logs    *syncBuf
	secrets []string
	keys    int
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type pOption func(*pEnv, *LLMConfig)

func withFake(script fake.Script) pOption {
	return func(e *pEnv, c *LLMConfig) { e.prov = fake.New(script); c.Fake = e.prov }
}
func withSecrets(v ...string) pOption {
	return func(e *pEnv, c *LLMConfig) { c.Secrets = func() []string { return v } }
}

func newPEnv(t *testing.T, opts ...pOption) *pEnv {
	t.Helper()
	e := &pEnv{t: t, dir: t.TempDir(), logs: &syncBuf{}}
	reg := kinds.New()
	var err error
	if e.store, err = model.Open(filepath.Join(e.dir, "schematic.db"), model.WithValidator(kinds.NewValidator(reg))); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if e.live, err = OpenLive(filepath.Join(e.dir, "events.db"), e.store, WithLiveLogger(log)); err != nil {
		t.Fatal(err)
	}
	p, err := e.store.CreateProject(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	e.project = p.ID
	cfg := &LLMConfig{BudgetPath: filepath.Join(e.dir, "usage.json")}
	for _, o := range opts {
		o(e, cfg)
	}
	e.srv = httptest.NewServer(New(Config{Version: "test", Logger: log, Model: e.store, Live: e.live, Registry: reg, DefaultProject: p.ID, LLM: cfg}))
	t.Cleanup(func() {
		e.live.Shutdown()
		e.srv.Close()
		e.live.Close()
		e.store.Close()
	})
	return e
}

func (e *pEnv) url(path string) string { return e.srv.URL + path }
func (e *pEnv) purl(suffix string) string {
	return e.srv.URL + "/api/projects/" + e.project + suffix
}

func (e *pEnv) do(method, url, body string) (int, map[string]any, string) {
	e.t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, string(raw)
}

const sessionActor = `{"type":"user","session":"tab-1"}`

func (e *pEnv) prompt(text string, selection ...string) (int, map[string]any, string) {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"actor": json.RawMessage(sessionActor), "text": text, "selection": selection})
	return e.do("POST", e.purl("/prompt"), string(b))
}

// userChange applies a change as the person at the canvas, over HTTP.
func (e *pEnv) userChange(ops ...model.Op) changeResp {
	e.t.Helper()
	e.keys++
	p, err := e.store.GetProject(context.Background(), e.project)
	if err != nil {
		e.t.Fatal(err)
	}
	ch := model.Change{ProjectID: e.project, BaseRevision: p.HeadRevision, IdempotencyKey: fmt.Sprintf("u-%d", e.keys),
		Actor: model.Actor{Type: model.ActorUser, Session: "tab-1"}, Ops: ops}
	b, _ := json.Marshal(ch)
	code, _, raw := e.do("POST", e.purl("/changes"), string(b))
	if code != 200 {
		e.t.Fatalf("change: %d %s", code, raw)
	}
	var r changeResp
	_ = json.Unmarshal([]byte(raw), &r)
	return r
}

func (e *pEnv) nodeBySlug(slug string) model.Node {
	e.t.Helper()
	snap, err := e.store.Snapshot(context.Background(), e.project)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, n := range snap.Nodes {
		if n.Slug == slug {
			return n
		}
	}
	e.t.Fatalf("no node %q", slug)
	return model.Node{}
}

func withKey(key string) pOption { return func(_ *pEnv, c *LLMConfig) { c.APIKey = llm.Secret(key) } }

// everything returns every body the server and the stores can show about the
// project, for the tests that look for a secret.
func (e *pEnv) everything() string {
	e.t.Helper()
	var all strings.Builder
	for _, p := range []string{"/snapshot", "/timeline?limit=500", "/proposals"} {
		_, _, raw := e.do("GET", e.purl(p), "")
		all.WriteString(raw)
	}
	_, _, raw := e.do("GET", e.url("/api/llm/settings"), "")
	all.WriteString(raw)
	calls, err := e.store.LLMCalls(context.Background(), 1000)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, c := range calls {
		all.WriteString(c.Response + c.PromptHash + c.Model + c.ChangeID)
	}
	all.WriteString(e.logs.String())
	return all.String()
}

func TestPromptBuildsTheReportStoryAndShowsRationale(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	code, body, raw := e.prompt("customers, orders, nightly report")
	if code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	out, _ := body["outcome"].(map[string]any)
	if applied, _ := out["applied"].([]any); len(applied) != 4 {
		t.Fatalf("outcome = %s", raw)
	}
	// The snapshot carries each field's rationale next to its source.
	var snap struct {
		Nodes        []model.Node `json:"nodes"`
		FieldSources map[string][]struct {
			Path      string `json:"path"`
			Source    string `json:"source"`
			Rationale string `json:"rationale"`
		} `json:"fieldSources"`
	}
	_, _, sraw := e.do("GET", e.purl("/snapshot"), "")
	if err := json.Unmarshal([]byte(sraw), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Nodes) != 3 {
		t.Fatalf("nodes = %d: %s", len(snap.Nodes), sraw)
	}
	data := e.nodeBySlug("data")
	found := false
	for _, fs := range snap.FieldSources[data.ID] {
		if fs.Path == "/tables/~[t-orders]/name" {
			found = true
			if fs.Source != "llm" || fs.Rationale == "" {
				t.Errorf("tables field source = %+v", fs)
			}
		}
	}
	if !found {
		t.Errorf("no /tables/~[t-orders]/name source row in %+v", snap.FieldSources[data.ID])
	}
	// The timeline names the in-app LLM, in the prompting tab's session, with the rationale.
	var tl struct {
		Items []struct {
			Actor     model.Actor `json:"actor"`
			Rationale string      `json:"rationale"`
		} `json:"items"`
	}
	_, _, traw := e.do("GET", e.purl("/timeline?limit=100"), "")
	if err := json.Unmarshal([]byte(traw), &tl); err != nil {
		t.Fatal(err)
	}
	if len(tl.Items) < 4 {
		t.Fatalf("timeline = %s", traw)
	}
	for _, it := range tl.Items {
		if it.Actor.Type != "llm" || it.Actor.Session != "tab-1" || it.Rationale == "" {
			t.Errorf("timeline item = %+v", it)
		}
	}
	calls, err := e.store.LLMCalls(context.Background(), 20)
	if err != nil || len(calls) != 3 {
		t.Fatalf("llm_call rows = %d (%v), want 3", len(calls), err)
	}
	for _, c := range calls {
		if c.TokensIn <= 0 || c.TokensOut <= 0 {
			t.Errorf("call without token counts: %+v", c)
		}
	}
}

// M3 end to end over HTTP: the LLM's change to a user-set field becomes a
// proposal, the field stays, and accepting applies it as the user.
func TestM3ProposalAcceptAsUserAndDismiss(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	id := e.userChange(model.NodeAdd{Kind: "logic", Slug: "report"}).IDs[0]
	e.userChange(model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"retries":3}`)})
	before := e.nodeBySlug("report")

	code, body, raw := e.prompt("fail fast")
	if code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	out := body["outcome"].(map[string]any)
	if props, _ := out["proposals"].([]any); len(props) != 1 {
		t.Fatalf("outcome = %s", raw)
	}
	if after := e.nodeBySlug("report"); string(after.Config) != string(before.Config) {
		t.Fatalf("a pinned field changed: %s -> %s", before.Config, after.Config)
	}

	var list struct {
		Proposals []struct {
			ID        string `json:"id"`
			Summary   string `json:"summary"`
			Rationale string `json:"rationale"`
			Fields    []struct {
				OwnerID  string          `json:"ownerId"`
				Path     string          `json:"path"`
				Source   string          `json:"source"`
				Current  json.RawMessage `json:"current"`
				Proposed json.RawMessage `json:"proposed"`
			} `json:"fields"`
		} `json:"proposals"`
	}
	_, _, lraw := e.do("GET", e.purl("/proposals"), "")
	if err := json.Unmarshal([]byte(lraw), &list); err != nil || len(list.Proposals) != 1 {
		t.Fatalf("proposals = %s (%v)", lraw, err)
	}
	p := list.Proposals[0]
	// Every field the operation changes is listed: the pinned retries and the
	// default timeout it also sets.
	if p.Rationale == "" || p.Summary == "" || len(p.Fields) != 2 || p.Fields[0].Path != "/retries" || p.Fields[0].Source != "user" ||
		string(p.Fields[0].Current) != "3" || string(p.Fields[0].Proposed) != "1" || p.Fields[1].Path != "/timeoutSeconds" {
		t.Fatalf("proposal = %+v", p)
	}

	// Only a user with a session may accept.
	if code, _, _ := e.do("POST", e.purl("/proposals/"+p.ID+"/accept"), `{"actor":{"type":"llm","session":"tab-1"}}`); code != 403 {
		t.Errorf("llm accept status = %d, want 403", code)
	}
	if code, _, _ := e.do("POST", e.purl("/proposals/"+p.ID+"/accept"), `{"actor":{"type":"user"}}`); code != 400 {
		t.Errorf("sessionless accept status = %d, want 400", code)
	}
	code, _, raw = e.do("POST", e.purl("/proposals/"+p.ID+"/accept"), `{"actor":`+sessionActor+`}`)
	if code != 200 {
		t.Fatalf("accept: %d %s", code, raw)
	}
	after := e.nodeBySlug("report")
	if !strings.Contains(string(after.Config), `"retries":1`) {
		t.Errorf("config after accept = %s", after.Config)
	}
	rows, err := e.store.FieldSources(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Path == "/retries" && r.Source != model.SourceUser {
			t.Errorf("retries source after accept = %s, want user", r.Source)
		}
	}
	recs, _ := e.store.Timeline(context.Background(), e.project, 0, 100)
	if last := recs[len(recs)-1]; last.Actor.Type != model.ActorUser || !strings.Contains(string(last.Payload), "rationale") {
		t.Errorf("last op = %+v, want a user op", last)
	}
	if _, _, lraw := e.do("GET", e.purl("/proposals"), ""); strings.Contains(lraw, p.ID) {
		t.Errorf("accepted proposal is still listed: %s", lraw)
	}
	if code, _, _ := e.do("POST", e.purl("/proposals/"+p.ID+"/accept"), `{"actor":`+sessionActor+`}`); code != 409 {
		t.Errorf("second accept status = %d, want 409 (already resolved)", code)
	}

	// A second proposal can be dismissed; nothing changes.
	e.userChange(model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"timeoutSeconds":90}`)})
	e.prompt("fail fast")
	_, _, lraw = e.do("GET", e.purl("/proposals"), "")
	if err := json.Unmarshal([]byte(lraw), &list); err != nil || len(list.Proposals) != 1 {
		t.Fatalf("proposals = %s (%v)", lraw, err)
	}
	cfg := e.nodeBySlug("report").Config
	if code, _, raw := e.do("POST", e.purl("/proposals/"+list.Proposals[0].ID+"/dismiss"), `{"actor":`+sessionActor+`}`); code != 200 {
		t.Fatalf("dismiss: %d %s", code, raw)
	}
	if got := e.nodeBySlug("report").Config; string(got) != string(cfg) {
		t.Errorf("dismiss changed the config: %s -> %s", cfg, got)
	}
	if _, _, lraw := e.do("GET", e.purl("/proposals"), ""); strings.Contains(lraw, list.Proposals[0].ID) {
		t.Errorf("dismissed proposal is still listed")
	}
}

func TestHTTPStillRefusesLLMActorFromClients(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	ch := model.Change{ProjectID: e.project, IdempotencyKey: "x", Actor: model.Actor{Type: model.ActorLLM, ID: "in-app", Session: "tab-1"},
		Ops: []model.Op{model.NodeAdd{Kind: "users", Slug: "users"}}}
	b, _ := json.Marshal(ch)
	if code, body, raw := e.do("POST", e.purl("/changes"), string(b)); code != 403 || body["code"] != "forbidden_actor" {
		t.Errorf("llm change over HTTP: %d %s", code, raw)
	}
	// The prompt endpoint does not take an actor from the client either.
	for _, actor := range []string{`{"type":"llm","session":"tab-1"}`, `{"type":"agent","id":"x","session":"s"}`, `{"type":"system"}`} {
		if code, _, raw := e.do("POST", e.purl("/prompt"), `{"actor":`+actor+`,"text":"sign in"}`); code != 403 {
			t.Errorf("prompt as %s: %d %s", actor, code, raw)
		}
	}
	if code, _, _ := e.do("POST", e.purl("/prompt"), `{"actor":{"type":"user"},"text":"sign in"}`); code != 400 {
		t.Errorf("sessionless prompt status = %d, want 400", code)
	}
	if code, _, _ := e.do("POST", e.purl("/prompt"), `{"actor":`+sessionActor+`,"text":"   "}`); code != 400 {
		t.Errorf("empty prompt status = %d, want 400", code)
	}
	if n := len(e.prov.Requests()); n != 0 {
		t.Errorf("the provider saw %d requests from refused prompts", n)
	}
}

func TestPromptProgressReachesOtherTabsOverSSE(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	req, _ := http.NewRequest("GET", e.purl("/events"), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	types := make(chan string, 256)
	go func() {
		buf := make([]byte, 0, 4096)
		tmp := make([]byte, 1024)
		for {
			n, err := resp.Body.Read(tmp)
			buf = append(buf, tmp[:n]...)
			for {
				i := bytes.Index(buf, []byte("\n\n"))
				if i < 0 {
					break
				}
				frame := string(buf[:i])
				buf = buf[i+2:]
				if !strings.Contains(frame, "event: prompt") {
					continue
				}
				for _, line := range strings.Split(frame, "\n") {
					if d, ok := strings.CutPrefix(line, "data: "); ok {
						var ev struct {
							Type    string `json:"type"`
							Session string `json:"session"`
						}
						if json.Unmarshal([]byte(d), &ev) == nil {
							types <- ev.Type + "/" + ev.Session
						}
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	if code, _, raw := e.prompt("sign in"); code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	var seen []string
	deadline := time.After(5 * time.Second)
	for !strings.HasPrefix(strings.Join(seen, ","), "start/tab-1") || !strings.Contains(strings.Join(seen, ","), "done/tab-1") {
		select {
		case s := <-types:
			seen = append(seen, s)
		case <-deadline:
			t.Fatalf("prompt events = %v", seen)
		}
	}
	joined := strings.Join(seen, ",")
	for _, want := range []string{"turn/", "applied/", "text/"} {
		if !strings.Contains(joined, want) {
			t.Errorf("events %v lack %s", seen, want)
		}
	}
}

func TestPromptWithAnOperatorKeyIsRefusedBeforeTheCall(t *testing.T) {
	key := "sk-live-" + "ABCDEFGH" + "12345678"
	e := newPEnv(t, withFake(fake.Demo), withKey(key))
	code, body, raw := e.prompt("sign in, and use " + key + " to send mail")
	if code != 422 || body["code"] != "secret_in_prompt" {
		t.Fatalf("prompt with a key: %d %s", code, raw)
	}
	if n := len(e.prov.Requests()); n != 0 {
		t.Errorf("the provider saw %d requests", n)
	}
	if strings.Contains(raw, key) {
		t.Error("the refusal repeats the key")
	}
	if calls, _ := e.store.LLMCalls(context.Background(), 5); len(calls) != 0 {
		t.Errorf("llm_call rows = %d", len(calls))
	}
}

func TestPromptWithAnEnvSecretIsRefused(t *testing.T) {
	secret := "env-secret-value-98765"
	e := newPEnv(t, withFake(fake.Demo), withSecrets(secret))
	code, body, raw := e.prompt("sign in with " + secret)
	if code != 422 || body["code"] != "secret_in_prompt" {
		t.Fatalf("prompt with an env secret: %d %s", code, raw)
	}
	if n := len(e.prov.Requests()); n != 0 {
		t.Errorf("the provider saw %d requests", n)
	}
}

// M12: operator keys never appear in the snapshot, timeline, op payloads, API answers or logs.
func TestKeysStayOutOfEverything(t *testing.T) {
	key := "sk-live-" + "ZZYYXXWW" + "99887766"
	e := newPEnv(t, withFake(fake.Demo), withKey(key))
	if code, _, raw := e.prompt("customers, orders, nightly report"); code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	_, _, got := e.do("GET", e.url("/api/llm/settings"), "")
	if strings.Contains(got, key) || strings.Contains(got, "7766") {
		t.Errorf("GET settings = %s", got)
	}
	if all := e.everything(); strings.Contains(all, key) {
		t.Error("the key shows up in the snapshot, timeline, llm_call rows or logs")
	}
	// Op payloads, straight from the store.
	recs, _ := e.store.Timeline(context.Background(), e.project, 0, 500)
	for _, r := range recs {
		if strings.Contains(string(r.Payload), key) {
			t.Errorf("op %d payload holds the key", r.ID)
		}
	}
}

func TestUsageLimitPausesWithoutALinkAndNeverFallsBack(t *testing.T) {
	calls := 0
	e := newPEnv(t, withFake(func(req llm.Request) (*llm.Result, error) {
		calls++
		return nil, llm.NewUsageLimitError("subscription_sharing_usage_limit_exceeded", "plan limit", "req-1")
	}))
	code, body, raw := e.prompt("sign in")
	if code != 429 || body["code"] != "usage_limit" || body["usageUrl"] != nil {
		t.Fatalf("usage limit: %d %s", code, raw)
	}
	if calls != 1 {
		t.Errorf("provider calls = %d, want 1: no retry, no fallback", calls)
	}
}

func TestOnlyOnePromptRunsPerProject(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	e := newPEnv(t, withFake(func(req llm.Request) (*llm.Result, error) {
		once.Do(func() { close(started) })
		<-release
		return &llm.Result{Text: "done"}, nil
	}))
	done := make(chan int, 1)
	go func() {
		code, _, _ := e.prompt("sign in")
		done <- code
	}()
	<-started
	code, body, raw := e.prompt("sign in again")
	if code != 409 || body["code"] != "prompt_running" {
		t.Errorf("second prompt: %d %s", code, raw)
	}
	close(release)
	if code := <-done; code != 200 {
		t.Errorf("first prompt status = %d", code)
	}
}

func TestSelectionAndModelContextReachTheProvider(t *testing.T) {
	e := newPEnv(t, withFake(func(req llm.Request) (*llm.Result, error) { return &llm.Result{Text: "ok"}, nil }))
	a := e.userChange(model.NodeAdd{Kind: "users", Slug: "users"}).IDs[0]
	e.userChange(model.NodeAdd{Kind: "data", Slug: "data"})
	if code, _, raw := e.prompt("explain this", a); code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	msg := e.prov.Requests()[0].Messages[0].Text
	for _, want := range []string{a, `"slug":"users"`, `"slug":"data"`, "Request: explain this", "the request is about these blocks"} {
		if !strings.Contains(msg, want) {
			t.Errorf("prompt lacks %q:\n%s", want, msg)
		}
	}
	// A selection that is not a block of the project is refused up front.
	if code, _, _ := e.prompt("explain this", "nope"); code != 400 {
		t.Errorf("unknown selection status = %d", code)
	}
}

func TestPromptRoutesNeedConfigAndRegistry(t *testing.T) {
	dir := t.TempDir()
	store, err := model.Open(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	live, err := OpenLive(filepath.Join(dir, "e.db"), store)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	srv := httptest.NewServer(New(Config{Model: store, Live: live}))
	defer srv.Close()
	for _, p := range []string{"/api/llm/settings", "/api/llm/models"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Errorf("GET %s without LLM config: %d, want 404", p, resp.StatusCode)
		}
	}
}
