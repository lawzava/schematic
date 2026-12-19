// Package upgrademodel holds what the canvas shows about a stack upgrade
// (M5.3): the notice that one is available and the dialog of the draft's
// upgrade plan. Prod's upgrade plan reuses the promote dialog. It parses the
// server's plan and has no browser, Gio or network dependencies.
package upgrademodel

import (
	"encoding/json"
	"fmt"

	"github.com/lawzava/schematic/ui/promotemodel"
)

// Target is the environment the notice's Review button opens.
type Target string

// Targets.
const (
	None  Target = ""
	Draft Target = "draft"
	Prod  Target = "prod"
)

// NoticeFor picks the environment to review: the draft first, since prod
// follows it through a promote.
func NoticeFor(draftAvailable, prodAvailable bool) Target {
	switch {
	case draftAvailable:
		return Draft
	case prodAvailable:
		return Prod
	}
	return None
}

// Text is the notice. It is the same for both environments.
func (t Target) Text() string {
	if t == None {
		return ""
	}
	return "Stack upgrade available"
}

// Hint says what Review opens, for the button's title.
func (t Target) Hint(from, to string) string {
	switch t {
	case Draft:
		return fmt.Sprintf("Review moving the draft from stack %s to %s", from, to)
	case Prod:
		return fmt.Sprintf("Review the promote plan that moves prod from stack %s to %s", from, to)
	}
	return ""
}

// Step is one line of the draft's upgrade plan.
type Step struct {
	Block       string `json:"block"`
	Key         string `json:"key"`
	Action      string `json:"action"`
	Safety      string `json:"safety"`
	Description string `json:"description"`
}

// Plan is GET .../plan/upgrade.
type Plan struct {
	Available   bool     `json:"available"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	Revision    int64    `json:"revision"`
	Steps       []Step   `json:"steps"`
	Destructive bool     `json:"destructive"`
	Empty       bool     `json:"empty"`
	Problems    []string `json:"problems"`
}

// ParsePlan decodes a plan and rejects an unknown safety class.
func ParsePlan(data []byte) (Plan, error) {
	var p Plan
	if err := json.Unmarshal(data, &p); err != nil {
		return Plan{}, fmt.Errorf("upgrade plan: %w", err)
	}
	for _, s := range p.Steps {
		switch s.Safety {
		case "safe", "disruptive", "destructive":
		default:
			return Plan{}, fmt.Errorf("upgrade plan: unknown safety class %q", s.Safety)
		}
	}
	return p, nil
}

// StepView is one step as the dialog draws it.
type StepView struct {
	Text   string
	Label  string
	Safety string
}

// Group is the steps of one block.
type Group struct {
	Block string
	Title string
	Steps []StepView
}

// View is what the draft upgrade dialog shows.
type View struct {
	Open  bool
	Title string
	Intro string
	// Groups are the plan's steps by block, in plan order.
	Groups []Group
	// Warning is shown above a plan with destructive steps.
	Warning string
	// ConfirmEnabled says the Upgrade button works.
	ConfirmEnabled bool
	Busy           bool
	Error, Result  string
}

// Dialog is the state of the draft upgrade dialog. The zero value is closed.
type Dialog struct {
	open, busy bool
	plan       *Plan
	err        string
	result     string
}

// OpenPlan shows a freshly fetched plan.
func (d *Dialog) OpenPlan(p Plan) {
	d.open, d.plan, d.busy, d.err, d.result = true, &p, false, "", ""
}

// Close hides the dialog.
func (d *Dialog) Close() { d.open = false }

// IsOpen reports whether the dialog is shown.
func (d *Dialog) IsOpen() bool { return d.open }

func (d *Dialog) canUpgrade() bool {
	return d.open && d.plan != nil && d.plan.Available && len(d.plan.Problems) == 0 && !d.busy && d.result == ""
}

// Begin starts the upgrade of the plan on screen. It returns false when the
// button is not allowed now.
func (d *Dialog) Begin() (from, to string, ok bool) {
	if !d.canUpgrade() {
		return "", "", false
	}
	d.busy, d.err = true, ""
	return d.plan.From, d.plan.To, true
}

// Finish records the answer to the upgrade request. Status 0 is a transport
// failure. A 200 carries the draft plan status: a waiting one means a
// destructive step needs its own confirmation.
func (d *Dialog) Finish(status int, body string) {
	d.busy = false
	var e struct {
		Error string `json:"error"`
		State string `json:"state"`
	}
	_ = json.Unmarshal([]byte(body), &e)
	switch {
	case status == 200 && e.State == "waiting":
		d.result = "The draft moved to the new stack. A destructive step waits for you to confirm it."
	case status == 200:
		to := ""
		if d.plan != nil {
			to = d.plan.To
		}
		d.result = "The draft now runs stack " + to + "."
	case e.Error != "":
		d.err = e.Error
	case status == 0:
		d.err = "Cannot reach the server."
	default:
		d.err = fmt.Sprintf("The server said %d.", status)
	}
}

// View derives the dialog. nameOf gives a block's display name; an empty
// answer keeps the block ID.
func (d *Dialog) View(nameOf func(id string) string) View {
	v := View{Open: d.open, Busy: d.busy, Error: d.err, Result: d.result}
	if !d.open || d.plan == nil {
		return v
	}
	p := d.plan
	v.Title = "Upgrade the draft stack"
	v.ConfirmEnabled = d.canUpgrade()
	switch {
	case !p.Available:
		v.Intro = "The draft already runs the newest stack."
		return v
	case len(p.Problems) > 0:
		v.Intro = fmt.Sprintf("The draft does not compile with stack %s. Fix it first:", p.To)
		g := Group{Title: "Problems"}
		for _, m := range p.Problems {
			g.Steps = append(g.Steps, StepView{Text: m, Label: promotemodel.SafetyLabel("destructive"), Safety: "destructive"})
		}
		v.Groups = []Group{g}
		return v
	}
	v.Intro = fmt.Sprintf("The draft moves from stack %s to %s. Prod keeps running its own stack until you promote.", p.From, p.To)
	if p.Empty {
		v.Intro += " No block changes: upgrading only moves the pin."
	}
	var cur *Group
	for _, s := range p.Steps {
		if cur == nil || cur.Block != s.Block {
			title := s.Block
			if nameOf != nil {
				if n := nameOf(s.Block); n != "" {
					title = n
				}
			}
			v.Groups = append(v.Groups, Group{Block: s.Block, Title: title})
			cur = &v.Groups[len(v.Groups)-1]
		}
		cur.Steps = append(cur.Steps, StepView{Text: s.Description, Label: promotemodel.SafetyLabel(s.Safety), Safety: s.Safety})
	}
	if p.Destructive {
		v.Warning = "This upgrade removes data from the draft. You confirm that in a second step."
	}
	return v
}
