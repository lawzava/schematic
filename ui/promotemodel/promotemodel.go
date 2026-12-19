// Package promotemodel holds what the canvas shows about prod: the status
// chip, the Promote button's state and the promote plan dialog. It parses the
// server's promote status and plan and has no browser, Gio or network
// dependencies.
package promotemodel

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Generation is a prod generation as the status reports it.
type Generation struct {
	Seq      int64  `json:"seq"`
	Revision int64  `json:"revision"`
	Hash     string `json:"semanticHash"`
	Status   string `json:"status"`
	Result   string `json:"result"`
	Stack    string `json:"stackVersion"`
	Applied  string `json:"appliedAt"`
	Created  string `json:"createdAt"`
	// SnapshotRef is where the database snapshot taken before this generation
	// applied lives; for manual recovery only.
	SnapshotRef string `json:"snapshotRef"`
}

// SnapshotNote says where the generation's pre-promote snapshot is, or is empty
// when it has none. The path is for manual recovery only: nothing restores it.
func (g Generation) SnapshotNote() string {
	if g.SnapshotRef == "" {
		return ""
	}
	return "Database snapshot taken before it applied, for manual recovery only: " + g.SnapshotRef
}

// oldResult is the result text prod generations recorded before issue #117:
// the number counted adapter groups, not plan steps.
var oldResult = regexp.MustCompile(`^(Rolled back to generation \d+\. )?Applied (\d+) step\(s\)\.$`)

// ResultText is the generation's result as the row shows it. An older
// generation's group count is not passed off as a step count.
func (g Generation) ResultText() string {
	return oldResult.ReplaceAllString(g.Result, "${1}Applied the whole plan (in ${2} groups).")
}

// RollbackLabel is the text of the rollback button of a generation row.
func (Generation) RollbackLabel() string { return "Roll back to this generation" }

// RollbackAria is the button's accessible name, which names the generation.
func (g Generation) RollbackAria() string { return fmt.Sprintf("Roll back to generation %d", g.Seq) }

// SnapshotUse is what the pre-promote snapshots take on disk.
type SnapshotUse struct {
	Count   int   `json:"count"`
	Bytes   int64 `json:"bytes"`
	Removed int   `json:"removed"`
	Keep    int   `json:"keep"`
}

// Summary is one sentence on what the snapshots take, and what is kept.
func (u SnapshotUse) Summary() string {
	noun := "snapshots"
	if u.Count == 1 {
		noun = "snapshot"
	}
	return fmt.Sprintf("%d %s on disk, %s. The newest %d and the current generation's are kept.", u.Count, noun, formatBytes(u.Bytes), u.Keep)
}

func formatBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// Status is GET .../promote (and the "promote" event).
type Status struct {
	State   string      `json:"state"`
	Message string      `json:"message"`
	Current *Generation `json:"current"`
	Last    *Generation `json:"last"`
	Applied []string    `json:"applied"`
	// Pending are the steps a degraded prod could not take on restart.
	Pending       []Step `json:"pending"`
	DraftRevision int64  `json:"draftRevision"`
	DraftHash     string `json:"draftHash"`
	Differs       bool   `json:"differs"`
	StackVersion  string `json:"stackVersion"`
	// StackCurrent is the newest stack the server defines; UpgradeAvailable
	// says prod's pin (StackVersion) is older. It applies through a promote.
	StackCurrent     string `json:"stackCurrent"`
	UpgradeAvailable bool   `json:"upgradeAvailable"`
	// Snapshots is what the pre-promote snapshots take on disk.
	Snapshots *SnapshotUse `json:"snapshots"`
}

// CanRollBackTo says a generation row offers "Roll back to this generation": it
// applied, prod runs another one, and no promotion is running.
func (s Status) CanRollBackTo(g Generation) bool {
	return g.Status == "applied" && s.Current != nil && s.Current.Seq != g.Seq && !s.Busy()
}

// ParseStatus decodes a status and rejects an unknown state.
func ParseStatus(data []byte) (Status, error) {
	var s Status
	if err := json.Unmarshal(data, &s); err != nil {
		return Status{}, fmt.Errorf("promote status: %w", err)
	}
	switch s.State {
	case "idle", "restoring", "applying", "applied", "failed", "degraded":
	default:
		return Status{}, fmt.Errorf("promote status: unknown state %q", s.State)
	}
	return s, nil
}

