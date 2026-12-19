// Package planmodel holds the draft plan status the canvas shows: the parsed
// server status, the dot of a block, the confirmation dialog and the top bar
// chip. It has no browser, Gio or network dependencies.
package planmodel

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// State is the plan state of a block, and of the draft as a whole.
type State string

const (
	Pending  State = "pending"
	Applying State = "applying"
	Applied  State = "applied"
	Failed   State = "failed"
	Waiting  State = "waiting"
	// Incomplete: the block is still being edited, or waits for one that is;
	// the draft applied everything else.
	Incomplete State = "incomplete"
)

func (s State) valid() bool {
	switch s {
	case Pending, Applying, Applied, Failed, Waiting, Incomplete:
		return true
	}
	return false
}

// Step is a step of a pass that waits for confirmation. Safety is
// "destructive", "disruptive" or "safe"; a server that does not send it
// lists destructive steps only.
type Step struct {
	Key         string `json:"key"`
	Action      string `json:"action"`
	Safety      string `json:"safety"`
	Description string `json:"description"`
}

// Destructive reports whether the step loses data.
func (s Step) Destructive() bool { return s.Safety == "" || s.Safety == "destructive" }

// Block is the plan status of one block.
type Block struct {
	ID string `json:"id"`
	// Name is the block's slug from the server; it names a removed block.
	Name    string `json:"name"`
	State   State  `json:"state"`
	Message string `json:"message"`
	Steps   []Step `json:"steps"`
}

// Status is the server's draft plan status (GET .../plan, SSE "plan").
type Status struct {
	Project  string  `json:"project"`
	Env      string  `json:"env"`
	Seq      int64   `json:"seq"`
	State    State   `json:"state"`
	Revision int64   `json:"revision"`
	PlanID   string  `json:"planId"`
	Message  string  `json:"message"`
	Blocks   []Block `json:"blocks"`
	// Stack is the stack version the draft runs, StackCurrent the newest the
	// server defines, and UpgradeAvailable says the draft can move to it.
	Stack            string `json:"stack"`
	StackCurrent     string `json:"stackCurrent"`
	UpgradeAvailable bool   `json:"upgradeAvailable"`
}

// Parse decodes a status and rejects unknown states.
func Parse(data []byte) (Status, error) {
	var s Status
	if err := json.Unmarshal(data, &s); err != nil {
		return Status{}, fmt.Errorf("plan status: %w", err)
	}
	if !s.State.valid() {
		return Status{}, fmt.Errorf("plan status: unknown state %q", s.State)
	}
	for _, b := range s.Blocks {
		if !b.State.valid() {
			return Status{}, fmt.Errorf("plan status: block %q has unknown state %q", b.ID, b.State)
		}
	}
	return s, nil
}

// Block returns the status entry of a block.
func (s Status) Block(id string) (Block, bool) {
	for _, b := range s.Blocks {
		if b.ID == id {
			return b, true
		}
	}
	return Block{}, false
}

// BlockLine is the one line the inspector shows for a block, or "" when the
// block has no entry. Destructive steps follow the first line.
func (s Status) BlockLine(id string) string {
	b, ok := s.Block(id)
	if !ok {
		return ""
	}
	switch b.State {
	case Waiting:
		lines := []string{"Waiting for confirmation"}
		for _, st := range b.Steps {
			lines = append(lines, st.Description)
		}
		return strings.Join(lines, "\n")
	case Failed:
		if b.Message != "" {
			return "Failed: " + b.Message
		}
		return "Failed"
	case Incomplete:
		return "Incomplete: " + b.Message
	case Pending:
		// A code step that builds, or a pass paused by another block.
		if b.Message != "" {
			return "Pending: " + b.Message
		}
		return "Pending"
	case Applying:
		return "Applying"
	}
	return "Applied"
}

// Store keeps the newest status.
type Store struct {
	cur  Status
	have bool
}

// Merge applies a pushed status unless it is not newer than the one held. It
// reports whether the store changed.
func (s *Store) Merge(st Status) bool {
	if s.have && st.Seq <= s.cur.Seq {
		return false
	}
	s.cur, s.have = st, true
	return true
}

// Replace takes a fetched status as the truth: a restarted server counts its
// sequence from the start again.
func (s *Store) Replace(st Status) { s.cur, s.have = st, true }

