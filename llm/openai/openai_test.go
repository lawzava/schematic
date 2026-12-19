package openai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/openai"
)

const testKey = "sk-test-" + "0123" + "4567" + "89ab" + "cdef"

// fake is an httptest Responses API. It records every request.
type fake struct {
	t      *testing.T
	mu     sync.Mutex
	bodies []map[string]any
	auths  []string
	paths  []string
	// handle writes the answer to POST /v1/responses.
	handle func(w http.ResponseWriter, r *http.Request)
}

func newFake(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) (*fake, *httptest.Server) {
	f := &fake{t: t, handle: handle}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Errorf("request body is not JSON: %v", err)
			}
			f.bodies = append(f.bodies, m)
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		f.mu.Unlock()
		f.handle(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fake) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

func (f *fake) body(i int) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.bodies) {
		f.t.Fatalf("only %d requests", len(f.bodies))
	}
	return f.bodies[i]
}

// sse writes events as a server-sent-events stream.
func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fl := w.(http.Flusher)
	for _, e := range events {
		var ev struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(e), &ev)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, e)
		fl.Flush()
	}
}

func completed(extra string) string {
	return `{"type":"response.completed","sequence_number":99,"response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-test",` +
		extra + `"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":3},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":2},"total_tokens":18}}}`
}

func textStream(w http.ResponseWriter, _ *http.Request) {
	sse(w,
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","status":"in_progress"}}`,
		`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hel"}`,
		`{"type":"response.output_text.delta","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"lo"}`,
		completed(`"output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello"}]}],`),
	)
}

// Redirect only the test transport to the local fixture. Production has
// no configurable base URL.
type fixtureTransport struct{ target *url.URL }

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != "https://api.openai.com/v1/responses" {
		return nil, errors.New("unexpected Responses URL")
	}
	r = r.Clone(r.Context())
	r.URL.Scheme = f.target.Scheme
	r.URL.Host = f.target.Host
	r.Host = f.target.Host
	return http.DefaultTransport.RoundTrip(r)
}

func fixtureClient(t *testing.T, endpoint string, hc *http.Client) *http.Client {
	t.Helper()
	target, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if hc == nil {
		hc = &http.Client{}
	}
	hc.Transport = fixtureTransport{target}
	return hc
}