// ParseGenerations decodes GET .../generations, newest first.
func ParseGenerations(data []byte) ([]Generation, error) {
	var r struct {
		Generations []Generation `json:"generations"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("generations: %w", err)
	}
	return r.Generations, nil
}

// Busy says a promotion or a restore is running.
func (s Status) Busy() bool { return s.State == "applying" || s.State == "restoring" }

// ChipText is the text of the prod indicator next to the draft status.
func (s Status) ChipText() string {
	switch {
	case s.State == "applying":
		return "Prod · promoting…"
	case s.State == "restoring":
		return "Prod · starting…"
	case s.State == "failed":
		if s.Current != nil {
			return fmt.Sprintf("Prod · generation %d · promote failed", s.Current.Seq)
		}
		return "Prod · promote failed"
	case s.State == "degraded" && s.Current != nil:
		return fmt.Sprintf("Prod · generation %d · degraded", s.Current.Seq)
	case s.Current != nil:
		return fmt.Sprintf("Prod · generation %d · rev %d", s.Current.Seq, s.Current.Revision)
	}
	return "Prod · not promoted"
}

// ShortChipText keeps the live status visible beside the publish button.
func (s Status) ShortChipText() string {
	switch {
	case s.State == "applying":
		return "Live · updating"
	case s.State == "restoring":
		return "Live · starting"
	case s.State == "failed":
		return "Live · failed"
	case s.State == "degraded":
		return "Live · degraded"
	case s.Current != nil:
		return fmt.Sprintf("Live · v%d", s.Current.Seq)
	}
	return "Live · none"
}

// ChipState is the visual state of the chip: none, ok, busy or failed.
func (s Status) ChipState() string {
	switch {
	case s.Busy():
		return "busy"
	case s.State == "failed", s.State == "degraded":
		return "failed"
	case s.Current != nil:
		return "ok"
	}
	return "none"
}

// PromoteEnabled says the Promote button works: the draft head is not what
// prod runs, or prod is degraded and a promote can converge it, and no
// promotion is running.
func (s Status) PromoteEnabled() bool {
	return (s.Differs || s.State == "degraded") && !s.Busy()
}

// PromoteHint is the button's title: why it is, or is not, available.
func (s Status) PromoteHint() string {
	switch {
	case s.Busy():
		return "A publish is already running"
	case s.State == "degraded" && !s.Differs:
		return "Prod is degraded: review the plan to apply its pending steps"
	case !s.Differs:
		return "The live app already runs this draft"
	case s.Current == nil:
		return "Review your draft before publishing for the first time"
	}
	return fmt.Sprintf("Review draft revision %d before publishing", s.DraftRevision)
}

// Step is one line of a promote plan.
type Step struct {
	Block       string `json:"block"`
	Name        string `json:"name"`
	Key         string `json:"key"`
	Action      string `json:"action"`
	Safety      string `json:"safety"`
	Description string `json:"description"`
	Reason      string `json:"reason"`
}

// Problem is a reason the head cannot be promoted.
type Problem struct {
	Block   string `json:"block"`
	Message string `json:"message"`
	// Incomplete says the block is still being edited (issue #113).
	Incomplete bool `json:"incomplete"`
	// Temporary says the server could not check the draft right now, for
	// example build its code (issue #126); the draft may be fine.
	Temporary bool `json:"temporary"`
}

// Plan is the readable plan of POST .../promote/plan.
type Plan struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	// StackVersion is the stack the plan compiles with; StackFrom is set on a
	// stack upgrade plan and names the stack prod runs now.
	StackVersion string    `json:"stackVersion"`
	StackFrom    string    `json:"stackFrom"`
	Generation   int64     `json:"generation"`
	From         int64     `json:"from"`
	Steps        []Step    `json:"steps"`
	Destructive  bool      `json:"destructive"`
	Empty        bool      `json:"empty"`
	Problems     []Problem `json:"problems"`
	// RollbackTo is set when the plan rolls prod back to that generation, and
	// Notes are the sentences it adds: what is not restored.
	RollbackTo int64    `json:"rollbackTo"`
	Notes      []string `json:"notes"`
}

// ParsePlan decodes a plan.
func ParsePlan(data []byte) (Plan, error) {
	var p Plan
	if err := json.Unmarshal(data, &p); err != nil {
		return Plan{}, fmt.Errorf("promote plan: %w", err)
	}
	for _, s := range p.Steps {
		switch s.Safety {
		case "safe", "disruptive", "destructive":
		default:
			return Plan{}, fmt.Errorf("promote plan: unknown safety class %q", s.Safety)
		}
	}
	return p, nil
}

// SafetyLabel is the word and glyph of a class. Color never carries it alone.
func SafetyLabel(safety string) string {
	switch safety {
	case "destructive":
		return "✕ Destructive"
	case "disruptive":
		return "⚠ Disruptive"
	}
	return "✓ Safe"
}

// StepView is one step as the dialog draws it.
type StepView struct {
	Text        string
	Label       string
	Safety      string
	Reason      string
	Destructive bool
}

// Group is the steps of one block.
type Group struct {
	Block string
	Title string
	Steps []StepView
}

// View is what the dialog shows.
type View struct {
	ShowApps bool // Successful publish, not a rollback or status check.
	Open     bool
	Title    string
	Intro    string
	// Groups are the plan's steps by block, in plan order.
	Groups []Group
	// Warning is shown above a plan with destructive steps.
	Warning string
	// NeedsCheck says the destructive check box is shown; Checked its state.
	NeedsCheck bool
	Checked    bool
	// CheckLabel words the check box.
	CheckLabel string
	// PromoteEnabled says the Promote button works.
	PromoteEnabled bool
	// Busy says the request is running.
	Busy bool
	// Error and Result are the last answers.
	Error  string
	Result string
	// ReadOnly says the dialog only reports prod's state (no Promote button).
	ReadOnly bool
	// ShowPromote says the Promote button is shown: a plan is on screen and
	// can be promoted (or is being).
	ShowPromote bool
	// Notes are a rollback's plain sentences above the steps.
	Notes []string
	// ConfirmLabel and BusyLabel word the confirm button: Promote or Roll back.
	ConfirmLabel string
	BusyLabel    string
}

// Messages.
const (
	StaleMessage = "The plan changed while you were reading it. Review the new plan."
	EmptyMessage = "No block changes. Promoting only records a new generation."
)

// Dialog is the state of the promote dialog. The zero value is closed.
type Dialog struct {
	open     bool
	status   bool // the read-only prod status view
	plan     *Plan
	checked  bool
	busy     bool
	err      string
	result   string
	sentPlan string
	// sentRollback is the rollback target of the request in flight, so the
	// answer can name it after the plan is gone.
	sentRollback int64
}

// RollbackTo is the generation the plan on screen rolls prod back to, or 0 for
// a promote plan.
func (d *Dialog) RollbackTo() int64 {
	if d.plan == nil {
		return 0
	}
	return d.plan.RollbackTo
}

// OpenPlan shows a freshly computed plan.
func (d *Dialog) OpenPlan(p Plan) {
	d.open, d.status = true, false
	d.plan, d.checked, d.busy, d.err, d.result = &p, false, false, "", ""
}

// OpenStatus shows prod's status without a plan.
func (d *Dialog) OpenStatus() {
	d.open, d.status = true, true
	d.plan, d.checked, d.busy, d.err, d.result = nil, false, false, "", ""
}

// Fail shows an error in the open dialog (a plan that could not be fetched).
func (d *Dialog) Fail(msg string) { d.err, d.busy = msg, false }

// Close hides the dialog. A running promotion keeps running.
func (d *Dialog) Close() { d.open = false }

// IsOpen reports whether the dialog is shown.
func (d *Dialog) IsOpen() bool { return d.open }

// SetChecked sets the destructive check box.
func (d *Dialog) SetChecked(v bool) {
	if d.plan != nil && d.plan.Destructive {
		d.checked = v
	}
}

// Begin starts the promotion of the plan on screen. It returns the plan ID and
// whether destructive steps are consented to, or false when Promote is not
// allowed now.
func (d *Dialog) Begin() (planID string, destructive bool, ok bool) {
	if !d.open || d.plan == nil || d.busy || d.plan.ID == "" || len(d.plan.Problems) > 0 {
		return "", false, false
	}
	if d.plan.Destructive && !d.checked {
		return "", false, false
	}
	d.busy, d.err, d.result, d.sentPlan, d.sentRollback = true, "", "", d.plan.ID, d.plan.RollbackTo
	return d.plan.ID, d.plan.Destructive && d.checked, true
}

// Finish records the answer to a confirmation. Status 0 is a transport failure.
func (d *Dialog) Finish(status int, body string) {
	d.busy = false
	var e struct {
		Error      string          `json:"error"`
		Code       string          `json:"code"`
		Plan       json.RawMessage `json:"plan"`
		Generation *Generation     `json:"generation"`
	}
	_ = json.Unmarshal([]byte(body), &e)
	switch {
	case status == 200:
		d.plan = nil
		seq := int64(0)
		if e.Generation != nil {
			seq = e.Generation.Seq
		}
		if d.sentRollback > 0 {
			d.result = fmt.Sprintf("Rolled back to generation %d. Prod now runs generation %d.", d.sentRollback, seq)
		} else {
			d.result = "Published"
		}
	case status == 409 && e.Code == "stale_plan":
		d.err = StaleMessage
		d.checked = false
		if p, err := ParsePlan(e.Plan); err == nil && len(e.Plan) > 0 {
			d.plan = &p
		}
	case e.Code == "apply_failed":
		d.plan = nil
		if d.sentRollback > 0 {
			d.err = "Not rolled back. " + e.Error
		} else {
			d.err = "Not promoted. " + e.Error
		}
	case e.Error != "":
		d.err = e.Error
	case status == 0:
		d.err = "Cannot reach the server."
	default:
		d.err = fmt.Sprintf("The server said %d.", status)
	}
}

// View derives the dialog. nameOf gives a block's display name (the plan
// carries its slug); an empty answer keeps the slug.
func (d *Dialog) View(nameOf func(id string) string) View {
	v := View{Open: d.open, Error: d.err, Result: d.result, Busy: d.busy, ReadOnly: d.status}
	if !d.open {
		return v
	}
	if d.status || d.plan == nil {
		v.Title = "Live app (Prod)"
		v.ShowApps = d.result != "" && d.sentRollback == 0 && !d.status
		return v
	}
	p := d.plan
	v.Title = "Publish your draft?"
	v.ConfirmLabel, v.BusyLabel = "Publish", "Publishing…"
	if p.From == 0 {
		v.Intro = "Your draft will go live for the first time. Review the changes below."
	} else {
		v.Intro = fmt.Sprintf("Draft revision %d will replace the live version (generation %d).", p.Revision, p.From)
	}
	if p.StackFrom != "" {
		v.Title = fmt.Sprintf("Upgrade prod stack · generation %d", p.Generation)
		v.Intro = fmt.Sprintf("Prod moves from stack %s to %s. ", p.StackFrom, p.StackVersion) + v.Intro
	}
	if p.RollbackTo > 0 {
		v.Title = fmt.Sprintf("Roll back to generation %d · new generation %d", p.RollbackTo, p.Generation)
		v.ConfirmLabel, v.BusyLabel = "Roll back", "Rolling back…"
		v.Intro = fmt.Sprintf("Prod runs generation %d now. This records generation %d with the configuration of generation %d.", p.From, p.Generation, p.RollbackTo)
		v.Notes = slices.Clone(p.Notes)
	}
	if len(p.Problems) > 0 {
		// Nothing can be promoted: say why, and keep "Destructive" for
		// destructive steps.
		v.Title = "Cannot promote to prod"
		v.Intro = "The draft has incomplete blocks. Finish or delete them first:"
		var g Group
		g.Title = "Problems"
		allTemporary := true
		for _, pr := range p.Problems {
			allTemporary = allTemporary && pr.Temporary
		}
		for _, pr := range p.Problems {
			label := "Incomplete"
			switch {
			case pr.Temporary:
				label = "Try again"
				if allTemporary {
					v.Intro = "The code could not be built right now. Close this and promote again in a moment:"
				}
			case !pr.Incomplete:
				label = "Cannot promote"
				v.Intro = "The draft does not compile for prod. Fix it first:"
			}
			g.Steps = append(g.Steps, StepView{Text: pr.Message, Label: label, Safety: "problem"})
		}
		v.Groups = []Group{g}
		return v
	}
	if p.Empty {
		v.Intro += " " + EmptyMessage
	}
	var cur *Group
	for _, s := range p.Steps {
		if cur == nil || cur.Block != s.Block {
			title := s.Name
			if nameOf != nil {
				if n := nameOf(s.Block); n != "" {
					title = n
				}
			}
			if title == "" {
				title = s.Block
			}
			v.Groups = append(v.Groups, Group{Block: s.Block, Title: title})
			cur = &v.Groups[len(v.Groups)-1]
		}
		cur.Steps = append(cur.Steps, StepView{
			Text: s.Description, Label: SafetyLabel(s.Safety), Safety: s.Safety, Reason: s.Reason, Destructive: s.Safety == "destructive",
		})
	}
	if p.Destructive {
		v.Warning = "This plan deletes data in prod. It cannot be undone."
		v.NeedsCheck, v.Checked = true, d.checked
		var names []string
		for _, g := range v.Groups {
			for _, s := range g.Steps {
				if s.Destructive {
					names = append(names, s.Text)
				}
			}
		}
		v.CheckLabel = "I understand: " + strings.Join(names, "; ")
	}
	v.ShowPromote = true
	v.PromoteEnabled = !d.busy && p.ID != "" && (!p.Destructive || d.checked)
	return v
}
