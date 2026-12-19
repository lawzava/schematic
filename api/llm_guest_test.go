package api

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestGuestAllowance(t *testing.T) {
	var limit, hits atomic.Int32
	e := newPEnv(t, func(_ *pEnv, c *LLMConfig) {
		c.APIKey = "fixture-operator-key"
		c.DailyCalls = 3
		c.WorkspaceLimit = func() int { return int(limit.Load()) }
		c.Transport = responsesTransport(func(*http.Request) (*http.Response, error) { hits.Add(1); return nil, errors.New("fixture") })
	})
	for _, tc := range []struct{ cap, hits, remaining int32 }{{0, 0, 0}, {2, 1, 1}, {1, 1, 0}, {0, 1, 0}, {9, 2, 1}} {
		limit.Store(tc.cap)
		e.prompt("hello")
		_, b, _ := e.do("GET", e.url("/api/llm/settings"), "")
		if hits.Load() != tc.hits || b["remaining"] != float64(tc.remaining) || b["limit"] != float64(min(3, tc.cap)) {
			t.Fatalf("cap %d: %v, hits %d", tc.cap, b, hits.Load())
		}
	}
}
