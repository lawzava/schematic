//go:build js

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"syscall/js"
	"time"

	"github.com/lawzava/schematic/ui/promotemodel"
)

// promoteCSS styles the prod chip and the promote dialog. A step shows its
// safety class as a word and a glyph as well as a color; a destructive step is
// framed and tinted, and the plan needs a check box before Promote works.
const promoteCSS = `
.sc-prod-chip { max-width: 240px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 13px; }
.sc-prod-chip[hidden] { display: none; }
.sc-prod-chip[data-state=ok] { border-color: #16a34a; }
.sc-prod-chip[data-state=busy] { border-color: #2563eb; background: #dbeafe; }
.sc-prod-chip[data-state=failed] { background: #fee2e2; border-color: #dc2626; }
#sc-promote:disabled { opacity: .5; }
#sc-promote-dialog { width: min(100%, 560px); }
#sc-promote-dialog h2 { margin: 0 0 8px; }
#sc-promote-dialog h3 { margin: 12px 0 4px; font-size: 14px; }
#sc-promote-dialog ul { margin: 0; padding: 0; list-style: none; display: flex; flex-direction: column; gap: 6px; }
.sc-pstep { padding: 6px 8px; border: 1.5px solid #cfc8b4; border-radius: 8px; background: #fff; overflow-wrap: anywhere; }
.sc-pstep-label { display: inline-block; margin-right: 6px; font: 600 12px system-ui; color: #166534; }
.sc-pstep[data-safety=disruptive] { border-color: #d97706; background: #fffbeb; }
.sc-pstep[data-safety=disruptive] .sc-pstep-label { color: #92400e; }
.sc-pstep[data-safety=destructive] { border: 2px solid #b91c1c; border-left-width: 8px; background: #fee2e2; font-weight: 600; }
.sc-pstep[data-safety=destructive] .sc-pstep-label { color: #991b1b; }
.sc-pstep[data-safety=problem] { border: 2px solid #b91c1c; background: #fee2e2; }
.sc-pstep[data-safety=problem] .sc-pstep-label { color: #991b1b; }
.sc-pstep-reason { display: block; margin-top: 2px; font: 400 12px/1.35 system-ui; color: #5b5648; }
#sc-promote-warning { margin: 8px 0; padding: 8px; border: 2px solid #b91c1c; border-radius: 8px; background: #fee2e2; color: #7f1d1d; font: 600 14px/1.4 system-ui; }
#sc-promote-warning[hidden], #sc-promote-checkrow[hidden], #sc-promote-gens[hidden] { display: none; }
.sc-promote-overlay { padding-top: calc(var(--sc-top, 64px) + 8px + env(safe-area-inset-top)); padding-bottom: calc(var(--sc-pbar, 96px) + 8px); }
.sc-promote-overlay .sc-dialog { max-height: 100%; }
/* A phone's top bar (152 px) and prompt bar left the plan about 100 px of
   steps (issue #95). The dialog is modal and its backdrop blocks the chrome
   anyway, so on a phone it takes the whole height. */
@media (max-width: 600px) { .sc-promote-overlay { padding-top: calc(8px + env(safe-area-inset-top)); padding-bottom: calc(8px + env(safe-area-inset-bottom)); } }
#sc-promote-dialog > .sc-row { position: sticky; bottom: -16px; margin: 0 -16px -16px; padding: 8px 16px 16px; background: #faf7f0; border-radius: 0 0 12px 12px; }
#sc-promote-checkrow { display: flex; align-items: center; gap: 12px; box-sizing: border-box; min-height: 56px; margin: 10px 0 4px; padding: 6px 8px; border: 1.5px solid #cfc8b4; border-radius: 8px; background: #fff; font: 14px/1.35 system-ui; cursor: pointer; }
#sc-promote-check { flex: none; width: 44px; height: 44px; margin: 0; cursor: pointer; }
#sc-promote-checklabel { flex: 1; overflow-wrap: anywhere; }
#sc-promote-msg { min-height: 1.4em; margin: 8px 0; font-size: 13px; overflow-wrap: anywhere; }
#sc-promote-msg.err { color: #b91c1c; }
#sc-promote-msg.ok { color: #166534; }
#sc-promote-gens li { font-size: 13px; }
#sc-promote-notes { margin: 8px 0; padding: 8px; border: 1.5px solid #cfc8b4; border-radius: 8px; background: #f8f6ee; font: 13px/1.4 system-ui; }
#sc-promote-notes[hidden] { display: none; }
#sc-promote-notes p { margin: 0 0 6px; font: 13px/1.4 system-ui; overflow-wrap: anywhere; }
#sc-promote-notes p:last-child { margin-bottom: 0; }
.sc-rollback { display: block; min-height: 44px; margin-top: 6px; }
.sc-pstep-use { margin: 6px 0 0; font: 400 12px/1.35 system-ui; color: #5b5648; }
`

