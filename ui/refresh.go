//go:build js

package main

import (
	"syscall/js"

	"github.com/lawzava/schematic/ui/envmodel"
	"github.com/lawzava/schematic/ui/refreshmodel"
)

// refreshCSS styles the draft data refresh dialog (M5.4).
const refreshCSS = `
#sc-refresh-dialog { width: min(100%, 520px); }
#sc-refresh-dialog h2 { margin: 0 0 8px; }
#sc-refresh-text { margin: 8px 0; padding: 8px; border: 2px solid #b45309; border-radius: 8px; background: #fffbeb; color: #2b2b2b; font: 600 14px/1.4 system-ui, sans-serif; overflow-wrap: anywhere; }
#sc-refresh-notes { margin: 8px 0; padding-left: 20px; font: 14px/1.4 system-ui, sans-serif; }
#sc-refresh-notes li { margin: 4px 0; overflow-wrap: anywhere; }
#sc-refresh-notes:empty { display: none; }
#sc-refresh-msg { min-height: 1.4em; margin: 8px 0; font-size: 13px; overflow-wrap: anywhere; }
#sc-refresh-msg.err { color: #b91c1c; }
#sc-refresh-msg.ok { color: #166534; }
#sc-refresh-dialog .sc-row button { min-height: 44px; }
`

// refreshUI is the "Refresh draft data from prod" dialog. The Environment
// panel opens it; the server words what is replaced and what is kept, and the
// refresh needs the confirm button. Everything here runs on the UI loop.
type refreshUI struct {
	c      *appChrome
	s      *scope
	dialog refreshmodel.Dialog

	overlay, dlg, title, text, notes, msg, cancel, ok js.Value
}

func newRefreshUI(c *appChrome) *refreshUI { return &refreshUI{c: c, s: c.s} }

func (u *refreshUI) mount() {
	s := u.s
	document.Get("head").Call("appendChild", s.text("style", "", refreshCSS))
	u.overlay = s.el("div", "sc-overlay")
	u.dlg = s.el("div", "sc-dialog", "id", "sc-refresh-dialog", "role", "alertdialog", "aria-modal", "true",
		"aria-labelledby", "sc-refresh-title", "aria-describedby", "sc-refresh-text")
	u.title = s.text("h2", "", "Refresh draft data from prod", "id", "sc-refresh-title")
	u.text = s.el("p", "", "id", "sc-refresh-text")
	u.notes = s.el("ul", "", "id", "sc-refresh-notes")
	u.msg = s.el("div", "", "id", "sc-refresh-msg", "role", "status")
	u.cancel = s.text("button", "", "Cancel", "id", "sc-refresh-cancel", "type", "button")
	u.ok = s.text("button", "primary", "Replace draft data", "id", "sc-refresh-confirm", "type", "button")
	row := s.el("div", "sc-row")
	appendAll(row, u.cancel, u.ok)
	appendAll(u.dlg, u.title, u.text, u.notes, u.msg, row)
	u.overlay.Call("appendChild", u.dlg)
	document.Get("body").Call("appendChild", u.overlay)
	s.listen(u.cancel, "click", func(js.Value) { u.close() })
	s.listen(u.ok, "click", func(js.Value) { u.confirm() })
	s.listen(global, "keydown", func(e js.Value) {
		if u.dialog.IsOpen() && e.Get("key").String() == "Escape" {
			u.close()
		}
	})
}

func (u *refreshUI) close() {
	u.dialog.Close()
	u.render()
	if b := document.Call("getElementById", "sc-envvals-refresh"); b.Truthy() {
		b.Call("focus")
	}
}

// open fetches the preview and shows it.
func (u *refreshUI) open() {
	go func() {
		status, body, err := fetchJSON("GET", u.c.a.live.apiPath("/environments/draft/refresh"), "")
		u.c.a.insp.loop.post(func() {
			if err != nil || status != 200 {
				u.c.env.setStatus(envmodel.ErrorMessage(status, body), true)
				return
			}
			p, perr := refreshmodel.ParsePreview([]byte(body))
			if perr != nil {
				u.c.env.setStatus("The server sent an unreadable refresh preview.", true)
				return
			}
			u.dialog.Open(p)
			u.render()
			u.cancel.Call("focus") // the safe choice has the focus
		})
	}()
}

// confirm sends the refresh of the generation on screen.
func (u *refreshUI) confirm() {
	gen, ok := u.dialog.Begin()
	if !ok {
		return
	}
	u.render()
	body := refreshmodel.ConfirmBody(u.c.a.live.session, gen)
	go func() {
		status, resp, err := fetchJSON("POST", u.c.a.live.apiPath("/environments/draft/refresh"), body)
		if err != nil {
			status = 0
		}
		u.c.a.insp.loop.post(func() {
			u.dialog.Finish(status, resp)
			u.render()
			go u.c.a.live.fetchPlan()
		})
	}()
}

func (u *refreshUI) render() {
	v := u.dialog.View()
	cl := u.overlay.Get("classList")
	if !v.Open {
		if cl.Call("contains", "open").Bool() {
			cl.Call("remove", "open")
			u.c.publishControls()
		}
		return
	}
	s := u.s
	u.title.Set("textContent", v.Title)
	u.text.Set("textContent", v.Text)
	frag := document.Call("createDocumentFragment")
	for _, n := range v.Notes {
		frag.Call("appendChild", s.text("li", "", n))
	}
	u.notes.Call("replaceChildren", frag)
	u.ok.Set("textContent", v.ConfirmLabel)
	u.ok.Set("disabled", !v.ConfirmEnabled)
	u.ok.Set("hidden", v.Result != "" || (!v.ConfirmEnabled && !v.Busy))
	if v.Result != "" || !v.ConfirmEnabled && !v.Busy {
		u.cancel.Set("textContent", "Close")
	} else {
		u.cancel.Set("textContent", "Cancel")
	}
	msg, cls := "", ""
	switch {
	case v.Busy:
		msg = "Copying prod data. Draft requests wait until the copy is in place."
	case v.Error != "":
		msg, cls = v.Error, "err"
	case v.Result != "":
		msg, cls = v.Result, "ok"
	}
	u.msg.Set("textContent", msg)
	u.msg.Set("className", cls)
	if !cl.Call("contains", "open").Bool() {
		cl.Call("add", "open")
	}
	u.c.publishControls()
}
