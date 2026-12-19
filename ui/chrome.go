//go:build js

package main

import (
	"encoding/json"
	"fmt"
	"syscall/js"
	"time"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/chromemodel"
	"github.com/lawzava/schematic/ui/hook"
)

// appChrome shares the inspector's UI loop. Network and frame callbacks only
// post here; scene and tool state stay behind canvasApp.mu.
type appChrome struct {
	a                                                                           *canvasApp
	s                                                                           *scope
	top, project, status, agent, bar, palette, timeline, entries, more, message js.Value
	timelineScope, paletteScope                                                 *scope
	tools                                                                       map[string]js.Value
	kinds                                                                       map[string]chromemodel.Kind
	history                                                                     chromemodel.Timeline
	targets                                                                     chromemodel.Targets
	badges                                                                      chromemodel.Badges
	badgeEls                                                                    map[string]js.Value
	timelineOpen, paletteLoading, paletteLoaded                                 bool
	writes                                                                      chromemodel.Writer
	selected                                                                    string
	plan                                                                        *planUI
	promote                                                                     *promoteUI
	upgrade                                                                     *upgradeUI
	refresh                                                                     *refreshUI
	prompt                                                                      *promptUI
	launch                                                                      *launchUI
	captures                                                                    *capturesUI
	env                                                                         *environmentUI
	// topEdge is the viewport y below which sheets, panels and the prompt
	// result start: the top bar's bottom, or a notice's above the sheet.
	topEdge float64
	layout  chromemodel.Layout // the last measured layout
	// slugs reserves the slugs of accepted Adds the snapshot does not have yet.
	slugs chromemodel.SlugBook
}

func mountAppChrome(a *canvasApp, fb *feedbackUI) *appChrome {
	c := &appChrome{a: a, s: newScope(a.insp.loop), tools: map[string]js.Value{}, kinds: map[string]chromemodel.Kind{}, badges: chromemodel.Badges{}, badgeEls: map[string]js.Value{}}
	s := c.s
	document.Get("head").Call("appendChild", s.text("style", "", chromeCSS+launchCSS+agentsCSS))
	c.top = s.el("header", "sc-topbar", "id", "sc-topbar")
	c.project = s.text("strong", "sc-project", "Project", "id", "sc-project-name")
	c.status = s.text("span", "sc-environment", "connecting", "id", "sc-environment", "role", "status")
	timeline := c.button("sc-timeline-toggle", "Timeline", func() { c.setTimeline(!c.timelineOpen) })
	timeline.Call("setAttribute", "aria-controls", "sc-timeline")
	timeline.Call("setAttribute", "aria-expanded", "false")
	c.captures = newCapturesUI(c)
	captures := c.button("sc-captures-toggle", "Captures", func() { c.captures.toggle() })
	captures.Call("setAttribute", "aria-controls", "sc-captures")
	captures.Call("setAttribute", "aria-expanded", "false")
	c.env = newEnvironmentUI(c)
	envToggle := c.button("sc-env-toggle", "Environment", func() { c.env.toggle() })
	envToggle.Call("setAttribute", "aria-controls", "sc-envvals")
	envToggle.Call("setAttribute", "aria-expanded", "false")
	clean := c.button("sc-clean-toggle", "Clean", func() {
		on := a.toggleClean()
		document.Call("getElementById", "sc-clean-toggle").Call("setAttribute", "aria-pressed", on)
	})
	clean.Call("setAttribute", "aria-pressed", "false")
	c.agent = s.text("span", "sc-agent-indicator", "", "id", "sc-agent-indicator", "role", "status")
	c.agent.Set("hidden", true)
	c.plan = newPlanUI(c)
	a.plan = c.plan
	c.promote = newPromoteUI(c)
	feedback := document.Call("getElementById", "sc-feedback")
	feedback.Set("className", "sc-btn")
	c.launch = newLaunchUI(c)
	identity := appendAll(s.el("div", "sc-identity"), c.project, c.agent, c.status)
	actions := appendAll(s.el("div", "sc-actions"), c.plan.chip, c.promote.chip, c.launch.button, c.promote.button)
	appendAll(c.top, identity, actions)
	tools := []js.Value{captures, envToggle, c.mountAgents(), c.mountAccount()}
	if invitationsEnabled {
		tools = append(tools, c.mountInvitations())
	}
	c.mountMore(actions, []js.Value{timeline, feedback}, append(tools, clean)...)
	document.Get("body").Call("appendChild", c.top)
	c.message = s.text("div", "sc-chrome-notice", "", "id", "sc-chrome-notice", "role", "status")
	c.message.Set("hidden", true)
	document.Get("body").Call("appendChild", c.message)
	c.mountToolbar()
	c.mountTimeline()
	c.captures.mount()
	c.env.mount()
	dialog := document.Call("querySelector", ".sc-dialog")
	guide := s.text("p", "", "Feedback includes a canvas screenshot and model state. Add optional pen markup on the canvas before sending.", "id", "sc-feedback-context")
	markup := c.button("sc-feedback-markup", "Mark up canvas", func() {
		fb.hide()
		c.pickTool(chromemodel.Pen)
		c.info("Draw your markup, then reopen Feedback to attach it.")
	})
	appendAll(dialog, guide, markup)
	s.listen(dialog, "click", func(js.Value) { c.publishControls() })
	s.listen(feedback, "click", func(js.Value) { c.publishControls() })
	s.listen(global, "resize", func(js.Value) { c.resize(); c.renderBadges(); c.promote.render(); c.publishControls() })
	s.listen(c.palette, "scroll", func(js.Value) { c.publishControls() })
	s.listen(c.timeline, "scroll", func(js.Value) { c.publishControls() })
	s.listen(c.top, "keydown", func(e js.Value) {
		if e.Get("key").String() == "Escape" {
			c.setTimeline(false)
			c.captures.set(false)
			c.env.set(false)
			c.palette.Set("hidden", true)
		}
	})
	// Palette loading starts before project discovery; writes remain disabled
	// until there is a real snapshot and never guess a project or revision.
	c.loadPalette()
	c.plan.mountDialog()
	c.promote.mountDialog()
	c.upgrade = newUpgradeUI(c)
	c.upgrade.mount()
	c.refresh = newRefreshUI(c)
	c.refresh.mount()
	c.prompt = newPromptUI(c)
	c.prompt.mount()
	a.live.onPrompt = c.prompt.onEvent
	a.live.onPlan = c.plan.onPlan
	a.live.onPromote = c.promote.onStatus
	a.insp.planLine = c.plan.line
	a.insp.onOpen = c.sheetOpened
	// The top bar gains rows as chips appear or the screen narrows, the prompt
	// bar as proposals arrive, and notices come and go: follow their measured
	// sizes. The soft keyboard moves the prompt bar without resizing it; the
	// inspector's listener, registered first, has set --sc-kb by then.
	relayout := func() {
		c.resize()
		c.prompt.layout()
		c.syncCanvas()
		c.publishControls()
	}
	// Observe Apps opening and closing too, so closing it during a region
	// change schedules one layout after all panels have settled.
	s.observeSize(relayout, c.top, c.bar, c.prompt.bar, document.Call("getElementById", "sc-version"), c.message, c.upgrade.notice, a.insp.toastEl,
		c.timeline, c.palette, c.captures.panel, c.env.panel, c.launch.panel)
	// The prompt result and the sheet take canvas space when they open.
	s.observeSize(c.syncCanvas, c.prompt.result, a.insp.sheet)
	if vv := global.Get("visualViewport"); !vv.IsUndefined() && !vv.IsNull() {
		s.listen(vv, "resize", func(js.Value) { relayout() })
	}
	c.resize()
	c.syncCanvas()
	c.publishControls()
	return c
}

