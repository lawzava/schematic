package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/openai"
	"github.com/lawzava/schematic/model"
)

// The prompt endpoints (M3.3). A person types a request; the edit-time loop
// (package llm/edit) turns it into validated operations attributed to the
// in-app LLM, in the person's session. Progress is broadcast on the project's
// event stream as ephemeral "prompt" events, so every open tab sees it.

const (
	// promptTimeout bounds one run, the provider calls included.
	promptTimeout = 5 * time.Minute
	// maxProposals bounds the proposals kept per project; the oldest go first.
	maxProposals  = 50
	maxSelection  = 100
	maxPromptBody = 256 << 10
)

// llmRuntime is the state of the prompt loop: the operator model, the proposals
// waiting for a person, and which projects have a run in flight. Proposals live
// in memory; a restart drops them (the llm_call log and the op log are the
// durable record).
type llmRuntime struct {
	provider llm.Provider
	model    string
	budget   *callBudget

	mu        sync.Mutex
	running   map[string]bool
	proposals map[string][]*storedProposal
	// unfinished holds, per project and session, the last request that
	// stopped before it finished, for the next prompt (issue #116).
	unfinished *continuations
}

type storedProposal struct {
	edit.Proposal
	Session string
	// claimed is set while a person's accept or dismiss is resolving it.
	claimed bool
}

func newLLMRuntime(c *LLMConfig) *llmRuntime {
	limit := c.DailyCalls
	if limit == 0 {
		limit = 100
	}
	budget := &callBudget{path: c.BudgetPath, limit: max(0, limit), now: time.Now}
	provider := c.Fake
	if provider == nil && c.APIKey != "" {
		p, err := openai.New(openai.Config{APIKey: c.APIKey, HTTPClient: &http.Client{Transport: c.Transport}, BeforeRequest: budget.reserve})
		if err == nil {
			provider = operatorProvider{p}
		}
	}
	return &llmRuntime{
		provider: provider, model: operatorModel(c), budget: budget,
		running: map[string]bool{}, proposals: map[string][]*storedProposal{},
		unfinished: newContinuations(time.Now),
	}
}

// previous returns the session's unfinished request, if any.
func (r *llmRuntime) previous(project, session string) *edit.Previous {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.unfinished.get(project, session)
}

// finished records how a run ended. A run that stopped early is kept; when
// it followed another unfinished request, both prompts are kept, so a second
// "continue" still names the original request. Any other end clears it.
func (r *llmRuntime) finished(project, session, prompt string, prev *edit.Previous, out *edit.Outcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if out == nil || !out.Stop.Unfinished() {
		r.unfinished.drop(project, session)
		return
	}
	p := edit.Previous{Prompt: prompt, Stop: out.Stop}
	if prev != nil {
		p.Prompt, p.Applied = truncateRunes(prev.Prompt+"\nThen: "+prompt, edit.MaxPromptBytes/4), append([]string(nil), prev.Applied...)
	}
	for _, a := range out.Applied {
		p.Applied = append(p.Applied, a.Summary)
	}
	if len(p.Applied) > maxUnfinishedApplied {
		p.Applied = p.Applied[len(p.Applied)-maxUnfinishedApplied:]
	}
	r.unfinished.put(project, session, p)
}

// maxUnfinishedApplied bounds the change summaries kept for "continue".
const maxUnfinishedApplied = 200

func (r *llmRuntime) begin(project string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running[project] {
		return false
	}
	r.running[project] = true
	return true
}

func (r *llmRuntime) end(project string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.running, project)
}

func (r *llmRuntime) add(project, session string, p edit.Proposal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := append(r.proposals[project], &storedProposal{Proposal: p, Session: session})
	if len(list) > maxProposals {
		list = list[len(list)-maxProposals:]
	}
	r.proposals[project] = list
}

func (r *llmRuntime) list(project string) []storedProposal {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]storedProposal, 0, len(r.proposals[project]))
	for _, p := range r.proposals[project] {
		out = append(out, *p)
	}
	return out
}

func (r *llmRuntime) get(project, id string) (storedProposal, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.proposals[project] {
		if p.ID == id {
			return *p, true
		}
	}
	return storedProposal{}, false
}

