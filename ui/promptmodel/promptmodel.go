// Package promptmodel holds what the prompt bar and the proposal list
// show, with no browser or network in it: it reads the server's
// "prompt" events and answers, and says what to put on screen.
package promptmodel

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lawzava/schematic/internal/fieldpath"
)

// Configured reads the operator's prompt availability, not the daily budget.
func Configured(body string) bool {
	var settings struct {
		Configured bool `json:"configured"`
	}
	return json.Unmarshal([]byte(body), &settings) == nil && settings.Configured
}

// ShowBar keeps proposal review available without a prompt composer.
func ShowBar(configured bool, waiting int) bool {
	return configured || waiting > 0
}

// Applied is a change the model made.
type Applied struct {
	ChangeID  string `json:"changeId"`
	Revision  int64  `json:"revision"`
	Tool      string `json:"tool"`
	Summary   string `json:"summary"`
	Rationale string `json:"rationale"`
}

// Field is one pinned field of a proposal.
type Field struct {
	OwnerID string `json:"ownerId"`
	Block   string `json:"block"`
	Path    string `json:"path"`
	// Label is the server's readable path when Path names list items by id.
	Label    string          `json:"label"`
	Source   string          `json:"source"`
	Current  json.RawMessage `json:"current"`
	Proposed json.RawMessage `json:"proposed"`
}

// Proposal is a change waiting for a person to accept or dismiss it.
type Proposal struct {
	ID        string  `json:"id"`
	Summary   string  `json:"summary"`
	Rationale string  `json:"rationale"`
	Fields    []Field `json:"fields"`
}

// FieldName is the readable name of a field: the block and the path inside its
// config, "report: retries" or "data: tables › 0 › name". A list item named
// by its id (package fieldpath) shows its name from the server's Label, else
// its id: "data: tables › orders › name".
func (f Field) FieldName() string {
	path := f.Label
	if path == "" && f.Path != "" {
		path = fieldpath.Label(f.Path, " › ")
	}
	if path == "" {
		path = "config"
	}
	if f.Block != "" {
		return f.Block + ": " + path
	}
	return path
}

func show(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "unset"
	}
	s := string(raw)
	if s == "null" {
		return "removed"
	}
	if len(s) > 80 {
		s = s[:77] + "..."
	}
	return s
}

// Change is "current → proposed" for the field.
func (f Field) Change() string { return show(f.Current) + " → " + show(f.Proposed) }

// Status of a run.
type Status string

const (
	Idle    Status = ""
	Running Status = "running"
	Done    Status = "done"
	Paused  Status = "paused"
	Failed  Status = "error"
)

// Run is the state of one prompt, as the bar shows it.
type Run struct {
	ID        string
	Mine      bool // this tab started it
	Prompt    string
	Status    Status
	Text      string // the model's words of the latest turn
	Tool      string // the tool call it is making now
	Applied   []Applied
	Proposals []Proposal
	Retries   []string // tool errors the model is fixing
	Errors    []string // tool errors it gave up on
	Message   string
	Stop      string
	// Accepted and Dismissed count this run's proposals a person resolved.
	Accepted, Dismissed int

	// resolved holds every proposal ID whose resolution was counted, across
	// runs, so the answer to this tab's request and the event echo count
	// once even when a new run started in between.
	resolved map[string]bool
	// resolvedOrder is resolved in the order counted; only the last
	// maxResolvedIDs are kept, so a long-lived tab does not grow without
	// bound. A late echo is never that old.
	resolvedOrder []string
	// ownResolved counts the resolutions of this run's own proposals: then
	// its text describes a state that is gone.
	ownResolved int
}

// reset replaces the run, keeping which resolutions were counted.
func (r *Run) reset(n Run) {
	seen, order := r.resolved, r.resolvedOrder
	*r = n
	r.resolved, r.resolvedOrder = seen, order
}

type event struct {
	RunID      string    `json:"runId"`
	Type       string    `json:"type"`
	Text       string    `json:"text"`
	Prompt     string    `json:"prompt"`
	Applied    *Applied  `json:"applied"`
	Proposal   *Proposal `json:"proposal"`
	Stop       string    `json:"stop"`
	Message    string    `json:"message"`
	ID         string    `json:"id"`
	Resolution string    `json:"resolution"`
	Errors     []string  `json:"errors"`
}

