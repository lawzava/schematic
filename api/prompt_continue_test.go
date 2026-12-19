package api

import (
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/fake"
)

// Issue #116 (a): after a run stops at the turn limit, the session's next
// prompt carries the earlier request, so "continue" can finish it. A run that
// finishes clears it.
func TestContinueSeesTheUnfinishedRequest(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	if code, body, raw := e.prompt("store customers and orders"); code != 200 {
		t.Fatalf("store: %d %s", code, raw)
	} else if out := body["outcome"].(map[string]any); out["stop"] != "done" {
		t.Fatalf("store outcome = %s", raw)
	}
	code, body, raw := e.prompt("demo: turn limit")
	if code != 200 || body["outcome"].(map[string]any)["stop"] != "max_turns" {
		t.Fatalf("turn limit: %d %s", code, raw)
	}
	code, body, raw = e.prompt("continue")
	if code != 200 {
		t.Fatalf("continue: %d %s", code, raw)
	}
	out := body["outcome"].(map[string]any)
	if out["stop"] != "done" || len(out["applied"].([]any)) != 3 {
		t.Fatalf("continue outcome = %s", raw)
	}
	reqs := e.prov.Requests()
	first := firstUserText(reqs, "continue")
	if !strings.Contains(first, `"demo: turn limit"`) || !strings.Contains(first, "turn limit was reached") {
		t.Errorf("continue did not carry the earlier request:\n%s", first)
	}
	// The continue run finished: the next prompt carries nothing.
	if code, _, raw := e.prompt("sign in"); code != 200 {
		t.Fatalf("sign in: %d %s", code, raw)
	}
	if text := firstUserText(e.prov.Requests(), "sign in"); strings.Contains(text, "Earlier request") {
		t.Errorf("a finished run is still carried:\n%s", text)
	}
}

// firstUserText returns the first user message of the last request whose
// prompt is prompt.
func firstUserText(reqs []llm.Request, prompt string) string {
	for i := len(reqs) - 1; i >= 0; i-- {
		if m := fake.Prompt(reqs[i]); strings.HasSuffix(m, "Request: "+prompt) {
			return m
		}
	}
	return ""
}