// claim takes a proposal for resolving. Only one accept or dismiss gets it: the
// others find it claimed or gone. Release it when applying fails.
func (r *llmRuntime) claim(project, id string) (storedProposal, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.proposals[project] {
		if p.ID == id {
			if p.claimed {
				return storedProposal{}, false
			}
			p.claimed = true
			return *p, true
		}
	}
	return storedProposal{}, false
}

func (r *llmRuntime) release(project, id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.proposals[project] {
		if p.ID == id {
			p.claimed = false
		}
	}
}

func (r *llmRuntime) remove(project, id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.proposals[project]
	for i, p := range list {
		if p.ID == id {
			r.proposals[project] = append(list[:i:i], list[i+1:]...)
			return true
		}
	}
	return false
}

// proposalView is a proposal as the UI shows it.
type proposalView struct {
	ID        string           `json:"id"`
	Tool      string           `json:"tool"`
	Summary   string           `json:"summary"`
	Rationale string           `json:"rationale"`
	CreatedAt string           `json:"createdAt"`
	Session   string           `json:"session"`
	Fields    []edit.FieldView `json:"fields"`
}

// proposalView describes a proposal against the model as it is now. The view
// lists only the fields whose proposed value differs from the current one;
// changes reports whether any does, so a proposal that would change nothing is
// not offered.
func (s *server) proposalView(ctx context.Context, project string, p storedProposal) (v proposalView, changes bool) {
	v = proposalView{ID: p.ID, Tool: p.Tool, Summary: p.Summary, Rationale: p.Rationale, CreatedAt: p.CreatedAt, Session: p.Session, Fields: []edit.FieldView{}}
	snap, err := s.cfg.Model.Snapshot(ctx, project)
	if err != nil {
		s.log.Error("proposal fields", "err", err)
		return v, true
	}
	// Judged on the configs the store would write: the registry's defaults
	// filled in, as the store does before it compares (M3).
	var norm model.Validator
	if s.cfg.Registry != nil {
		norm = kinds.NewValidator(s.cfg.Registry)
	}
	v.Fields, changes = edit.ProposalViewNormalized(snap, p.Proposal, norm)
	return v, changes
}

// promptResponse is the outcome of a run as the UI gets it.
type promptResponse struct {
	RunID     string         `json:"runId"`
	Text      string         `json:"text"`
	Stop      edit.Stop      `json:"stop"`
	Turns     int            `json:"turns"`
	Applied   []edit.Applied `json:"applied"`
	Proposals []proposalView `json:"proposals"`
	Errors    []string       `json:"errors"`
	Usage     edit.Usage     `json:"usage"`
}

func (s *server) outcomeView(ctx context.Context, project, session string, out *edit.Outcome) *promptResponse {
	if out == nil {
		return nil
	}
	r := &promptResponse{RunID: out.RunID, Text: out.Text, Stop: out.Stop, Turns: out.Turns, Applied: out.Applied,
		Errors: out.Errors, Usage: out.Usage, Proposals: []proposalView{}}
	for _, p := range out.Proposals {
		if v, changes := s.proposalView(ctx, project, storedProposal{Proposal: p, Session: session}); changes {
			r.Proposals = append(r.Proposals, v)
		}
	}
	if r.Applied == nil {
		r.Applied = []edit.Applied{}
	}
	if r.Errors == nil {
		r.Errors = []string{}
	}
	return r
}

// promptEvent is the data of a "prompt" event.
type promptEvent struct {
	RunID      string        `json:"runId,omitempty"`
	Session    string        `json:"session,omitempty"`
	Type       string        `json:"type"`
	Turn       int           `json:"turn,omitempty"`
	Text       string        `json:"text,omitempty"`
	Prompt     string        `json:"prompt,omitempty"`
	Applied    *edit.Applied `json:"applied,omitempty"`
	Proposal   *proposalView `json:"proposal,omitempty"`
	Stop       edit.Stop     `json:"stop,omitempty"`
	Message    string        `json:"message,omitempty"`
	ID         string        `json:"id,omitempty"`
	Resolution string        `json:"resolution,omitempty"`
	Errors     []string      `json:"errors,omitempty"`
}

func (s *server) broadcastPrompt(project string, ev promptEvent) {
	b, err := json.Marshal(ev)
	if err != nil {
		s.log.Error("prompt event", "err", err)
		return
	}
	s.cfg.Live.Broadcast(project, "prompt", b)
}

// promptHost lets the loop write through the event-publishing writer and read
// the bounded model view that read_model serves to agents.
type promptHost struct {
	s       *server
	project string
}