// ClearsInput reports whether a run that succeeded empties the prompt input:
// only while it holds the prompt that was sent, or nothing. Text typed during
// the run stays, as a draft.
func ClearsInput(input, sent string) bool {
	input = strings.TrimSpace(input)
	return input == "" || input == sent
}

// Begin starts a run from this tab, before the server has answered.
func (r *Run) Begin(prompt string) {
	r.reset(Run{Mine: true, Prompt: prompt, Status: Running})
}

// Event applies a "prompt" event. It returns the resolved proposal's ID for a
// proposal_resolved event, so the caller can drop it from its list.
func (r *Run) Event(data []byte) (resolved string, err error) {
	var e event
	if err := json.Unmarshal(data, &e); err != nil {
		return "", fmt.Errorf("prompt event: %w", err)
	}
	if e.Type == "proposal_resolved" {
		r.Resolved(e.ID, e.Resolution)
		return e.ID, nil
	}
	if e.Type == "start" {
		// A run of this tab already started with Begin; another tab's run
		// replaces whatever is shown.
		if !r.Mine || r.Status != Running || r.ID != "" {
			r.reset(Run{Prompt: e.Prompt})
		}
		r.ID, r.Status = e.RunID, Running
		return "", nil
	}
	if r.ID != "" && e.RunID != "" && e.RunID != r.ID {
		return "", nil // an older run's late event
	}
	if r.ID == "" {
		r.ID = e.RunID
	}
	switch e.Type {
	case "turn":
		r.Text, r.Tool, r.Status = "", "", Running
	case "text":
		r.Text += e.Text
	case "tool":
		r.Tool = e.Text
	case "applied":
		if e.Applied != nil && !r.hasApplied(e.Applied.ChangeID) {
			r.Applied = append(r.Applied, *e.Applied)
		}
	case "proposal":
		if e.Proposal != nil && !r.hasProposal(e.Proposal.ID) {
			r.Proposals = append(r.Proposals, *e.Proposal)
		}
	case "tool_error":
		r.Retries = append(r.Retries, e.Text)
	case "done":
		r.Status, r.Stop, r.Tool = Done, e.Stop, ""
		// The unrepaired errors arrive with done, so a tab that did not send
		// the prompt shows them too.
		r.Errors = e.Errors
	case "paused":
		r.Status, r.Tool = Paused, ""
	case "error":
		r.Status, r.Message, r.Tool = Failed, e.Message, ""
	}
	return "", nil
}

// DropProposal removes a proposal the person accepted or dismissed from the
// run on screen.
func (r *Run) DropProposal(id string) {
	for i, p := range r.Proposals {
		if p.ID == id {
			r.Proposals = append(r.Proposals[:i:i], r.Proposals[i+1:]...)
			return
		}
	}
}

// Resolved records that a person accepted or dismissed one of this run's
// proposals ("accepted" or "dismissed") and drops it. A proposal the run does
// not hold, or one already dropped, changes nothing, so the answer to this
// tab's request and the event that follows count once.
func (r *Run) Resolved(id, resolution string) {
	if id == "" || r.resolved[id] || (resolution != "accepted" && resolution != "dismissed") {
		return
	}
	if r.resolved == nil {
		r.resolved = map[string]bool{}
	}
	r.resolved[id] = true
	r.resolvedOrder = append(r.resolvedOrder, id)
	if over := len(r.resolvedOrder) - maxResolvedIDs; over > 0 {
		for _, old := range r.resolvedOrder[:over] {
			delete(r.resolved, old)
		}
		r.resolvedOrder = append([]string(nil), r.resolvedOrder[over:]...)
	}
	if r.hasProposal(id) {
		r.DropProposal(id)
		r.ownResolved++
	}
	if resolution == "accepted" {
		r.Accepted++
	} else {
		r.Dismissed++
	}
}

// resolutionParts are the headline parts for the resolved proposals.
func (r *Run) resolutionParts() []string {
	var parts []string
	if n := r.Accepted; n > 0 {
		parts = append(parts, plural(n, "proposal", "proposals")+" accepted")
	}
	if n := r.Dismissed; n > 0 {
		parts = append(parts, plural(n, "proposal", "proposals")+" dismissed")
	}
	return parts
}

