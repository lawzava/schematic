//go:build js

package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"syscall/js"
)

type invitationsUI struct {
	c                                                                     *appChrome
	dialog, status, refresh, content, form, share, roster, capacity, done js.Value
	rows                                                                  *scope
	request                                                               int
	busy                                                                  bool
}

func (c *appChrome) mountInvitations() js.Value {
	s := c.s
	u := &invitationsUI{c: c}
	d := s.el("dialog", "sc-dialog", "id", "sc-invitations", "aria-labelledby", "sc-invitations-title")
	u.dialog = d
	u.refresh = c.button("sc-invitations-refresh", "Refresh", func() { u.load("") })
	closeButton := c.button("sc-invitations-close", "Close", func() { d.Call("close") })
	u.status = s.el("div", "", "role", "status")
	u.content = s.el("fieldset", "")
	u.capacity = s.el("strong", "", "aria-live", "polite")
	u.share = s.el("section", "")
	u.roster = s.el("div", "")
	u.form = u.createForm()
	u.done = c.button("sc-link-done", "Done", func() {
		u.share.Call("replaceChildren")
		u.share.Set("hidden", true)
		u.refresh.Set("hidden", false)
		u.roster.Set("hidden", false)
		u.form.Call("reset")
		u.form.Set("hidden", false)
		closeButton.Call("focus")
		u.load("Link created.")
	})
	head := appendAll(s.el("header", ""), appendAll(s.el("div", "sc-panel-head"),
		s.text("h2", "", "Invitations", "id", "sc-invitations-title"), closeButton), u.status)
	appendAll(d, s.text("style", "", invitationsCSS), head, appendAll(s.el("div", "sc-panel-head"), u.capacity, u.refresh),
		appendAll(u.content, u.form, u.share, u.roster))
	appendAll(document.Get("body"), d)
	s.listenNow(d, "keydown", func(e js.Value) { e.Call("stopPropagation") })
	s.listenNow(u.share, "click", c.launch.copyLink)
	var opener js.Value
	s.listen(d, "close", func(js.Value) {
		u.request++
		u.busy = false
		u.share.Call("replaceChildren")
		u.roster.Call("replaceChildren")
		if u.rows != nil {
			u.rows.close()
		}
		opener.Call("focus")
		c.publishControls()
	})
	open := func(from string) {
		opener = document.Call("getElementById", from)
		u.capacity.Set("textContent", "Workspace capacity")
		u.form.Call("reset")
		u.form.Set("hidden", true)
		u.share.Set("hidden", true)
		u.refresh.Set("hidden", false)
		u.roster.Set("hidden", false)
		d.Call("showModal")
		d.Set("scrollTop", 0)
		u.load("")
	}
	welcomeHead := c.launch.welcome.Call("querySelector", ".sc-panel-head")
	welcomeHead.Call("insertBefore", c.button("sc-welcome-invitations", "Invitations", func() { open("sc-welcome-invitations") }), welcomeHead.Get("lastElementChild"))
	return c.button("sc-invitations-toggle", "Invitations", func() { open("sc-more-toggle") })
}

func (u *invitationsUI) pending(busy bool, message string) {
	u.busy = busy
	u.refresh.Set("disabled", busy)
	u.content.Set("disabled", busy)
	u.status.Set("textContent", message)
}

// Keep requests serialized. A closed dialog must never receive the result
// (especially the single-use display of a newly created URL) after reopening.
func (u *invitationsUI) requestJSON(path string, payload map[string]any, message string, done func(string)) {
	if u.busy || !u.dialog.Get("open").Bool() {
		return
	}
	u.pending(true, message)
	u.request++
	id := u.request
	go func() {
		method, body := "GET", ""
		if payload != nil {
			b, _ := json.Marshal(payload)
			method, body = "POST", string(b)
		}
		code, text, err := fetchJSON(method, "/api/invitations"+path, body)
		u.c.s.loop.post(func() {
			if id != u.request || !u.dialog.Get("open").Bool() {
				return
			}
			u.pending(false, "")
			switch {
			case err == nil && code == 200:
				done(text)
			case code == 400:
				u.status.Set("textContent", "Check the name and number limits, then try again.")
			case code == 409 || code == 404:
				u.status.Set("textContent", "This item changed. Refresh to see the latest state.")
			default:
				u.status.Set("textContent", "Invitations unavailable. Refresh to check the latest state before trying again.")
			}
			u.c.publishControls()
		})
	}()
}