func (h promptHost) Snapshot(ctx context.Context, project string) (*model.Snapshot, error) {
	return h.s.cfg.Model.Snapshot(ctx, project)
}

func (h promptHost) Apply(ctx context.Context, ch model.Change) (model.Result, error) {
	a, err := h.s.cfg.Live.Apply(ctx, ch)
	return a.Result, err
}

func (h promptHost) NewID() (string, error) { return h.s.cfg.Model.NewID() }

func (h promptHost) LogCall(ctx context.Context, c model.LLMCall) error {
	_, err := h.s.cfg.Model.AddLLMCall(ctx, c)
	return err
}

type outlineEntry struct {
	ID          string `json:"id"`
	Parent      string `json:"parent,omitempty"`
	Kind        string `json:"kind"`
	Slug        string `json:"slug"`
	DisplayName string `json:"displayName,omitempty"`
}

type pinnedField struct {
	Path   string       `json:"path"`
	Source model.Source `json:"source"`
}

// maxOutline bounds the block list that heads the prompt context.
const maxOutline = 400

// Context builds the model JSON of the prompt: an outline of every block, and
// the blocks themselves with their edges and notes, bounded like read_model
// (the selected blocks in full when there is a selection). Fields a person or
// an agent set are listed per block as "pinned".
func (h promptHost) Context(ctx context.Context, project string, selection []string) (json.RawMessage, error) {
	mcp := &mcpAPI{cfg: MCPConfig{Model: h.s.cfg.Model, Live: h.s.cfg.Live, Registry: h.s.cfg.Registry, DefaultProject: project}, log: h.s.log}
	view, err := mcp.readModel(ctx, project, mcpInput{Blocks: selection})
	if err != nil {
		return nil, err
	}
	snap, err := h.s.cfg.Model.Snapshot(ctx, project)
	if err != nil {
		return nil, err
	}
	out := struct {
		Revision  int64                    `json:"revision"`
		Outline   []outlineEntry           `json:"outline"`
		Blocks    []model.Node             `json:"blocks"`
		Edges     []model.Edge             `json:"edges"`
		Notes     map[string][]noteView    `json:"notes,omitempty"`
		Pinned    map[string][]pinnedField `json:"pinned,omitempty"`
		Truncated string                   `json:"truncated,omitempty"`
	}{Revision: view.Revision, Outline: []outlineEntry{}, Blocks: view.Nodes, Edges: view.Edges, Notes: view.Notes, Pinned: map[string][]pinnedField{}}
	for i, n := range snap.Nodes {
		if i == maxOutline {
			out.Truncated = "The outline lists the first " + "400" + " blocks only."
			break
		}
		out.Outline = append(out.Outline, outlineEntry{n.ID, n.ParentID, n.Kind, n.Slug, n.DisplayName})
	}
	if view.Truncated && out.Truncated == "" {
		out.Truncated = "The model is larger than shown: the outline lists every block, but only some are given in full. Ask the person to select the blocks that matter."
	}
	for _, n := range view.Nodes {
		rows, err := h.s.cfg.Model.FieldSources(ctx, n.ID)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.Source == model.SourceUser || r.Source == model.SourceAgent {
				out.Pinned[n.ID] = append(out.Pinned[n.ID], pinnedField{r.Path, r.Source})
			}
		}
	}
	return json.Marshal(out)
}

