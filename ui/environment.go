//go:build js

package main

import (
	"strings"
	"syscall/js"

	"github.com/lawzava/schematic/ui/chromemodel"
	"github.com/lawzava/schematic/ui/envmodel"
)

// environmentCSS styles the Environment panel. Values are shown with
// textContent only; a secret is never present in the page, only its name.
const environmentCSS = `
#sc-envvals { left:var(--sc-left,100px); gap:8px; }
#sc-envvals[hidden], #sc-envvals [hidden] { display:none; }
.sc-env-note { margin:0; font-size:13px; color:#5b5648; }
#sc-envvals-list { display:flex; flex-direction:column; gap:8px; }
#sc-envvals > * { flex:none; }
.sc-env-row { display:flex; align-items:center; gap:8px; padding:6px 8px; border:1.5px solid #cfc8b4; border-radius:8px; background:#fff; }
.sc-env-row-main { flex:1 1 auto; min-width:0; display:flex; flex-direction:column; text-align:left; background:none; border:0; padding:2px 0; font:inherit; color:inherit; cursor:pointer; min-height:44px; justify-content:center; }
.sc-env-name { font:600 14px/1.3 ui-monospace,monospace; overflow-wrap:anywhere; }
.sc-env-line { font-size:12px; color:#5b5648; overflow-wrap:anywhere; }
#sc-envvals-form { display:flex; flex-direction:column; gap:4px; flex:none; }
#sc-envvals-data { display:flex; flex-direction:column; gap:4px; padding:8px; border:1.5px solid #cfc8b4; border-radius:8px; background:#fff; }
#sc-envvals-data .sc-btn { min-height:44px; }
#sc-envvals-list { margin-top:4px; padding-top:8px; border-top:2px solid #cfc8b4; flex:none; }
#sc-envvals-form label { font-weight:600; font-size:14px; }
#sc-envvals-form input, #sc-envvals-form select, #sc-envvals > select { display:block; box-sizing:border-box; width:100%; min-height:44px; padding:8px 10px; font:16px system-ui,sans-serif; border:2px solid #2b2b2b; border-radius:8px; background:#fff; color:#2b2b2b; }
.sc-env-status { margin:0; min-height:20px; font-size:13px; overflow-wrap:anywhere; }
.sc-env-status.err { color:#b91c1c; }
@media(max-width:600px) { #sc-envvals { left:4px; right:4px; top:calc(var(--sc-top) + 8px + env(safe-area-inset-top)); bottom:max(calc(var(--sc-kb,0px) + 156px),calc(156px + env(safe-area-inset-bottom))); width:auto; max-width:none; } }
`

// envNamesList is the datalist the credential fields of the inspector use.
const envNamesList = "sc-env-names"

// environmentUI is the Environment panel: the values and secrets of the draft
// environment (M4.6). A secret can be set, replaced and removed but never
// read: the server does not return it, and the value field is cleared as
// soon as it is sent.
type environmentUI struct {
	c    *appChrome
	s    *scope
	rows *scope
	open bool
	list []envmodel.Entry
	// loaded is true once a list has arrived, so the pickers know it.
	loaded bool
	// env is the environment the panel shows and writes: draft, or prod
	// (M5.1). draftList feeds the credential pickers of the inspector
	// whichever one is shown.
	env       string
	draftList []envmodel.Entry
	envPick   js.Value
	note      js.Value
	// dataBox holds the draft data refresh; only the draft view shows it.
	dataBox js.Value

	panel, listBox, form, name, kind, value, save, status, names js.Value
}

func newEnvironmentUI(c *appChrome) *environmentUI {
	return &environmentUI{c: c, s: c.s, env: envmodel.Env}
}

