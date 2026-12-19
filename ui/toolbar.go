//go:build js

package main

import (
	"encoding/json"
	"fmt"
	"syscall/js"
	"time"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/chromemodel"
	"github.com/lawzava/schematic/ui/edgeform"
	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/inkmodel"
	"github.com/lawzava/schematic/ui/proj"
)

func (c *appChrome) mountToolbar() {
	s := c.s
	c.bar = s.el("nav", "sc-toolbar", "id", "sc-toolbar", "aria-label", "Canvas tools")
	for _, mode := range chromemodel.ToolNames {
		mode := mode
		// The accessible name is the visible label (WCAG 2.5.3, issue #126).
		b := c.button("sc-tool-"+mode, chromemodel.ToolLabel(mode), func() { c.pickTool(mode) })
		b.Call("setAttribute", "aria-pressed", mode == chromemodel.Select)
		c.tools[mode] = b
		c.bar.Call("appendChild", b)
	}
	document.Get("body").Call("appendChild", c.bar)
	c.palette = s.el("aside", "sc-chrome-panel", "id", "sc-palette", "aria-label", "Block kinds and connections")
	c.palette.Set("hidden", true)
	document.Get("body").Call("appendChild", c.palette)
	c.a.insp.edges.load = c.loadPalette
	s.listen(c.palette, "keydown", func(e js.Value) {
		if e.Get("key").String() == "Escape" {
			c.palette.Set("hidden", true)
			c.tools[chromemodel.Add].Call("focus")
			c.publishControls()
		}
	})
}
func (c *appChrome) pickTool(mode string) {
	c.a.mu.Lock()
	c.a.sc.Abort()
	c.a.tools.Set(mode)
	c.a.ink.router.Cancel()
	c.a.ink.active = nil
	c.a.ink.last = nil
	c.a.penTool.Store(mode == chromemodel.Pen)
	c.a.eraserTool.Store(mode == chromemodel.Eraser)
	c.a.mu.Unlock()
	c.launch.close()
	c.launch.sync()
	for m, b := range c.tools {
		b.Call("setAttribute", "aria-pressed", m == mode)
	}
	c.palette.Set("hidden", true)
	c.setTimeline(false)
	c.captures.set(false)
	c.env.set(false)
	c.notice("")
	switch mode {
	case chromemodel.Add:
		c.regionOpened(chromemodel.PanelRegion)
		c.showKinds()
		if !c.paletteLoaded {
			c.loadPalette()
		}
	case chromemodel.Connect:
		c.info("Drag from one block to another to connect their ports.")
	case chromemodel.Note:
		c.openNotes()
	}
	c.a.invalidate()
}
func (c *appChrome) openNotes() {
	c.a.mu.Lock()
	id := c.a.sc.Selected
	c.a.mu.Unlock()
	if id == "" {
		c.info("Select a block, then choose Note.")
		return
	}
	in := c.a.insp
	in.noteSelected(id)
	in.loop.post(func() {
		in.dismissed = false
		in.update()
		if ta, ok := in.fixed[keyNoteNew]; ok {
			ta.Call("scrollIntoView", js.ValueOf(map[string]any{"block": "center"}))
			ta.Call("focus")
			in.publishControls()
		}
	})
}
func (c *appChrome) paletteHead(title string) *scope {
	if c.paletteScope != nil {
		c.paletteScope.close()
	}
	s := newScope(c.a.insp.loop)
	c.paletteScope = s
	c.palette.Call("replaceChildren")
	head := s.el("div", "sc-panel-head")
	close := s.text("button", "sc-btn", "×", "id", "sc-palette-close", "type", "button", "aria-label", "Close palette")
	s.listen(close, "click", func(js.Value) {
		c.palette.Set("hidden", true)
		c.tools[chromemodel.Add].Call("focus")
		c.publishControls()
	})
	appendAll(head, s.text("h2", "", title), close)
	c.palette.Call("appendChild", head)
	return s
}
func (c *appChrome) loadPalette() {
	if c.paletteLoading {
		return
	}
	c.paletteLoading = true
	go func() {
		status, body, err := fetchJSON("GET", "/api/kinds", "")
		c.a.insp.loop.post(func() {
			c.paletteLoading = false
			var data struct {
				Palette []chromemodel.Kind `json:"palette"`
			}
			if err != nil || status != 200 || json.Unmarshal([]byte(body), &data) != nil || data.Palette == nil {
				c.paletteLoaded = false
				if !c.palette.Get("hidden").Bool() {
					c.showKinds()
				}
				return
			}
			for _, k := range data.Palette {
				c.kinds[k.ID] = k
			}
			c.paletteLoaded = true
			// The same answer carries the edge config schemas (issue #112). A
			// server without them leaves edges without settings, not loading.
			schemas, err := edgeform.ParseSchemas([]byte(body))
			if err != nil {
				schemas = map[string]*form.Field{}
			}
			c.a.insp.edges.schemas = schemas
			if c.a.insp.edges.id != "" {
				c.a.insp.update()
			}
			if !c.palette.Get("hidden").Bool() {
				c.showKinds()
			}
		})
	}()
}
func (c *appChrome) showKinds() {
	s := c.paletteHead("Add a block")
	if !c.paletteLoaded {
		text := "Loading kinds…"
		if !c.paletteLoading {
			text = "Kinds could not be loaded."
		}
		c.palette.Call("appendChild", s.text("p", "", text))
		if !c.paletteLoading {
			retry := s.text("button", "sc-btn", "Retry", "id", "sc-palette-retry", "type", "button")
			s.listen(retry, "click", func(js.Value) { c.loadPalette(); c.showKinds() })
			c.palette.Call("appendChild", retry)
		}
	} else {
		// Preserve registry order without relying on Go map iteration.
		for _, k := range sortedKinds(c.kinds) {
			if k.Layer != "system" {
				continue
			}
			k := k
			b := s.text("button", "sc-btn", k.DisplayName, "id", "sc-kind-"+sanitize(k.ID), "type", "button", "data-kind", k.ID)
			b.Set("disabled", c.writes.Sending())
			s.listen(b, "click", func(js.Value) { c.addBlock(k) })
			c.palette.Call("appendChild", b)
		}
	}
	c.palette.Set("hidden", false)
	c.publishControls()
}
func (c *appChrome) writeContext() chromemodel.WriteContext {
	l := c.a.live
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.haveSnap || l.project == "" {
		return chromemodel.WriteContext{}
	}
	return chromemodel.WriteContext{Session: l.session, Key: l.keys.Next(l.session), Revision: l.snap.Revision, Ready: true}
}
func (c *appChrome) addBlock(k chromemodel.Kind) {
	if c.writes.Sending() {
		return
	}
	// The block goes to the free spot nearest the middle of the free canvas,
	// so blocks added one after another do not stack (issue #95), inside
	// the width the canvas shows, so a phone shows it whole (issue #125).
	c.a.mu.Lock()
	v := c.a.view(global.Get("innerWidth").Float(), global.Get("innerHeight").Float())
	cam := c.a.sc.Cam
	centre := cam.ToWorld(camera.Point{X: (v.X0 + v.X1) / 2, Y: (v.Y0 + v.Y1) / 2})
	tl := cam.ToWorld(camera.Point{X: v.X0 + canvasMargin, Y: v.Y0 + canvasMargin})
	br := cam.ToWorld(camera.Point{X: v.X1 - canvasMargin, Y: v.Y1 - canvasMargin})
	x, y := c.a.sc.FreeSpotIn(centre, proj.DefaultW, proj.DefaultH, camera.Rect{X0: tl.X, Y0: tl.Y, X1: br.X, Y1: br.Y})
	c.a.mu.Unlock()
	taken, _ := c.topNodes()
	slug := c.slugs.Pick(k.DisplayName, taken)
	id := inkmodel.NewID()
	c.sendChange(func(ctx chromemodel.WriteContext) ([]byte, error) {
		return chromemodel.AddChange(ctx.Session, ctx.Key, ctx.Revision, id, k, slug, camera.Point{X: x, Y: y})
	}, func(status int, text string, err error) {
		if err != nil || status != 200 {
			c.showKinds()
			c.notice(chromemodel.ConnectReason(status, text))
			return
		}
		// Taken until a snapshot has the block (review of #101).
		c.slugs.Accept(id, slug)
		c.palette.Set("hidden", true)
		c.pickTool(chromemodel.Select)
		c.a.live.refresh()
	})
	c.showKinds()
}