// promoteUI is the prod side of the canvas: the chip that says what prod
// runs, the Promote button and the plan dialog. The dialog state is in
// promotemodel; everything here runs on the UI loop.
type promoteUI struct {
	c  *appChrome
	s  *scope
	st promotemodel.Status
	// have is true once a status has arrived.
	have   bool
	dialog promotemodel.Dialog
	// poll is set while a promotion runs, so the status keeps refreshing even
	// if the event stream is slow.
	polling bool
	gens    []promotemodel.Generation

	chip, button, overlay, dlg, title, intro, warning, list, checkRow, check, checkLabel js.Value
	msg, gensBox, cancel, confirm, notes                                                 js.Value
}

func newPromoteUI(c *appChrome) *promoteUI {
	u := &promoteUI{c: c, s: c.s}
	s := u.s
	document.Get("head").Call("appendChild", s.text("style", "", promoteCSS))
	u.chip = s.text("button", "sc-btn sc-prod-chip", "Live · …", "id", "sc-prod-chip", "type", "button",
		"aria-haspopup", "dialog", "title", "Live app status")
	u.chip.Set("hidden", true)
	s.listen(u.chip, "click", func(js.Value) { u.openStatus() })
	u.button = c.button("sc-promote", "Publish", func() { u.start() })
	u.button.Set("disabled", true)
	u.button.Call("setAttribute", "title", "Nothing to publish yet")
	return u
}

// mountDialog adds the dialog to the page.
func (u *promoteUI) mountDialog() {
	s := u.s
	// The overlay keeps the dialog between the top bar and the prompt bar; the
	// dialog scrolls inside.
	u.overlay = s.el("div", "sc-overlay sc-promote-overlay")
	u.dlg = s.el("div", "sc-dialog", "id", "sc-promote-dialog", "role", "dialog", "aria-modal", "true", "aria-labelledby", "sc-promote-title")
	u.title = s.text("h2", "", "Publish your draft?", "id", "sc-promote-title")
	u.intro = s.el("p", "", "id", "sc-promote-intro")
	u.warning = s.el("div", "", "id", "sc-promote-warning", "role", "alert")
	u.warning.Set("hidden", true)
	u.notes = s.el("div", "", "id", "sc-promote-notes")
	u.notes.Set("hidden", true)
	u.list = s.el("div", "", "id", "sc-promote-steps")
	u.gensBox = s.el("div", "", "id", "sc-promote-gens")
	u.gensBox.Set("hidden", true)
	// The whole row is the label, so a touch anywhere on it ticks the box.
	u.checkRow = s.el("label", "", "id", "sc-promote-checkrow")
	u.check = s.el("input", "", "type", "checkbox", "id", "sc-promote-check")
	u.checkLabel = s.el("span", "", "id", "sc-promote-checklabel")
	appendAll(u.checkRow, u.check, u.checkLabel)
	u.checkRow.Set("hidden", true)
	u.msg = s.el("div", "", "id", "sc-promote-msg", "role", "alert")
	u.cancel = s.text("button", "", "Cancel", "id", "sc-promote-cancel", "type", "button")
	u.confirm = s.text("button", "primary", "Publish", "id", "sc-promote-confirm", "type", "button")
	row := s.el("div", "sc-row")
	appendAll(row, u.cancel, u.confirm)
	appendAll(u.dlg, u.title, u.intro, u.warning, u.notes, u.list, u.gensBox, u.checkRow, u.msg, row)
	u.overlay.Call("appendChild", u.dlg)
	document.Get("body").Call("appendChild", u.overlay)

	s.listen(u.cancel, "click", func(js.Value) { u.dialog.Close(); u.render() })
	s.listen(u.confirm, "click", func(js.Value) { u.doConfirm() })
	s.listen(u.check, "change", func(js.Value) {
		u.dialog.SetChecked(u.check.Get("checked").Bool())
		u.render()
	})
	s.listen(global, "keydown", func(e js.Value) {
		if u.dialog.IsOpen() && e.Get("key").String() == "Escape" {
			u.dialog.Close()
			u.render()
		}
	})
}

