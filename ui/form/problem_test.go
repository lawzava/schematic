package form

import (
	"strings"
	"testing"
)

func TestScheduleProblem(t *testing.T) {
	for _, spec := range []string{"", "0 23 * * *", "*/5 8-18 * JAN,MAR MON-FRI", "@every 30s", " @daily ", "0 9 * * ?", "@hourly"} {
		if got := ScheduleProblem(spec); got != "" {
			t.Errorf("%q: %s", spec, got)
		}
	}
	for _, spec := range []string{"0 29 * * *", "61 9 * * *", "0 0 0 * * *", "TZ=UTC", "TZ=UTC 0 9 * * *", "*/0 * * * *", "@sometimes"} {
		if got := ScheduleProblem(spec); !strings.Contains(got, "0 9 * * *") || !strings.Contains(got, "0-23") {
			t.Errorf("%q: expected hour bounds and example, got %q", spec, got)
		}
	}
}

func TestNetworkFailureNeedsManualRecovery(t *testing.T) {
	p := ParseProblem(0, nil)
	if !strings.Contains(p.Message, "not confirmed") || !strings.Contains(p.Message, "Reconnect") {
		t.Errorf("lost reply is ambiguous: %q", p.Message)
	}
	if !p.HoldDraft(4, 4, false) || !ParseProblem(503, nil).HoldDraft(4, 4, false) ||
		p.HoldDraft(4, 5, false) || p.HoldDraft(4, 4, true) ||
		ParseProblem(400, nil).HoldDraft(4, 4, false) {
		t.Error("hold only the latest unconfirmed edit, never replace newer typing or queued edits")
	}
}

func TestParseProblem(t *testing.T) {
	cases := []struct {
		status int
		body   string
		code   string
		inMsg  string
	}{
		{409, `{"error":"model: conflict","code":"conflict","baseRevision":3,"head":5,"fields":["n/A/intent"]}`, "conflict", "changed"},
		{422, `{"error":"model: llm change rejected","code":"proposal","fields":[{"ownerId":"A","path":"/x","source":"user"}]}`, "proposal", "pinned"},
		{400, `{"error":"model: invalid: operation 0 (node.rename): model: invalid: slug \"A b\" must match ^[a-z]","code":"invalid"}`, "invalid", "lug"},
		{404, `{"error":"model: not found: node X","code":"not_found"}`, "not_found", "no longer exists"},
		{500, `oops`, "", "500"},
		{0, ``, "", "network"},
	}
	for i, c := range cases {
		p := ParseProblem(c.status, []byte(c.body))
		if p.Code != c.code {
			t.Errorf("%d: code = %q", i, p.Code)
		}
		if !strings.Contains(p.Message, c.inMsg) {
			t.Errorf("%d: message %q lacks %q", i, p.Message, c.inMsg)
		}
	}
	// The wire prefix "model: invalid: " is noise to a person.
	p := ParseProblem(400, []byte(`{"error":"model: invalid: slug is bad","code":"invalid"}`))
	if p.Message != "Slug is bad" {
		t.Errorf("message = %q", p.Message)
	}
	if !ParseProblem(409, []byte(`{"code":"conflict"}`)).Stale() {
		t.Error("conflict should be stale")
	}
	if ParseProblem(400, []byte(`{"code":"invalid"}`)).Stale() {
		t.Error("invalid is not stale")
	}
}

// Issue #126 minor: the API's error keeps the node or edge ID and the field
// pointer for agents that parse them; a person reads the message alone,
// which names the blocks by name.
func TestReasonDropsIDAndPointer(t *testing.T) {
	for in, want := range map[string]string{
		`model: invalid: node 01M7H4NNHCCR1309SDE8PQYFNG /target: Step "load" calls block "shop".`:                                                                       `Step "load" calls block "shop".`,
		`model: invalid: edge 01M7H4NNHCCR1309SDE8PQYFNG /tables/0: Table "x" does not exist in the destination data block.`:                                             `Table "x" does not exist in the destination data block.`,
		`model: invalid: operation 0 (node.configure): model: invalid: /tables/0/columns/4/default: Column "age": the default must be a number, for example 0, or NULL.`: `Column "age": the default must be a number, for example 0, or NULL.`,
		"model: invalid: node 01M7H4NNHCCR1309SDE8PQYFNG /tables/0/name: Table name \"a\" is used.\n/tables/1/name: Table name \"b\" is used.":                           "Table name \"a\" is used.\nTable name \"b\" is used.",
		`model: invalid: node 01M7H4NNHCCR1309SDE8PQYFNG Parent block "x" does not exist.`:                                                                               `Parent block "x" does not exist.`,
		`model: invalid: /orders/{id} matches /orders/{x} already.`:                                                                                                      `/orders/{id} matches /orders/{x} already.`,
		`model: invalid: node is a word here`: `node is a word here`,
	} {
		if got := Reason(in); got != want {
			t.Errorf("Reason(%q) = %q, want %q", in, got, want)
		}
	}
}
