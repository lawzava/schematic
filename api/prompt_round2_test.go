package api

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// logicWithPinnedRetries makes a logic block whose retries a person set to v.
func (e *pEnv) logicWithPinnedRetries(v int) string {
	e.t.Helper()
	id := e.userChange(model.NodeAdd{Kind: "logic", Slug: "report"}).IDs[0]
	e.userChange(model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"retries":` + itoa(v) + `}`)})
	return id
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

type proposalList struct {
	Proposals []struct {
		ID     string `json:"id"`
		Fields []struct {
			Path     string          `json:"path"`
			Current  json.RawMessage `json:"current"`
			Proposed json.RawMessage `json:"proposed"`
		} `json:"fields"`
	} `json:"proposals"`
}

func (e *pEnv) proposals() proposalList {
	e.t.Helper()
	_, _, raw := e.do("GET", e.purl("/proposals"), "")
	var l proposalList
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		e.t.Fatalf("proposals: %v: %s", err, raw)
	}
	return l
}

// Codex finding 2: Accept keeps the revision the proposal was made against, so
// a field edited since then is not silently overwritten.
func TestAcceptRefusesAStaleProposalAndShowsTheCurrentValue(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	id := e.logicWithPinnedRetries(3)
	if code, _, raw := e.prompt("fail fast"); code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	l := e.proposals()
	if len(l.Proposals) != 1 {
		t.Fatalf("proposals = %+v", l)
	}
	pid := l.Proposals[0].ID
	// An edit to another block does not make it stale.
	e.userChange(model.NodeAdd{Kind: "users", Slug: "users"})
	// The person sets retries to 7 after the proposal was shown.
	e.userChange(model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"retries":7}`)})

	code, body, raw := e.do("POST", e.purl("/proposals/"+pid+"/accept"), `{"actor":`+sessionActor+`}`)
	if code != 409 || body["code"] != "stale_proposal" {
		t.Fatalf("accept of a stale proposal: %d %s", code, raw)
	}
	if !strings.Contains(string(e.nodeBySlug("report").Config), `"retries":7`) {
		t.Fatalf("the later edit was overwritten: %s", e.nodeBySlug("report").Config)
	}
	fields, _ := body["fields"].([]any)
	if len(fields) != 1 {
		t.Fatalf("answer lacks the current values: %s", raw)
	}
	f := fields[0].(map[string]any)
	if f["path"] != "/retries" || f["current"] != float64(7) || f["proposed"] != float64(1) {
		t.Errorf("field = %v", f)
	}
	// It stays listed, now showing the current value, and can be dismissed.
	l = e.proposals()
	if len(l.Proposals) != 1 || string(l.Proposals[0].Fields[0].Current) != "7" {
		t.Fatalf("proposals = %+v", l)
	}
	if code, _, raw := e.do("POST", e.purl("/proposals/"+pid+"/dismiss"), `{"actor":`+sessionActor+`}`); code != 200 {
		t.Fatalf("dismiss: %d %s", code, raw)
	}
}

func TestAcceptStillWorksWhenOnlyOtherFieldsChanged(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	e.logicWithPinnedRetries(3)
	e.prompt("fail fast")
	pid := e.proposals().Proposals[0].ID
	e.userChange(model.NodeAdd{Kind: "users", Slug: "users"})
	if code, _, raw := e.do("POST", e.purl("/proposals/"+pid+"/accept"), `{"actor":`+sessionActor+`}`); code != 200 {
		t.Fatalf("accept: %d %s", code, raw)
	}
	if !strings.Contains(string(e.nodeBySlug("report").Config), `"retries":1`) {
		t.Errorf("config = %s", e.nodeBySlug("report").Config)
	}
}