// onStatus receives the prod status from an event or a fetch. Any goroutine.
func (u *promoteUI) onStatus(data string) {
	st, err := promotemodel.ParseStatus([]byte(data))
	if err != nil {
		consoleError("promote:", err.Error())
		return
	}
	u.c.a.insp.loop.post(func() {
		newProd := u.have && st.Current != nil && (u.st.Current == nil || u.st.Current.Seq != st.Current.Seq)
		u.st, u.have = st, true
		u.c.launch.sync()
		if newProd {
			u.c.launch.highlight("live")
		}
		u.c.launch.refresh()
		u.render()
		// The Runs section offers prod runs once prod runs a generation.
		u.c.a.insp.runs.setProd(st.Current != nil)
		if u.c.upgrade != nil {
			u.c.upgrade.render()
		}
		if st.Busy() && !u.polling {
			u.polling = true
			go u.poll()
		}
	})
}

// poll refreshes the status once a second while a promotion runs.
func (u *promoteUI) poll() {
	for {
		time.Sleep(time.Second)
		busy := make(chan bool, 1)
		u.c.a.insp.loop.post(func() { busy <- u.st.Busy() })
		if !<-busy {
			u.c.a.insp.loop.post(func() { u.polling = false })
			return
		}
		u.c.a.live.fetchPromote()
	}
}

// refreshSoon re-reads the status after a model change, since the Promote
// button depends on the draft head.
func (u *promoteUI) refreshSoon() {
	time.AfterFunc(600*time.Millisecond, func() { u.c.a.live.fetchPromote() })
}

// start fetches the plan and opens the dialog on it.
func (u *promoteUI) start() {
	if !u.have || !u.st.PromoteEnabled() {
		return
	}
	u.openPlan(u.c.a.live.planPromote)
}

// startUpgrade opens the dialog on the plan that moves prod to the newest
// stack. It works when the draft equals prod, unlike start.
func (u *promoteUI) startUpgrade() {
	if !u.have || !u.st.UpgradeAvailable || u.st.Busy() {
		return
	}
	u.openPlan(u.c.a.live.planPromoteUpgrade)
}

func (u *promoteUI) openPlan(plan func() (int, string)) {
	u.msg.Set("textContent", "Planning…")
	go func() {
		status, body := plan()
		u.c.a.insp.loop.post(func() {
			if status != 200 {
				u.c.notice(promoteError(status, body))
				return
			}
			p, err := promotemodel.ParsePlan([]byte(body))
			if err != nil {
				u.c.notice("The server sent an unreadable promote plan.")
				return
			}
			u.dialog.OpenPlan(p)
			u.render()
			u.focusCancel() // the safe choice has the focus
		})
	}()
}

// focusCancel gives the safe choice the focus without scrolling the dialog
// away from its title and summary.
func (u *promoteUI) focusCancel() {
	u.dlg.Set("scrollTop", 0)
	u.cancel.Call("focus", map[string]any{"preventScroll": true})
}

// startRollback fetches the plan that rolls prod back to generation seq and
// opens the same dialog on it.
func (u *promoteUI) startRollback(seq int64) {
	if !u.have || u.st.Busy() {
		return
	}
	go func() {
		status, body := u.c.a.live.planRollback(seq)
		u.c.a.insp.loop.post(func() {
			if status != 200 {
				u.dialog.Fail(promoteError(status, body))
				u.render()
				return
			}
			p, err := promotemodel.ParsePlan([]byte(body))
			if err != nil {
				u.dialog.Fail("The server sent an unreadable rollback plan.")
				u.render()
				return
			}
			u.dialog.OpenPlan(p)
			u.render()
			u.focusCancel() // the safe choice has the focus
		})
	}()
}

// openStatus shows what prod runs, with its recent generations.
func (u *promoteUI) openStatus() {
	u.dialog.OpenStatus()
	u.render()
	u.focusCancel()
	go func() {
		status, body, err := fetchJSON("GET", u.c.a.live.apiPath("/generations?env=prod&limit=10"), "")
		if err != nil || status != 200 {
			return
		}
		list, perr := promotemodel.ParseGenerations([]byte(body))
		if perr != nil {
			return
		}
		u.c.a.insp.loop.post(func() { u.gens = list; u.render() })
	}()
}

