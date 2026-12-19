//go:build js

package main

import (
	"fmt"
	"syscall/js"
	"time"

	"github.com/lawzava/schematic/ui/capturemodel"
	"github.com/lawzava/schematic/ui/chromemodel"
)

// capturesCSS styles the Captures panel. Captured text is shown with
// textContent only, in wrapping blocks that never grow the panel sideways.
const capturesCSS = `
#sc-captures { left:var(--sc-left,100px); gap:8px; }
#sc-captures[hidden], #sc-captures [hidden] { display:none; }
.sc-cap-note { margin:0; font-size:13px; color:#5b5648; }
.sc-cap-tabs { display:flex; flex-wrap:wrap; gap:6px; }
.sc-cap-tabs .sc-btn { flex:1 1 auto; }
#sc-captures-list { display:flex; flex-direction:column; gap:8px; }
.sc-cap-row { display:flex; flex-direction:column; align-items:flex-start; width:100%; min-height:72px; height:auto; padding:8px 10px; text-align:left; overflow-wrap:break-word; white-space:normal; }
.sc-cap-kind { font:600 12px/1.4 ui-monospace,monospace; color:#7c2d12; }
.sc-cap-title { font-weight:600; max-width:100%; overflow-wrap:break-word; }
.sc-cap-meta { font-size:12px; font-weight:400; color:#5b5648; max-width:100%; overflow-wrap:anywhere; }
#sc-captures-detail { display:flex; flex-direction:column; gap:8px; min-width:0; }
#sc-captures-detail > h3 { margin:4px 0; font-size:16px; line-height:1.3; overflow-wrap:break-word; }
.sc-cap-status { margin:0; padding:6px 8px; border:1.5px solid #5b5648; border-radius:8px; background:#efeadc; font-size:13px; overflow-wrap:anywhere; }
.sc-cap-fields { display:grid; grid-template-columns:minmax(64px,auto) minmax(0,1fr); gap:2px 10px; margin:0; font-size:13px; }
.sc-cap-fields dt { font-weight:600; color:#5b5648; overflow-wrap:anywhere; }
.sc-cap-fields dd { margin:0; overflow-wrap:anywhere; }
.sc-cap-section h3 { margin:4px 0; font-size:13px; }
.sc-cap-section pre { margin:0; padding:8px; max-height:240px; overflow:auto; white-space:pre-wrap; overflow-wrap:anywhere; border:1.5px solid #cfc8b4; border-radius:8px; background:#fff; font:12px/1.4 ui-monospace,monospace; }
@media(max-width:600px) { #sc-captures { left:4px; right:4px; top:calc(var(--sc-top) + 8px + env(safe-area-inset-top)); bottom:max(calc(var(--sc-kb,0px) + 72px),calc(72px + env(safe-area-inset-bottom))); width:auto; max-width:none; } }
`

// pollEvery is how often an open list looks for new captures.
const pollEvery = 4 * time.Second

// capturesUI is the Captures panel: what the draft environment would have
// sent. It belongs to the UI loop like the rest of the chrome.
type capturesUI struct {
	c     *appChrome
	s     *scope
	rows  *scope
	open  bool
	inbox capturemodel.Inbox
	// detail is the capture on screen (0: the list); asked guards its fetch.
	detail int64
	asked  int
	poll   int
	err    string

	panel, list, more, head, tabs, detailBox, note js.Value
	tabBtns                                        map[string]js.Value
}

func newCapturesUI(c *appChrome) *capturesUI {
	return &capturesUI{c: c, s: c.s, tabBtns: map[string]js.Value{}}
}