func (u *invitationsUI) load(notice string) {
	u.requestJSON("", nil, "Checking workspaces…", func(text string) {
		var data invitationDashboard
		if json.Unmarshal([]byte(text), &data) != nil {
			u.status.Set("textContent", "Could not read invitations. Try Refresh.")
			return
		}
		u.capacity.Set("textContent", fmt.Sprintf("%d of %d workspaces available", data.Capacity.Available, data.Capacity.Total))
		if data.Capacity.Available == 0 {
			notice = strings.TrimSpace(notice + " All workspaces are taken. New guests can’t join yet.")
		}
		u.form.Set("hidden", !u.share.Get("hidden").Bool())
		u.renderRoster(data)
		u.status.Set("textContent", notice)
	})
}

func numberField(s *scope, id string, value, min int) js.Value {
	return s.el("input", "", "type", "number", "id", id, "inputmode", "numeric", "min", strconv.Itoa(min), "value", strconv.Itoa(value), "required", "")
}

func (u *invitationsUI) createForm() js.Value {
	s := u.c.s
	form := s.el("form", "", "autocomplete", "off")
	label := s.el("input", "", "type", "text", "id", "sc-link-label", "required", "", "maxlength", "80", "placeholder", "Design group")
	uses := numberField(s, "sc-link-uses", 0, 0)
	days := numberField(s, "sc-link-days", 7, 1)
	days.Call("setAttribute", "max", "30")
	appendAll(form, s.text("h3", "", "Share one link"),
		s.text("p", "", "Each guest gets a private workspace. The same browser returns to it."),
		appendAll(s.text("label", "", "Link label"), label),
		appendAll(s.el("div", "inv-fields"), appendAll(s.text("label", "", "Max uses"), uses), appendAll(s.text("label", "", "Expires in days"), days)),
		s.text("p", "", "Use 0 for all available spaces. Links last 1 to 30 days."),
		s.text("button", "sc-btn primary", "Create link", "type", "submit", "id", "sc-link-create"))
	s.listenNow(form, "submit", func(e js.Value) {
		e.Call("preventDefault")
		name := strings.TrimSpace(label.Get("value").String())
		n, err := strconv.Atoi(uses.Get("value").String())
		ttl, _ := strconv.Atoi(days.Get("value").String())
		if name == "" || err != nil {
			u.status.Set("textContent", "Enter a link label and a whole number of uses.")
			if name == "" {
				label.Call("focus")
			} else {
				uses.Call("focus")
			}
			return
		}
		u.requestJSON("/create", map[string]any{"label": name, "maxUses": n, "ttlDays": ttl}, "Creating link…", func(text string) {
			var reply struct{ Token string }
			if json.Unmarshal([]byte(text), &reply) != nil || reply.Token == "" {
				u.status.Set("textContent", "No link returned. Refresh to check your links.")
				return
			}
			u.showLink(name, reply.Token)
		})
	})
	return form
}

func (u *invitationsUI) showLink(name, token string) {
	s := u.c.s
	field := s.el("textarea", "", "readonly", "", "data-keep-visible", "", "aria-label", "Invitation URL", "id", "sc-link-url", "rows", "3", "spellcheck", "false")
	field.Set("value", global.Get("location").Get("origin").String()+"/#join="+token)
	copyButton := s.text("button", "sc-btn primary", "Copy link", "type", "button", "id", "sc-link-copy")
	u.share.Call("replaceChildren", s.text("h3", "", name),
		s.text("p", "", "Copy this link now. You won’t see it again after you leave this screen."),
		appendAll(s.el("div", "sc-copy"), field, copyButton, s.el("span", "", "role", "status")), u.done)
	u.form.Set("hidden", true)
	u.share.Set("hidden", false)
	u.refresh.Set("hidden", true)
	u.roster.Set("hidden", true)
	u.dialog.Set("scrollTop", 0)
	copyButton.Call("focus")
}