func promoteError(status int, body string) string {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &e)
	if e.Error != "" {
		return e.Error
	}
	if status == 0 {
		return "Cannot reach the server."
	}
	return fmt.Sprintf("The server said %d.", status)
}

// doConfirm sends the promotion of the plan on screen. The request returns
// when the apply is over; the status events show progress meanwhile.
func (u *promoteUI) doConfirm() {
	id, destructive, ok := u.dialog.Begin()
	if !ok {
		return
	}
	u.render()
	rollbackTo := u.dialog.RollbackTo()
	go func() {
		var status int
		var body string
		if rollbackTo > 0 {
			status, body = u.c.a.live.confirmRollback(rollbackTo, id, destructive)
		} else {
			status, body = u.c.a.live.confirmPromote(id, destructive)
		}
		u.c.a.insp.loop.post(func() {
			u.dialog.Finish(status, body)
			published := u.dialog.View(nil).ShowApps
			if published {
				u.dialog.Close()
			}
			u.render()
			if published {
				u.c.launch.published()
			}
			go u.c.a.live.fetchPromote()
		})
	}()
}

// render brings the chip, the button and the dialog in line with the state.
func (u *promoteUI) render() {
	if !u.have {
		u.chip.Set("hidden", true)
		return
	}
	u.chip.Set("hidden", false)
	text := u.st.ChipText()
	shown := u.st.ShortChipText()
	if global.Get("innerWidth").Float() <= 900 {
		shown = strings.Replace(shown, " · ", "\n", 1)
	}
	u.chip.Set("textContent", shown)
	u.chip.Call("setAttribute", "data-state", u.st.ChipState())
	u.chip.Call("setAttribute", "title", text+". Press for details.")
	u.chip.Call("setAttribute", "aria-description", text+". Press for details.")
	u.button.Set("disabled", !u.st.PromoteEnabled())
	u.button.Call("setAttribute", "title", u.st.PromoteHint())
	u.button.Call("setAttribute", "aria-description", u.st.PromoteHint())
	if !u.overlay.Truthy() {
		return
	}
	v := u.dialog.View(u.c.plan.blockName)
	if !v.Open {
		if u.overlay.Get("classList").Call("contains", "open").Bool() {
			u.overlay.Get("classList").Call("remove", "open")
			u.c.publishControls()
		}
		return
	}
	u.title.Set("textContent", v.Title)
	if v.ReadOnly {
		u.renderStatusView()
	} else {
		u.intro.Set("textContent", v.Intro)
		u.warning.Set("hidden", v.Warning == "")
		u.warning.Set("textContent", v.Warning)
		u.list.Call("replaceChildren", u.stepsFragment(v))
		u.gensBox.Set("hidden", true)
	}
	u.renderNotes(v)
	u.checkRow.Set("hidden", !v.NeedsCheck)
	u.checkLabel.Set("textContent", v.CheckLabel)
	u.check.Set("checked", v.Checked)
	u.check.Set("disabled", v.Busy)
	u.confirm.Set("hidden", !v.ShowPromote)
	u.confirm.Set("disabled", !v.PromoteEnabled)
	switch {
	case v.Busy:
		u.confirm.Set("textContent", v.BusyLabel)
	case v.ConfirmLabel != "":
		u.confirm.Set("textContent", v.ConfirmLabel)
	default:
		u.confirm.Set("textContent", "Publish")
	}
	if v.ReadOnly || v.Result != "" {
		u.cancel.Set("textContent", "Close")
	} else {
		u.cancel.Set("textContent", "Cancel")
	}
	msg, cls := "", ""
	switch {
	case v.Busy:
		msg = "Applying the plan. Prod keeps serving generation " + fmt.Sprint(u.currentSeq()) + " until every step is done."
		if len(u.st.Applied) > 0 {
			msg += " Applied so far: " + joinList(u.st.Applied) + "."
		}
	case v.Error != "":
		msg, cls = v.Error, "err"
	case v.Result != "":
		msg, cls = v.Result, "ok"
	}
	u.msg.Set("textContent", msg)
	u.msg.Set("className", cls)
	if !u.overlay.Get("classList").Call("contains", "open").Bool() {
		u.overlay.Get("classList").Call("add", "open")
	}
	u.c.publishControls()
}

// renderNotes fills the sentences a rollback plan adds above its steps.
func (u *promoteUI) renderNotes(v promotemodel.View) {
	u.notes.Set("hidden", len(v.Notes) == 0 || v.ReadOnly)
	frag := document.Call("createDocumentFragment")
	if !v.ReadOnly {
		for _, n := range v.Notes {
			frag.Call("appendChild", u.s.text("p", "", n))
		}
	}
	u.notes.Call("replaceChildren", frag)
}

