package api

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/llm/fake"
)

// Codex round 2, finding 2 over HTTP: the person's pinned retries already hold
// the proposed value, but the same operation also changes the default timeout.
// The proposal stays, listing the timeout only.
func TestProposalStaysWhenOnlyAnUnpinnedFieldWouldChange(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	e.logicWithPinnedRetries(1) // the demo proposes retries 1 and timeoutSeconds 10
	code, body, raw := e.prompt("fail fast")
	if code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	if props, _ := body["outcome"].(map[string]any)["proposals"].([]any); len(props) != 1 {
		t.Fatalf("outcome proposals = %v", props)
	}
	l := e.proposals()
	if len(l.Proposals) != 1 || len(l.Proposals[0].Fields) != 1 || l.Proposals[0].Fields[0].Path != "/timeoutSeconds" ||
		string(l.Proposals[0].Fields[0].Current) != "30" || string(l.Proposals[0].Fields[0].Proposed) != "10" {
		t.Fatalf("proposals = %+v, want one field /timeoutSeconds 30 -> 10", l)
	}
	// Accepting applies the whole operation, the timeout change included.
	if code, _, raw := e.do("POST", e.purl("/proposals/"+l.Proposals[0].ID+"/accept"), `{"actor":`+sessionActor+`}`); code != 200 {
		t.Fatalf("accept: %d %s", code, raw)
	}
	var cfg struct {
		Timeout int `json:"timeoutSeconds"`
	}
	if err := json.Unmarshal(e.nodeBySlug("report").Config, &cfg); err != nil || cfg.Timeout != 10 {
		t.Errorf("config = %s (%v)", e.nodeBySlug("report").Config, err)
	}
}