// mount adds the panel; the toggle lives in the top bar (appChrome).
func (u *capturesUI) mount() {
	s := u.s
	document.Get("head").Call("appendChild", s.text("style", "", capturesCSS))
	u.panel = s.el("aside", "sc-chrome-panel", "id", "sc-captures", "aria-label", "Captured email and requests")
	u.panel.Set("hidden", true)
	u.head = s.el("div", "sc-panel-head")
	closeBtn := u.c.button("sc-captures-close", "×", func() { u.set(false); document.Call("getElementById", "sc-captures-toggle").Call("focus") })
	closeBtn.Call("setAttribute", "aria-label", "Close captures")
	appendAll(u.head, s.text("h2", "", "Captures"), closeBtn)
	u.note = s.text("p", "sc-cap-note", "The draft never sends email or webhooks. What it tried to send is kept here, on this machine.")
	u.tabs = s.el("div", "sc-cap-tabs", "role", "group", "aria-label", "Filter")
	for _, t := range [][2]string{{"", "All"}, {capturemodel.KindEmail, "Email"}, {capturemodel.KindRequest, "Requests"}} {
		kind := t[0]
		id := "sc-captures-tab-" + kind
		if kind == "" {
			id = "sc-captures-tab-all"
		}
		b := u.c.button(id, t[1], func() { u.pickKind(kind) })
		b.Call("setAttribute", "aria-pressed", kind == "")
		u.tabBtns[kind] = b
		u.tabs.Call("appendChild", b)
	}
	u.tabs.Call("appendChild", u.c.button("sc-captures-refresh", "Refresh", func() { u.load(false) }))
	u.list = s.el("div", "", "id", "sc-captures-list", "aria-live", "polite")
	u.more = u.c.button("sc-captures-more", "Older captures", func() { u.load(true) })
	u.detailBox = s.el("div", "", "id", "sc-captures-detail")
	u.detailBox.Set("hidden", true)
	appendAll(u.panel, u.head, u.note, u.tabs, u.list, u.more, u.detailBox)
	document.Get("body").Call("appendChild", u.panel)
	s.listen(u.panel, "keydown", func(e js.Value) {
		if e.Get("key").String() == "Escape" {
			if u.detail != 0 {
				u.back()
				return
			}
			u.set(false)
			document.Call("getElementById", "sc-captures-toggle").Call("focus")
			u.c.publishControls()
		}
	})
}

// set opens or closes the panel. Opening closes the other panels.
func (u *capturesUI) set(open bool) {
	if u.open == open {
		return
	}
	u.open = open
	u.inbox.Open(open)
	u.poll++
	u.panel.Set("hidden", !open)
	document.Call("getElementById", "sc-captures-toggle").Call("setAttribute", "aria-expanded", open)
	if !open {
		u.detail = 0
		u.asked++
		u.c.publishControls()
		return
	}
	u.c.setTimeline(false)
	u.c.env.set(false)
	u.c.palette.Set("hidden", true)
	u.c.regionOpened(chromemodel.PanelRegion)
	u.showList()
	u.load(false)
	u.schedule(u.poll)
	u.c.publishControls()
}

func (u *capturesUI) toggle() { u.set(!u.open) }

// schedule looks for new captures while the list is open. Only the newest
// page is refreshed, and not while a capture is being read.
func (u *capturesUI) schedule(gen int) {
	time.AfterFunc(pollEvery, func() {
		u.c.a.insp.loop.post(func() {
			if !u.open || u.poll != gen {
				return
			}
			if u.detail == 0 && len(u.inbox.Items) <= capturemodel.PageSize {
				u.load(false)
			}
			u.schedule(gen)
		})
	})
}

func (u *capturesUI) pickKind(kind string) {
	u.inbox.SetKind(kind)
	for k, b := range u.tabBtns {
		b.Call("setAttribute", "aria-pressed", k == kind)
	}
	u.render()
	u.load(false)
}

// load requests the newest page, or the page after the oldest one held.
func (u *capturesUI) load(older bool) {
	project := u.c.a.live.projectID()
	if project == "" {
		return
	}
	req, ok := u.inbox.Request(older)
	if !ok {
		return
	}
	u.more.Set("disabled", true)
	go func() {
		status, body, err := fetchJSON("GET", capturemodel.ListPath(project, u.inbox.Kind, req.Before, capturemodel.PageSize), "")
		u.c.a.insp.loop.post(func() {
			if !u.inbox.Current(req) {
				return // closed, filtered or reloaded while this was on its way
			}
			if err != nil || status != 200 {
				u.inbox.Failed(req)
				u.fail("Cannot load captures. Use Refresh to retry.")
				return
			}
			page, perr := capturemodel.ParseList([]byte(body))
			if perr != nil {
				u.inbox.Failed(req)
				u.fail("Unreadable captures response. Use Refresh to retry.")
				return
			}
			u.inbox.Loaded(req, page)
			u.err = ""
			u.render()
		})
	}()
}

func (u *capturesUI) fail(msg string) {
	u.err = msg
	u.render()
}