func (u *environmentUI) mount() {
	s := u.s
	document.Get("head").Call("appendChild", s.text("style", "", environmentCSS))
	// The pickers of the inspector's credential fields.
	u.names = s.el("datalist", "", "id", envNamesList)
	document.Get("body").Call("appendChild", u.names)

	u.panel = s.el("aside", "sc-chrome-panel", "id", "sc-envvals", "aria-label", "Environment values and secrets")
	u.panel.Set("hidden", true)
	head := s.el("div", "sc-panel-head")
	closeBtn := u.c.button("sc-envvals-close", "×", func() { u.set(false); document.Call("getElementById", "sc-env-toggle").Call("focus") })
	closeBtn.Call("setAttribute", "aria-label", "Close environment")
	appendAll(head, s.text("h2", "", "Environment"), closeBtn)
	u.envPick = s.el("select", "", "id", "sc-envvals-env", "aria-label", "Environment")
	u.envPick.Call("appendChild", s.text("option", "", "Draft", "value", "draft"))
	u.envPick.Call("appendChild", s.text("option", "", "Prod", "value", "prod"))
	s.listen(u.envPick, "change", func(js.Value) {
		u.env = u.envPick.Get("value").String()
		u.list, u.loaded = nil, false
		u.syncNote()
		u.setStatus("", false)
		u.render()
		u.load()
	})
	u.note = s.el("p", "sc-env-note")
	note := u.note
	// Draft data (M5.4): a copy of prod, refreshed only on request.
	u.dataBox = s.el("div", "", "id", "sc-envvals-data", "role", "group", "aria-label", "Draft data")
	refresh := u.c.button("sc-envvals-refresh", "Refresh draft data from prod", func() { u.c.refresh.open() })
	appendAll(u.dataBox, s.text("p", "sc-env-note", "Draft data is a copy of prod, refreshed only when you ask."), refresh)
	u.syncNote()
	u.listBox = s.el("div", "", "id", "sc-envvals-list", "aria-live", "polite")

	u.form = s.el("div", "", "id", "sc-envvals-form", "role", "group", "aria-label", "Set a value or secret")
	u.name = s.el("input", "", "type", "text", "id", "sc-envvals-name", "autocomplete", "off", "autocapitalize", "none", "spellcheck", "false", "placeholder", "MAIL_KEY", "aria-label", "Name", "maxlength", "64")
	u.kind = s.el("select", "", "id", "sc-envvals-kind", "aria-label", "Kind")
	u.kind.Call("appendChild", s.text("option", "", "Secret (write-only)", "value", "secret"))
	u.kind.Call("appendChild", s.text("option", "", "Plain value", "value", "value"))
	u.value = s.el("input", "", "type", "password", "id", "sc-envvals-value", "autocomplete", "new-password", "autocapitalize", "none", "spellcheck", "false", "placeholder", "Value", "aria-label", "Value")
	u.save = u.c.button("sc-envvals-save", "Save", func() { u.submit() })
	u.save.Set("className", "sc-btn primary")
	u.status = s.el("p", "sc-env-status", "id", "sc-envvals-status", "role", "status")
	appendAll(u.form,
		s.text("label", "", "Name", "for", "sc-envvals-name"), u.name,
		s.text("label", "", "Kind", "for", "sc-envvals-kind"), u.kind,
		s.text("label", "", "Value", "for", "sc-envvals-value"), u.value,
		u.save, u.status)
	appendAll(u.panel, head, u.envPick, note, u.dataBox, u.form, u.listBox)
	document.Get("body").Call("appendChild", u.panel)

	s.listen(u.kind, "change", func(js.Value) { u.syncKind() })
	s.listen(u.panel, "keydown", func(e js.Value) {
		if e.Get("key").String() == "Escape" {
			u.set(false)
			document.Call("getElementById", "sc-env-toggle").Call("focus")
			u.c.publishControls()
		}
	})
	u.render()
}

// syncNote words the panel's note for the environment it shows.
func (u *environmentUI) syncNote() {
	u.dataBox.Set("hidden", u.env == "prod")
	if u.env == "prod" {
		u.note.Set("textContent", "Prod values and secrets. Prod never uses a draft value: a block that names a credential missing here fails in prod. A secret is write-only: once saved it can be replaced or removed, never read.")
		return
	}
	u.note.Set("textContent", "Draft values and secrets. Blocks name them under Credentials. A secret is write-only: once saved it can be replaced or removed, never read.")
}

// syncKind shows a secret as dots and a plain value as text.
func (u *environmentUI) syncKind() {
	if u.kind.Get("value").String() == "secret" {
		u.value.Set("type", "password")
		u.value.Set("autocomplete", "new-password")
	} else {
		u.value.Set("type", "text")
		u.value.Set("autocomplete", "off")
	}
}

func (u *environmentUI) toggle() { u.set(!u.open) }

// set opens or closes the panel. Opening closes the other panels.
func (u *environmentUI) set(open bool) {
	if u.open == open {
		return
	}
	u.open = open
	u.panel.Set("hidden", !open)
	document.Call("getElementById", "sc-env-toggle").Call("setAttribute", "aria-expanded", open)
	if open {
		u.c.setTimeline(false)
		u.c.captures.set(false)
		u.c.palette.Set("hidden", true)
		u.c.regionOpened(chromemodel.PanelRegion)
		u.setStatus("", false)
		u.load()
	}
	u.c.publishControls()
}

func (u *environmentUI) setStatus(msg string, isErr bool) {
	u.status.Set("textContent", msg)
	if isErr {
		u.status.Set("className", "sc-env-status err")
	} else {
		u.status.Set("className", "sc-env-status")
	}
}