// topNodes returns the slugs the blocks on the canvas use (a new block's slug
// must differ from its siblings') and the IDs of all nodes in the snapshot.
func (c *appChrome) topNodes() (slugs, ids map[string]bool) {
	l := c.a.live
	l.mu.Lock()
	defer l.mu.Unlock()
	slugs, ids = map[string]bool{}, map[string]bool{}
	for _, n := range l.snap.Nodes {
		ids[n.ID] = true
		if n.Parent == "" {
			slugs[n.Slug] = true
		}
	}
	return slugs, ids
}

func (c *appChrome) connect(pair chromemodel.Pair) {
	c.regionOpened(chromemodel.PanelRegion)
	c.setTimeline(false)
	c.notice("")
	c.a.live.mu.Lock()
	var fromKind, toKind string
	for _, n := range c.a.live.snap.Nodes {
		if n.ID == pair.From {
			fromKind = n.Kind
		}
		if n.ID == pair.To {
			toKind = n.Kind
		}
	}
	c.a.live.mu.Unlock()
	a, aok := c.kinds[fromKind]
	b, bok := c.kinds[toKind]
	if !aok || !bok {
		c.notice("Kind ports are not loaded yet. Choose Add to retry loading them.")
		return
	}
	choices := chromemodel.Connections(a, b)
	if len(choices) == 0 || !providedBy(b, choices[0]) {
		// No compatible pair: one attempt lets the server say why.
		var first chromemodel.Connection
		if len(choices) > 0 {
			first = choices[0]
		}
		c.connectPorts(pair, first, json.RawMessage(`{}`))
		return
	}
	in := c.a.insp
	schema := func(i int) *form.Field { return in.edges.schemas[choices[i].Capability] }
	tables := edgeform.TableNames(in.model.Nodes[pair.To].Config)
	if len(choices) == 1 && len(edgeform.Form(schema(0), choices[0].Capability, tables)) == 0 {
		c.connectPorts(pair, choices[0], json.RawMessage(`{}`)) // nothing to choose
		return
	}
	// Edges are permissions: the person sees, and may change, what a new
	// edge grants before it exists. A data-api edge starts as read and write
	// on every table (edgeform.NewDraft), sent as an explicit config.
	from, to := in.nodeName(pair.From), in.nodeName(pair.To)
	s := c.paletteHead("Connect " + from + " to " + to)
	idx := 0
	draft := edgeform.NewDraft(schema(0), choices[0].Capability)
	body := s.el("div", "sc-connect-body", "id", "sc-connect-body")
	c.palette.Call("appendChild", body)
	if len(choices) > 1 {
		wrap := s.el("div", "sc-field")
		sel := s.el("select", "", "id", "sc-connect-ports")
		for i, p := range choices {
			sel.Call("appendChild", s.text("option", "", connectionLabel(p), "value", fmt.Sprint(i)))
		}
		appendAll(wrap, s.text("label", "", "What "+from+" uses from "+to, "for", "sc-connect-ports"), sel)
		body.Call("appendChild", wrap)
		var render func()
		s.listen(sel, "change", func(js.Value) {
			idx = sel.Get("selectedIndex").Int()
			draft = edgeform.NewDraft(schema(idx), choices[idx].Capability)
			render()
		})
		settings := s.el("div", "", "id", "sc-connect-settings")
		body.Call("appendChild", settings)
		render = func() { c.connectSettings(s, settings, choices[idx], schema(idx), from, to, tables, &draft) }
		render()
	} else {
		settings := s.el("div", "", "id", "sc-connect-settings")
		body.Call("appendChild", settings)
		c.connectSettings(s, settings, choices[0], schema(0), from, to, tables, &draft)
	}
	// Connect and Cancel stay in view below the scrolling settings, on
	// every screen (judge J4).
	row := s.el("div", "sc-foot-row sc-connect-foot")
	submit := s.text("button", "sc-btn primary", "Connect", "id", "sc-connect-submit", "type", "button")
	submit.Set("disabled", c.writes.Sending())
	cancel := s.text("button", "sc-btn", "Cancel", "id", "sc-connect-cancel", "type", "button")
	s.listen(submit, "click", func(js.Value) { c.connectPorts(pair, choices[idx], draft.Config()) })
	s.listen(cancel, "click", func(js.Value) {
		c.palette.Set("hidden", true)
		c.publishControls()
	})
	appendAll(row, submit, cancel)
	c.palette.Call("appendChild", row)
	c.palette.Set("hidden", false)
	c.publishControls()
}