// render draws the list from the inbox.
func (u *capturesUI) render() {
	if u.rows != nil {
		u.rows.close()
	}
	s := newScope(u.c.a.insp.loop)
	u.rows = s
	u.list.Call("replaceChildren")
	if u.err != "" {
		u.list.Call("appendChild", s.text("p", "sc-cap-note", u.err, "role", "alert"))
	}
	if len(u.inbox.Items) == 0 && u.err == "" {
		msg := "Nothing captured yet. Email and requests that the draft would send appear here."
		if u.inbox.Loading {
			msg = "Loading captures…"
		}
		u.list.Call("appendChild", s.text("p", "sc-cap-note", msg))
	}
	now := time.Now()
	for _, it := range u.inbox.Items {
		it := it
		b := s.el("button", "sc-btn sc-cap-row", "id", fmt.Sprintf("sc-captures-row-%d", it.ID), "type", "button", "data-capture", fmt.Sprint(it.ID))
		kind := "Email"
		if it.Kind == capturemodel.KindRequest {
			kind = "Request"
		}
		title := it.Title
		if title == "" {
			title = "(no subject)"
		}
		appendAll(b, s.text("span", "sc-cap-kind", kind), s.text("span", "sc-cap-title", title), s.text("span", "sc-cap-meta", capturemodel.Meta(it, now)))
		s.listen(b, "click", func(js.Value) { u.read(it.ID) })
		u.list.Call("appendChild", b)
	}
	u.more.Set("hidden", !u.inbox.More())
	u.more.Set("disabled", u.inbox.Loading)
	u.c.publishControls()
}

// read fetches one capture and shows it.
func (u *capturesUI) read(id int64) {
	project := u.c.a.live.projectID()
	if project == "" {
		return
	}
	u.asked++
	ask := u.asked
	go func() {
		status, body, err := fetchJSON("GET", capturemodel.ItemPath(project, id), "")
		u.c.a.insp.loop.post(func() {
			if !u.open || u.asked != ask {
				return
			}
			if err != nil || status != 200 {
				u.c.notice("Cannot read this capture. It may have been dropped to make room.")
				return
			}
			it, perr := capturemodel.ParseItem([]byte(body))
			if perr != nil {
				u.c.notice("Unreadable capture.")
				return
			}
			u.c.notice("")
			u.showDetail(it)
		})
	}()
}

func (u *capturesUI) showList() {
	u.detail = 0
	u.detailBox.Set("hidden", true)
	u.detailBox.Call("replaceChildren")
	for _, e := range []js.Value{u.note, u.tabs, u.list} {
		e.Set("hidden", false)
	}
	u.more.Set("hidden", !u.inbox.More())
	u.c.publishControls()
}

func (u *capturesUI) back() {
	last := u.detail
	u.asked++
	u.showList()
	u.render()
	// The row that was read keeps the focus, so a keyboard user continues
	// where they were.
	if b := document.Call("getElementById", fmt.Sprintf("sc-captures-row-%d", last)); !b.IsNull() {
		b.Call("focus")
	}
	u.c.publishControls()
}

// showDetail replaces the list by one capture, as text only.
func (u *capturesUI) showDetail(it capturemodel.Item) {
	if u.rows != nil {
		u.rows.close()
		u.rows = nil
	}
	d := capturemodel.Detail(it)
	s := newScope(u.c.a.insp.loop)
	u.rows = s
	u.detail = it.ID
	for _, e := range []js.Value{u.note, u.tabs, u.list, u.more} {
		e.Set("hidden", true)
	}
	back := s.text("button", "sc-btn", "Back to list", "id", "sc-captures-back", "type", "button")
	s.listen(back, "click", func(js.Value) { u.back() })
	box := u.detailBox
	box.Call("replaceChildren")
	appendAll(box, back, s.text("h3", "", d.Heading), s.text("p", "sc-cap-status", d.Status, "role", "status"))
	dl := s.el("dl", "sc-cap-fields")
	for _, f := range d.Fields {
		appendAll(dl, s.text("dt", "", f.Name), s.text("dd", "", f.Value))
	}
	box.Call("appendChild", dl)
	for _, sec := range d.Sections {
		w := s.el("section", "sc-cap-section")
		pre := s.text("pre", "", sec.Body, "tabindex", "0", "aria-label", sec.Title)
		appendAll(w, s.text("h3", "", sec.Title), pre)
		box.Call("appendChild", w)
	}
	if d.Note != "" {
		box.Call("appendChild", s.text("p", "sc-cap-note", d.Note))
	}
	box.Set("hidden", false)
	back.Call("focus")
	u.panel.Set("scrollTop", 0)
	u.c.publishControls()
}