func newProvider(t *testing.T, url string, mod ...func(*openai.Config)) *openai.Provider {
	t.Helper()
	cfg := openai.Config{APIKey: llm.Secret(testKey)}
	for _, m := range mod {
		m(&cfg)
	}
	cfg.HTTPClient = fixtureClient(t, url, cfg.HTTPClient)
	p, err := openai.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTextTurnStreamsAndSendsRequiredFlags(t *testing.T) {
	// The environment must not leak into requests.
	t.Setenv("OPENAI_API_KEY", "sk-from-env")
	t.Setenv("OPENAI_ORG_ID", "org-from-env")
	f, srv := newFake(t, textStream)
	p := newProvider(t, srv.URL)

	var deltas []string
	temp := 0.5
	res, err := p.Turn(context.Background(), llm.Request{
		Model:           "gpt-test",
		System:          "be brief",
		Messages:        []llm.Message{{Role: llm.RoleUser, Text: "hi"}},
		MaxOutputTokens: 123,
		Temperature:     &temp,
	}, func(d llm.Delta) { deltas = append(deltas, d.Text) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Hello" || res.Stop != llm.StopEnd || res.Model != "gpt-test" {
		t.Fatalf("result = %+v", res)
	}
	if got := strings.Join(deltas, "|"); got != "Hel|lo" {
		t.Fatalf("deltas = %q", got)
	}
	want := llm.Usage{InputTokens: 11, OutputTokens: 7, CachedInputTokens: 3, ReasoningTokens: 2}
	if res.Usage != want {
		t.Fatalf("usage = %+v, want %+v", res.Usage, want)
	}

	b := f.body(0)
	if b["store"] != false {
		t.Errorf("store = %v, want false", b["store"])
	}
	if b["stream"] != true {
		t.Errorf("stream = %v, want true", b["stream"])
	}
	if _, ok := b["previous_response_id"]; ok {
		t.Error("previous_response_id was sent")
	}
	if b["model"] != "gpt-test" || b["instructions"] != "be brief" {
		t.Errorf("model/instructions = %v / %v", b["model"], b["instructions"])
	}
	if b["max_output_tokens"] != float64(123) || b["temperature"] != 0.5 {
		t.Errorf("max_output_tokens/temperature = %v / %v", b["max_output_tokens"], b["temperature"])
	}
	in := b["input"].([]any)
	if len(in) != 1 || in[0].(map[string]any)["role"] != "user" || in[0].(map[string]any)["content"] != "hi" {
		t.Errorf("input = %v", in)
	}
	if f.auths[0] != "Bearer "+testKey {
		t.Errorf("Authorization = %q", f.auths[0])
	}
	if f.paths[0] != "POST /v1/responses" {
		t.Errorf("path = %q", f.paths[0])
	}
}

func TestToolCallRoundTrip(t *testing.T) {
	f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w,
			`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add_block","arguments":"","status":"in_progress"}}`,
			`{"type":"response.function_call_arguments.delta","sequence_number":2,"item_id":"fc_1","output_index":0,"delta":"{\"kind\":"}`,
			`{"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"fc_1","output_index":0,"delta":"\"api\"}"}`,
			`{"type":"response.function_call_arguments.done","sequence_number":4,"item_id":"fc_1","output_index":0,"arguments":"{\"kind\":\"api\"}"}`,
			`{"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add_block","arguments":"{\"kind\":\"api\"}","status":"completed"}}`,
			completed(`"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add_block","arguments":"{\"kind\":\"api\"}","status":"completed"}],`),
		)
	})
	p := newProvider(t, srv.URL)

	var frags []llm.ToolCallDelta
	res, err := p.Turn(context.Background(), llm.Request{
		Model: "gpt-test",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Text: "add an api"},
			{Role: llm.RoleAssistant, Text: "ok", ToolCalls: []llm.ToolCall{{ID: "call_0", Name: "list", Args: json.RawMessage(`{}`)}}},
			{Role: llm.RoleTool, ToolCallID: "call_0", Text: "[]"},
		},
		Tools: []llm.Tool{{
			Name:        "add_block",
			Description: "adds a block",
			Schema:      json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string"}},"required":["kind"]}`),
		}},
		ToolChoice: llm.ToolChoice{Mode: llm.ToolChoiceTool, Name: "add_block"},
	}, func(d llm.Delta) {
		if d.ToolCall != nil {
			frags = append(frags, *d.ToolCall)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != llm.StopToolCalls || len(res.ToolCalls) != 1 {
		t.Fatalf("result = %+v", res)
	}
	tc := res.ToolCalls[0]
	if tc.ID != "call_1" || tc.Name != "add_block" || string(tc.Args) != `{"kind":"api"}` {
		t.Fatalf("tool call = %+v (%s)", tc, tc.Args)
	}
	var args string
	for _, fr := range frags {
		args += fr.Args
	}
	if args != `{"kind":"api"}` || frags[0].ID != "call_1" || frags[0].Name != "add_block" {
		t.Fatalf("fragments = %+v", frags)
	}

	b := f.body(0)
	in := b["input"].([]any)
	var types []string
	for _, it := range in {
		m := it.(map[string]any)
		if ty, ok := m["type"].(string); ok {
			types = append(types, ty)
		} else {
			types = append(types, "message:"+m["role"].(string))
		}
	}
	if got := strings.Join(types, ","); got != "message:user,message:assistant,function_call,function_call_output" {
		t.Fatalf("input item order = %s", got)
	}
	call := in[2].(map[string]any)
	if call["call_id"] != "call_0" || call["name"] != "list" || call["arguments"] != "{}" {
		t.Errorf("function_call item = %v", call)
	}
	out := in[3].(map[string]any)
	if out["call_id"] != "call_0" || out["output"] != "[]" {
		t.Errorf("function_call_output item = %v", out)
	}
	tools := b["tools"].([]any)
	tool := tools[0].(map[string]any)
	if tool["type"] != "function" || tool["name"] != "add_block" || tool["description"] != "adds a block" {
		t.Errorf("tool = %v", tool)
	}
	if params := tool["parameters"].(map[string]any); params["type"] != "object" {
		t.Errorf("parameters = %v", params)
	}
	choice := b["tool_choice"].(map[string]any)
	if choice["type"] != "function" || choice["name"] != "add_block" {
		t.Errorf("tool_choice = %v", choice)
	}
}

func TestFailsWithoutResponseCompleted(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w,
			`{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","status":"in_progress"}}`,
			`{"type":"response.output_text.delta","sequence_number":1,"item_id":"m","output_index":0,"content_index":0,"delta":"partial"}`,
		)
	})
	p := newProvider(t, srv.URL)
	res, err := p.Turn(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: llm.RoleUser, Text: "hi"}}}, nil)
	if !errors.Is(err, llm.ErrIncomplete) || res != nil {
		t.Fatalf("res = %+v, err = %v; want nil and ErrIncomplete", res, err)
	}
}