// sheetOpened keeps the block sheet apart from the left panels and the
// prompt result where they do not fit side by side: whichever opens last
// stays (review of #90).
func (c *appChrome) sheetOpened() { c.regionOpened(chromemodel.SheetRegion) }

// regionOpened closes every region that may not stay open beside r
// (chromemodel's Exclusive rule). The panels' own toggles close the other
// panels.
func (c *appChrome) regionOpened(r chromemodel.Region) {
	c.launch.close()
	if r != chromemodel.SheetRegion && c.layout.Exclusive(r, chromemodel.SheetRegion) {
		c.hideCrowdedInspector()
	}
	if r != chromemodel.PanelRegion && c.layout.Exclusive(r, chromemodel.PanelRegion) {
		if c.timelineOpen {
			c.setTimeline(false)
		}
		c.captures.set(false)
		c.env.set(false)
		c.palette.Set("hidden", true)
	}
	if r != chromemodel.ResultRegion && c.layout.Exclusive(r, chromemodel.ResultRegion) && c.prompt != nil && c.prompt.open {
		c.prompt.open = false
		c.prompt.render()
	}
}
func (c *appChrome) button(id, label string, fn func()) js.Value {
	b := c.s.text("button", "sc-btn", label, "id", id, "type", "button")
	c.s.listen(b, "click", func(js.Value) { fn(); c.publishControls() })
	return b
}

