//go:build js

package main

import (
	"encoding/json"
	"fmt"
	"syscall/js"
	"time"

	"github.com/lawzava/schematic/ui/chromemodel"
)

func (c *appChrome) mountTimeline() {
	s := c.s
	c.timeline = s.el("aside", "sc-chrome-panel", "id", "sc-timeline", "aria-label", "Project timeline")
	c.timeline.Set("hidden", true)
	head := s.el("div", "sc-panel-head")
	close := c.button("sc-timeline-close", "×", func() { c.setTimeline(false); document.Call("getElementById", "sc-timeline-toggle").Call("focus") })
	close.Call("setAttribute", "aria-label", "Close timeline")
	appendAll(head, s.text("h2", "", "Timeline"), close)
	c.entries = s.el("div", "", "id", "sc-timeline-entries", "aria-live", "polite")
	c.more = c.button("sc-timeline-more", "Older entries", func() { c.loadTimelinePage(true) })
	retry := c.button("sc-timeline-refresh", "Refresh", func() { c.loadTimeline() })
	appendAll(c.timeline, head, retry, c.entries, c.more)
	document.Get("body").Call("appendChild", c.timeline)
	s.listen(c.timeline, "keydown", func(e js.Value) {
		if e.Get("key").String() == "Escape" {
			c.setTimeline(false)
			document.Call("getElementById", "sc-timeline-toggle").Call("focus")
		}
	})
}
func (c *appChrome) setTimeline(open bool) {
	c.timelineOpen = open
	c.history.Open(open)
	c.timeline.Set("hidden", !open)
	document.Call("getElementById", "sc-timeline-toggle").Call("setAttribute", "aria-expanded", open)
	if open {
		c.regionOpened(chromemodel.PanelRegion)
		c.palette.Set("hidden", true)
		if c.captures != nil {
			c.captures.set(false)
		}
		if c.env != nil {
			c.env.set(false)
		}
		c.renderTimeline()
		c.loadTimeline()
	}
	c.publishControls()
}

func (c *appChrome) loadTimeline() {
	c.loadTimelinePage(false)
}

// One latest page on open; only Older entries requests another page. The
// cursor is an op ID, distinct from the event stream's sequence number.
func (c *appChrome) loadTimelinePage(older bool) {
	if c.a.live.projectID() == "" {
		return
	}
	req, ok := c.history.Request(older)
	if !ok {
		return
	}
	c.more.Set("disabled", true)
	go func() {
		status, body, err := fetchJSON("GET", c.a.live.apiPath(fmt.Sprintf("/timeline?limit=%d&before=%d", chromemodel.TimelinePageSize, req.Before)), "")
		c.a.insp.loop.post(func() {
			if !c.history.Current(req) {
				return // closed or reopened while this request was in flight
			}
			var page chromemodel.Page
			if err != nil || status != 200 {
				c.history.Failed(req)
				c.timelineError("Cannot load timeline. Use Refresh to retry.")
				return
			}
			if err = json.Unmarshal([]byte(body), &page); err != nil {
				c.history.Failed(req)
				c.timelineError("Unreadable timeline response. Use Refresh to retry.")
				return
			}
			if err = c.history.Loaded(req, page); err != nil {
				c.timelineError(err.Error())
				return
			}
			for _, entry := range page.Items {
				c.targets.Observe(entry)
			}
			c.renderTimeline()
		})
	}()
}
func (c *appChrome) timelineError(msg string) {
	c.more.Set("disabled", false)
	// Preserve history and focus if a live refresh fails.
	c.notice(msg)
}
func (c *appChrome) renderTimeline() {
	if c.timelineScope != nil {
		c.timelineScope.close()
	}
	s := newScope(c.a.insp.loop)
	c.timelineScope = s
	c.entries.Call("replaceChildren")
	entries := c.history.Latest(0)
	if len(entries) == 0 {
		msg := "No timeline entries yet."
		if c.history.Loading {
			msg = "Loading timeline…"
		}
		c.entries.Call("appendChild", s.text("p", "", msg))
	}
	for _, entry := range entries {
		entry := entry
		b := s.el("button", "sc-btn sc-timeline-entry", "id", fmt.Sprintf("sc-timeline-entry-%d", entry.ID), "type", "button", "data-entry", fmt.Sprint(entry.ID))
		b.Call("setAttribute", "aria-current", c.selected == fmt.Sprint(entry.ID))
		appendAll(b, s.text("span", "sc-timeline-actor", chromemodel.ActorLabel(entry.Actor, c.a.live.session)), s.text("span", "", entry.Summary()))
		if entry.Rationale != "" {
			b.Call("appendChild", s.text("span", "sc-timeline-why", "Why: "+entry.Rationale))
		}
		b.Call("appendChild", s.text("span", "sc-timeline-time", chromemodel.RelativeTime(entry.CreatedAt, time.Now())))
		s.listen(b, "click", func(js.Value) {
			id := c.entryBlock(entry)
			c.a.mu.Lock()
			block := c.a.sc.Block(id)
			if block != nil {
				c.a.sc.Select(id)
			}
			c.a.mu.Unlock()
			if block == nil {
				c.info("This entry has no block on the current canvas.")
				return
			}
			c.selected = fmt.Sprint(entry.ID)
			c.notice("")
			// Close before opening the inspector where the two do not fit side
			// by side: they never stack.
			crowded := c.layout.Crowded
			if crowded {
				c.setTimeline(false)
			}
			c.a.insp.noteSelected(id)
			c.a.insp.loop.post(func() {
				c.a.insp.dismissed = false
				c.a.insp.update()
				// The focused entry is gone with the panel: keep the keyboard
				// in the sheet that replaced it.
				if crowded && c.a.insp.shown {
					c.a.insp.closeBtn.Call("focus")
				}
			})
			if global.Get("innerWidth").Float() > 600 {
				left := c.layout.Left + 4
				if c.timelineOpen {
					left = c.layout.Left + 332
				}
				c.a.reveal(id, left, c.topEdge+12, global.Get("innerWidth").Float()-400, global.Get("innerHeight").Float()-24)
			}
			c.a.invalidate()
			// Update attributes in place, so a keyboard user's focused row survives.
			rows := c.entries.Call("querySelectorAll", "button[data-entry]")
			for i := 0; i < rows.Length(); i++ {
				row := rows.Index(i)
				row.Call("setAttribute", "aria-current", row.Call("getAttribute", "data-entry").String() == c.selected)
			}
			c.publishControls()
		})
		c.entries.Call("appendChild", b)
	}
	c.more.Set("hidden", !c.history.CanLoadOlder())
	c.more.Set("disabled", c.history.Loading)
	c.publishControls()
}

// entryBlock follows note and edge IDs back to their owning node using the
// snapshot first and the retained op log for entities removed since then.
func (c *appChrome) entryBlock(entry chromemodel.Entry) string {
	return c.targets.Block(entry)
}

// hideCrowdedInspector closes the block sheet when a panel opens and the two
// do not fit side by side (a phone, a narrow tablet). Note in the
// always-reachable toolbar restores a selected block's sheet.
func (c *appChrome) hideCrowdedInspector() {
	if c.layout.Crowded {
		c.a.insp.flushDirty()
		c.a.insp.dismissed = true
		c.a.insp.update()
	}
}