func TestIncompleteEventIsAnError(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"type":"response.incomplete","sequence_number":1,"response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`)
	})
	_, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, nil)
	if !errors.Is(err, llm.ErrIncomplete) || !strings.Contains(err.Error(), "max_output_tokens") {
		t.Fatalf("err = %v", err)
	}
}

// Issue #126: a failure event with no code and no message read
// "llm: response did not complete: :". It now reads as a sentence a person can
// act on, with the provider's reason when it gives one.
func TestEmptyFailureReadsAsASentence(t *testing.T) {
	cases := []struct{ name, event, want string }{
		{"failed without error", `{"type":"response.failed","sequence_number":1,"response":{"id":"r","status":"failed"}}`,
			"The model's response did not complete. Send the prompt again."},
		{"failed with empty error", `{"type":"response.failed","sequence_number":1,"response":{"id":"r","status":"failed","error":{"code":"","message":""}}}`,
			"The model's response did not complete. Send the prompt again."},
		{"error event without fields", `{"type":"error","sequence_number":1}`,
			"The model's response did not complete. Send the prompt again."},
		{"incomplete without reason", `{"type":"response.incomplete","sequence_number":1,"response":{"id":"r","status":"incomplete"}}`,
			"The model's response did not complete. Send the prompt again."},
		{"incomplete with reason", `{"type":"response.incomplete","sequence_number":1,"response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`,
			"The model's response did not complete (max_output_tokens). Send the prompt again."},
		{"failed with message only", `{"type":"response.failed","sequence_number":1,"response":{"id":"r","status":"failed","error":{"message":"The server had an error."}}}`,
			"The model's response did not complete (The server had an error.). Send the prompt again."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) { sse(w, c.event) })
			_, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, nil)
			if !errors.Is(err, llm.ErrIncomplete) {
				t.Fatalf("err = %v, want ErrIncomplete", err)
			}
			if strings.Contains(err.Error(), ": :") || strings.HasSuffix(err.Error(), ": ") {
				t.Fatalf("err = %q", err)
			}
			if got := llm.IncompleteMessage(err); got != c.want {
				t.Fatalf("message = %q, want %q", got, c.want)
			}
		})
	}
}

func TestUsageLimitFromHTTP429(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("x-request-id", "req_abc")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"You hit your plan limit.","type":"usage_limit","code":"subscription_sharing_usage_limit_exceeded","param":null}}`))
	})
	p := newProvider(t, srv.URL)
	_, err := p.Turn(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: llm.RoleUser, Text: "hi"}}}, nil)
	if !errors.Is(err, llm.ErrUsageLimit) {
		t.Fatalf("err = %v, want ErrUsageLimit", err)
	}
	var ul *llm.UsageLimitError
	if !errors.As(err, &ul) || ul.Code != "subscription_sharing_usage_limit_exceeded" || ul.RequestID != "req_abc" || !strings.Contains(ul.Message, "plan limit") {
		t.Fatalf("usage limit error = %+v", ul)
	}
}

func TestUsageLimitFromFailedEvent(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"type":"response.failed","sequence_number":1,"response":{"id":"r","status":"failed","error":{"code":"subscription_sharing_usage_limit_exceeded","message":"limit"}}}`)
	})
	_, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, nil)
	if !errors.Is(err, llm.ErrUsageLimit) {
		t.Fatalf("err = %v, want ErrUsageLimit", err)
	}
}