func (s *server) postPrompt(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	var req struct {
		Actor     model.Actor `json:"actor"`
		Text      string      `json:"text"`
		Selection []string    `json:"selection"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPromptBody)).Decode(&req); err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", "invalid request", nil)
		return
	}
	if !userActorOr400(w, req.Actor) {
		return
	}
	text := strings.TrimSpace(req.Text)
	switch {
	case text == "":
		writeCoded(w, http.StatusBadRequest, "invalid", "the prompt is empty", nil)
		return
	case len(text) > edit.MaxPromptBytes:
		writeCoded(w, http.StatusBadRequest, "invalid", "the prompt is too long", nil)
		return
	case len(req.Selection) > maxSelection:
		writeCoded(w, http.StatusBadRequest, "invalid", "too many blocks are selected", nil)
		return
	}
	snap, err := s.cfg.Model.Snapshot(r.Context(), p.ID)
	if err != nil {
		s.writeModelError(w, err)
		return
	}
	known := map[string]bool{}
	for _, n := range snap.Nodes {
		known[n.ID] = true
	}
	for _, id := range req.Selection {
		if !known[id] {
			writeCoded(w, http.StatusBadRequest, "invalid", "the selection names a block that does not exist: "+id, nil)
			return
		}
	}
	if s.llm.provider == nil {
		writeCoded(w, http.StatusConflict, "llm_not_configured", "Prompts are unavailable. You can still edit the canvas manually.", nil)
		return
	}
	secrets, guard, err := s.promptSecrets(r.Context(), p.ID)
	if err != nil {
		writeCoded(w, http.StatusServiceUnavailable, "provider_error", "Prompts are temporarily unavailable.", nil)
		return
	}
	if gerr := guard.Check(llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Text: text}}}); gerr != nil {
		s.writeLLMError(w, gerr, nil)
		return
	}
	if !s.llm.begin(p.ID) {
		writeCoded(w, http.StatusConflict, "prompt_running", "another prompt is still running on this project", nil)
		return
	}
	defer s.llm.end(p.ID)

	session := req.Actor.Session
	// The run outlives the request: its changes are real once applied, and
	// other tabs follow it on the event stream.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), promptTimeout)
	defer cancel()
	runner := &edit.Runner{
		Provider: llm.Guarded(s.llm.provider, guard), Model: s.llm.model,
		Guard: guard, Secrets: secrets,
		Registry: s.cfg.Registry, Host: promptHost{s: s, project: p.ID},
	}
	runner.Emit = func(e edit.Event) {
		ev := promptEvent{RunID: e.RunID, Session: session, Type: e.Type, Turn: e.Turn, Text: e.Text, Applied: e.Applied, Stop: e.Stop, Errors: e.Errors}
		switch e.Type {
		case edit.EventStart:
			ev.Prompt = truncateRunes(text, 200)
		case edit.EventProposal:
			v, changes := s.proposalView(ctx, p.ID, storedProposal{Proposal: *e.Proposal, Session: session})
			if !changes {
				return // it would change nothing: not offered
			}
			s.llm.add(p.ID, session, *e.Proposal)
			ev.Proposal = &v
		}
		s.broadcastPrompt(p.ID, ev)
	}
	prev := s.llm.previous(p.ID, session)
	out, err := runner.Run(ctx, edit.Request{Project: p.ID, Prompt: text, Selection: req.Selection, Session: session, Previous: prev})
	if err == nil {
		s.llm.finished(p.ID, session, text, prev, out)
	}
	if err != nil {
		ev := promptEvent{RunID: runner.RunID(), Session: session, Type: "error", Message: promptErrorMessage(err)}
		if errors.Is(err, llm.ErrUsageLimit) || errors.Is(err, errDailyLimit) {
			ev.Type = "paused"
		}
		s.broadcastPrompt(p.ID, ev)
		s.writeLLMError(w, err, s.outcomeView(ctx, p.ID, session, out))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"outcome": s.outcomeView(ctx, p.ID, session, out)})
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func promptErrorMessage(err error) string {
	switch {
	case errors.Is(err, errDailyLimit):
		return "This workspace has used its daily prompt allowance. It resets at midnight UTC."
	case errors.Is(err, llm.ErrUsageLimit):
		return "The model's usage limit was reached. Try again later."
	case errors.Is(err, llm.ErrSecretInRequest):
		return "The request contains a secret value. Remove it and try again."
	case errors.Is(err, openai.ErrInputLimit):
		return "The prompt and canvas context are too large. Select fewer blocks or shorten the prompt."
	case errors.Is(err, llm.ErrIncomplete):
		return llm.IncompleteMessage(llm.ErrIncomplete)
	case errors.Is(err, llm.ErrUnsupported):
		return "This model does not support the request."
	default:
		return "The model request failed. Try again later."
	}
}

func (s *server) writeLLMError(w http.ResponseWriter, err error, out *promptResponse) {
	extra := map[string]any{}
	if out != nil {
		extra["outcome"] = out
	}
	msg := promptErrorMessage(err)
	switch {
	case errors.Is(err, errDailyLimit), errors.Is(err, llm.ErrUsageLimit):
		writeCoded(w, http.StatusTooManyRequests, "usage_limit", msg, extra)
	case errors.Is(err, llm.ErrSecretInRequest):
		writeCoded(w, http.StatusUnprocessableEntity, "secret_in_prompt", msg, extra)
	case errors.Is(err, openai.ErrInputLimit):
		writeCoded(w, http.StatusRequestEntityTooLarge, "input_limit", msg, extra)
	case errors.Is(err, llm.ErrUnsupported):
		writeCoded(w, http.StatusUnprocessableEntity, "llm_unsupported", msg, extra)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeCoded(w, http.StatusGatewayTimeout, "timeout", "The request timed out or was cancelled.", extra)
	case errors.Is(err, errProvider), errors.Is(err, llm.ErrIncomplete):
		writeCoded(w, http.StatusBadGateway, "provider_error", msg, extra)
	default:
		s.writeModelError(w, err)
	}
}

func (s *server) getProposals(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	views := []proposalView{}
	for _, sp := range s.llm.list(p.ID) {
		if v, changes := s.proposalView(r.Context(), p.ID, sp); changes {
			views = append(views, v)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": views})
}

// actorBody reads {"actor": ...} and checks it is a user with a session.
func actorBody(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	var req struct {
		Actor model.Actor `json:"actor"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", "invalid request", nil)
		return model.Actor{}, false
	}
	return req.Actor, userActorOr400(w, req.Actor)
}