// Current returns the status held, and whether there is one.
func (s *Store) Current() (Status, bool) { return s.cur, s.have }

// Shape is the glyph of a status dot. Color alone never carries the state.
type Shape int

const (
	Hollow Shape = iota // pending: an empty circle
	Ring                // applying: a ring with a hole
	Solid               // applied: a filled circle
	Cross               // failed: an X
	Pause               // waiting: two bars
	Dash                // incomplete: an empty circle with a bar across
)

// RGB is a color in 8-bit channels.
type RGB struct{ R, G, B uint8 }

// Dot is how a status is drawn.
type Dot struct {
	Shape Shape
	Color RGB
	Label string
}

// DotFor returns the dot of a state.
func DotFor(s State) Dot {
	switch s {
	case Applying:
		return Dot{Ring, RGB{0x25, 0x63, 0xeb}, "Applying"}
	case Applied:
		return Dot{Solid, RGB{0x16, 0xa3, 0x4a}, "Applied"}
	case Failed:
		return Dot{Cross, RGB{0xdc, 0x26, 0x26}, "Failed"}
	case Waiting:
		return Dot{Pause, RGB{0xd9, 0x77, 0x06}, "Waiting for confirmation"}
	case Incomplete:
		return Dot{Dash, RGB{0x7c, 0x3a, 0xed}, "Incomplete"}
	}
	return Dot{Hollow, RGB{0x5b, 0x56, 0x48}, "Pending"}
}

// DotFor returns the dot of a block, or false when the block has no entry.
func (s Status) DotFor(id string) (Dot, bool) {
	b, ok := s.Block(id)
	if !ok {
		return Dot{}, false
	}
	return DotFor(b.State), true
}

// ChipText is the text of the top bar chip.
func ChipText(s Status) string {
	switch s.State {
	case Waiting:
		// Short, so the top bar keeps one row; the title has the rest.
		return "Draft · confirm"
	case Incomplete:
		// Part of the draft applied; the blocks say what they miss. Short,
		// so the top bar keeps one row on a tablet.
		return "Draft · partial"
	}
	return "Draft · " + string(s.State)
}

// ChipTitle is the tooltip of the top bar chip.
func ChipTitle(s Status) string {
	switch s.State {
	case Incomplete:
		return "Draft · partial: some blocks are incomplete, everything else applied."
	case Waiting:
		return "Draft · confirm changes: destructive steps wait for your confirmation."
	}
	return ChipText(s)
}

// Line is one row of the chip's panel: a block that is not simply applied.
type Line struct {
	Block string // "" for the draft as a whole
	State State
	Text  string
}

// PanelView is what the chip's panel shows: Lines, or Empty when there are
// none.
type PanelView struct {
	Lines []Line
	Empty string
}

// Panel lists the blocks of the status that are not simply applied, in the
// server's order, each with what it misses, why it failed or what it waits
// for. name gives a block's display name; a block with none shows its ID.
func Panel(s Status, name func(id string) string) PanelView {
	var v PanelView
	for _, b := range s.Blocks {
		if b.State == Applied {
			continue
		}
		title := cmp.Or(b.Name, b.ID)
		if name != nil {
			title = cmp.Or(name(b.ID), title)
		}
		text := s.BlockLine(b.ID)
		if b.State == Waiting {
			var steps []string
			for _, st := range b.Steps {
				steps = append(steps, st.Description)
			}
			text = "Waiting for confirmation"
			if len(steps) > 0 {
				text += ": " + strings.Join(steps, "; ")
			}
		}
		v.Lines = append(v.Lines, Line{Block: b.ID, State: b.State, Text: title + ": " + text})
	}
	if len(v.Lines) == 0 {
		switch s.State {
		case Applied:
			v.Empty = "Everything in the draft is applied."
		case Failed:
			v.Lines = []Line{{State: Failed, Text: "Failed: " + cmp.Or(s.Message, "the draft cannot apply.")}}
		default:
			v.Empty = "The draft is " + string(s.State) + "."
		}
	}
	return v
}

// StaleMessage is shown when the server refuses a confirmation because the
// plan changed.
const StaleMessage = "The plan changed. Review it again."

