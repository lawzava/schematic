package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Fake secrets, built from pieces so no scanner mistakes them for keys.
const (
	e2eMailKey  = "mk_te" + "st_e2e_0123456789ab"
	e2eAPIToken = "tok_te" + "st_e2e_fedcba987654"
)

// lockedBuffer is a log sink that several goroutines write to.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (e *draftEnv) do(method, url, body string) (int, string) {
	e.t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// M4.6 and M12 end to end. A logic graph sends mail through an email preset and
// calls an HTTP API through an http-api preset with a bearer secret. In draft
// the mail lands in the capture inbox, the request is recorded with the token
// hidden, and a fake SMTP server and a fake API see nothing. A missing
// credential stubs. The secret values appear nowhere: not in the snapshot, the
// timeline, the op log, MCP read_model, the prompt guard, the logs, the run
// records, any API response, nor any file of the data directory.
func TestM46DraftIntegrationsAndM12SecretsStayOut(t *testing.T) {
	var smtp atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			smtp.Add(1)
			c.Close()
		}
	}()
	var web atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { web.Add(1) }))
	defer svc.Close()

	logs := &lockedBuffer{}
	e := newDraftEnvWith(t, func(c *config) { c.FakeLLM = true }, func(o *runOptions) {
		o.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	values := e.ui.URL + "/api/projects/" + e.app.project + "/environments/draft/values"
	for name, body := range map[string]string{
		"MAIL_KEY":  `{"actor":{"type":"user","session":"tab-1"},"value":"` + e2eMailKey + `","secret":true}`,
		"API_TOKEN": `{"actor":{"type":"user","session":"tab-1"},"value":"` + e2eAPIToken + `","secret":true}`,
	} {
		if code, text := e.do("PUT", values+"/"+name, body); code != 200 || strings.Contains(text, e2eMailKey) || strings.Contains(text, e2eAPIToken) {
			t.Fatalf("PUT %s = %d %s", name, code, text)
		}
	}

	api := e.apply(model.NodeAdd{Kind: "logic", Slug: "api"}).IDs[0]
	mail := e.apply(model.NodeAdd{Kind: "integration", Slug: "mail", Config: json.RawMessage(
		`{"preset":"email","from":"Shop <shop@example.test>","credentials":{"apiKey":"MAIL_KEY"}}`)}).IDs[0]
	hooks := e.apply(model.NodeAdd{Kind: "integration", Slug: "hooks", Config: json.RawMessage(
		`{"preset":"http-api","baseURL":"` + svc.URL + `","auth":"bearer","credentials":{"token":"API_TOKEN"}}`)}).IDs[0]
	// The edges come first: a step that calls a block without one is refused (M6).
	e.apply(
		model.EdgeConnect{From: api, FromPort: "outbound", To: mail, ToPort: "outbound"},
		model.EdgeConnect{From: api, FromPort: "outbound", To: hooks, ToPort: "outbound"},
	)
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: api, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	hook := node("trigger.http", "go", `{"method":"GET","path":"/go"}`)
	send := node("step.call", "send", `{"target":"mail","action":"send","input":{"to":["ann@example.test"],"subject":"Welcome","text":"Hello"}}`)
	hit := node("step.call", "hit", `{"target":"hooks","action":"request","input":{"method":"POST","path":"/orders","body":{"n":1}}}`)
	reply := node("step.respond", "reply", `{"body":{"status":"=input.status","stubbed":"=input.stubbed"}}`)
	e.apply(
		model.EdgeConnect{From: send, FromPort: "in", To: hook, ToPort: "out"},
		model.EdgeConnect{From: hit, FromPort: "in", To: send, ToPort: "out"},
		model.EdgeConnect{From: reply, FromPort: "in", To: hit, ToPort: "out"},
	)
	e.waitApplied()

	code, body, _ := e.get(e.apps + "/draft/api/go")
	if code != 200 || body != `{"status":202,"stubbed":false}` {
		t.Fatalf("GET /draft/api/go = %d %q", code, body)
	}
	time.Sleep(50 * time.Millisecond)
	if smtp.Load() != 0 || web.Load() != 0 {
		t.Fatalf("something left the machine: smtp=%d web=%d", smtp.Load(), web.Load())
	}

	// A missing draft credential stubs; the request is still recorded.
	if code, text := e.do("DELETE", values+"/API_TOKEN", `{"actor":{"type":"user","session":"tab-1"}}`); code != 200 {
		t.Fatalf("DELETE = %d %s", code, text)
	}
	code, body, _ = e.get(e.apps + "/draft/api/go")
	if code != 200 || body != `{"status":202,"stubbed":true}` {
		t.Fatalf("stubbed GET = %d %q", code, body)
	}
	// Restore it so the sweep below sees both secrets stored.
	if code, text := e.do("PUT", values+"/API_TOKEN", `{"actor":{"type":"user","session":"tab-1"},"value":"`+e2eAPIToken+`","secret":true}`); code != 200 {
		t.Fatalf("PUT = %d %s", code, text)
	}

	captures := e.ui.URL + "/api/projects/" + e.app.project + "/environments/draft/captures"
	code, list, _ := e.get(captures)
	var page struct{ Items []struct{ ID int64 } }
	if code != 200 || json.Unmarshal([]byte(list), &page) != nil || len(page.Items) != 4 {
		t.Fatalf("GET captures = %d %s", code, list)
	}
	var seen []string
	seen = append(seen, list)
	for _, it := range page.Items {
		_, item, _ := e.get(captures + "/" + itoa(it.ID))
		seen = append(seen, item)
	}
	joined := strings.Join(seen, "\n")
	if !strings.Contains(joined, `"from":"Shop \u003cshop@example.test\u003e"`) {
		t.Fatalf("the email did not use the preset sender: %s", joined)
	}
	if !strings.Contains(joined, `"Authorization":["[redacted]"]`) {
		t.Fatalf("the bearer token is not shown as redacted: %s", joined)
	}

	// Everything an outsider can read.
	proj := e.ui.URL + "/api/projects/" + e.app.project
	for _, path := range []string{"/snapshot", "/timeline", "/blocks/" + api + "/runs", "/environments/draft/values", "/plan"} {
		_, text, _ := e.get(proj + path)
		seen = append(seen, text)
	}
	_, settings, _ := e.get(e.ui.URL + "/api/llm/settings")
	seen = append(seen, settings)

	// MCP read_model.
	client := mcp.NewClient(&mcp.Implementation{Name: "m12-agent", Version: "test"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: e.ui.URL + "/mcp", HTTPClient: &http.Client{Transport: mcpTestTransport{}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "read_model", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("read_model: %+v, %v", res, err)
	}
	raw, _ := json.Marshal(res)
	seen = append(seen, string(raw))

	// The op log, as stored.
	ops, err := os.ReadFile(filepath.Join(e.dir, modelFile))
	if err != nil {
		t.Fatal(err)
	}
	seen = append(seen, string(ops))

	// Prompt side: a prompt holding either secret is refused before any model
	// runs, and a refusal does not echo it.
	for _, s := range []string{e2eMailKey, e2eAPIToken} {
		code, text := e.do("POST", proj+"/prompt", `{"actor":{"type":"user","session":"tab-1"},"text":"please use `+s+` for the mail"}`)
		if code == 200 || strings.Contains(text, s) {
			t.Fatalf("prompt with a secret = %d %s", code, text)
		}
		seen = append(seen, text)
	}
	if code, text := e.do("POST", proj+"/prompt", `{"actor":{"type":"user","session":"tab-1"},"text":"add a sign in"}`); code != 200 {
		t.Fatalf("an ordinary prompt = %d %s", code, text)
	}

	seen = append(seen, logs.String())
	for i, text := range seen {
		for _, s := range []string{e2eMailKey, e2eAPIToken} {
			if strings.Contains(text, s) {
				t.Errorf("a secret value is in output %d: %.200s", i, text)
			}
		}
	}

	// At rest: no file of the data directory holds a value in the clear.
	var files int
	err = filepath.WalkDir(e.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		for _, s := range []string{e2eMailKey, e2eAPIToken} {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%s holds a secret in the clear", strings.TrimPrefix(path, e.dir))
			}
		}
		return nil
	})
	if err != nil || files == 0 {
		t.Fatalf("walk: %v (%d files)", err, files)
	}
	if st, err := os.Stat(filepath.Join(e.dir, secretKeyFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v, %v", st, err)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }
