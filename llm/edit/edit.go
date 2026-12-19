// Package edit is the edit-time agent loop (decisions #1, #20, #36, #42). A
// prompt goes to an llm.Provider together with a bounded view of the model and
// the kind catalog; the model answers with function tool calls, each one a
// typed model operation with a short rationale. Every tool call becomes one
// model.Change attributed to the in-app LLM, validated and applied by the same
// layer as every other writer. A validation error goes back to the model for a
// few turns. A change that touches a field a person or an agent set is not
// applied: it comes back as a Proposal for a person to accept (design section
// 5, rule 2).
//
// The package imports model and kinds only. compile, reconcile and runtime
// never import it (decision #20, boundary_test.go): the LLM runs at edit time,
// and the reconciler never calls it.
package edit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/model"
)

// Defaults of Runner.
const (
	// DefaultMaxTurns bounds the provider calls of one prompt. With
	// apply_changes a large request needs about three turns (the batch, one
	// repair, the closing text). A model that still makes one call per turn
	// needed 12 turns for the tester-guide step 7 prompt (11 changes and the
	// closing text); 24 leaves room for repairs. DefaultMaxDuration is the
	// real bound: at the observed 4 to 7 s per turn, 24 turns fit in it.
	DefaultMaxTurns = 24
	// DefaultMaxRepairTurns bounds the turns that answer failed tool calls.
	DefaultMaxRepairTurns = 3
	// DefaultMaxDuration bounds the time of one run: no turn starts after it.
	// It stays below the server's 5 minute prompt timeout, so a turn that
	// starts just before it can still finish and the run ends with a clear
	// stop instead of a timeout error.
	DefaultMaxDuration = 3 * time.Minute
	// MaxPromptBytes is the longest prompt the loop accepts.
	MaxPromptBytes = 8 << 10
)

// Host is what the loop needs from the server. The server implements it over
// its event-publishing writer, so the loop's changes reach every open tab.
type Host interface {
	// Snapshot returns the semantic model at its head revision.
	Snapshot(ctx context.Context, project string) (*model.Snapshot, error)
	// Context returns the bounded model view that goes into the prompt as
	// JSON: the blocks (the selected ones in full), their edges and notes.
	Context(ctx context.Context, project string, selection []string) (json.RawMessage, error)
	// Apply applies a change. Errors keep their model identity: errors.Is
	// against model.ErrInvalid and friends, errors.As to *model.ProposalError.
	Apply(ctx context.Context, ch model.Change) (model.Result, error)
	// NewID returns a new ULID, for new blocks and proposals.
	NewID() (string, error)
	// LogCall appends a row to llm_call.
	LogCall(ctx context.Context, c model.LLMCall) error
}

// Runner runs prompts against one provider. Build a new Runner per prompt: the
// server sets Provider (guarded) and Model from the operator configuration.
type Runner struct {
	Provider llm.Provider
	// Model is the model ID sent with every request and recorded as the actor
	// ID of the changes.
	Model    string
	Registry *kinds.Registry
	Host     Host
	// MaxTurns and MaxRepairTurns default to the constants above.
	MaxTurns, MaxRepairTurns int
	// MaxDuration is the time budget of a run: no turn starts after it. It
	// defaults to DefaultMaxDuration.
	MaxDuration time.Duration
	// Now returns the current time; nil means time.Now. Tests set it.
	Now func() time.Time
	// Redact scrubs text before it is stored in llm_call. Nil keeps it as is.
	Redact func(string) string
	// Guard holds the stored secret values. Every tool call the model makes is
	// checked against it before it is applied.
	Guard *llm.Guard
	// Secrets are the same values, for redacting what leaves the server:
	// streamed text, the outcome text and what goes back to the model. When
	// Redact is nil it redacts with them.
	Secrets []llm.Secret
	// SecretFunc, when set, returns the secret values as they are now, and is
	// read whenever the loop checks a request or a tool call, redacts text or
	// holds back streamed text. It lets a credential that is replaced in the
	// middle of a run (a refreshed token) be guarded from then on. When set it
	// replaces Guard and Secrets.
	SecretFunc func() []string
	// Refresh, when set, is asked about every provider error. Returning true
	// makes the loop call the provider once more for the same turn, for a
	// credential that was refreshed. Both calls are logged.
	Refresh func(ctx context.Context, err error) (retry bool, rerr error)
	// Emit receives progress events, on the goroutine that calls Run. Nil
	// discards them.
	Emit func(Event)

	runID string
}

// Request is one prompt.
type Request struct {
	Project string
	Prompt  string
	// Selection lists block IDs the request is about. Empty means the whole
	// project.
	Selection []string
	// Session is the prompting person's session. The changes carry it, so the
	// timeline shows whose prompt they came from.
	Session string
	// Previous, when set, is the session's earlier request that stopped
	// before it finished.
	Previous *Previous
}

// Stop says why a run ended.
type Stop string

const (
	StopDone        Stop = "done"         // the model finished
	StopMaxTurns    Stop = "max_turns"    // the turn limit was reached
	StopRepairLimit Stop = "repair_limit" // failed tool calls were not fixed in time
	StopMaxTokens   Stop = "max_tokens"   // the output limit cut the answer
	StopRefusal     Stop = "refusal"      // the model declined
	StopTimeLimit   Stop = "time_limit"   // the run used its time budget
)

// Unfinished reports whether the run stopped before the model said it was
// done, so the request may be half applied.
func (s Stop) Unfinished() bool {
	switch s {
	case StopMaxTurns, StopTimeLimit, StopRepairLimit, StopMaxTokens:
		return true
	}
	return false
}

// reason is the stop as a phrase for the next prompt.
func (s Stop) reason() string {
	switch s {
	case StopMaxTurns:
		return "the turn limit was reached"
	case StopTimeLimit:
		return "the time limit was reached"
	case StopRepairLimit:
		return "some changes were not valid"
	case StopMaxTokens:
		return "the answer was cut off"
	}
	return string(s)
}

// Previous is an earlier request of the same session that stopped before it
// finished. The next prompt carries it, so "continue" can finish it.
type Previous struct {
	Prompt string
	Stop   Stop
	// Applied are the summaries of the changes it applied.
	Applied []string
}

// Applied is a change the loop applied.
type Applied struct {
	ChangeID  string   `json:"changeId"`
	Revision  int64    `json:"revision"`
	Tool      string   `json:"tool"`
	Summary   string   `json:"summary"`
	Rationale string   `json:"rationale"`
	IDs       []string `json:"ids,omitempty"`
}

// Proposal is a change the model wanted that touches fields a person or an
// agent set. Nothing was written. A person accepts it by applying Change as a
// user (Change.AsActor).
type Proposal struct {
	ID        string           `json:"id"`
	Tool      string           `json:"tool"`
	Summary   string           `json:"summary"`
	Rationale string           `json:"rationale"`
	Change    model.Change     `json:"change"`
	Fields    []model.FieldRef `json:"fields"`
	CreatedAt string           `json:"createdAt"`
}

// Outcome is what a run did. It is returned, partly filled, together with an
// error when the provider failed midway.
type Outcome struct {
	RunID     string     `json:"runId"`
	Text      string     `json:"text"`
	Stop      Stop       `json:"stop"`
	Turns     int        `json:"turns"`
	Applied   []Applied  `json:"applied"`
	Proposals []Proposal `json:"proposals"`
	// Errors lists the tool calls that failed and were not repaired, with
	// the reason, however the run ended. A failure counts as repaired when a
	// later turn has a call for the same intent (see intentKey) that worked;
	// a call that fails the same way turn after turn is listed once.
	Errors []string `json:"errors"`
	Usage  Usage    `json:"usage"`
	// Warnings are problems that did not stop the run, for example an llm_call
	// row that could not be written.
	Warnings []string `json:"warnings"`
}

// Usage is the token count of a whole run.
type Usage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
}

// Event types.
const (
	EventStart     = "start"      // the run began
	EventTurn      = "turn"       // a provider call began
	EventText      = "text"       // a piece of the model's streamed text
	EventTool      = "tool"       // the model started a tool call; Text is its name
	EventApplied   = "applied"    // a change was applied
	EventProposal  = "proposal"   // a change became a proposal
	EventToolError = "tool_error" // a tool call failed; the model sees the error
	EventDone      = "done"       // the run ended; Stop says why
)

// Event is one progress notice of a run.
type Event struct {
	RunID    string    `json:"runId,omitempty"`
	Type     string    `json:"type"`
	Turn     int       `json:"turn,omitempty"`
	Text     string    `json:"text,omitempty"`
	Applied  *Applied  `json:"applied,omitempty"`
	Proposal *Proposal `json:"proposal,omitempty"`
	Stop     Stop      `json:"stop,omitempty"`
	// Errors, on the done event, are the run's unrepaired tool errors
	// (Outcome.Errors), so every tab can show them.
	Errors []string `json:"errors,omitempty"`
}

func (r *Runner) emit(e Event) {
	if r.Emit != nil {
		e.RunID = r.runID
		r.Emit(e)
	}
}

// RunID is the ID of the run in progress or last run, empty before Run
// has started.
func (r *Runner) RunID() string { return r.runID }

// redact scrubs the stored secrets, then whatever Redact adds, out of text that
// leaves the server or is stored.
func (r *Runner) redact(s string) string {
	if secrets := r.secrets(); len(secrets) > 0 {
		s = llm.Redact(s, secrets...)
	}
	if r.Redact != nil {
		s = r.Redact(s)
	}
	return s
}

// secrets returns the secret values as they are now.
func (r *Runner) secrets() []llm.Secret {
	if r.SecretFunc == nil {
		return r.Secrets
	}
	vals := r.SecretFunc()
	out := make([]llm.Secret, len(vals))
	for i, v := range vals {
		out[i] = llm.Secret(v)
	}
	return out
}

// guard returns the guard for the secret values as they are now.
func (r *Runner) guard() *llm.Guard {
	if r.SecretFunc == nil {
		return r.Guard
	}
	return llm.NewGuard(r.SecretFunc()...)
}

// holdBack is how many runes of streamed text wait for the next fragment, so a
// secret split across two fragments is still redacted.
func (r *Runner) holdBack() int {
	n := 0
	for _, s := range r.secrets() {
		n = max(n, len([]rune(s.Reveal()))-1)
	}
	return n
}

// checkCall refuses a tool call whose id, name or arguments hold a secret.
func (r *Runner) checkCall(tc llm.ToolCall) error {
	return r.guard().Check(llm.Request{Messages: []llm.Message{{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{tc}}}})
}

// logContext is the context for writing a llm_call row: it outlives the
// prompt's deadline and cancellation, because the row of a call that failed
// by deadline is the one worth keeping, but it is bounded.
func logContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

