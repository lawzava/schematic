//go:build js

package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"syscall/js"
	"time"
	"unicode/utf8"

	"github.com/lawzava/schematic/ui/chromemodel"
	"github.com/lawzava/schematic/ui/inkmodel"
	"github.com/lawzava/schematic/ui/launchmodel"
	"github.com/lawzava/schematic/ui/starter"
)

// launchUI belongs to the inspector UI loop. Neither panel is modal.
type launchUI struct {
	c                                   *appChrome
	welcome, question, create, problem  js.Value
	button, panel, links, closeButton   js.Value
	picker, count, label, reopen, tip   js.Value
	questions                           map[string]string
	kind                                string
	preview, liveFirst                  bool
	connected, dismissed, pending, open bool
	request                             int
	lastListing                         string
	lastLiveFirst                       bool
}

func newLaunchUI(c *appChrome) *launchUI {
	u := &launchUI{c: c, questions: map[string]string{
		"poll": "Should we try a four-day week?", "waitlist": "Join the early access list",
	}}
	s := c.s
	u.welcome = s.el("form", "sc-chrome-panel", "id", "sc-welcome", "aria-labelledby", "sc-welcome-title")
	u.welcome.Set("hidden", true)
	dismiss := c.button("sc-welcome-close", "×", func() {
		u.dismissed = true
		u.sync()
		u.reopen.Call("focus")
	})
	dismiss.Call("setAttribute", "aria-label", "Dismiss welcome")
	u.reopen = c.button("sc-starters-reopen", "Choose a starter", func() {
		u.dismissed = false
		u.sync()
		u.picker.Call("focus")
	})
	u.reopen.Set("hidden", true)
	u.picker = s.el("select", "", "id", "sc-starter", "aria-label", "Starter")
	appendAll(u.picker, s.text("option", "", "Poll · yes or no", "value", "poll"),
		s.text("option", "", "Waitlist · collect emails", "value", "waitlist"))
	u.label = s.el("label", "", "for", "sc-question")
	u.count = s.el("div", "sc-count", "id", "sc-question-count")
	u.question = s.el("input", "", "id", "sc-question", "type", "text", "autocomplete", "off",
		"aria-describedby", "sc-question-count sc-poll-error")
	u.problem = s.el("div", "", "id", "sc-poll-error", "role", "alert")
	u.create = s.el("button", "sc-btn primary", "type", "submit", "id", "sc-create-poll")
	u.choose()
	s.listen(u.picker, "change", func(js.Value) { u.choose() })
	appendAll(u.welcome,
		appendAll(s.el("div", "sc-panel-head"), s.text("span", "sc-kicker", "Schematic  /  First app"), dismiss),
		s.text("h2", "", "Build your first app", "id", "sc-welcome-title"),
		u.picker, u.label, u.question, u.count, u.problem, u.create,
		s.text("small", "", "Preview your draft before publishing."),
		s.text("footer", "", "Start from scratch with Add or describe a change below."))
	s.listenNow(u.welcome, "submit", func(e js.Value) {
		e.Call("preventDefault")
		c.a.insp.loop.post(u.submit)
	})
	s.listen(u.question, "input", func(js.Value) { u.feedback() })
	u.button = c.button("sc-apps-toggle", "Apps", u.toggle)
	u.button.Call("setAttribute", "title", "Preview your draft or open the live app")
	u.button.Set("hidden", true)
	u.button.Call("setAttribute", "aria-controls", "sc-apps")
	u.button.Call("setAttribute", "aria-expanded", false)
	u.panel = s.el("aside", "sc-chrome-panel", "id", "sc-apps", "aria-label", "Apps")
	u.panel.Set("hidden", true)
	u.closeButton = c.button("sc-apps-close", "×", u.returnFocus)
	u.closeButton.Call("setAttribute", "aria-label", "Close apps")
	u.links = s.el("div", "", "aria-live", "polite")
	s.listenNow(u.links, "click", u.copyLink)
	u.tip = s.el("p", "", "id", "sc-starter-tip", "role", "status")
	appendAll(u.panel, appendAll(s.el("div", "sc-panel-head"), s.text("h2", "", "Open an app"), u.closeButton), u.tip, u.links)
	appendAll(document.Get("body"), u.welcome, u.panel, u.reopen)
	s.listen(document, "pointerdown", func(e js.Value) {
		target := e.Get("target")
		if !u.welcome.Get("hidden").Bool() && e.Get("pointerType").String() == "pen" && target.Get("tagName").String() == "CANVAS" {
			u.dismissed = true
			u.sync()
		}
		if u.open && !u.panel.Call("contains", target).Bool() && !u.button.Call("contains", target).Bool() {
			u.close()
		}
	})
	s.listen(document, "keydown", func(e js.Value) {
		if u.open && e.Get("key").String() == "Escape" {
			u.returnFocus()
		}
	})
	return u
}