// resize places the toolbar, sheets and panels below the top bar's measured
// height: the bar wraps onto more rows on a narrow screen (issue #90). The
// sheet and the panels also start below any notice that reaches into the
// sheet's or the open panel's column, so neither hides the other. Each step
// publishes its offsets before the next one measures what they move: the
// header height places the toolbar and the notices, the toolbar's width the
// left panels and the notices.
func (c *appChrome) resize() {
	width, height := global.Get("innerWidth").Float(), global.Get("innerHeight").Float()
	_, headerTop, _, header := rect(c.top)
	l := chromemodel.MeasuredLayout(width, height, header)
	setRootVar("--sc-top", fmt.Sprintf("%.0fpx", l.Top))
	if !l.Phone {
		// A short screen wraps the tools into more columns (CSS grid).
		x, _, w, _ := rect(c.bar)
		l = l.BesideToolbar(x + w)
	}
	setRootVar("--sc-left", fmt.Sprintf("%.0fpx", l.Left))
	setRootVar("--sc-pleft", fmt.Sprintf("%.0fpx", l.PromptLeft))
	document.Get("documentElement").Call("setAttribute", "data-sc-beside", fmt.Sprint(!l.Crowded))
	panelOpen := c.timelineOpen || !c.palette.Get("hidden").Bool() || (c.captures != nil && c.captures.open) || (c.env != nil && c.env.open) || (c.launch != nil && c.launch.open)
	var notices []chromemodel.Box
	floating := []js.Value{c.a.insp.toastEl}
	if c.message.Get("parentElement").Equal(document.Get("body")) {
		floating = append(floating, c.message) // in a panel it flows with the panel
	}
	if c.upgrade != nil {
		floating = append(floating, c.upgrade.notice)
	}
	for _, e := range floating {
		x, y, w, h := rect(e)
		notices = append(notices, chromemodel.Box{X: x, Y: y, W: w, H: h})
	}
	l = l.BelowNotices(width, height, headerTop, panelOpen, notices)
	c.layout = l
	c.topEdge = l.TopEdge(headerTop)
	setRootVar("--sc-sheet-bottom", fmt.Sprintf("%.0fpx", l.SheetBottom))
	setRootVar("--sc-sheet-top", fmt.Sprintf("%.0fpx", l.SheetTop))
	setRootVar("--sc-sheet-max", fmt.Sprintf("%.1fpx", l.SheetMax))
	setRootVar("--sc-toolbar-height", fmt.Sprintf("%.0fpx", l.ToolbarHeight))
	setRootVar("--sc-target", fmt.Sprintf("%.0fpx", l.ToolSize))
	document.Get("documentElement").Call("setAttribute", "data-sc-phone", fmt.Sprint(l.Phone))
	resultOpen := c.prompt != nil && !c.prompt.result.Get("hidden").Bool()
	if l.Crowded && (panelOpen || resultOpen) {
		c.hideCrowdedInspector()
	}
}

// notice shows an error or a refusal (red border); info shows guidance in a
// neutral style. An empty message hides either.
func (c *appChrome) notice(msg string) { c.say(msg, "error") }
func (c *appChrome) info(msg string)   { c.say(msg, "info") }
func (c *appChrome) say(msg, tone string) {
	c.message.Call("setAttribute", "data-tone", tone)
	parent := document.Get("body")
	if !c.palette.IsUndefined() && !c.palette.Get("hidden").Bool() {
		parent = c.palette
	} else if c.timelineOpen {
		parent = c.timeline
	} else if c.captures != nil && c.captures.open {
		parent = c.captures.panel
	} else if c.env != nil && c.env.open {
		parent = c.env.panel
	}
	parent.Call("appendChild", c.message)
	c.message.Set("textContent", msg)
	c.message.Set("hidden", msg == "")
	c.a.hook.SetNotice(msg)
	if msg != "" && !parent.Equal(document.Get("body")) {
		c.message.Call("scrollIntoView", js.ValueOf(map[string]any{"block": "nearest"}))
	}
	publish(c.a.hook)
}
func (c *appChrome) modelApplied(body []byte) {
	c.a.insp.loop.post(func() {
		if err := c.targets.Snapshot(body); err != nil {
			c.notice("Cannot read timeline block references.")
		}
		_, ids := c.topNodes()
		c.slugs.Seen(ids)
		c.launch.sync()
		c.launch.refresh()
		var snap struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(body, &snap) == nil && snap.Name != "" {
			c.project.Set("textContent", snap.Name)
			c.project.Call("setAttribute", "title", snap.Name)
		}
	})
}
func (c *appChrome) liveState(state string) {
	c.a.insp.loop.post(func() {
		if state == "open" {
			state = "connected"
		}
		c.status.Set("textContent", state)
		c.launch.connected = state == "connected"
		c.launch.sync()
		c.launch.refresh()
		if state == "connected" {
			c.loadTimeline()
			// The credential fields of the inspector offer these names.
			c.env.load()
			if c.prompt != nil {
				go c.prompt.refreshProposals()
			}
		}
	})
}
func (c *appChrome) event(typ, data string) {
	c.a.insp.loop.post(func() {
		if typ == "change" {
			c.launch.liveFirst = false
			c.promote.refreshSoon()
			if entries, err := c.history.Event([]byte(data)); err == nil {
				now := time.Now()
				agent := false
				for _, op := range entries {
					c.badges.Touch(c.entryBlock(op), op.Actor, now)
					agent = agent || op.Actor.Type == "agent"
				}
				c.renderBadges()
				if agent {
					time.AfterFunc(chromemodel.BadgeDuration, func() { c.a.insp.loop.post(c.renderBadges) })
				}
				if c.timelineOpen {
					c.renderTimeline()
				}
			}
		} else if typ == "resync" {
			c.loadTimeline()
		}
	})
}