// Run runs one prompt to its end. The error is nil when the model finished, or
// the loop gave up on repairs or turns (Outcome.Stop says which). A provider
// error is returned as is, for example one that matches llm.ErrUsageLimit or
// llm.ErrSecretInRequest; the Outcome holds what was applied before it.
func (r *Runner) Run(ctx context.Context, req Request) (*Outcome, error) {
	prompt := strings.TrimSpace(req.Prompt)
	switch {
	case r.Provider == nil || r.Host == nil || r.Registry == nil:
		return nil, errors.New("edit: runner needs a provider, host and registry")
	case req.Project == "":
		return nil, fmt.Errorf("%w: prompt needs a project", model.ErrInvalid)
	case req.Session == "":
		return nil, fmt.Errorf("%w: prompt needs a session", model.ErrInvalid)
	case prompt == "":
		return nil, fmt.Errorf("%w: the prompt is empty", model.ErrInvalid)
	case len(prompt) > MaxPromptBytes:
		return nil, fmt.Errorf("%w: the prompt is longer than %d bytes", model.ErrInvalid, MaxPromptBytes)
	}
	maxTurns, maxRepairs := r.MaxTurns, r.MaxRepairTurns
	if maxTurns <= 0 {
		maxTurns = DefaultMaxTurns
	}
	if maxRepairs <= 0 {
		maxRepairs = DefaultMaxRepairTurns
	}
	maxDuration, now := r.MaxDuration, r.Now
	if maxDuration <= 0 {
		maxDuration = DefaultMaxDuration
	}
	if now == nil {
		now = time.Now
	}
	started := now()
	runID, err := r.Host.NewID()
	if err != nil {
		return nil, err
	}
	r.runID = runID
	// After an unfinished request the context is the whole model: what is
	// missing may lie outside the current selection. The selection itself is
	// kept in the message, so a request about "this block" still works.
	contextSel := req.Selection
	if req.Previous != nil {
		contextSel = nil
	}
	modelJSON, err := r.Host.Context(ctx, req.Project, contextSel)
	if err != nil {
		return nil, err
	}
	run := &run{r: r, req: req, id: runID, out: &Outcome{RunID: runID, Stop: StopDone, Applied: []Applied{}, Proposals: []Proposal{}, Errors: []string{}, Warnings: []string{}}}
	tools := Tools(r.Registry)
	system := SystemPrompt(r.Registry)
	msgs := []llm.Message{{Role: llm.RoleUser, Text: userMessage(modelJSON, req.Selection, req.Previous, prompt, maxTurns, maxDuration)}}

	r.emit(Event{Type: EventStart})
	out := run.out
	// Every return from here on, a provider or host error included, reports
	// the tool calls that failed and were not repaired.
	defer run.finishErrors()
	// The time budget bounds each provider call too: a turn that starts just
	// before the budget ends is cut off at it, not at the server's timeout.
	budget := func() time.Duration { return maxDuration - now().Sub(started) }
	repairs := 0
	for turn := 1; ; turn++ {
		if turn > maxTurns {
			out.Stop = StopMaxTurns
			break
		}
		if turn > 1 && budget() <= 0 {
			out.Stop = StopTimeLimit
			break
		}
		lreq := llm.Request{Model: r.Model, System: system, Messages: msgs, Tools: tools}
		hash, err := promptHash(lreq)
		if err != nil {
			return out, err
		}
		r.emit(Event{Type: EventTurn, Turn: turn})
		var res *llm.Result
		outOfTime := false
		for attempt := 0; ; attempt++ {
			if gerr := r.guard().Check(lreq); gerr != nil {
				return out, gerr // refused before any call was made: nothing to log
			}
			stream := &streamer{emit: r.emit, turn: turn, redact: r.redact, hold: r.holdBack}
			tctx, cancel := context.WithTimeout(ctx, max(budget(), 0))
			res, err = r.Provider.Turn(tctx, lreq, stream.delta)
			outOfTime = err != nil && tctx.Err() != nil && ctx.Err() == nil
			cancel()
			stream.flush(true)
			if err == nil {
				break
			}
			if errors.Is(err, llm.ErrSecretInRequest) {
				return out, err // refused before any call was made: nothing to log
			}
			if outOfTime {
				// The budget, not the server, ended the call: a clean stop that
				// keeps what was applied, logged like any failed call.
				if lerr := run.logFailure(ctx, lreq, hash, err); lerr != nil {
					out.Warnings = append(out.Warnings, fmt.Errorf("edit: cannot log the failed call: %w", lerr).Error())
				}
				break
			}
			if lerr := run.logFailure(ctx, lreq, hash, err); lerr != nil {
				lerr = fmt.Errorf("edit: cannot log the failed call: %w", lerr)
				// Kept whether or not the call is retried: on the outcome and in
				// the server log, and joined to the error when the run ends here.
				out.Warnings = append(out.Warnings, lerr.Error())
				slog.Warn("llm_call row not written", "run", runID, "err", lerr)
				err = errors.Join(err, lerr)
			}
			if attempt == 0 && r.Refresh != nil {
				retry, rerr := r.Refresh(ctx, err)
				if rerr != nil {
					return out, rerr
				}
				if retry {
					continue
				}
			}
			return out, err
		}
		if outOfTime {
			out.Stop = StopTimeLimit
			break
		}
		out.Turns = turn
		out.Usage.InputTokens += res.Usage.InputTokens
		out.Usage.OutputTokens += res.Usage.OutputTokens
		text := r.redact(res.Text)
		if strings.TrimSpace(text) != "" {
			out.Text = text
		}

		// A tool call that holds a stored secret is not applied and not sent
		// back: the history keeps a placeholder, the model gets an error.
		var changeIDs []string
		var failures []string
		safe := make([]llm.ToolCall, len(res.ToolCalls))
		var toolMsgs []llm.Message
		for i, tc := range res.ToolCalls {
			if gerr := r.checkCall(tc); gerr != nil {
				safe[i] = llm.ToolCall{ID: fmt.Sprintf("rejected-%d", i+1), Name: "rejected", Args: json.RawMessage("{}")}
				const why = "the arguments contain a stored secret value, so the call was not applied. Never put credentials in arguments; refer to a secret by name."
				note := fmt.Sprintf("call %d: %s", i+1, why)
				toolMsgs = append(toolMsgs, llm.Message{Role: llm.RoleTool, ToolCallID: safe[i].ID, IsError: true, Text: toolJSON(map[string]any{"error": why})})
				failures = append(failures, note)
				run.track.failed(neverRepaired(), turn, note)
				r.emit(Event{Type: EventToolError, Turn: turn, Text: note})
				continue
			}
			safe[i] = tc
			execute := run.execute
			if tc.Name == batchTool {
				execute = run.executeBatch
			}
			msg, ids, failed, err := execute(ctx, tc, turn)
			// A batch returns the IDs of the items it applied before an
			// operational error too: the llm_call row must link them.
			changeIDs = append(changeIDs, ids...)
			if err != nil {
				logRes := *res
				logRes.Text, logRes.ToolCalls = text, safe[:i+1]
				_ = run.logCall(ctx, lreq, hash, &logRes, changeIDs)
				return out, err
			}
			if failed != "" {
				failures = append(failures, failed)
			}
			toolMsgs = append(toolMsgs, msg)
		}
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Text: text, ToolCalls: safe})
		msgs = append(msgs, toolMsgs...)
		logRes := *res
		logRes.Text, logRes.ToolCalls = text, safe
		if err := run.logCall(ctx, lreq, hash, &logRes, changeIDs); err != nil {
			return out, err
		}
		if len(res.ToolCalls) == 0 {
			switch res.Stop {
			case llm.StopMaxTokens:
				out.Stop = StopMaxTokens
			case llm.StopRefusal:
				out.Stop = StopRefusal
			}
			break
		}
		if len(failures) > 0 {
			repairs++
			if repairs > maxRepairs {
				out.Stop = StopRepairLimit
				break
			}
		}
	}
	run.finishErrors()
	r.emit(Event{Type: EventDone, Stop: out.Stop, Errors: out.Errors})
	return out, nil
}