func (u *launchUI) choose() {
	if u.kind != "" {
		u.questions[u.kind] = u.question.Get("value").String()
	}
	u.kind = u.picker.Get("value").String()
	label := "Poll question"
	if u.kind == "waitlist" {
		label = "Waitlist heading"
	}
	u.label.Set("textContent", label)
	u.question.Set("value", u.questions[u.kind])
	u.create.Set("textContent", "Create "+u.kind)
	u.feedback()
}

func (u *launchUI) feedback() {
	text := u.question.Get("value").String()
	n := utf8.RuneCountInString(text)
	u.count.Set("textContent", strconv.Itoa(n)+" / 120 characters")
	msg := ""
	if strings.TrimSpace(text) == "" {
		msg = "Enter some text to get started."
	} else if n > 120 {
		msg = "Shorten the text to 120 characters."
	}
	u.problem.Set("textContent", msg)
	u.create.Set("disabled", u.pending || msg != "")
}

func (u *launchUI) sync() {
	a := u.c.a
	a.mu.Lock()
	state := launchmodel.Canvas{
		Connected: u.connected, Ready: a.haveSnap, Selecting: a.tools.Mode() == chromemodel.Select,
		Ink: len(a.ink.rows)+len(a.ink.local) > 0, Blocks: len(a.sc.Blocks) > 0,
		Dismissed: u.dismissed, Prod: u.c.promote.st.Current != nil,
	}
	hint := state.EmptyHint()
	changed := a.emptyHint != hint
	a.emptyHint = hint
	a.mu.Unlock()
	if changed {
		a.invalidate()
	}
	hideWelcome, hideApps := !state.Welcome(), !state.Apps()
	state.Dismissed = false
	u.reopen.Set("hidden", !u.dismissed || !state.Welcome() || u.pending || u.preview)
	if u.preview && state.Blocks {
		u.preview = false
		if !u.open {
			u.toggle()
		}
	}
	if u.welcome.Get("hidden").Bool() == hideWelcome && u.button.Get("hidden").Bool() == hideApps {
		return
	}
	u.welcome.Set("hidden", hideWelcome)
	u.button.Set("hidden", hideApps)
	if hideApps {
		u.close()
	}
	u.c.publishControls()
}

func (u *launchUI) submit() {
	c := u.c
	if u.pending || u.welcome.Get("hidden").Bool() {
		return
	}
	question := u.question.Get("value").String()
	if c.writes.Sending() {
		u.problem.Set("textContent", "Another change is saving. Try again in a moment.")
		return
	}
	u.pending = true
	u.problem.Set("textContent", "")
	u.question.Set("disabled", true)
	u.picker.Set("disabled", true)
	u.create.Set("disabled", true)
	u.create.Set("textContent", "Creating "+u.kind+"…")
	build := starter.Poll
	if u.kind == "waitlist" {
		build = starter.Waitlist
	}
	var invalid error
	c.sendChange(func(ctx chromemodel.WriteContext) ([]byte, error) {
		var body []byte
		body, invalid = build(ctx.Session, ctx.Key, ctx.Revision, question, inkmodel.NewID)
		return body, invalid
	}, func(status int, text string, err error) {
		u.pending = false
		u.question.Set("disabled", false)
		u.picker.Set("disabled", false)
		u.create.Set("disabled", false)
		u.create.Set("textContent", "Create "+u.kind)
		if err != nil || status != 200 {
			u.sync()
			msg := "Could not create the " + u.kind + ". Check your connection and try again."
			if invalid != nil {
				msg = invalid.Error()
				u.question.Call("focus")
			} else if status != 0 {
				msg = chromemodel.ConnectReason(status, text)
			}
			u.problem.Set("textContent", msg)
			if u.welcome.Get("hidden").Bool() {
				c.notice(msg)
			}
			return
		}
		u.dismissed = true
		u.preview = true
		u.sync()
		u.highlight("preview")
		// The SSE snapshot can precede the POST response. Fit now or on
		// the next snapshot, including after clearing a previous project.
		a := c.a
		a.mu.Lock()
		a.needFit = len(a.sc.Blocks) == 0
		if !a.needFit {
			a.follow.Fit(a.sc, time.Now(), fitSettle, int(a.activity.Load()))
		}
		a.mu.Unlock()
		a.invalidate()
		a.live.refresh()
	})
}