// Group is the destructive steps of one block, for the dialog.
type Group struct {
	Block string
	Title string
	Steps []string
}

// DialogView is what the confirmation dialog shows.
type DialogView struct {
	Open           bool
	PlanID         string
	Groups         []Group
	ConfirmEnabled bool
	// ConfirmLabel names the destructive action, for example "Drop 2 tables".
	ConfirmLabel string
	Error        string
}

// confirmLabel words the confirmation button for the destructive steps;
// more says the pass holds other steps that confirming applies too.
func confirmLabel(actions []string, more bool) string {
	n := len(actions)
	plural := func(one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}
	verbs := map[string]string{"drop_table": "Drop", "rebuild_table": "Rebuild"}
	if v := verbs[actions[0]]; v != "" && !slices.ContainsFunc(actions, func(a string) bool { return a != actions[0] }) {
		if more {
			return fmt.Sprintf("Apply plan and %s %d %s", strings.ToLower(v), n, plural("table", "tables"))
		}
		return fmt.Sprintf("%s %d %s", v, n, plural("table", "tables"))
	}
	if more {
		return fmt.Sprintf("Apply plan with %d destructive %s", n, plural("change", "changes"))
	}
	return fmt.Sprintf("Apply %d destructive %s", n, plural("change", "changes"))
}

// Dialog is the state of the confirmation dialog. The zero value is ready.
type Dialog struct {
	dismissed string // the plan ID the person cancelled
	busy      bool
	err       string
	errPlan   string // the plan ID the error belongs to
	sending   string // the plan ID being confirmed
}

// View derives the dialog from the current status. name gives a block's
// display name; a block with no name is shown by its ID.
func (d *Dialog) View(st Status, name func(id string) string) DialogView {
	if d.err != "" && d.errPlan != st.PlanID {
		d.err = ""
	}
	v := DialogView{Error: d.err}
	if st.State != Waiting || st.PlanID == "" || d.dismissed == st.PlanID {
		return v
	}
	v.Open, v.PlanID, v.ConfirmEnabled = true, st.PlanID, !d.busy
	var actions []string
	more := false
	for _, b := range st.Blocks {
		if len(b.Steps) == 0 {
			continue
		}
		g := Group{Block: b.ID, Title: cmp.Or(b.Name, b.ID)}
		if name != nil {
			if n := name(b.ID); n != "" {
				g.Title = n
			}
		}
		for _, s := range b.Steps {
			// Confirming applies every listed step; the ones that lose no
			// data say what they are.
			if !s.Destructive() {
				more = true
				g.Steps = append(g.Steps, strings.ToUpper(s.Safety[:1])+s.Safety[1:]+": "+s.Description)
				continue
			}
			g.Steps = append(g.Steps, s.Description)
			actions = append(actions, s.Action)
		}
		v.Groups = append(v.Groups, g)
	}
	v.ConfirmLabel = "Confirm"
	if len(actions) > 0 {
		v.ConfirmLabel = confirmLabel(actions, more)
	}
	return v
}

// Cancel closes the dialog for this plan. The plan stays waiting.
func (d *Dialog) Cancel(st Status) {
	d.dismissed = st.PlanID
	d.err = ""
}

// Reopen shows the dialog again (the chip was pressed).
func (d *Dialog) Reopen() { d.dismissed = "" }

// Begin starts a confirmation. It returns the plan ID to send, or false when
// nothing is waiting or one is in flight already.
func (d *Dialog) Begin(st Status) (string, bool) {
	if d.busy || st.State != Waiting || st.PlanID == "" {
		return "", false
	}
	d.busy, d.err, d.sending = true, "", st.PlanID
	return st.PlanID, true
}

// Finish records the answer to the confirmation. Status 0 is a transport
// failure.
func (d *Dialog) Finish(status int, body string) {
	d.busy = false
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal([]byte(body), &e)
	d.errPlan = d.sending
	switch {
	case status == 200:
		d.dismissed = d.sending // do not flash open again on a late status
	case status == 409 && e.Code == "stale_plan":
		d.err = StaleMessage
	case e.Error != "":
		d.err = e.Error
	case status == 0:
		d.err = "Cannot reach the server."
	default:
		d.err = fmt.Sprintf("The server said %d.", status)
	}
}