// finishErrors sets the outcome's errors to the failures that were not
// repaired, redacted like everything else that leaves the server. It is
// idempotent, so the deferred call after the done event changes nothing.
func (s *run) finishErrors() {
	open := s.track.open()
	for i, e := range open {
		open[i] = s.r.redact(e)
	}
	s.out.Errors = open
}

// run is the state of one Run.
type run struct {
	r     *Runner
	req   Request
	id    string
	out   *Outcome
	calls int
	track failureTrack
}

// logFailure records a provider call that failed: no response, no tokens, an
// error summary in place of the answer.
func (s *run) logFailure(ctx context.Context, lreq llm.Request, hash string, cause error) error {
	body, err := json.Marshal(map[string]string{"error": cause.Error(), "stop": "error"})
	if err != nil {
		return err
	}
	ctx, cancel := logContext(ctx)
	defer cancel()
	return s.r.Host.LogCall(ctx, model.LLMCall{Model: lreq.Model, PromptHash: hash, Response: s.r.redact(string(body))})
}

func (s *run) logCall(ctx context.Context, lreq llm.Request, hash string, res *llm.Result, changeIDs []string) error {
	type wireCall struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	}
	resp := struct {
		Text      string     `json:"text"`
		Stop      string     `json:"stop"`
		ToolCalls []wireCall `json:"toolCalls,omitempty"`
	}{Text: res.Text, Stop: string(res.Stop)}
	for _, c := range res.ToolCalls {
		args := c.Args
		if !json.Valid(args) {
			args, _ = json.Marshal(string(args))
		}
		resp.ToolCalls = append(resp.ToolCalls, wireCall{c.ID, c.Name, args})
	}
	body, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	name := res.Model
	if name == "" {
		name = lreq.Model
	}
	ctx, cancel := logContext(ctx)
	defer cancel()
	return s.r.Host.LogCall(ctx, model.LLMCall{
		ChangeID:   strings.Join(changeIDs, ","),
		Model:      name,
		PromptHash: hash,
		Response:   s.r.redact(string(body)),
		TokensIn:   res.Usage.InputTokens,
		TokensOut:  res.Usage.OutputTokens,
	})
}