// providedBy reports whether the pair is compatible: b provides the
// capability the consumer port asks for.
func providedBy(b chromemodel.Kind, p chromemodel.Connection) bool {
	for _, q := range b.Ports {
		if q.ID == p.ToPort {
			return q.Direction == "provide" && q.Capability == p.Capability
		}
	}
	return false
}

// connectionLabel names a port pair in plain words: the capability, and the
// ports only when they are not simply named after it.
func connectionLabel(p chromemodel.Connection) string {
	l := edgeform.CapabilityLabel(p.Capability)
	if l != p.Capability {
		l += " (" + p.Capability + ")"
	}
	if p.FromPort != p.Capability || p.ToPort != p.Capability {
		l += " · " + p.FromPort + " → " + p.ToPort
	}
	return l
}

// connectSettings shows the settings of the chosen connection and what it
// will grant, in the connect step.
func (c *appChrome) connectSettings(s *scope, parent js.Value, p chromemodel.Connection, schema *form.Field, from, to string, tables []string, draft *edgeform.Draft) {
	parent.Call("replaceChildren")
	summary := s.text("p", "sc-edge-summary", "", "id", "sc-connect-summary", "role", "status")
	ctl := edgeform.Form(schema, p.Capability, tables)
	var ec *edgeControls
	sync := func() {
		ec.show(*draft, false)
		summary.Set("textContent", edgeform.Summary(p.Capability, from, to, *draft, tables))
	}
	parent.Call("appendChild", summary)
	ec = buildEdgeControls(s, parent, ctl, "sc-connect-", to, false,
		func() edgeform.Draft { return *draft },
		func(d edgeform.Draft) { *draft = d; sync() })
	sync()
	c.publishControls()
}
func (c *appChrome) connectPorts(pair chromemodel.Pair, ports chromemodel.Connection, cfg json.RawMessage) {
	if c.writes.Sending() {
		return
	}
	c.sendChange(func(ctx chromemodel.WriteContext) ([]byte, error) {
		return form.BuildChange(ctx.Session, ctx.Key, ctx.Revision, form.Op{Type: "edge.connect", Args: map[string]any{"from": pair.From, "to": pair.To, "fromPort": ports.FromPort, "toPort": ports.ToPort, "config": cfg}})
	}, func(status int, text string, err error) {
		if err != nil || status != 200 {
			reason := chromemodel.ConnectReason(status, text)
			c.a.mu.Lock()
			c.a.tools.Reject(pair, reason)
			c.a.mu.Unlock()
			c.notice(reason)
		} else {
			c.a.mu.Lock()
			c.a.tools.ClearRejection()
			c.a.mu.Unlock()
			c.palette.Set("hidden", true)
			c.notice("")
			c.a.live.refresh()
		}
		c.a.invalidate()
		c.publishControls()
	})
}

// node.add and edge.connect touch only fresh node/edge IDs. Layout and ink
// touch no fields; inspector writes touch existing IDs, so independent queues
// cannot conflict. Validation failures (such as deleted endpoints) still apply.
// Build from the latest applied revision at send time; retries reuse that body.
func (c *appChrome) sendChange(build func(chromemodel.WriteContext) ([]byte, error), done func(int, string, error)) {
	if !c.writes.Begin() {
		return
	}
	go func() {
		status, text, err := c.writes.Send(c.writeContext, build, func(body []byte) (int, string, error) {
			var status int
			var text string
			var err error
			for attempt := 0; attempt < writeAttempts; attempt++ {
				status, text, err = fetchJSON("POST", c.a.live.apiPath("/changes"), string(body))
				if err == nil && status < 500 {
					break
				}
				if attempt+1 < writeAttempts {
					time.Sleep(proj.Backoff(attempt))
				}
			}
			return status, text, err
		})
		c.a.insp.loop.post(func() {
			c.writes.Done()
			done(status, text, err)
		})
	}()
}