// load reads the list. It also fills the pickers, so the inspector can offer
// the names whether or not the panel is open.
func (u *environmentUI) load() {
	project := u.c.a.live.projectID()
	if project == "" {
		return
	}
	env := u.env
	go func() {
		status, body, err := fetchJSON("GET", envmodel.ListPathFor(project, env), "")
		u.c.a.insp.loop.post(func() {
			if err != nil || status != 200 {
				if u.open {
					u.setStatus(envmodel.ErrorMessage(status, body), true)
				}
				return
			}
			list, perr := envmodel.ParseList([]byte(body))
			if perr != nil {
				if u.open {
					u.setStatus("Unreadable environment values from the server.", true)
				}
				return
			}
			if env == envmodel.Env {
				u.draftList = list
				u.fillNames()
			}
			if env != u.env {
				return // the switch moved on while this was on its way
			}
			u.list, u.loaded = list, true
			u.render()
		})
	}()
}

// fillNames puts the names in the datalist of the credential fields.
func (u *environmentUI) fillNames() {
	u.names.Call("replaceChildren")
	for _, n := range envmodel.Names(u.draftList) {
		u.names.Call("appendChild", u.s.text("option", "", "", "value", n))
	}
}

// render draws the rows.
func (u *environmentUI) render() {
	if u.rows != nil {
		u.rows.close()
	}
	s := newScope(u.c.a.insp.loop)
	u.rows = s
	u.listBox.Call("replaceChildren")
	if len(u.list) == 0 {
		msg := "Nothing set yet."
		if !u.loaded {
			msg = "Loading…"
		}
		u.listBox.Call("appendChild", s.text("p", "sc-env-note", msg))
	}
	for _, e := range u.list {
		e := e
		row := s.el("div", "sc-env-row", "data-name", e.Name)
		pick := s.el("button", "sc-env-row-main", "type", "button", "id", "sc-envvals-pick-"+sanitize(e.Name),
			"aria-label", "Replace "+e.Name)
		appendAll(pick, s.text("span", "sc-env-name", e.Name), s.text("span", "sc-env-line", envmodel.Line(e)))
		rm := s.text("button", "sc-btn danger", "Remove", "type", "button", "id", "sc-envvals-rm-"+sanitize(e.Name), "aria-label", "Remove "+e.Name)
		s.listen(pick, "click", func(js.Value) { u.edit(e) })
		s.listen(rm, "click", func(js.Value) { u.remove(e.Name) })
		appendAll(row, pick, rm)
		u.listBox.Call("appendChild", row)
	}
	u.c.publishControls()
}

// edit puts a row into the form. A plain value is filled in; a secret leaves
// the value empty, because there is nothing to show.
func (u *environmentUI) edit(e envmodel.Entry) {
	u.name.Set("value", e.Name)
	if e.Secret {
		u.kind.Set("value", "secret")
		u.value.Set("value", "")
	} else {
		u.kind.Set("value", "value")
		u.value.Set("value", e.Value)
	}
	u.syncKind()
	u.value.Call("focus")
	u.setStatus("", false)
}

func (u *environmentUI) submit() {
	project := u.c.a.live.projectID()
	name := strings.TrimSpace(u.name.Get("value").String())
	secret := u.kind.Get("value").String() == "secret"
	value := u.value.Get("value").String()
	if project == "" {
		u.setStatus("The project is not loaded yet.", true)
		return
	}
	if msg := envmodel.Validate(name, value, secret); msg != "" {
		u.setStatus(msg, true)
		return
	}
	// Built now, with the environment shown now: switching Draft and Prod
	// while it is on its way cannot send it to the other environment.
	env := u.env
	req := envmodel.SetRequest(project, env, name, u.c.a.live.session, value, secret)
	// The value leaves the page with the request; nothing keeps it.
	u.value.Set("value", "")
	u.save.Set("disabled", true)
	u.setStatus("Saving…", false)
	go func() {
		status, resp, err := fetchJSON(req.Method, req.URL, req.Body)
		if err != nil {
			status = 0
		}
		u.c.a.insp.loop.post(func() {
			u.save.Set("disabled", false)
			if status != 200 {
				u.setStatus(envmodel.ErrorMessage(status, resp), true)
				return
			}
			if env == u.env {
				u.name.Set("value", "")
				u.panel.Set("scrollTop", 0)
				u.load()
			}
			u.setStatus("Saved "+name+" in "+env+".", false)
		})
	}()
}

func (u *environmentUI) remove(name string) {
	project := u.c.a.live.projectID()
	if project == "" {
		return
	}
	env := u.env
	req := envmodel.DeleteRequest(project, env, name, u.c.a.live.session)
	go func() {
		status, resp, err := fetchJSON(req.Method, req.URL, req.Body)
		if err != nil {
			status = 0
		}
		u.c.a.insp.loop.post(func() {
			if status != 200 {
				u.setStatus(envmodel.ErrorMessage(status, resp), true)
				return
			}
			if env == "prod" {
				u.setStatus("Removed "+name+" from prod. Blocks that name it now fail in prod.", false)
			} else {
				u.setStatus("Removed "+name+". Blocks that name it now use the stub.", false)
			}
			if env == u.env {
				u.load()
			}
		})
	}()
}