// execute runs one tool call and returns the tool message for the model, the
// IDs of the changes it applied, and a description of the failure when the
// call failed. A non-nil error ends the run: the failure is not the model's
// to fix.
func (s *run) execute(ctx context.Context, tc llm.ToolCall, turn int) (msg llm.Message, changeIDs []string, failure string, err error) {
	s.calls++
	msg = llm.Message{Role: llm.RoleTool, ToolCallID: tc.ID}
	key := intentOf(tc)
	fail := func(text string) (llm.Message, []string, string, error) {
		msg.IsError = true
		msg.Text = toolJSON(map[string]any{"error": text})
		note := callLabel(tc) + ": " + strings.TrimPrefix(text, "model: ")
		s.track.failed(key, turn, note)
		s.r.emit(Event{Type: EventToolError, Turn: turn, Text: note})
		return msg, nil, note, nil
	}
	s.r.emit(Event{Type: EventTool, Turn: turn, Text: tc.Name})

	built, err := s.r.build(ctx, s.req.Project, tc)
	if err != nil {
		return fail(err.Error())
	}
	ch := model.Change{
		ProjectID:      s.req.Project,
		BaseRevision:   built.base,
		IdempotencyKey: fmt.Sprintf("llm-%s-%d", s.id, s.calls),
		Actor:          model.Actor{Type: model.ActorLLM, ID: s.r.Model, Session: s.req.Session},
		Rationale:      built.rationale,
		Ops:            built.ops,
	}
	res, err := s.r.Host.Apply(ctx, ch)
	var pe *model.ProposalError
	switch {
	case err == nil:
		a := Applied{ChangeID: res.ChangeID, Revision: res.Revision, Tool: tc.Name, Summary: built.summary, Rationale: built.rationale, IDs: res.IDs}
		s.out.Applied = append(s.out.Applied, a)
		s.track.worked(key, turn)
		s.r.emit(Event{Type: EventApplied, Turn: turn, Applied: &a})
		reply := map[string]any{"ok": true, "changeId": res.ChangeID, "revision": res.Revision}
		if built.newID != "" {
			reply["id"] = built.newID
		}
		msg.Text = toolJSON(reply)
		return msg, []string{res.ChangeID}, "", nil
	case errors.As(err, &pe):
		id, idErr := s.r.Host.NewID()
		if idErr != nil {
			return msg, nil, "", idErr
		}
		change := pe.Change
		change.ProjectID = s.req.Project
		p := Proposal{ID: id, Tool: tc.Name, Summary: built.summary, Rationale: built.rationale, Change: change,
			Fields: pe.Fields, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		s.out.Proposals = append(s.out.Proposals, p)
		s.track.worked(key, turn) // handled: the person decides now
		s.r.emit(Event{Type: EventProposal, Turn: turn, Proposal: &p})
		msg.Text = toolJSON(map[string]any{
			"ok": false, "proposal": true, "fields": fieldList(pe.Fields),
			"message": "Not applied: these fields were set by the user or an agent and you may not overwrite them. " +
				"The change is recorded as a proposal for the person to accept or dismiss. Do not retry it or work around it; carry on with the rest of the request.",
		})
		return msg, nil, "", nil
	case isToolError(err):
		return fail(err.Error())
	default:
		return msg, nil, "", err
	}
}

// isToolError reports errors the model can fix by changing its call.
func isToolError(err error) bool {
	for _, target := range []error{model.ErrInvalid, model.ErrNotFound, model.ErrDuplicate, model.ErrConflict, model.ErrIdempotencyMismatch} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func fieldList(fields []model.FieldRef) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = fmt.Sprintf("%s%s (%s)", f.OwnerID, f.Path, f.Source)
	}
	return out
}

func toolJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return `{"error":"cannot encode tool result"}`
	}
	return string(b)
}

func promptHash(req llm.Request) (string, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// maxPreviousApplied bounds the change summaries of an earlier request that go
// into the next prompt.
const maxPreviousApplied = 40

func userMessage(modelJSON json.RawMessage, selection []string, prev *Previous, prompt string, maxTurns int, maxDuration time.Duration) string {
	var b strings.Builder
	b.WriteString("Model (read-only context, JSON):\n")
	b.Write(modelJSON)
	b.WriteString("\n\n")
	switch {
	case len(selection) > 0 && prev != nil:
		b.WriteString("Selection: these blocks are currently selected: " + strings.Join(selection, ", ") +
			". The model above is the whole project, because an earlier request is unfinished. A request about \"this block\" or \"these blocks\" means the selected ones.\n\n")
	case len(selection) > 0:
		b.WriteString("Selection: the request is about these blocks: " + strings.Join(selection, ", ") + "\n\n")
	default:
		b.WriteString("Selection: none. The request is about the whole project.\n\n")
	}
	if prev != nil && strings.TrimSpace(prev.Prompt) != "" {
		// The model state above already holds what the earlier run did; this
		// says what it was for, so "continue" can finish it.
		p := prev.Prompt
		if len(p) > MaxPromptBytes {
			p = p[:MaxPromptBytes]
		}
		fmt.Fprintf(&b, "Earlier request in this session, which stopped before it finished (%s): %q\n", prev.Stop.reason(), p)
		if len(prev.Applied) > 0 {
			b.WriteString("It applied these changes, which are already in the model above:\n")
			for i, a := range prev.Applied {
				if i == maxPreviousApplied {
					fmt.Fprintf(&b, "- and %d more\n", len(prev.Applied)-i)
					break
				}
				b.WriteString("- " + a + "\n")
			}
		}
		b.WriteString("If the request below asks to continue, finish that earlier request: add only what is still missing.\n\n")
	}
	fmt.Fprintf(&b, "Limits: this request gets at most %d turns and %.0f seconds. Batch your operations.\n\n", maxTurns, maxDuration.Seconds())
	b.WriteString("Request: " + prompt)
	return b.String()
}

// streamer batches text deltas into events, so a fast stream does not become
// one event per token.
type streamer struct {
	emit   func(Event)
	turn   int
	buf    strings.Builder
	last   time.Time
	redact func(string) string
	hold   func() int // runes to hold back, read at each flush
}

const (
	streamBatchRunes = 48
	streamBatchEvery = 120 * time.Millisecond
)

func (s *streamer) delta(d llm.Delta) {
	switch {
	case d.ToolCall != nil:
		return
	case d.Text != "":
		s.buf.WriteString(d.Text)
		if s.last.IsZero() {
			s.last = time.Now()
		}
		if len([]rune(s.buf.String())) >= streamBatchRunes || time.Since(s.last) >= streamBatchEvery {
			s.flush(false)
		}
	}
}

func (s *streamer) holdRunes() int {
	if s.hold == nil {
		return 0
	}
	return s.hold()
}

// flush sends the buffered text, redacted. Unless final, the last hold runes
// stay behind: they may be the start of a secret the next fragment finishes.
func (s *streamer) flush(final bool) {
	if s.buf.Len() == 0 {
		return
	}
	text := s.buf.String()
	if s.redact != nil {
		text = s.redact(text)
	}
	s.buf.Reset()
	if hold := s.holdRunes(); !final && hold > 0 {
		rs := []rune(text)
		if len(rs) <= hold {
			s.buf.WriteString(text)
			return
		}
		s.buf.WriteString(string(rs[len(rs)-hold:]))
		text = string(rs[:len(rs)-hold])
	}
	s.emit(Event{Type: EventText, Turn: s.turn, Text: text})
	s.last = time.Now()
}
