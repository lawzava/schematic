package chromemodel

import (
	"encoding/json"
	"strings"
	"testing"
)

// M3.3: the timeline shows why the in-app LLM made a change.
func TestTimelineEntriesCarryTheRationale(t *testing.T) {
	var timeline Timeline
	timeline.Open(true)
	event := []byte(`{"seq":4,"changeId":"c1","actor":{"type":"llm","id":"gpt-5","session":"tab-1"},"rationale":"Customers need tables.","createdAt":"2026-11-02T10:00:00Z",
		"ops":[{"id":9,"type":"node.add","target":"n1","args":{"slug":"data"}},{"id":10,"type":"node.setIntent","target":"n1"}]}`)
	entries, err := timeline.Event(event)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Rationale != "Customers need tables." || entries[1].Rationale != "Customers need tables." {
		t.Fatalf("entries = %+v", entries)
	}
	var page Page
	if err := json.Unmarshal([]byte(`{"items":[{"id":3,"type":"node.configure","actor":{"type":"llm"},"rationale":"Run at 02:00."}],"next":3,"more":false}`), &page); err != nil {
		t.Fatal(err)
	}
	if page.Items[0].Rationale != "Run at 02:00." {
		t.Errorf("page entry = %+v", page.Items[0])
	}
}

func TestLLMActorLabelNamesTheModel(t *testing.T) {
	if got := ActorLabel(Actor{Type: "llm", ID: "gpt-5", Session: "tab-1"}, "tab-1"); got != "llm · gpt-5" {
		t.Errorf("label = %q", got)
	}
	if got := ActorLabel(Actor{Type: "llm", ID: strings.Repeat("m", 80)}, ""); len([]rune(got)) > 40 {
		t.Errorf("long model name is not shortened: %q", got)
	}
}

func TestPromptControlsAreExported(t *testing.T) {
	sel := ControlSelector()
	for _, want := range []string{"#sc-prompt-input", "#sc-prompt-send", "#sc-prompt-result button", ".sc-overlay.open input", ".sc-overlay.open select"} {
		if !strings.Contains(sel, want) {
			t.Errorf("selector lacks %s: %s", want, sel)
		}
	}
}
