package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/model"
)

type responsesTransport func(*http.Request) (*http.Response, error)

func (f responsesTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	return f(r)
}

func TestOperatorOnly(t *testing.T) {
	e := newPEnv(t)
	for _, route := range []struct{ method, path string }{
		{"PUT", "settings"}, {"GET", "models"}, {"POST", "siwc/import"},
		{"POST", "siwc/pair"}, {"GET", "siwc/status"},
	} {
		status, _, raw := e.do(route.method, e.url("/api/llm/"+route.path), `{"actor":`+sessionActor+`,"provider":"chatgpt","model":"m"}`)
		if status != 404 && status != 405 {
			t.Errorf("%s %s: %d %s", route.method, route.path, status, raw)
		}
	}
	code, body, raw := e.do("GET", e.url("/api/llm/settings"), "")
	if code != 200 || len(body) != 4 || body["configured"] != false || body["model"] != "gpt-5.4-mini" || body["limit"] != float64(100) || body["remaining"] != float64(100) {
		t.Errorf("settings %d %s", code, raw)
	}
	if code, b, _ := e.prompt("hello"); code != 409 || b["code"] != "llm_not_configured" {
		t.Errorf("missing key: %d %v", code, b)
	}
	e.userChange(model.NodeAdd{Kind: "users", Slug: "users"})
}

func TestOperatorPromptSuccess(t *testing.T) {
	e := newPEnv(t, func(_ *pEnv, c *LLMConfig) {
		c.APIKey = "fixture-operator-key"
		c.Transport = responsesTransport(func(r *http.Request) (*http.Response, error) {
			var b struct{ Model string }
			if json.NewDecoder(r.Body).Decode(&b) != nil || b.Model != "gpt-5.4-mini" {
				t.Error("missing default operator model")
			}
			wire := `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Done"}]}]}}` + "\n\n"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(wire)), Header: http.Header{}}, nil
		})
	})
	code, b, raw := e.prompt("hello")
	out, _ := b["outcome"].(map[string]any)
	if code != 200 || out["text"] != "Done" {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	_, s, _ := e.do("GET", e.url("/api/llm/settings"), "")
	if s["remaining"] != float64(99) {
		t.Fatalf("settings: %v", s)
	}
}

func TestOperatorResponsesBudgetInsideLoop(t *testing.T) {
	key := "fixture-" + "operator-1234567"
	var hits atomic.Int32
	var legacy string
	e := newPEnv(t, func(e *pEnv, c *LLMConfig) {
		legacy = filepath.Join(e.dir, "llm.json")
		if err := os.WriteFile(legacy, []byte("ignored old settings"), 0600); err != nil {
			t.Fatal(err)
		}
		c.APIKey = llm.Secret(key)
		c.Model = "gpt-test"
		c.DailyCalls = 1
		c.Transport = responsesTransport(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			var b map[string]any
			if json.NewDecoder(r.Body).Decode(&b) != nil || b["model"] != "gpt-test" || b["max_output_tokens"] != float64(4096) || b["store"] != false || r.Method != "POST" || r.URL.String() != "https://api.openai.com/v1/responses" || r.Header.Get("Authorization") != "Bearer "+key {
				t.Error("wrong operator request")
			}
			// A bad tool call forces a repair turn.
			wire := `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","call_id":"c","name":"unknown","arguments":"{}"}]}}` + "\n\n"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(wire)), Header: http.Header{}}, nil
		})
	})
	_, _, s := e.do("GET", e.url("/api/llm/settings"), "")
	if hits.Load() != 0 || strings.Contains(s, key) {
		t.Fatalf("status: %s", s)
	}
	if code, _, _ := e.prompt("echo " + key); code != 422 || hits.Load() != 0 {
		t.Fatal("guard did not stop key")
	}
	for range 2 {
		if code, b, raw := e.prompt("hello"); code != 429 || b["code"] != "usage_limit" || hits.Load() != 1 {
			t.Fatalf("budget %d %s, hits %d", code, raw, hits.Load())
		}
	}
	_, b, raw := e.do("GET", e.url("/api/llm/settings"), "")
	if len(b) != 4 || b["remaining"] != float64(0) || b["configured"] != true || b["model"] != "gpt-test" || b["limit"] != float64(1) {
		t.Fatalf("status %s", raw)
	}
	if x, _ := os.ReadFile(legacy); string(x) != "ignored old settings" || strings.Contains(e.everything(), key) {
		t.Fatal("changed legacy file or disclosed key")
	}
}

func TestOperatorBudgetConcurrentRestartUTC(t *testing.T) {
	now := time.Date(2026, 1, 1, 18, 59, 59, 0, time.FixedZone("local", -5*3600))
	var hits atomic.Int32
	cfg := LLMConfig{APIKey: "test-operator-key", BudgetPath: filepath.Join(t.TempDir(), "usage"), DailyCalls: 3, Transport: responsesTransport(func(*http.Request) (*http.Response, error) {
		hits.Add(1)
		return nil, errors.New("private upstream failure")
	})}
	newProvider := func() llm.Provider {
		rt := newLLMRuntime(&cfg)
		rt.budget.now = func() time.Time { return now }
		return rt.provider
	}
	call := func(p llm.Provider, text string) error {
		_, err := p.Turn(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: llm.RoleUser, Text: text}}}, nil)
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("unsafe failure: %v", err)
		}
		return err
	}
	p := newProvider()
	call(p, strings.Repeat("x", 257<<10))
	if hits.Load() != 0 {
		t.Fatal("sent oversized input")
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { call(p, "hello") })
	}
	wg.Wait()
	p = newProvider()
	if !errors.Is(call(p, "hello"), errDailyLimit) || hits.Load() != 3 {
		t.Fatalf("restart hits=%d", hits.Load())
	}
	now = now.Add(time.Second)
	call(p, "hello")
	if hits.Load() != 4 {
		t.Fatal("no midnight UTC reset")
	}
	if err := os.WriteFile(cfg.BudgetPath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	call(newProvider(), "hello")
	if hits.Load() != 4 {
		t.Fatal("corrupt ledger allowed a call")
	}
}

func TestOperatorErrorsStayPrivate(t *testing.T) {
	e := newPEnv(t, func(_ *pEnv, c *LLMConfig) {
		c.APIKey = "fixture-operator-key"
		c.Transport = responsesTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 401, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"private upstream diagnostic"}}`))}, nil
		})
	})
	code, b, raw := e.prompt("hello")
	if code != 502 || b["code"] != "provider_error" || strings.Contains(raw+e.everything(), "private upstream diagnostic") {
		t.Errorf("error %d %s", code, raw)
	}
}