func (u *launchUI) highlight(env string) {
	if u.open {
		return
	}
	u.button.Call("setAttribute", "data-new", env)
	u.button.Call("setAttribute", "title", "Open "+env+" apps")
	u.button.Call("setAttribute", "aria-description", "Open "+env+" apps")
}

func (u *launchUI) returnFocus() {
	u.close()
	u.button.Call("focus")
}

func (u *launchUI) close() {
	if !u.open {
		return
	}
	u.open = false
	u.liveFirst = false
	u.lastListing = ""
	u.request++
	u.panel.Set("hidden", true)
	u.button.Call("setAttribute", "aria-expanded", false)
	u.links.Call("replaceChildren")
	u.c.publishControls()
}

func (u *launchUI) toggle() {
	if u.open {
		u.close()
		return
	}
	c := u.c
	c.regionOpened(chromemodel.PanelRegion)
	c.setTimeline(false)
	c.captures.set(false)
	c.env.set(false)
	c.palette.Set("hidden", true)
	c.plan.setPanel(false)
	u.open = true
	u.button.Call("removeAttribute", "data-new")
	u.button.Call("setAttribute", "title", "Preview your draft or open the live app")
	u.button.Call("setAttribute", "aria-description", "Preview your draft or open the live app")
	u.button.Call("setAttribute", "aria-expanded", true)
	u.panel.Set("hidden", false)
	u.closeButton.Call("focus")
	u.refresh()
}

// Do not toggle a panel closed if it was already open when Publish finished.
func (u *launchUI) published() {
	u.liveFirst = true
	u.lastListing = ""
	if !u.open {
		u.toggle()
	} else {
		u.closeButton.Call("focus")
		u.refresh()
	}
	u.panel.Set("scrollTop", 0)
}

// Fetch only while open. A close, reconnect or newer publication invalidates
// the previous response, even if its fetch is still in flight.
func (u *launchUI) refresh() {
	if !u.open {
		return
	}
	u.request++
	tip := ""
	m := u.c.a.insp.model
	for _, b := range m.Nodes {
		if b.Kind != "logic" || (b.Slug != "poll" && b.Slug != "waitlist") {
			continue
		}
		switch launchmodel.FindPage(m, b.ID).Kind {
		case "poll":
			if tip == "" {
				tip = "Preview your draft to vote. Select Poll on the canvas to edit the question."
			}
		case "waitlist":
			tip = "Preview your draft to try the form. Select Waitlist to edit the heading or Responses to view private signups."
		}
	}
	if u.liveFirst {
		tip = "Published. Your changes are live."
	}
	u.tip.Set("textContent", tip)
	u.tip.Set("hidden", tip == "")
	request := u.request
	if !u.connected {
		u.lastListing = ""
		u.links.Set("textContent", "Reconnecting to your apps…")
		return
	}
	if u.lastListing == "" {
		u.links.Set("textContent", "Checking app links…")
	}
	go func() {
		status, body, err := fetchJSON("GET", "/api/links", "")
		var listing launchmodel.Listing
		ok := err == nil && status == 200 && json.Unmarshal([]byte(body), &listing) == nil
		u.c.a.insp.loop.post(func() {
			if request != u.request {
				return
			}
			if !ok {
				u.lastListing = ""
				u.links.Set("textContent", "Could not load apps. Reopen Apps to try again.")
				return
			}
			// Status polls must not steal focus or clear a manual copy selection.
			st := u.c.promote.st
			liveFirst := u.liveFirst || (!st.Differs && st.Current != nil && !u.preview)
			if body == u.lastListing && liveFirst == u.lastLiveFirst {
				return
			}
			u.lastListing, u.lastLiveFirst = body, liveFirst
			u.links.Call("replaceChildren")
			empty := "Add a site or a GET route and wait for Draft to apply."
			if tip != "" && !u.liveFirst {
				empty = "Waiting for the draft link. Check the draft status if it doesn’t appear."
			}
			for _, env := range launchmodel.Environments(liveFirst) {
				if env == "draft" {
					u.section(listing, env, "Preview", empty)
				} else {
					msg := "Publish your draft to get a live link."
					if u.liveFirst || st.Current != nil {
						msg = "No live page to open. Check that your app has a site or a GET route."
					}
					u.section(listing, env, "Live", msg)
				}
			}
			u.c.publishControls()
		})
	}()
}