// acceptProposal applies a proposal as the person who accepts it (design
// section 5, rule 2): the same operations, attributed to the user, at the
// revision the proposal was made against.
func (s *server) acceptProposal(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	actor, ok := actorBody(w, r)
	if !ok {
		return
	}
	// Claim first: one accept or dismiss resolves a proposal, the rest are told
	// it is taken. The claim is released when applying fails.
	sp, claimed := s.llm.claim(p.ID, r.PathValue("id"))
	if !claimed {
		writeResolved(w)
		return
	}
	// The change keeps the revision the proposal was made against, so a field
	// edited since then is a conflict, not silently overwritten.
	ch := sp.Change.AsActor(actor, "accept-"+sp.ID)
	ch.ProjectID = p.ID
	res, err := s.cfg.Live.Apply(r.Context(), ch)
	var conflict *model.ConflictError
	switch {
	case err == nil:
	case errors.As(err, &conflict):
		s.llm.release(p.ID, sp.ID)
		extra := map[string]any{"conflicts": conflict.Fields, "fields": []edit.FieldView{}}
		if snap, serr := s.cfg.Model.Snapshot(r.Context(), p.ID); serr == nil {
			extra["fields"] = edit.ProposalFields(snap, sp.Proposal)
		}
		writeCoded(w, http.StatusConflict, "stale_proposal",
			"A field this proposal changes was edited after it was made. Review the current value, then dismiss the proposal or ask again.", extra)
		return
	case errors.Is(err, model.ErrInvalid), errors.Is(err, model.ErrNotFound), errors.Is(err, model.ErrDuplicate):
		s.llm.release(p.ID, sp.ID)
		writeCoded(w, http.StatusConflict, "stale_proposal", "The proposal no longer applies: "+err.Error(), nil)
		return
	default:
		s.llm.release(p.ID, sp.ID)
		s.writeModelError(w, err)
		return
	}
	s.llm.remove(p.ID, sp.ID)
	s.broadcastPrompt(p.ID, promptEvent{Type: "proposal_resolved", ID: sp.ID, Resolution: "accepted", Session: actor.Session})
	out := map[string]any{"changeId": res.ChangeID, "revision": res.Revision, "replayed": res.Replayed, "ids": res.IDs}
	if res.Seq > 0 {
		out["seq"] = res.Seq
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) dismissProposal(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectOr404(w, r)
	if !ok {
		return
	}
	actor, ok := actorBody(w, r)
	if !ok {
		return
	}
	sp, claimed := s.llm.claim(p.ID, r.PathValue("id"))
	if !claimed {
		writeResolved(w)
		return
	}
	s.llm.remove(p.ID, sp.ID)
	s.broadcastPrompt(p.ID, promptEvent{Type: "proposal_resolved", ID: sp.ID, Resolution: "dismissed", Session: actor.Session})
	writeJSON(w, http.StatusOK, map[string]any{"dismissed": true})
}

// writeResolved answers an accept or dismiss that lost: the proposal is being
// resolved by another request, or it is gone.
func writeResolved(w http.ResponseWriter) {
	writeCoded(w, http.StatusConflict, "proposal_resolved", "That proposal was already accepted or dismissed.", nil)
}