// IdleHeadline is the headline when no run is shown, only the proposals
// waiting on the server (after a reload): what was resolved here, and how
// many wait.
func (r *Run) IdleHeadline(waiting int) string {
	parts := r.resolutionParts()
	if len(parts) == 0 {
		return "Proposals waiting for you"
	}
	if waiting > 0 {
		parts = append(parts, plural(waiting, "proposal", "proposals")+" to review")
	}
	return strings.Join(parts, ", ") + "."
}

// HasNews reports whether the result panel has anything to show: a run,
// waiting proposals, or the outcome of resolving the last of them.
func (r *Run) HasNews(waiting int) bool {
	return r.Status != Idle || waiting > 0 || r.Accepted+r.Dismissed > 0
}

// ReplyLabel is the caption over the model's text once a proposal of this
// run was resolved: the text then describes the state when the run ended,
// for example "waiting as a proposal", not the state now.
func (r *Run) ReplyLabel() string {
	if r.ownResolved > 0 && r.Text != "" {
		return "The model's note when it finished:"
	}
	return ""
}

func (r *Run) hasApplied(id string) bool {
	for _, a := range r.Applied {
		if a.ChangeID == id {
			return true
		}
	}
	return false
}

func (r *Run) hasProposal(id string) bool {
	for _, p := range r.Proposals {
		if p.ID == id {
			return true
		}
	}
	return false
}

