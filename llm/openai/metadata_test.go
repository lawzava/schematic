package openai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/openai"
)

// assertClean fails if the key appears in any rendering of err or in logs.
func assertClean(t *testing.T, key string, err error, logs string) {
	t.Helper()
	var ul *llm.UsageLimitError
	var api *llm.APIError
	renderings := []string{err.Error(), fmt.Sprintf("%v|%+v|%#v|%s|%q", err, err, err, err, err), logs}
	if errors.As(err, &api) {
		j, _ := json.Marshal(api)
		renderings = append(renderings, string(j), fmt.Sprintf("%+v %#v", *api, *api),
			api.Code, api.Type, api.Param, api.Message, api.RequestID)
	}
	if errors.As(err, &ul) {
		j, _ := json.Marshal(ul)
		renderings = append(renderings, string(j), fmt.Sprintf("%+v %#v", *ul, *ul),
			ul.Code, ul.Message, ul.RequestID)
	}
	for _, r := range renderings {
		if strings.Contains(r, key) {
			t.Errorf("key leaks: %s", r)
		}
	}
}

func TestErrorMetadataIsRedacted(t *testing.T) {
	cases := map[string]struct {
		status    int
		body      string
		usageLim  bool
		wantInErr string
	}{
		"api error":   {400, `{"error":{"message":"m KEY","type":"t_KEY","code":"c_KEY","param":"p_KEY"}}`, false, ""},
		"usage limit": {429, `{"error":{"message":"limit KEY","type":"usage","code":"subscription_sharing_usage_limit_exceeded"}}`, true, "limit"},
		"detail":      {403, `{"detail":"denied KEY"}`, false, "denied"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			body := strings.ReplaceAll(tc.body, "KEY", testKey)
			_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("x-request-id", "req_"+testKey)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(body))
			})
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			p := newProvider(t, srv.URL, func(c *openai.Config) { c.Logger = log })
			_, err := p.Turn(context.Background(), llm.Request{Model: "m"}, nil)
			if err == nil {
				t.Fatal("want error")
			}
			if errors.Is(err, llm.ErrUsageLimit) != tc.usageLim {
				t.Fatalf("usage limit = %v, err %v", !tc.usageLim, err)
			}
			assertClean(t, testKey, err, logs.String())
			if tc.wantInErr != "" && !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("error lost its message: %v", err)
			}
		})
	}
}

func TestStreamedErrorMetadataIsRedacted(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, fmt.Sprintf(`{"type":"response.failed","sequence_number":1,"response":{"id":"r","status":"failed","error":{"code":"code_%s","message":"msg %s"}}}`, testKey, testKey))
	})
	_, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, nil)
	if err == nil {
		t.Fatal("want error")
	}
	assertClean(t, testKey, err, "")
}

func TestIncompleteReasonIsRedacted(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, fmt.Sprintf(`{"type":"response.incomplete","sequence_number":1,"response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"why_%s"}}}`, testKey))
	})
	_, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, nil)
	if err == nil {
		t.Fatal("want error")
	}
	assertClean(t, testKey, err, "")
}

// A truncated tool call must never come back as an executable call.
func TestTruncatedToolCallIsNotReturned(t *testing.T) {
	t.Run("incomplete event after a finished call item", func(t *testing.T) {
		_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
			sse(w,
				`{"type":"response.output_item.done","sequence_number":1,"output_index":0,"item":{"type":"function_call","id":"fc","call_id":"c","name":"f","arguments":"{\"a\":","status":"incomplete"}}`,
				`{"type":"response.incomplete","sequence_number":2,"response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`,
			)
		})
		res, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, nil)
		if !errors.Is(err, llm.ErrIncomplete) || res != nil {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
	})
	t.Run("completed response holding an incomplete call", func(t *testing.T) {
		_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
			sse(w, completed(`"output":[{"type":"function_call","id":"fc","call_id":"c","name":"f","arguments":"{\"a\":","status":"incomplete"}],`))
		})
		res, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, nil)
		if !errors.Is(err, llm.ErrIncomplete) || res != nil {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
	})
	t.Run("call item done as incomplete before completed", func(t *testing.T) {
		_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
			sse(w,
				`{"type":"response.output_item.done","sequence_number":1,"output_index":0,"item":{"type":"function_call","id":"fc","call_id":"c","name":"f","arguments":"{\"a\":","status":"incomplete"}}`,
				completed(`"output":[],`),
			)
		})
		res, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, nil)
		if !errors.Is(err, llm.ErrIncomplete) || res != nil {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
	})
}