// syncCanvas tells the canvas which part of the viewport the chrome leaves
// free (issue #72): the top bar, the toolbar, the prompt bar and its result,
// the open sheet and an open left panel are cut away. Hidden regions measure
// zero and drop out.
func (c *appChrome) syncCanvas() {
	regions := []js.Value{c.top, c.bar, c.palette, c.timeline, c.a.insp.sheet, c.launch.panel}
	if c.prompt != nil {
		regions = append(regions, c.prompt.bar, c.prompt.result)
	}
	if c.captures != nil {
		regions = append(regions, c.captures.panel)
	}
	if c.env != nil {
		regions = append(regions, c.env.panel)
	}
	var boxes []chromemodel.Box
	for _, e := range regions {
		if e.IsUndefined() || e.IsNull() {
			continue
		}
		x, y, w, h := rect(e)
		boxes = append(boxes, chromemodel.Box{X: x, Y: y, W: w, H: h})
	}
	width, height := global.Get("innerWidth").Float(), global.Get("innerHeight").Float()
	c.a.setCanvas(chromemodel.CanvasView(width, height, boxes))
}

// tick follows camera/selection changes, including drags, without a DOM timer.
func (c *appChrome) tick() {
	c.a.insp.loop.post(func() {
		c.syncCanvas()
		c.renderBadges()
		if c.prompt != nil {
			c.prompt.syncScope()
		}
		c.publishControls()
	})
}
func (c *appChrome) renderBadges() {
	active := c.badges.Active(time.Now())
	keep := map[string]bool{}
	c.a.mu.Lock()
	for _, b := range active {
		block := c.a.sc.Block(b.Block)
		if block == nil {
			continue
		}
		keep[b.Block] = true
		e, ok := c.badgeEls[b.Block]
		if !ok {
			e = c.s.text("span", "sc-editing-badge", b.Text, "data-block", b.Block)
			c.badgeEls[b.Block] = e
			document.Get("body").Call("appendChild", e)
		}
		e.Set("textContent", b.Text)
		p := c.a.sc.Cam.ToScreen(camera.Point{X: block.X, Y: block.Y})
		e.Get("style").Set("left", fmt.Sprintf("%.1fpx", p.X))
		e.Get("style").Set("top", fmt.Sprintf("%.1fpx", p.Y-26))
	}
	c.a.mu.Unlock()
	for id, e := range c.badgeEls {
		if !keep[id] {
			e.Call("remove")
			delete(c.badgeEls, id)
		}
	}
	c.agent.Set("hidden", len(active) == 0)
	if len(active) > 0 {
		c.agent.Set("textContent", active[0].Text)
		c.agent.Call("setAttribute", "title", active[0].Text)
	}
}
func (c *appChrome) publishControls() {
	var controls []hook.Control
	list := document.Call("querySelectorAll", chromemodel.ControlSelector())
	width, height := global.Get("innerWidth").Float(), global.Get("innerHeight").Float()
	for i := 0; i < list.Length(); i++ {
		e := list.Index(i)
		x, y, w, h := rect(e)
		if w <= 0 || h <= 0 || x+w <= 0 || y+h <= 0 || x >= width || y >= height {
			continue
		}
		// Exclude controls scrolled outside their panel's clipping rectangle.
		panel := e.Call("closest", ".sc-chrome-panel")
		if !panel.IsNull() {
			px, py, pw, ph := rect(panel)
			if x+w <= px || x >= px+pw || y+h <= py || y >= py+ph {
				continue
			}
		}
		id := e.Get("id").String()
		if id != "" {
			controls = append(controls, hook.Control{ID: id, X: round1(x), Y: round1(y), W: round1(w), H: round1(h)})
		}
	}
	c.a.mu.Lock()
	mode := c.a.tools.Mode()
	c.a.mu.Unlock()
	c.a.hook.SetChrome(c.timelineOpen, mode, controls)
	publish(c.a.hook)
}
