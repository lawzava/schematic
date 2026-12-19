package edit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// storeHost is the smallest Host: the loop writes straight into a model.Store.
type storeHost struct{ s *model.Store }

func (h storeHost) Snapshot(ctx context.Context, p string) (*model.Snapshot, error) {
	return h.s.Snapshot(ctx, p)
}
func (h storeHost) Context(ctx context.Context, p string, selection []string) (json.RawMessage, error) {
	snap, err := h.s.Snapshot(ctx, p)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"revision": snap.Revision, "nodes": snap.Nodes, "edges": snap.Edges, "selection": selection})
}
func (h storeHost) Apply(ctx context.Context, ch model.Change) (model.Result, error) {
	return h.s.Apply(ctx, ch)
}
func (h storeHost) NewID() (string, error) { return h.s.NewID() }
func (h storeHost) LogCall(ctx context.Context, c model.LLMCall) error {
	_, err := h.s.AddLLMCall(ctx, c)
	return err
}

type rig struct {
	t       *testing.T
	store   *model.Store
	project string
	reg     *kinds.Registry
	keys    int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	reg := kinds.New()
	s, err := model.Open(filepath.Join(t.TempDir(), "m.db"), model.WithValidator(kinds.NewValidator(reg)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	p, err := s.CreateProject(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, store: s, project: p.ID, reg: reg}
}

func (r *rig) runner(p llm.Provider) *edit.Runner {
	return &edit.Runner{Provider: p, Model: "fake-model", Registry: r.reg, Host: storeHost{r.store}}
}

// write applies ops as actor at the current head.
func (r *rig) write(actor model.Actor, ops ...model.Op) model.Result {
	r.t.Helper()
	snap, err := r.store.Snapshot(context.Background(), r.project)
	if err != nil {
		r.t.Fatal(err)
	}
	r.keys++
	res, err := r.store.Apply(context.Background(), model.Change{ProjectID: r.project, BaseRevision: snap.Revision,
		IdempotencyKey: fmt.Sprintf("setup-%d", r.keys), Actor: actor, Rationale: "setup", Ops: ops})
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func (r *rig) snapshot() *model.Snapshot {
	r.t.Helper()
	snap, err := r.store.Snapshot(context.Background(), r.project)
	if err != nil {
		r.t.Fatal(err)
	}
	return snap
}

func (r *rig) node(slug string) model.Node {
	r.t.Helper()
	for _, n := range r.snapshot().Nodes {
		if n.Slug == slug {
			return n
		}
	}
	r.t.Fatalf("no node %q", slug)
	return model.Node{}
}

func (r *rig) source(owner, path string) model.FieldSource {
	r.t.Helper()
	rows, err := r.store.FieldSources(context.Background(), owner)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, row := range rows {
		if row.Path == path {
			return row
		}
	}
	r.t.Fatalf("no field source %s%s in %+v", owner, path, rows)
	return model.FieldSource{}
}

var (
	you   = model.Actor{Type: model.ActorUser, ID: "founder", Session: "tab-1"}
	agent = model.Actor{Type: model.ActorAgent, ID: "claude", Session: "s-claude"}
)

// M3: an LLM tool call that targets a field the user set and a field an agent
// set becomes one proposal. Both fields keep their values. Accepting the
// proposal applies it as the user.
func TestM3ToolCallOnPinnedFieldsBecomesProposal(t *testing.T) {
	r := newRig(t)
	id := r.write(you, model.NodeAdd{Kind: "logic", Slug: "report"}).IDs[0]
	// You set retries; an agent from another session set the timeout.
	r.write(you, model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"retries":3}`)})
	r.write(agent, model.NodeConfigure{ID: id, Patch: json.RawMessage(`{"timeoutSeconds":60}`)})
	before := r.node("report")
	head := r.snapshot().Revision

	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("c1", "configure_block", map[string]any{
				"block": "report", "rationale": "Fail fast: one retry, a short timeout.",
				"patch": json.RawMessage(`{"retries":1,"timeoutSeconds":10}`),
			})}}, nil
		}
		return &llm.Result{Text: "I could not change those fields."}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "fail fast", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Applied) != 0 || len(out.Proposals) != 1 {
		t.Fatalf("applied %d, proposals %d; want 0 and 1 (errors %v)", len(out.Applied), len(out.Proposals), out.Errors)
	}
	p := out.Proposals[0]
	if p.Rationale != "Fail fast: one retry, a short timeout." || p.ID == "" || p.Summary == "" {
		t.Errorf("proposal = %+v", p)
	}
	if len(p.Fields) == 0 {
		t.Fatal("proposal names no pinned fields")
	}
	sources := map[model.Source]bool{}
	for _, f := range p.Fields {
		sources[f.Source] = true
	}
	if !sources[model.SourceUser] || !sources[model.SourceAgent] {
		t.Errorf("proposal fields %+v should cover a user field and an agent field", p.Fields)
	}
	views := edit.ProposalFields(r.snapshot(), p)
	seen := map[string][2]string{}
	for _, v := range views {
		seen[v.Path] = [2]string{string(v.Current), string(v.Proposed)}
	}
	if seen["/retries"] != [2]string{"3", "1"} || seen["/timeoutSeconds"] != [2]string{"60", "10"} {
		t.Errorf("field views = %+v", seen)
	}
	after := r.node("report")
	if string(after.Config) != string(before.Config) || r.snapshot().Revision != head {
		t.Errorf("the pinned fields changed: config %s -> %s, revision %d -> %d", before.Config, after.Config, head, r.snapshot().Revision)
	}
	// The model was told the change was not applied and must not be retried.
	last := prov.Requests()[1].Messages[len(prov.Requests()[1].Messages)-1]
	if last.Role != llm.RoleTool || !strings.Contains(last.Text, "proposal") {
		t.Errorf("tool result for the proposal = %+v", last)
	}

	// Accepting applies the same operations as the user.
	acc := p.Change.AsActor(you, "accept-1")
	acc.BaseRevision = r.snapshot().Revision
	if _, err := r.store.Apply(context.Background(), acc); err != nil {
		t.Fatalf("accept: %v", err)
	}
	for _, path := range []string{"/retries", "/timeoutSeconds"} {
		if got := r.source(id, path); got.Source != model.SourceUser {
			t.Errorf("accepted %s source = %q, want user", path, got.Source)
		}
	}
	if !strings.Contains(string(r.node("report").Config), `"retries":1`) {
		t.Errorf("accepted config = %s", r.node("report").Config)
	}
}

// The prompt "customers, orders, nightly report" becomes data, logic and
// schedule blocks, and every field the loop sets carries its rationale.
func TestPromptBuildsBlocksWithRationalePerField(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		var res *llm.Result
		switch fake.Stage(req) {
		case 0:
			res = &llm.Result{Text: "Adding storage and a nightly job.", ToolCalls: []llm.ToolCall{
				fake.Call("a", "add_block", map[string]any{"kind": "data", "slug": "data", "displayName": "Data",
					"rationale": "Customers and orders need tables.", "intent": "Stores customers and orders.",
					"config": json.RawMessage(`{"tables":[{"id":"t-customers","name":"customers","columns":[{"id":"c-cid","name":"id","type":"text","primary":true}]},{"id":"t-orders","name":"orders","columns":[{"id":"c-oid","name":"id","type":"text","primary":true}]}]}`)}),
				fake.Call("b", "add_block", map[string]any{"kind": "logic", "slug": "nightly-report", "displayName": "Nightly report",
					"rationale": "The report runs as a logic block."}),
			}}
		case 1:
			res = &llm.Result{ToolCalls: []llm.ToolCall{
				fake.Call("c", "add_block", map[string]any{"kind": "trigger.schedule", "parent": "nightly-report", "slug": "every-night",
					"rationale": "Run it at 02:00.", "config": json.RawMessage(`{"cron":"0 2 * * *"}`)}),
				fake.Call("d", "connect", map[string]any{"from": "nightly-report", "fromPort": "data-api", "to": "data", "toPort": "data-api",
					"rationale": "The report reads orders."}),
			}}
		default:
			res = &llm.Result{Text: "Done."}
		}
		res.Usage = fake.Usage(req, res)
		return res, nil
	})
	var events []edit.Event
	run := r.runner(prov)
	run.Emit = func(e edit.Event) { events = append(events, e) }
	out, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "customers, orders, nightly report", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Applied) != 4 || len(out.Proposals) != 0 || len(out.Errors) != 0 {
		t.Fatalf("applied %d proposals %d errors %v", len(out.Applied), len(out.Proposals), out.Errors)
	}
	snap := r.snapshot()
	kindsSeen := map[string]bool{}
	for _, n := range snap.Nodes {
		kindsSeen[n.Kind] = true
	}
	for _, k := range []string{"data", "logic", "trigger.schedule"} {
		if !kindsSeen[k] {
			t.Errorf("no %s node in %+v", k, snap.Nodes)
		}
	}
	if len(snap.Edges) != 1 {
		t.Errorf("edges = %d, want 1", len(snap.Edges))
	}
	data := r.node("data")
	if data.Intent != "Stores customers and orders." {
		t.Errorf("intent = %q", data.Intent)
	}
	// Every provenance row the loop wrote is an llm row with a rationale.
	for _, n := range snap.Nodes {
		rows, err := r.store.FieldSources(context.Background(), n.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Source == model.SourceLLM && row.Rationale == "" {
				t.Errorf("%s%s has source llm and no rationale", n.Slug, row.Path)
			}
		}
	}
	if got := r.source(data.ID, "/tables/~[t-customers]/name"); got.Source != model.SourceLLM || got.Rationale != "Customers and orders need tables." {
		t.Errorf("tables source = %+v", got)
	}
	trigger := r.node("every-night")
	if got := r.source(trigger.ID, "/cron"); got.Source != model.SourceLLM || got.Rationale != "Run it at 02:00." {
		t.Errorf("cron source = %+v", got)
	}
	// The timeline attributes every change to the in-app LLM in the user's session.
	recs, err := r.store.Timeline(context.Background(), r.project, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		if rec.Actor.Type != model.ActorLLM || rec.Actor.Session != "tab-1" || rec.Actor.ID != "fake-model" {
			t.Errorf("op %d actor = %+v, want llm/fake-model in session tab-1", rec.ID, rec.Actor)
		}
	}
	// One llm_call row per provider call, with token counts and the change IDs.
	calls, err := r.store.LLMCalls(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || len(prov.Requests()) != 3 {
		t.Fatalf("llm_call rows %d, provider calls %d; want 3 and 3", len(calls), len(prov.Requests()))
	}
	for i, c := range calls {
		if c.Model != "fake-model" || c.PromptHash == "" || c.TokensIn <= 0 || c.TokensOut <= 0 || c.Response == "" {
			t.Errorf("call %d = %+v", i, c)
		}
	}
	if n := len(strings.Split(calls[0].ChangeID, ",")); n != 2 {
		t.Errorf("first call change IDs = %q, want 2", calls[0].ChangeID)
	}
	if calls[2].ChangeID != "" {
		t.Errorf("final text-only call has change IDs %q", calls[2].ChangeID)
	}
	if calls[0].PromptHash == calls[1].PromptHash {
		t.Error("two different requests share a prompt hash")
	}
	if len(events) == 0 || events[len(events)-1].Type != edit.EventDone {
		t.Errorf("events do not end with done: %+v", events)
	}
}

func TestValidationErrorGoesBackToTheModelAndRecovers(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		switch fake.Stage(req) {
		case 0:
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", map[string]any{
				"kind": "data", "slug": "data", "rationale": "Storage.", "config": json.RawMessage(`{"tables":"oops"}`)})}}, nil
		case 1:
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("b", "add_block", map[string]any{
				"kind": "data", "slug": "data", "rationale": "Storage, fixed.", "config": json.RawMessage(`{"tables":[]}`)})}}, nil
		}
		return &llm.Result{Text: "ok"}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "add storage", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	reqs := prov.Requests()
	if len(reqs) != 3 {
		t.Fatalf("provider calls = %d, want 3", len(reqs))
	}
	fb := fake.ToolResults(reqs[1])
	if len(fb) != 1 || !fb[0].IsError || !strings.Contains(fb[0].Text, "tables") {
		t.Fatalf("validation feedback = %+v", fb)
	}
	if len(out.Applied) != 1 || len(out.Errors) != 0 || out.Stop != edit.StopDone {
		t.Errorf("outcome = %+v", out)
	}
	if r.node("data").Slug != "data" {
		t.Error("the corrected block is missing")
	}
}

func TestRepairTurnsAreBounded(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", map[string]any{
			"kind": "data", "slug": "data", "rationale": "Storage.", "config": json.RawMessage(`{"tables":"oops"}`)})}}, nil
	})
	run := r.runner(prov)
	run.MaxRepairTurns = 2
	out, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "add storage", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stop != edit.StopRepairLimit || len(out.Errors) == 0 {
		t.Errorf("outcome = %+v", out)
	}
	if n := len(prov.Requests()); n != 3 {
		t.Errorf("provider calls = %d, want 3 (the first try plus 2 repairs)", n)
	}
	if len(r.snapshot().Nodes) != 0 {
		t.Error("a rejected change left a node behind")
	}
}

func TestToolCallNeedsARationale(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", map[string]any{"kind": "data", "slug": "data"})}}, nil
		}
		return &llm.Result{Text: "stopping"}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.ToolResults(prov.Requests()[1])
	if len(fb) != 1 || !fb[0].IsError || !strings.Contains(fb[0].Text, "rationale") {
		t.Errorf("feedback = %+v", fb)
	}
	if len(out.Applied) != 0 || len(r.snapshot().Nodes) != 0 {
		t.Error("a change without a rationale was applied")
	}
}

func TestUnknownToolAndUnknownBlockAreToolErrors(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{
				fake.Call("a", "drop_database", map[string]any{"rationale": "x"}),
				fake.Call("b", "remove_block", map[string]any{"block": "ghost", "rationale": "x"}),
			}}, nil
		}
		return &llm.Result{Text: "ok"}, nil
	})
	if _, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"}); err != nil {
		t.Fatal(err)
	}
	fb := fake.ToolResults(prov.Requests()[1])
	if len(fb) != 2 || !fb[0].IsError || !fb[1].IsError || fb[0].ToolCallID != "a" || fb[1].ToolCallID != "b" {
		t.Errorf("feedback = %+v", fb)
	}
}

// A usage limit pauses the loop. Nothing falls back to another provider, and
// what was already applied stays applied.
func TestUsageLimitPausesTheLoop(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", map[string]any{"kind": "users", "slug": "users", "rationale": "Sign-in."})}}, nil
		}
		return nil, llm.NewUsageLimitError("insufficient_quota", "limit reached", "req-1")
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "add sign-in", Session: "tab-1"})
	if !errors.Is(err, llm.ErrUsageLimit) {
		t.Fatalf("err = %v, want ErrUsageLimit", err)
	}
	if out == nil || len(out.Applied) != 1 {
		t.Fatalf("outcome = %+v", out)
	}
	if n := len(prov.Requests()); n != 2 {
		t.Errorf("provider calls = %d, want 2", n)
	}
}

// M12 prompt side: a prompt that holds a secret value is refused before the
// provider is called, and nothing is logged for it.
func TestGuardRefusesSecretsBeforeTheCall(t *testing.T) {
	r := newRig(t)
	secret := "sk-test-" + "01234567" + "89abcdef"
	prov := fake.New(func(llm.Request) (*llm.Result, error) { return &llm.Result{Text: "hi"}, nil })
	run := r.runner(llm.Guarded(prov, llm.NewGuard(secret)))
	_, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "use the key " + secret + " for email", Session: "tab-1"})
	if !errors.Is(err, llm.ErrSecretInRequest) {
		t.Fatalf("err = %v, want ErrSecretInRequest", err)
	}
	if n := len(prov.Requests()); n != 0 {
		t.Errorf("the provider saw %d requests", n)
	}
	calls, _ := r.store.LLMCalls(context.Background(), 5)
	if len(calls) != 0 {
		t.Errorf("llm_call rows = %d", len(calls))
	}
}

func TestResponseIsRedactedBeforeItIsLogged(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(llm.Request) (*llm.Result, error) { return &llm.Result{Text: "the token is tok-ABCDEFGH1234"}, nil })
	run := r.runner(prov)
	run.Redact = func(s string) string { return llm.Redact(s, llm.Secret("tok-ABCDEFGH1234")) }
	if _, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "hello", Session: "tab-1"}); err != nil {
		t.Fatal(err)
	}
	calls, _ := r.store.LLMCalls(context.Background(), 5)
	if len(calls) != 1 || strings.Contains(calls[0].Response, "tok-ABCDEFGH1234") || !strings.Contains(calls[0].Response, "[REDACTED]") {
		t.Errorf("logged response = %+v", calls)
	}
}

func TestSelectionReachesThePrompt(t *testing.T) {
	r := newRig(t)
	id := r.write(you, model.NodeAdd{Kind: "users", Slug: "users"}).IDs[0]
	prov := fake.New(func(llm.Request) (*llm.Result, error) { return &llm.Result{Text: "ok"}, nil })
	if _, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "tighten this", Selection: []string{id}, Session: "tab-1"}); err != nil {
		t.Fatal(err)
	}
	req := prov.Requests()[0]
	if !strings.Contains(req.Messages[0].Text, id) || !strings.Contains(req.Messages[0].Text, "tighten this") {
		t.Errorf("user message lacks the selection or the request: %s", req.Messages[0].Text)
	}
	if !strings.Contains(req.System, "rationale") || !strings.Contains(req.System, "trigger.schedule") {
		t.Error("system prompt lacks the rules or the kinds catalog")
	}
	names := map[string]bool{}
	for _, tl := range req.Tools {
		names[tl.Name] = true
		var schema map[string]any
		if err := json.Unmarshal(tl.Schema, &schema); err != nil || schema["type"] != "object" {
			t.Errorf("tool %s schema = %s (%v)", tl.Name, tl.Schema, err)
		}
	}
	for _, n := range []string{"add_block", "configure_block", "rename_block", "remove_block", "set_intent", "connect", "configure_edge", "disconnect_edge", "add_note"} {
		if !names[n] {
			t.Errorf("tool %s is missing", n)
		}
	}
}

func TestEmptyPromptIsRejected(t *testing.T) {
	r := newRig(t)
	prov := fake.New(nil)
	if _, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "  ", Session: "tab-1"}); !errors.Is(err, model.ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
	if _, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x"}); !errors.Is(err, model.ErrInvalid) {
		t.Errorf("no session: err = %v, want ErrInvalid", err)
	}
}

func TestStreamingDeltasBecomeEvents(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(llm.Request) (*llm.Result, error) {
		return &llm.Result{Text: strings.Repeat("streaming words ", 20)}, nil
	})
	var mu sync.Mutex
	var text strings.Builder
	run := r.runner(prov)
	run.Emit = func(e edit.Event) {
		mu.Lock()
		defer mu.Unlock()
		if e.Type == edit.EventText {
			text.WriteString(e.Text)
		}
	}
	if _, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "hello", Session: "tab-1"}); err != nil {
		t.Fatal(err)
	}
	if got := text.String(); got != strings.Repeat("streaming words ", 20) {
		t.Errorf("streamed text = %q", got)
	}
}

// The dev server's fake model builds the same system as the story prompt.
func TestDemoScriptBuildsTheReportStory(t *testing.T) {
	r := newRig(t)
	out, err := r.runner(fake.New(fake.Demo)).Run(context.Background(), edit.Request{Project: r.project, Prompt: "customers, orders, nightly report", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Applied) != 4 || len(out.Errors) != 0 || out.Stop != edit.StopDone {
		t.Fatalf("outcome = %+v", out)
	}
	if got := len(r.snapshot().Nodes); got != 3 {
		t.Errorf("nodes = %d, want data, logic and schedule", got)
	}
}
