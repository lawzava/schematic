package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
)

// Fake secret, built from pieces so no scanner mistakes it for a key.
const apiFakeSecret = "sk_te" + "st_apienv_0123456789"

func envServer(t *testing.T) (*env, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	sealer, err := model.OpenKeyFile(filepath.Join(dir, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := model.Open(filepath.Join(dir, "schematic.db"), model.WithSealer(sealer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	live, err := OpenLive(filepath.Join(dir, "events.db"), store)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { live.Close() })
	p, err := store.CreateProject(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(Config{Version: "test", Model: store, Live: live, DefaultProject: p.ID}))
	t.Cleanup(srv.Close)
	return &env{t: t, store: store, live: live, project: p.ID}, srv
}

func rawDo(t *testing.T, method, url, body string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw), resp.Header
}

// M4.6: values and secrets are set per environment; a secret is write-only
// from the browser.
func TestM46EnvValuesAndWriteOnlySecrets(t *testing.T) {
	e, srv := envServer(t)
	base := srv.URL + "/api/projects/" + e.project + "/environments/draft/values"

	code, body := doJSON(t, "GET", base, "")
	if list, _ := body["values"].([]any); code != 200 || len(list) != 0 {
		t.Fatalf("empty list = %d %v", code, body)
	}
	code, body = doJSON(t, "PUT", base+"/SENDER", `{`+userActorJSON+`,"value":"app@example.test"}`)
	if code != 200 || body["name"] != "SENDER" || body["secret"] != false || body["value"] != "app@example.test" {
		t.Fatalf("PUT value = %d %v", code, body)
	}
	code, text, hdr := rawDo(t, "PUT", base+"/MAIL_KEY", `{`+userActorJSON+`,"value":"`+apiFakeSecret+`","secret":true}`)
	if code != 200 || strings.Contains(text, apiFakeSecret) || !strings.Contains(text, `"secret":true`) || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("PUT secret = %d %s %v", code, text, hdr)
	}
	// The listing names the secret and never returns it.
	code, text, _ = rawDo(t, "GET", base, "")
	if code != 200 || strings.Contains(text, apiFakeSecret) || !strings.Contains(text, `"MAIL_KEY"`) || !strings.Contains(text, `"SENDER"`) {
		t.Fatalf("GET = %d %s", code, text)
	}
	if code, text, _ = rawDo(t, "GET", base+"/MAIL_KEY", ""); code == 200 && strings.Contains(text, apiFakeSecret) {
		t.Fatalf("a secret can be read back: %s", text)
	}
	// What the store holds is the secret, encrypted.
	if v, secret, ok, err := e.store.EnvValue(context.Background(), e.project, "draft", "MAIL_KEY"); err != nil || !ok || !secret || v != apiFakeSecret {
		t.Fatalf("store = %q %v %v %v", v, secret, ok, err)
	}

	code, body = doJSON(t, "DELETE", base+"/MAIL_KEY", `{`+userActorJSON+`}`)
	if code != 200 {
		t.Fatalf("DELETE = %d %v", code, body)
	}
	if code, _ = doJSON(t, "DELETE", base+"/MAIL_KEY", `{`+userActorJSON+`}`); code != 404 {
		t.Fatalf("second DELETE = %d", code)
	}
}

func TestM46EnvValidation(t *testing.T) {
	e, srv := envServer(t)
	base := srv.URL + "/api/projects/" + e.project + "/environments/draft/values"
	for name, c := range map[string]struct{ url, body string }{
		"bad name":       {base + "/1bad", `{` + userActorJSON + `,"value":"x"}`},
		"bad env":        {srv.URL + "/api/projects/" + e.project + "/environments/staging/values/OK", `{` + userActorJSON + `,"value":"x"}`},
		"unknown field":  {base + "/OK", `{` + userActorJSON + `,"value":"x","oops":1}`},
		"not json":       {base + "/OK", `value`},
		"empty secret":   {base + "/OK", `{` + userActorJSON + `,"value":"","secret":true}`},
		"no value field": {base + "/OK", `{` + userActorJSON + `}`},
		"huge":           {base + "/OK", `{` + userActorJSON + `,"value":"` + strings.Repeat("x", 20<<10) + `"}`},
	} {
		if code, text, _ := rawDo(t, "PUT", c.url, c.body); code < 400 || code >= 500 {
			t.Errorf("%s: PUT = %d %s", name, code, text)
		}
	}
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/projects/01NOSUCHPROJECT0000000000/environments/draft/values/OK", `{`+userActorJSON+`,"value":"x"}`); code != 404 {
		t.Errorf("unknown project = %d", code)
	}
}

const userActorJSON = `"actor":{"type":"user","session":"tab-1"}`

// Codex P1 1: the writes take the same actor rule as /changes. A missing,
// agent, llm or system actor is refused and nothing is stored; a user actor
// with a session works. Reads stay open.
func TestM46EnvWritesNeedAUserActor(t *testing.T) {
	e, srv := envServer(t)
	base := srv.URL + "/api/projects/" + e.project + "/environments/draft/values"
	for name, body := range map[string]string{
		"no actor":      `{"value":"x"}`,
		"agent":         `{"actor":{"type":"agent","session":"s"},"value":"x"}`,
		"llm":           `{"actor":{"type":"llm","session":"s"},"value":"x"}`,
		"system":        `{"actor":{"type":"system","session":"s"},"value":"x"}`,
		"user, no sess": `{"actor":{"type":"user"},"value":"x"}`,
	} {
		if code, text, _ := rawDo(t, "PUT", base+"/OK", body); code != 400 && code != 403 {
			t.Errorf("%s: PUT = %d %s", name, code, text)
		}
	}
	if code, _ := doJSON(t, "PUT", base+"/OK", `{`+userActorJSON+`,"value":"x"}`); code != 200 {
		t.Fatalf("user PUT = %d", code)
	}
	for name, body := range map[string]string{"no actor": ``, "agent": `{"actor":{"type":"agent","session":"s"}}`} {
		if code, _, _ := rawDo(t, "DELETE", base+"/OK", body); code != 400 && code != 403 {
			t.Errorf("%s: DELETE = %d", name, code)
		}
	}
	if _, _, ok, _ := e.store.EnvValue(context.Background(), e.project, "draft", "OK"); !ok {
		t.Fatal("a refused DELETE removed the value")
	}
	if code, _ := doJSON(t, "DELETE", base+"/OK", `{`+userActorJSON+`}`); code != 200 {
		t.Fatalf("user DELETE = %d", code)
	}
	if code, _ := doJSON(t, "GET", base, ""); code != 200 {
		t.Fatalf("GET = %d", code)
	}
}

// A store without a key cannot keep a secret, and says so.
func TestM46SecretWithoutAKeyIsRefused(t *testing.T) {
	e := newEnv(t)
	code, text, _ := rawDo(t, "PUT", e.srv.URL+"/api/projects/"+e.project+"/environments/draft/values/MAIL_KEY", `{`+userActorJSON+`,"value":"`+apiFakeSecret+`","secret":true}`)
	if code != 503 || strings.Contains(text, apiFakeSecret) {
		t.Fatalf("PUT secret = %d %s", code, text)
	}
}