const invitationsCSS = `
#sc-welcome-invitations { margin-left:auto; padding:0 4px; background:transparent; border-color:transparent; text-decoration:underline; text-underline-offset:4px; }
#sc-invitations { width:min(580px,100% - 24px); max-height:calc(100dvh - 24px); padding:0 20px 20px; line-height:1.45; overflow-wrap:anywhere; overscroll-behavior:contain; }
#sc-invitations::backdrop { background:rgba(43,43,43,.4); }
#sc-invitations header { position:sticky; top:0; padding:12px 0; background:#faf7f0; z-index:1; }
#sc-invitations header .sc-panel-head,#sc-invitations h2 { margin:0; }
#sc-invitations h2 { font:700 28px/1.15 Georgia,serif; letter-spacing:-.03em; }
#sc-invitations h3 { margin:0; font-size:17px; }
#sc-invitations p { margin:4px 0 12px; color:#5b5648; }
#sc-invitations fieldset { margin:0; padding:0; min-width:0; border:none; }
#sc-invitations fieldset > form,#sc-invitations fieldset > section { background:white; padding:16px; border:2px solid; border-radius:12px; }
#sc-invitations label { display:block; min-width:0; font-size:14px; font-weight:650; }
#sc-invitations input { display:block; box-sizing:border-box; margin-top:4px; min-height:44px; width:100%; min-width:0; padding:8px; color:inherit; font:16px system-ui; border:2px solid; border-radius:8px; }
#sc-invitations .inv-fields { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:12px; margin:12px 0 8px; }
#sc-invitations .inv-line { display:flex; flex-wrap:wrap; gap:8px; align-items:center; }
#sc-invitations form.inv-line { margin-bottom:12px; align-items:end; }
#sc-invitations form.inv-line label { flex:1 1 152px; }
#sc-invitations bdi { font-weight:700; font-size:16px; min-width:0; }
#sc-invitations .inv-state { padding:4px 8px; background:#efeadc; color:#5b4730; border-radius:6px; font-size:13px; font-weight:650; }
#sc-invitations article { padding:12px 0; border-top:1px dashed #5b5648; }
#sc-invitations div > section { margin-top:20px; }
#sc-invitations [role=status]:not(:empty) { display:block; padding:8px 0; font-size:14px; }
#sc-invitations .sc-btn.primary { width:100%; }
#sc-invitations textarea { min-height:0; margin-bottom:12px; }
#sc-link-done { margin-top:8px; width:100%; }
#sc-invitations :focus-visible { outline:3px solid #1d4ed8; outline-offset:2px; }
#sc-invitations :is(input,textarea,button) { scroll-margin-block:100px 12px; }
#sc-invitations .sc-btn:hover:enabled { background:#ffd36b; color:#2b2b2b; }
#sc-invitations .sc-panel-head > button { flex:none; }
#sc-invitations .sc-panel-head > strong { min-width:0; }
#sc-invitations .sc-copy { display:block; }
#sc-invitations [hidden] { display:none; }
@media(max-width:480px) { #sc-invitations { padding:0 12px 12px; } }
`