// Codex finding 3: accept and dismiss claim the proposal first, so a proposal
// is resolved once. Run with -race.
func TestConcurrentAcceptAndDismissResolveAProposalOnce(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	id := e.logicWithPinnedRetries(5)
	for round := 0; round < 12; round++ {
		if round > 0 {
			e.userChange(model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"retries":` + itoa(5+round) + `}`)})
		}
		e.prompt("fail fast")
		l := e.proposals()
		if len(l.Proposals) != 1 {
			t.Fatalf("round %d: proposals = %+v", round, l)
		}
		pid := l.Proposals[0].ID
		verbs := []string{"accept", "dismiss", "accept", "dismiss", "accept"}
		codes := make([]int, len(verbs))
		bodies := make([]string, len(verbs))
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, v := range verbs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				codes[i], _, bodies[i] = e.do("POST", e.purl("/proposals/"+pid+"/"+v), `{"actor":`+sessionActor+`}`)
			}()
		}
		close(start)
		wg.Wait()
		wins := 0
		winner := ""
		for i, c := range codes {
			switch c {
			case 200:
				wins++
				winner = verbs[i]
			case 409:
			default:
				t.Fatalf("round %d: %s answered %d %s", round, verbs[i], c, bodies[i])
			}
		}
		if wins != 1 {
			t.Fatalf("round %d: %d resolutions succeeded (%v), want exactly 1", round, wins, codes)
		}
		var cfg struct {
			Retries int `json:"retries"`
		}
		if err := json.Unmarshal(e.nodeBySlug("report").Config, &cfg); err != nil {
			t.Fatal(err)
		}
		retries1 := cfg.Retries == 1
		if winner == "accept" != retries1 {
			t.Fatalf("round %d: winner %s but retries==1 is %v", round, winner, retries1)
		}
		if n := len(e.proposals().Proposals); n != 0 {
			t.Fatalf("round %d: %d proposals left", round, n)
		}
	}
}

// A claim is released when applying fails, so the person can retry or dismiss.
func TestFailedAcceptReleasesTheClaim(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	id := e.logicWithPinnedRetries(3)
	e.prompt("fail fast")
	pid := e.proposals().Proposals[0].ID
	e.userChange(model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"retries":7}`)})
	for i := 0; i < 2; i++ {
		if code, body, raw := e.do("POST", e.purl("/proposals/"+pid+"/accept"), `{"actor":`+sessionActor+`}`); code != 409 || body["code"] != "stale_proposal" {
			t.Fatalf("attempt %d: %d %s (a failed accept must leave the proposal claimable)", i, code, raw)
		}
	}
	if code, _, raw := e.do("POST", e.purl("/proposals/"+pid+"/dismiss"), `{"actor":`+sessionActor+`}`); code != 200 {
		t.Fatalf("dismiss after failed accepts: %d %s", code, raw)
	}
	if code, body, _ := e.do("POST", e.purl("/proposals/"+pid+"/dismiss"), `{"actor":`+sessionActor+`}`); code != 409 || body["code"] != "proposal_resolved" {
		t.Errorf("second dismiss: %d %v", code, body)
	}
}

// Codex finding 8: a proposal that changes nothing is not offered.
func TestProposalWhoseFieldsAlreadyHoldTheValueIsDropped(t *testing.T) {
	e := newPEnv(t, withFake(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 { // retries only: nothing else for the operation to change
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("c", "configure_block", map[string]any{
				"block": "report", "rationale": "One retry.", "patch": json.RawMessage(`{"retries":1}`)})}}, nil
		}
		return &llm.Result{Text: "ok"}, nil
	}))
	e.logicWithPinnedRetries(1)
	code, body, raw := e.prompt("fail fast")
	if code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	if props, _ := body["outcome"].(map[string]any)["proposals"].([]any); len(props) != 0 {
		t.Errorf("outcome proposals = %v", props)
	}
	if n := len(e.proposals().Proposals); n != 0 {
		t.Errorf("listed proposals = %d, want 0", n)
	}
}

// Codex finding 1 over HTTP: a model echoing a operator key leaks it nowhere.
func TestModelEchoingAnOperatorKeyLeaksItNowhere(t *testing.T) {
	key := "sk-echo-" + "QWERTY123456ZXCV"
	script := func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{Text: "pad pad pad pad pad " + key + " pad",
				ToolCalls: []llm.ToolCall{fake.Call("n", "add_note", map[string]any{"block": "users", "body": "key " + key, "rationale": "context"})}}, nil
		}
		return &llm.Result{Text: "done " + key}, nil
	}
	e := newPEnv(t, withFake(script), withKey(key))
	id := e.userChange(model.NodeAdd{Kind: "users", Slug: "users"}).IDs[0]
	code, _, raw := e.prompt("leave a note")
	if code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	if strings.Contains(raw, key) {
		t.Error("the answer holds the key")
	}
	if notes, _ := e.store.Notes(context.Background(), id); len(notes) != 0 {
		t.Errorf("notes = %+v: a tool call with the key was applied", notes)
	}
	if strings.Contains(e.everything(), key) {
		t.Error("the key reached the snapshot, timeline, llm_call rows or logs")
	}
	recs, _ := e.store.Timeline(context.Background(), e.project, 0, 100)
	for _, r := range recs {
		if strings.Contains(string(r.Payload), key) {
			t.Errorf("op %d payload holds the key", r.ID)
		}
	}
}

// Codex finding 4 over HTTP: the failed call has its own row.
func TestUsageLimitCallHasALogRow(t *testing.T) {
	e := newPEnv(t, withFake(func(llm.Request) (*llm.Result, error) {
		return nil, llm.NewUsageLimitError("insufficient_quota", "limit", "r")
	}))
	if code, _, _ := e.prompt("sign in"); code != 429 {
		t.Fatalf("status %d", code)
	}
	calls, _ := e.store.LLMCalls(context.Background(), 5)
	if len(calls) != 1 || calls[0].TokensIn != 0 || !strings.Contains(calls[0].Response, "usage limit") {
		t.Errorf("llm_call rows = %+v", calls)
	}
}
