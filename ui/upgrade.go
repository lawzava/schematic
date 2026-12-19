//go:build js

package main

import (
	"syscall/js"

	"github.com/lawzava/schematic/ui/upgrademodel"
)

// upgradeCSS styles the stack upgrade notice and the draft upgrade dialog.
// The steps reuse the promote dialog's step styles.
const upgradeCSS = `
.sc-upgrade-notice { position: fixed; z-index: 14; left: calc(var(--sc-left, 100px) + 4px); top: calc(var(--sc-top) + 8px + env(safe-area-inset-top)); box-sizing: border-box; display: flex; align-items: center; gap: 8px; max-width: min(520px, calc(100vw - var(--sc-left, 100px) - 28px)); padding: 2px 4px 2px 12px; border: 2px solid #d97706; border-radius: 10px; background: #fffbeb; color: #2b2b2b; font: 14px system-ui, sans-serif; box-shadow: 2px 3px 0 #2b2b2b33; }
.sc-upgrade-notice[hidden] { display: none; }
.sc-upgrade-notice .sc-btn { flex: none; box-sizing: border-box; min-width: 44px; min-height: 44px; padding: 0 12px; }
#sc-upgrade-text { overflow-wrap: anywhere; }
#sc-upgrade-dialog { width: min(100%, 560px); }
#sc-upgrade-dialog h2 { margin: 0 0 8px; }
#sc-upgrade-dialog h3 { margin: 12px 0 4px; font-size: 14px; }
#sc-upgrade-dialog ul { margin: 0; padding: 0; list-style: none; display: flex; flex-direction: column; gap: 6px; }
#sc-upgrade-warning { margin: 8px 0; padding: 8px; border: 2px solid #b91c1c; border-radius: 8px; background: #fee2e2; color: #7f1d1d; font: 600 14px/1.4 system-ui; }
#sc-upgrade-warning[hidden] { display: none; }
#sc-upgrade-msg { min-height: 1.4em; margin: 8px 0; font-size: 13px; overflow-wrap: anywhere; }
#sc-upgrade-msg.err { color: #b91c1c; }
#sc-upgrade-msg.ok { color: #166534; }
#sc-upgrade-dialog .sc-row .sc-btn, #sc-upgrade-dialog .sc-row button { min-height: 44px; }
@media (max-width: 600px) { .sc-upgrade-notice { left: 8px; max-width: calc(100vw - 16px); } }
`

// upgradeUI shows that a newer stack is available and opens its plan. The
// draft's plan has a dialog of its own; prod's is the promote dialog, since
// prod upgrades only through a promote. Everything here runs on the UI loop.
type upgradeUI struct {
	c      *appChrome
	s      *scope
	target upgrademodel.Target
	dialog upgrademodel.Dialog

	notice, text, review                                       js.Value
	overlay, dlg, title, intro, warning, list, msg, cancel, ok js.Value
}

func newUpgradeUI(c *appChrome) *upgradeUI {
	u := &upgradeUI{c: c, s: c.s}
	s := u.s
	document.Get("head").Call("appendChild", s.text("style", "", upgradeCSS))
	u.notice = s.el("div", "sc-upgrade-notice", "id", "sc-upgrade-notice", "role", "status")
	u.text = s.text("span", "", "Stack upgrade available", "id", "sc-upgrade-text")
	u.review = s.text("button", "sc-btn", "Review", "id", "sc-upgrade-review", "type", "button")
	appendAll(u.notice, u.text, u.review)
	u.notice.Set("hidden", true)
	document.Get("body").Call("appendChild", u.notice)
	s.listen(u.review, "click", func(js.Value) { u.onReview() })
	return u
}

// mount adds the draft upgrade dialog to the page.
func (u *upgradeUI) mount() {
	s := u.s
	u.overlay = s.el("div", "sc-overlay")
	u.dlg = s.el("div", "sc-dialog", "id", "sc-upgrade-dialog", "role", "dialog", "aria-modal", "true", "aria-labelledby", "sc-upgrade-title")
	u.title = s.text("h2", "", "Upgrade the draft stack", "id", "sc-upgrade-title")
	u.intro = s.el("p", "", "id", "sc-upgrade-intro")
	u.warning = s.el("div", "", "id", "sc-upgrade-warning", "role", "alert")
	u.warning.Set("hidden", true)
	u.list = s.el("div", "", "id", "sc-upgrade-steps")
	u.msg = s.el("div", "", "id", "sc-upgrade-msg", "role", "alert")
	u.cancel = s.text("button", "", "Cancel", "id", "sc-upgrade-cancel", "type", "button")
	u.ok = s.text("button", "primary", "Upgrade draft", "id", "sc-upgrade-confirm", "type", "button")
	row := s.el("div", "sc-row")
	appendAll(row, u.cancel, u.ok)
	appendAll(u.dlg, u.title, u.intro, u.warning, u.list, u.msg, row)
	u.overlay.Call("appendChild", u.dlg)
	document.Get("body").Call("appendChild", u.overlay)
	s.listen(u.cancel, "click", func(js.Value) { u.dialog.Close(); u.renderDialog() })
	s.listen(u.ok, "click", func(js.Value) { u.doUpgrade() })
	s.listen(global, "keydown", func(e js.Value) {
		if u.dialog.IsOpen() && e.Get("key").String() == "Escape" {
			u.dialog.Close()
			u.renderDialog()
		}
	})
}