func (u *launchUI) section(listing launchmodel.Listing, env, name, empty string) {
	s := u.c.s
	links := listing.Links(global.Get("location").Get("origin").String(), env)
	appendAll(u.links, s.text("h3", "sc-kicker", name))
	if len(links) == 0 {
		if env == "draft" && listing.AppsOrigin == "" {
			empty = "Enable the apps listener to open published routes."
		}
		appendAll(u.links, s.text("p", "", empty))
		return
	}
	if links[0].URL == "" {
		flag := "-apps-url"
		if env == "prod" {
			flag = "-prod-url"
		}
		appendAll(u.links, s.text("p", "", "Set "+flag+" on the server to open these routes from this editor."))
	}
	if links[0].LocalOnly() {
		appendAll(u.links, s.text("p", "sc-local", "This link only works on this device. Others can’t open it."))
	}
	for _, l := range links {
		if l.URL == "" {
			appendAll(u.links, s.text("code", "", l.Path))
			continue
		}
		link := s.text("a", "", l.URL+" ↗", "href", l.URL, "target", "_blank",
			"rel", "noopener noreferrer", "aria-label", "Open "+name+" "+l.URL+" in a new tab")
		appendAll(u.links, link)
		if env == "prod" {
			field := s.el("textarea", "", "readonly", "", "aria-label", "Live link for "+l.Path)
			field.Set("value", l.URL)
			field.Set("hidden", true)
			appendAll(u.links, appendAll(s.el("div", "sc-copy"),
				s.text("button", "sc-btn", "Copy live link", "type", "button", "aria-label", "Copy live link for "+l.Path),
				s.el("span", "", "role", "status"), field))
		}
	}
}

// Start the write in the click callback while the browser grants activation.
func (u *launchUI) copyLink(e js.Value) {
	b := e.Get("target").Call("closest", ".sc-copy button")
	if !b.Truthy() {
		return
	}
	row := b.Get("parentElement")
	field, status := row.Call("querySelector", "textarea"), row.Call("querySelector", "span")
	finish := func(ok bool) {
		if !row.Get("isConnected").Bool() {
			return // the panel was closed or a newer listing replaced this row
		}
		b.Set("disabled", false)
		field.Set("hidden", ok && !field.Call("hasAttribute", "data-keep-visible").Bool())
		if ok {
			status.Set("textContent", "Copied")
			return
		}
		message := "Clipboard unavailable. Copy the selected link below."
		if field.Call("hasAttribute", "data-keep-visible").Bool() {
			message = "Clipboard unavailable. Copy the selected link."
		}
		status.Set("textContent", message)
		field.Call("focus")
		field.Call("select")
	}
	// Some browsers throw synchronously instead of returning a rejection.
	defer func() {
		if recover() != nil {
			finish(false)
		}
	}()
	clipboard := global.Get("navigator").Get("clipboard")
	if !clipboard.Truthy() || clipboard.Get("writeText").Type() != js.TypeFunction {
		finish(false)
		return
	}
	b.Set("disabled", true)
	status.Set("textContent", "Copying…")
	promise := clipboard.Call("writeText", field.Get("value"))
	go func() {
		_, err := await(promise)
		u.c.s.loop.post(func() { finish(err == nil) })
	}()
}