func (u *invitationsUI) renderRoster(data invitationDashboard) {
	if u.rows != nil {
		u.rows.close()
	}
	s := newScope(u.c.s.loop)
	u.rows = s
	links, members := s.el("section", ""), s.el("section", "")
	u.roster.Call("replaceChildren", links, members)
	appendAll(links, s.text("h3", "", fmt.Sprintf("Links · %d", len(data.Links))))
	if len(data.Links) == 0 {
		appendAll(links, s.text("p", "", "No links yet. Create one above to invite people."))
	} else {
		appendAll(links, s.text("p", "", "Revoking a link stops new joins. Existing members keep access."))
	}
	labels := map[string]string{}
	for _, l := range data.Links {
		labels[l.ID] = l.Label
		row := appendAll(s.el("article", ""), itemHeading(s, l.Label, l.state()),
			s.text("p", "", l.usage()+" · Expiry "+l.ExpiresAt.UTC().Format("2 Jan 2006, 15:04 UTC")))
		if !l.Expired && !l.Revoked {
			revoke := s.text("button", "sc-btn", "Revoke", "type", "button")
			s.listen(revoke, "click", func(js.Value) {
				if global.Call("confirm", "Revoke “"+l.Label+"”? Existing members keep access.").Bool() {
					u.change("/revoke", map[string]any{"id": l.ID}, "Link revoked.")
				}
			})
			appendAll(row, revoke)
		}
		appendAll(links, row)
	}
	appendAll(members, s.text("h3", "", fmt.Sprintf("Members · %d", len(data.Members))))
	if len(data.Members) == 0 {
		appendAll(members, s.text("p", "", "No one has joined yet."))
	} else {
		appendAll(members, s.text("p", "", "Display names are unverified. Check the workspace address before changing access."))
	}
	for i, m := range data.Members {
		appendAll(members, u.member(i, m, labels[m.LinkID]))
	}
}

func itemHeading(s *scope, name, state string) js.Value {
	return appendAll(s.el("div", "inv-line"), s.text("bdi", "", name), s.text("span", "inv-state", state))
}

func (u *invitationsUI) change(path string, payload map[string]any, notice string) {
	u.requestJSON(path, payload, "Saving changes…", func(string) { u.load(notice) })
}

func (u *invitationsUI) member(i int, m invitationMember, link string) js.Value {
	s := u.rows
	state := map[string]string{"pending": "Awaiting passkey", "joined": "Joined", "suspended": "Suspended", "retired": "Retired", "reserved": "Reserved"}[m.State]
	if state == "" {
		state = "Unreachable"
	}
	row := appendAll(s.el("article", ""), itemHeading(s, m.Name, state), s.text("p", "", m.Origin+" · "+link))
	switch m.State {
	case "pending", "joined", "suspended":
	case "retired":
		appendAll(row, s.text("p", "", "Access permanently closed. Data retained."))
		return row
	default:
		appendAll(row, s.text("p", "", "Controls unavailable. Refresh to check again."))
		return row
	}
	daily := numberField(s, "sc-daily-"+strconv.Itoa(i), m.DailyCalls, 0)
	daily.Call("setAttribute", "max", strconv.Itoa(m.MaxDailyCalls))
	form := appendAll(s.el("form", "inv-line"),
		appendAll(s.text("label", "", fmt.Sprintf("OpenAI calls per day (max %d)", m.MaxDailyCalls)), daily),
		s.text("button", "sc-btn", "Save", "type", "submit"))
	if m.MaxDailyCalls == 0 {
		form.Set("hidden", true)
		appendAll(row, s.text("p", "", "OpenAI is off for this workspace."))
	}
	s.listenNow(form, "submit", func(e js.Value) {
		e.Call("preventDefault")
		n, err := strconv.Atoi(daily.Get("value").String())
		if err != nil || n < 0 || n > m.MaxDailyCalls {
			u.status.Set("textContent", "Enter a whole number within the daily limit.")
			return
		}
		u.change("/member", map[string]any{"id": m.ID, "action": "limit", "dailyCalls": n}, "Daily allowance saved.")
	})
	action, title := "suspend", "Suspend"
	if m.State == "suspended" {
		action, title = "resume", "Resume"
	}
	toggle := s.text("button", "sc-btn", title, "type", "button")
	retire := s.text("button", "sc-btn danger", "Retire", "type", "button")
	s.listen(toggle, "click", func(js.Value) {
		u.change("/member", map[string]any{"id": m.ID, "action": action}, "Access updated.")
	})
	s.listen(retire, "click", func(js.Value) {
		if global.Call("confirm", "Permanently retire "+m.Origin+"?\n\nThis ends access and cannot be undone. No data will be erased. The workspace cannot be reassigned.").Bool() {
			u.change("/member", map[string]any{"id": m.ID, "action": "retire"}, "Workspace retired. Data retained.")
		}
	})
	return appendAll(row, form, appendAll(s.el("div", "inv-line"), toggle, retire))
}