// Response applies the answer to this tab's POST /prompt: the final outcome, or
// an error with a code.
func (r *Run) Response(status int, body string) {
	var a struct {
		Outcome *struct {
			RunID     string     `json:"runId"`
			Text      string     `json:"text"`
			Stop      string     `json:"stop"`
			Applied   []Applied  `json:"applied"`
			Proposals []Proposal `json:"proposals"`
			Errors    []string   `json:"errors"`
		} `json:"outcome"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if status == 0 {
		r.Status, r.Message = Failed, "Cannot reach the server. Try again."
		return
	}
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		r.Status, r.Message = Failed, fmt.Sprintf("Unreadable answer from the server (HTTP %d).", status)
		return
	}
	if o := a.Outcome; o != nil {
		if o.RunID != "" {
			r.ID = o.RunID
		}
		r.Text, r.Stop, r.Applied, r.Proposals, r.Errors = o.Text, o.Stop, o.Applied, o.Proposals, o.Errors
	}
	r.Tool, r.Retries = "", nil
	switch {
	case status == 200:
		r.Status = Done
	case a.Code == "usage_limit":
		r.Status = Paused
	case a.Code == "llm_not_configured" || a.Code == "llm_no_model":
		r.Status, r.Message = Failed, "Prompts are unavailable. Contact your workspace operator."
	case a.Code == "provider_error":
		r.Status, r.Message = Failed, "Could not complete the prompt. Try again."
	default:
		r.Status, r.Message = Failed, a.Error
		if r.Message == "" {
			r.Message = fmt.Sprintf("The prompt failed (HTTP %d).", status)
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Headline is the one-line state of the run.
func (r *Run) Headline() string {
	switch r.Status {
	case Running:
		switch {
		case r.Tool != "":
			return "Working: " + toolLabel(r.Tool)
		case len(r.Applied) > 0:
			return "Working… " + plural(len(r.Applied), "change", "changes") + " so far"
		}
		return "Thinking…"
	case Paused:
		return "Paused: workspace prompt limit reached. Try again after it resets."
	case Failed:
		return r.Message
	case Done:
		var parts []string
		if n := len(r.Applied); n > 0 {
			parts = append(parts, plural(n, "change", "changes")+" applied")
		}
		if n := len(r.Errors); n > 0 {
			parts = append(parts, plural(n, "change", "changes")+" refused")
		}
		parts = append(parts, r.resolutionParts()...)
		if n := len(r.Proposals); n > 0 {
			parts = append(parts, plural(n, "proposal", "proposals")+" to review")
		}
		head := "Nothing changed."
		if len(parts) > 0 {
			head = strings.Join(parts, ", ") + "."
		}
		listed := ""
		if len(r.Applied) > 0 {
			listed = "; the applied changes are listed below"
		}
		switch r.Stop {
		case "max_turns":
			head += " The model ran out of turns before it finished" + listed + `. Send "continue" to let it finish.`
		case "time_limit":
			head += " The model ran out of time before it finished" + listed + `. Send "continue" to let it finish.`
		case "repair_limit":
			head += ` Stopped: some changes were not valid. Send "continue" to let the model try again.`
		case "max_tokens":
			head += ` Stopped: the answer was cut off. Send "continue" to let the model finish.`
		case "refusal":
			head += " The model declined."
		}
		return head
	}
	return ""
}

func toolLabel(name string) string {
	return strings.ReplaceAll(name, "_", " ")
}

// Proposals is the list of proposals waiting on the server.
type Proposals struct{ List []Proposal }

// Replace reads GET /proposals.
func (p *Proposals) Replace(body []byte) error {
	var a struct {
		Proposals []Proposal `json:"proposals"`
	}
	if err := json.Unmarshal(body, &a); err != nil {
		return fmt.Errorf("proposals: %w", err)
	}
	p.List = a.Proposals
	return nil
}

// Add keeps a proposal once.
func (p *Proposals) Add(n Proposal) {
	for i, o := range p.List {
		if o.ID == n.ID {
			p.List[i] = n
			return
		}
	}
	p.List = append(p.List, n)
}

// Remove drops a proposal; it reports whether it was there.
func (p *Proposals) Remove(id string) bool {
	for i, o := range p.List {
		if o.ID == id {
			p.List = append(p.List[:i:i], p.List[i+1:]...)
			return true
		}
	}
	return false
}

// staleLines bounds the changed leaves a stale proposal message names per
// field.
const staleLines = 3

// ResolveResult reads the answer to an accept or dismiss. remove says the
// proposal is done with, whether this tab or another resolved it; msg is what
// to show on the proposal when it stays: a stale proposal names the current
// value of each field that changed since it was made.
func ResolveResult(status int, body string) (remove bool, msg string) {
	var a struct {
		Code   string  `json:"code"`
		Error  string  `json:"error"`
		Fields []Field `json:"fields"`
	}
	_ = json.Unmarshal([]byte(body), &a)
	switch {
	case status == 200, status == 404, a.Code == "proposal_resolved":
		return true, ""
	case a.Code == "stale_proposal":
		var parts []string
		for _, f := range a.Fields {
			// The leaves that differ, as on the proposal card.
			for _, d := range f.Diff(staleLines) {
				if now, proposed, ok := strings.Cut(d.Change, " → "); ok {
					parts = append(parts, fmt.Sprintf("%s is now %s (proposed %s)", d.Name, now, proposed))
				} else if d.Name != "" {
					parts = append(parts, d.Name+": "+d.Change)
				} else {
					parts = append(parts, d.Change)
				}
			}
		}
		msg = a.Error
		if len(parts) > 0 {
			msg += " " + strings.Join(parts, "; ") + "."
		}
		return false, msg
	}
	return false, ErrorMessage(status, body)
}

// Placeholder is the hint in the empty prompt input: the example only where
// the bar is wide enough to show it.
func Placeholder(width float64) string {
	if width < 900 {
		return "Describe a change"
	}
	return "Describe a change, e.g. customers, orders"
}

// Scope says what a prompt applies to, from the labels of the selected blocks.
func Scope(labels []string) string {
	switch len(labels) {
	case 0:
		return "Whole project"
	case 1:
		return "Selected: " + labels[0]
	}
	return "Selected: " + plural(len(labels), "block", "blocks")
}

// ActorBody is the body of the accept and dismiss requests.
func ActorBody(session string) []byte {
	b, _ := json.Marshal(map[string]any{"actor": map[string]string{"type": "user", "session": session}})
	return b
}

// PromptBody builds the POST /prompt body.
func PromptBody(session, text string, selection []string) ([]byte, error) {
	if selection == nil {
		selection = []string{}
	}
	return json.Marshal(map[string]any{"actor": map[string]string{"type": "user", "session": session}, "text": text, "selection": selection})
}

// ErrorMessage reads the "error" text of an answer, with a fallback for
// transport failures (status 0) and unreadable bodies.
func ErrorMessage(status int, body string) string {
	var a struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(body), &a) == nil && a.Error != "" {
		return a.Error
	}
	if status == 0 {
		return "Cannot reach the server. Try again."
	}
	return fmt.Sprintf("The server answered HTTP %d.", status)
}

// maxResolvedIDs bounds the resolutions a Run remembers for duplicate
// protection.
const maxResolvedIDs = 300