func TestOrdinaryRateLimitIsNotUsageLimit(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"slow down","type":"requests","code":"rate_limit_exceeded"}}`))
	})
	_, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, nil)
	var api *llm.APIError
	if errors.Is(err, llm.ErrUsageLimit) || !errors.As(err, &api) || api.Status != 429 || api.Code != "rate_limit_exceeded" {
		t.Fatalf("err = %v", err)
	}
}

func TestDetailBodyBeforeStreamOpens(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"detail":"region not permitted"}`))
	})
	_, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, nil)
	var api *llm.APIError
	if !errors.As(err, &api) || api.Status != 403 || !strings.Contains(api.Message, "region not permitted") {
		t.Fatalf("err = %v", err)
	}
}

// M12: the key never shows up in error text, logs, or formatted configs, even
// when the server echoes it back.
func TestKeyNeverLeaks(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"error":{"message":"Incorrect API key provided: %s.","type":"invalid_request_error","code":"invalid_api_key"}}`, testKey)
	})
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg := openai.Config{HTTPClient: fixtureClient(t, srv.URL, nil), APIKey: llm.Secret(testKey), Logger: log}
	p, err := openai.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, turnErr := p.Turn(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: llm.RoleUser, Text: "hi"}}}, nil)
	if turnErr == nil {
		t.Fatal("expected error")
	}
	log.Info("config", "cfg", cfg, "provider", p)

	outputs := map[string]string{
		"turn error": turnErr.Error(),
		"turn %+v":   fmt.Sprintf("%+v %#v", turnErr, turnErr),
		"logs":       logs.String(),
		"config %v":  fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg),
		"config ptr": fmt.Sprintf("%v %+v %#v", &cfg, &cfg, &cfg),
		"provider":   fmt.Sprintf("%v %+v %#v", p, p, p),
	}
	for name, out := range outputs {
		if strings.Contains(out, testKey) || strings.Contains(out, "0123456789abcdef") {
			t.Errorf("%s leaks the key: %s", name, out)
		}
	}
	if logs.Len() == 0 {
		t.Error("expected some debug logging to check")
	}
}

func TestNewNeedsAPIKey(t *testing.T) {
	if _, err := openai.New(openai.Config{}); err == nil {
		t.Fatal("accepted empty key")
	}
}

func TestCapabilitiesGateParameters(t *testing.T) {
	p := newProvider(t, "http://unused.invalid")
	caps := p.Capabilities()
	if !caps.Temperature || !caps.MaxOutputTokens || !caps.Tools || caps.PriorResponseIDs {
		t.Fatalf("api-key capabilities = %+v", caps)
	}

	f, srv := newFake(t, textStream)
	narrow := llm.Capabilities{Tools: true}
	p = newProvider(t, srv.URL, func(c *openai.Config) { c.Capabilities = &narrow })
	temp := 0.9
	_, err := p.Turn(context.Background(), llm.Request{
		Model: "m", Temperature: &temp, MaxOutputTokens: 50,
		Messages: []llm.Message{{Role: llm.RoleUser, Text: "x"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := f.body(0)
	for _, k := range []string{"temperature", "max_output_tokens", "previous_response_id"} {
		if _, ok := b[k]; ok {
			t.Errorf("%s was sent although the capability is off", k)
		}
	}
	if b["store"] != false || b["stream"] != true {
		t.Errorf("store/stream = %v / %v", b["store"], b["stream"])
	}
}

func TestGuardBlocksBeforeNetwork(t *testing.T) {
	f, srv := newFake(t, textStream)
	p := llm.Guarded(newProvider(t, srv.URL), llm.NewGuard("db-password-123"))
	_, err := p.Turn(context.Background(), llm.Request{
		Model:    "m",
		Messages: []llm.Message{{Role: llm.RoleUser, Text: "connect with db-password-123"}},
	}, nil)
	if !errors.Is(err, llm.ErrSecretInRequest) {
		t.Fatalf("err = %v", err)
	}
	if n := f.requests(); n != 0 {
		t.Fatalf("server saw %d requests, want 0", n)
	}
}

func TestContextCancelStopsTurn(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newProvider(t, srv.URL).Turn(ctx, llm.Request{Model: "m"}, nil)
	if err == nil {
		t.Fatal("want an error")
	}
}
