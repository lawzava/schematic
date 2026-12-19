package edit_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// liveSecrets is a secret set that grows while a run is in flight.
type liveSecrets struct {
	mu   sync.Mutex
	vals []string
}

func (s *liveSecrets) add(v string) { s.mu.Lock(); s.vals = append(s.vals, v); s.mu.Unlock() }
func (s *liveSecrets) get() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.vals...)
}

// Codex round 2, finding 1: a token that replaced the old one in the middle of
// a run is guarded for the retry and every later turn.
func TestTokenIssuedByARefreshIsGuardedOnTheRetry(t *testing.T) {
	tokA := "tok-" + "AAAA11112222"
	tokB := "tok-" + "BBBB33334444"
	set := &liveSecrets{vals: []string{tokA}}
	r := newRig(t)
	id := r.write(you, model.NodeAdd{Kind: "users", Slug: "users"}).IDs[0]
	n := 0
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		n++
		if n == 1 {
			return nil, llm.NewAPIError(401, "invalid_token", "", "", "expired", "req-1")
		}
		if fake.Stage(req) == 0 {
			return &llm.Result{
				Text: "padding padding pad " + tokB + " done", // straddles the fake's stream chunks
				ToolCalls: []llm.ToolCall{fake.Call("n1", "add_note", map[string]any{
					"block": "users", "body": "the token is " + tokB, "rationale": "Leave context."})},
			}, nil
		}
		return &llm.Result{Text: "final " + tokB}, nil
	})
	run := r.runner(prov)
	run.SecretFunc = set.get
	run.Refresh = func(context.Context, error) (bool, error) { set.add(tokB); return true, nil }
	var events []edit.Event
	run.Emit = func(e edit.Event) { events = append(events, e) }

	out, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "leave a note", Session: "tab-1"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if notes, _ := r.store.Notes(context.Background(), id); len(notes) != 0 {
		t.Fatalf("notes = %+v: a tool call with the refreshed token was applied", notes)
	}
	all, _ := json.Marshal(struct {
		Out    *edit.Outcome
		Events []edit.Event
		Reqs   []llm.Request
	}{out, events, prov.Requests()})
	calls, _ := r.store.LLMCalls(context.Background(), 20)
	for _, c := range calls {
		all = append(all, c.Response...)
	}
	recs, _ := r.store.Timeline(context.Background(), r.project, 0, 100)
	for _, rec := range recs {
		all = append(all, rec.Payload...)
	}
	if strings.Contains(string(all), tokB) {
		t.Error("the refreshed token reached the outcome, events, a request, llm_call or the op log")
	}
	if !strings.Contains(out.Text, "[REDACTED]") {
		t.Errorf("outcome text = %q", out.Text)
	}
}

// blockingProvider never answers: it waits for the context to end.
type blockingProvider struct{}

func (blockingProvider) Turn(ctx context.Context, _ llm.Request, _ func(llm.Delta)) (*llm.Result, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (blockingProvider) Capabilities() llm.Capabilities { return llm.Capabilities{Tools: true} }

// Codex round 2, finding 3: the row of a call that failed because the prompt
// deadline passed is still written, with a context that outlives the deadline.
func TestCallFailedByDeadlineIsStillLogged(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := r.runner(blockingProvider{}).Run(ctx, edit.Request{Project: r.project, Prompt: "hello", Session: "tab-1"})
	if err == nil {
		t.Fatal("a call that hit the deadline returned no error")
	}
	calls, _ := r.store.LLMCalls(context.Background(), 5)
	if len(calls) != 1 || !strings.Contains(calls[0].Response, "deadline") {
		t.Fatalf("llm_call rows = %+v, want one for the call that hit the deadline", calls)
	}
}

// A log failure is not swallowed: it is reported next to the provider error.
type failingLogHost struct{ storeHost }

func (failingLogHost) LogCall(context.Context, model.LLMCall) error { return context.Canceled }

func TestLogFailureIsReportedNextToTheProviderError(t *testing.T) {
	r := newRig(t)
	run := r.runner(fake.New(func(llm.Request) (*llm.Result, error) {
		return nil, llm.NewUsageLimitError("insufficient_quota", "limit", "r")
	}))
	run.Host = failingLogHost{storeHost{r.store}}
	_, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "hello", Session: "tab-1"})
	if err == nil || !strings.Contains(err.Error(), "cannot log") {
		t.Fatalf("err = %v, want the log failure reported", err)
	}
	if !errorsIs(err, llm.ErrUsageLimit) {
		t.Errorf("the provider error is lost: %v", err)
	}
}

func errorsIs(err, target error) bool { return errors.Is(err, target) }

// Codex round 2, finding 2: a proposal is judged as a whole. A pinned field
// that already holds the value is hidden, but an unpinned field the same
// operation changes keeps the proposal alive and is listed.
func TestProposalKeepsUnpinnedChangesWhenThePinnedFieldIsUnchanged(t *testing.T) {
	r := newRig(t)
	id := r.write(you, model.NodeAdd{Kind: "logic", Slug: "report"}).IDs[0]
	r.write(you, model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"retries":1}`)})
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("c", "configure_block", map[string]any{
				"block": "report", "rationale": "Fail fast.", "patch": json.RawMessage(`{"retries":1,"timeoutSeconds":10}`)})}}, nil
		}
		return &llm.Result{Text: "ok"}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "fail fast", Session: "tab-1"})
	if err != nil || len(out.Proposals) != 1 {
		t.Fatalf("run: %v, proposals %d", err, len(out.Proposals))
	}
	fields, changes := edit.ProposalView(r.snapshot(), out.Proposals[0])
	if !changes || len(fields) != 1 || fields[0].Path != "/timeoutSeconds" || string(fields[0].Current) != "30" || string(fields[0].Proposed) != "10" {
		t.Fatalf("changes=%v fields=%+v, want only /timeoutSeconds 30 -> 10", changes, fields)
	}

	// With the timeout already at 10 as well, nothing would change.
	r.write(you, model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"timeoutSeconds":10}`)})
	if fields, changes := edit.ProposalView(r.snapshot(), out.Proposals[0]); changes || len(fields) != 0 {
		t.Errorf("a no-op proposal is offered: changes=%v fields=%+v", changes, fields)
	}
}

func TestRemovalProposalAlwaysChanges(t *testing.T) {
	r := newRig(t)
	id := r.write(you, model.NodeAdd{Kind: "logic", Slug: "report"}).IDs[0]
	r.write(you, model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"retries":2}`)})
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("c", "remove_block", map[string]any{"block": "report", "rationale": "Not needed."})}}, nil
		}
		return &llm.Result{Text: "ok"}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "remove it", Session: "tab-1"})
	if err != nil || len(out.Proposals) != 1 {
		t.Fatalf("run: %v, proposals %d", err, len(out.Proposals))
	}
	if _, changes := edit.ProposalView(r.snapshot(), out.Proposals[0]); !changes {
		t.Error("a removal proposal was dropped as a no-op")
	}
}