func (u *promoteUI) currentSeq() int64 {
	if u.st.Current != nil {
		return u.st.Current.Seq
	}
	return 0
}

func joinList(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += "; "
		}
		out += s
	}
	return out
}

// stepsFragment draws the plan: a section per block, a framed line per step.
func (u *promoteUI) stepsFragment(v promotemodel.View) js.Value {
	s := u.s
	frag := document.Call("createDocumentFragment")
	for _, g := range v.Groups {
		sec := s.el("section", "sc-plan-group", "aria-label", g.Title)
		sec.Call("appendChild", s.text("h3", "", g.Title))
		ul := s.el("ul", "")
		for _, st := range g.Steps {
			li := s.el("li", "sc-pstep", "data-safety", st.Safety)
			appendAll(li, s.text("span", "sc-pstep-label", st.Label), s.text("span", "", st.Text))
			if st.Reason != "" {
				li.Call("appendChild", s.text("span", "sc-pstep-reason", st.Reason))
			}
			ul.Call("appendChild", li)
		}
		sec.Call("appendChild", ul)
		frag.Call("appendChild", sec)
	}
	return frag
}

// renderStatusView fills the read-only view: what prod runs, the last attempt
// and the recent generations.
func (u *promoteUI) renderStatusView() {
	s := u.s
	line := "Nothing is live yet. Publish your draft to make it live."
	if c := u.st.Current; c != nil {
		line = fmt.Sprintf("Prod runs generation %d, made from draft revision %d (stack %s).", c.Seq, c.Revision, u.st.StackVersion)
	}
	u.intro.Set("textContent", line)
	u.warning.Set("hidden", true)
	u.list.Call("replaceChildren")
	if l := u.st.Last; l != nil && u.st.State == "failed" {
		u.list.Call("appendChild", s.text("p", "", fmt.Sprintf("Generation %d did not apply. %s", l.Seq, l.Result)))
	} else if u.st.Message != "" {
		u.list.Call("appendChild", s.text("p", "", u.st.Message))
	}
	if len(u.st.Pending) > 0 {
		ul := s.el("ul", "")
		for _, p := range u.st.Pending {
			li := s.el("li", "sc-pstep", "data-safety", p.Safety)
			appendAll(li, s.text("span", "sc-pstep-label", promotemodel.SafetyLabel(p.Safety)), s.text("span", "", p.Description))
			if p.Reason != "" {
				li.Call("appendChild", s.text("span", "sc-pstep-reason", p.Reason))
			}
			ul.Call("appendChild", li)
		}
		u.list.Call("appendChild", s.text("h3", "", "Pending on prod"))
		u.list.Call("appendChild", ul)
	}
	u.gensBox.Set("hidden", len(u.gens) == 0)
	if len(u.gens) > 0 {
		ul := s.el("ul", "")
		for _, g := range u.gens {
			text := fmt.Sprintf("Generation %d · revision %d · %s", g.Seq, g.Revision, g.Status)
			li := s.el("li", "sc-pstep", "data-safety", safetyOfStatus(g.Status))
			li.Call("appendChild", s.text("span", "", text))
			if g.Result != "" {
				li.Call("appendChild", s.text("span", "sc-pstep-reason", g.ResultText()))
			}
			if note := g.SnapshotNote(); note != "" {
				li.Call("appendChild", s.text("span", "sc-pstep-reason", note))
			}
			if u.st.CanRollBackTo(g) {
				seq := g.Seq
				btn := s.text("button", "sc-btn sc-rollback", g.RollbackLabel(), "type", "button", "aria-label", g.RollbackAria(), "data-rollback", fmt.Sprint(seq))
				s.listen(btn, "click", func(js.Value) { u.startRollback(seq) })
				li.Call("appendChild", btn)
			}
			ul.Call("appendChild", li)
		}
		kids := []any{s.text("h3", "", "Generations"), ul}
		if use := u.st.Snapshots; use != nil {
			kids = append(kids, s.text("p", "sc-pstep-use", use.Summary()))
		}
		u.gensBox.Call("replaceChildren", kids...)
	}
}

func safetyOfStatus(status string) string {
	if status == "failed" {
		return "disruptive"
	}
	return "safe"
}