// render shows or hides the notice from the draft and prod statuses.
func (u *upgradeUI) render() {
	draft, have := u.c.plan.current()
	draftAvail := have && draft.UpgradeAvailable
	prodAvail := u.c.promote.have && u.c.promote.st.UpgradeAvailable
	t := upgrademodel.NoticeFor(draftAvail, prodAvail)
	var from, to string
	switch t {
	case upgrademodel.Draft:
		from, to = draft.Stack, draft.StackCurrent
	case upgrademodel.Prod:
		from, to = u.c.promote.st.StackVersion, u.c.promote.st.StackCurrent
	}
	changed := t != u.target
	u.target = t
	u.notice.Set("hidden", t == upgrademodel.None)
	if t != upgrademodel.None {
		hint := t.Hint(from, to)
		u.text.Set("textContent", t.Text())
		u.review.Call("setAttribute", "title", hint)
		u.review.Call("setAttribute", "aria-label", "Review: "+hint)
		u.notice.Call("setAttribute", "data-target", string(t))
	}
	if changed {
		u.c.publishControls()
	}
}

// onReview opens the plan of the environment the notice points at.
func (u *upgradeUI) onReview() {
	switch u.target {
	case upgrademodel.Draft:
		go func() {
			status, body := u.c.a.live.fetchDraftUpgrade()
			u.c.a.insp.loop.post(func() {
				if status != 200 {
					u.c.notice(promoteError(status, body))
					return
				}
				p, err := upgrademodel.ParsePlan([]byte(body))
				if err != nil {
					u.c.notice("The server sent an unreadable upgrade plan.")
					return
				}
				u.dialog.OpenPlan(p)
				u.renderDialog()
				u.cancel.Call("focus") // the safe choice has the focus
			})
		}()
	case upgrademodel.Prod:
		u.c.promote.startUpgrade()
	}
}

// doUpgrade sends the upgrade of the draft plan on screen.
func (u *upgradeUI) doUpgrade() {
	if _, _, ok := u.dialog.Begin(); !ok {
		return
	}
	u.renderDialog()
	go func() {
		status, body := u.c.a.live.upgradeDraft()
		u.c.a.insp.loop.post(func() {
			u.dialog.Finish(status, body)
			u.renderDialog()
			go u.c.a.live.fetchPlan()
			go u.c.a.live.fetchPromote()
		})
	}()
}

func (u *upgradeUI) renderDialog() {
	if !u.overlay.Truthy() {
		return
	}
	v := u.dialog.View(u.c.plan.blockName)
	open := u.overlay.Get("classList").Call("contains", "open").Bool()
	if !v.Open {
		if open {
			u.overlay.Get("classList").Call("remove", "open")
			u.c.publishControls()
		}
		return
	}
	s := u.s
	u.title.Set("textContent", v.Title)
	u.intro.Set("textContent", v.Intro)
	u.warning.Set("hidden", v.Warning == "")
	u.warning.Set("textContent", v.Warning)
	frag := document.Call("createDocumentFragment")
	for _, g := range v.Groups {
		sec := s.el("section", "sc-plan-group", "aria-label", g.Title)
		sec.Call("appendChild", s.text("h3", "", g.Title))
		ul := s.el("ul", "")
		for _, st := range g.Steps {
			li := s.el("li", "sc-pstep", "data-safety", st.Safety)
			appendAll(li, s.text("span", "sc-pstep-label", st.Label), s.text("span", "", st.Text))
			ul.Call("appendChild", li)
		}
		sec.Call("appendChild", ul)
		frag.Call("appendChild", sec)
	}
	u.list.Call("replaceChildren", frag)
	u.ok.Set("disabled", !v.ConfirmEnabled)
	if v.Busy {
		u.ok.Set("textContent", "Upgrading…")
	} else {
		u.ok.Set("textContent", "Upgrade draft")
	}
	u.ok.Set("hidden", v.Result != "")
	if v.Result != "" {
		u.cancel.Set("textContent", "Close")
	} else {
		u.cancel.Set("textContent", "Cancel")
	}
	msg, cls := "", ""
	switch {
	case v.Busy:
		msg = "Applying the plan. Prod keeps running its own stack."
	case v.Error != "":
		msg, cls = v.Error, "err"
	case v.Result != "":
		msg, cls = v.Result, "ok"
	}
	u.msg.Set("textContent", msg)
	u.msg.Set("className", cls)
	if !open {
		u.overlay.Get("classList").Call("add", "open")
	}
	u.c.publishControls()
}
