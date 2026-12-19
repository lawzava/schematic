package main

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseConfigFakeLLMFlagAndEnv(t *testing.T) {
	c, err := parseConfig(nil, env(nil))
	if err != nil || c.FakeLLM {
		t.Fatalf("default: %+v %v", c, err)
	}
	c, err = parseConfig([]string{"-fake-llm"}, env(nil))
	if err != nil || !c.FakeLLM {
		t.Fatalf("flag: %+v %v", c, err)
	}
	c, err = parseConfig(nil, env(map[string]string{"SCHEMATIC_FAKE_LLM": "1"}))
	if err != nil || !c.FakeLLM {
		t.Fatalf("env: %+v %v", c, err)
	}
}

// Secret values in the process environment reach the prompt guard (M12):
// variables whose name says secret, and only values long enough to be one.
func TestEnvSecretsPicksSecretLookingVariables(t *testing.T) {
	environ := []string{
		"PATH=/usr/bin", "HOME=/home/x", "LANG=en_US.UTF-8",
		"OPENAI_API_KEY=sk-" + "env-0123456789", "GITHUB_TOKEN=ghp_" + "envtoken1234", "DB_PASSWORD=" + "hunter2hunter2",
		"SOME_SECRET=short", "EMPTY_TOKEN=", "AWS_SECRET_ACCESS_KEY=aws+secret/value==", "BROKEN",
	}
	got := strings.Join(envSecrets(environ), "|")
	for _, want := range []string{"sk-env-0123456789", "ghp_envtoken1234", "hunter2hunter2", "aws+secret/value=="} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	for _, unwanted := range []string{"/usr/bin", "short", "en_US"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("%q should not be a secret: %q", unwanted, got)
		}
	}
}

func TestAppServesPromptEndpointsWithTheFakeModel(t *testing.T) {
	cfg := config{DataDir: filepath.Join(t.TempDir(), "data"), FakeLLM: true}
	a, err := newApp(context.Background(), cfg, "test", nil, defaultRunOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	var s struct {
		Configured bool
		Model      string
	}
	if code := getJSON(t, a.handler, "/api/llm/settings", &s); code != 200 || !s.Configured || s.Model != "fake-model" {
		t.Fatalf("settings = %d %+v", code, s)
	}
	body := `{"actor":{"type":"user","session":"tab-1"},"text":"sign in"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/projects/"+a.project+"/prompt", strings.NewReader(body))
	a.handler.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"applied"`) {
		t.Fatalf("prompt = %d %s", rec.Code, rec.Body)
	}
}

func TestAppWithoutTheFlagStillServesSettings(t *testing.T) {
	cfg := config{DataDir: filepath.Join(t.TempDir(), "data")}
	opts := defaultRunOptions()
	opts.environ = func() []string { return nil }
	a, err := newApp(context.Background(), cfg, "test", nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	var s struct {
		Configured bool
		Model      string
	}
	if code := getJSON(t, a.handler, "/api/llm/settings", &s); code != 200 || s.Configured || s.Model != "gpt-5.4-mini" {
		t.Fatalf("settings = %d %+v", code, s)
	}
}
