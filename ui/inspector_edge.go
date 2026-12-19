//go:build js

package main

import (
	"encoding/json"
	"math"
	"syscall/js"
	"time"

	"github.com/lawzava/schematic/ui/delmodel"
	"github.com/lawzava/schematic/ui/edgeform"
	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/proj"
)

// This file is the edge inspector and the Delete control (issue #112). The
// block inspector's sheet shows an edge while one is selected; a footer under
// the body deletes the block or disconnects the edge on screen, after a
// confirmation that names what goes with it. Both write through the normal
// change path as this tab's user (live.sendEdit).

// edgeUI is the inspector's edge and delete state. It belongs to the UI loop.
type edgeUI struct {
	id       string // the selected edge, or ""
	revealed string // the edge last revealed
	// schemas are the edge config schemas by capability, which the chrome
	// reads from GET /api/kinds with the palette; load asks it to (again).
	schemas map[string]*form.Field
	load    func()

	sc       *scope
	builtFor string // signature of what the body was built for
	ctl      *edgeControls
	saveBtn  js.Value // in the footer row, beside Disconnect
	problem  js.Value
	// elsewhere asks about a grant changed on the server under the draft.
	elsewhere, elsewhereMsg js.Value

	// editor holds each edge's draft, base and save on its way, apart from
	// every other edge's (edgeform.Editor): a save always patches the edge
	// it was made for, from that edge's own base, and an answer for another
	// edge or an older request changes nothing.
	editor edgeform.Editor

	// The delete footer: footRow holds Save (for an edge) and the Delete or
	// Disconnect button side by side.
	foot, footRow, startBtn, confirmBox, question, detail, confirmBtn, cancelBtn, delProblem js.Value
	plan                                                                                     delmodel.Plan
	planFor                                                                                  string // the block or edge the footer is for
	confirming, deleting                                                                     bool
}

// noteCanvas passes the canvas selection to the inspector from the frame
// loop. The edge goes first when one is selected, and last when it is
// cleared, so the sheet never closes in between when the selection moves
// from an edge to a block or back.
func (in *inspector) noteCanvas(block, edge string) {
	if edge != "" {
		in.noteEdge(edge)
		in.noteSelectedFrom(block, true)
		return
	}
	in.noteSelectedFrom(block, true)
	in.noteEdge(edge)
}

func (in *inspector) noteEdge(id string) {
	in.loop.post(func() {
		if id == in.edges.id {
			return
		}
		if id != "" && in.sel != in.root {
			in.flushDirty() // updateEdge replaces the child form before noteSelectedFrom
		}
		in.edges.id = id
		if id != "" {
			in.dismissed = false
		}
		in.update()
	})
}

// updateEdge shows the selected edge and reports whether an edge is selected;
// the block view then stays away. It is the first thing update does.
func (in *inspector) updateEdge() bool {
	ev := &in.edges
	if ev.id == "" {
		in.dropEdgeView()
		return false
	}
	e, ok := in.model.Edges[ev.id]
	if in.dismissed || !in.haveModel || !ok {
		in.dropEdgeView()
		in.hide()
		return true
	}
	if ev.schemas == nil && ev.load != nil {
		ev.load()
	}
	// The block view gives the body up.
	if in.sc != nil {
		in.body.Call("replaceChildren")
		in.sc.close()
		in.sc, in.sig, in.builtFor = nil, "", ""
		in.ctl, in.fields, in.fixed = map[string]*ctlRef{}, map[string]fieldRef{}, map[string]js.Value{}
	}
	capab := proj.Capability(e.ToPort)
	schema := ev.schemas[capab]
	from, to := in.nodeName(e.From), in.nodeName(e.To)
	tables := edgeform.TableNames(in.model.Nodes[e.To].Config)
	ctl := edgeform.Form(schema, capab, tables)

	// Each edge's draft follows the server until the person changes it; the
	// states of edges that left the model go.
	ev.editor.Prune(func(id string) bool { _, ok := in.model.Edges[id]; return ok })
	st := ev.editor.Sync(e.ID, edgeform.FromConfig(schema, e.Config), string(e.Config), in.model.Revision)

	sig := e.ID + "|" + capab + "|" + from + "|" + to + "|" + fmtList(tables) + "|" + boolText(schema != nil)
	if ev.sc == nil || ev.builtFor != sig {
		in.buildEdgeView(e, capab, from, to, tables, ctl, schema != nil)
		ev.builtFor = sig
	}
	opening := !in.shown
	in.shown = true
	in.sheet.Get("classList").Call("add", "open", "sc-edge-view")
	in.titleEl.Set("textContent", from+" → "+to)
	in.subEl.Set("textContent", edgeform.CapabilityLabel(capab)+" · "+capab)
	in.noticeEl.Set("hidden", true)
	in.planEl.Set("hidden", true)
	in.syncEdge(e, st, capab, from, to, tables, ctl)
	if opening && in.onOpen != nil {
		in.onOpen()
	}
	if opening || ev.revealed != e.ID {
		ev.revealed = e.ID
		in.revealEdge(e.ID)
	}
	in.syncDelete()
	in.publishControls()
	return true
}

func fmtList(l []string) string {
	b, _ := json.Marshal(l)
	return string(b)
}

func boolText(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// nodeName is a block's display name, else its slug.
func (in *inspector) nodeName(id string) string {
	if n, ok := in.model.Nodes[id]; ok {
		return blockLabel(n)
	}
	return id
}

// dropEdgeView removes the edge content from the body.
func (in *inspector) dropEdgeView() {
	ev := &in.edges
	if ev.sc == nil {
		return
	}
	in.body.Call("replaceChildren")
	if !ev.saveBtn.IsUndefined() {
		ev.saveBtn.Call("remove")
	}
	in.sheet.Get("classList").Call("remove", "sc-edge-view")
	ev.sc.close()
	ev.sc, ev.ctl, ev.builtFor = nil, nil, ""
	ev.saveBtn, ev.problem = js.Undefined(), js.Undefined()
}

// revealEdge pans the canvas so that the middle of the selected edge is not
// behind the sheet: above it on a narrow screen (like revealBlock), left of it
// on a wider one, where an edge often runs to a block under the sheet.
func (in *inspector) revealEdge(id string) {
	if in.reveal == nil {
		return
	}
	width, height := global.Get("innerWidth").Float(), global.Get("innerHeight").Float()
	sx, top, _, _ := rect(in.sheet)
	below := 64.0
	if bar := document.Call("getElementById", "sc-topbar"); !bar.IsNull() {
		_, y, _, h := rect(bar)
		below = max(below, y+h)
	}
	if width <= 600 {
		in.reveal(id, 0, below, width, top)
		// The phone sheet can still grow while the page settles (the chrome
		// sets its limits after it opens): reveal once more if its top moved.
		time.AfterFunc(300*time.Millisecond, func() {
			in.loop.post(func() {
				if _, now, _, _ := rect(in.sheet); in.shown && in.edges.id == id && math.Abs(now-top) > 4 {
					in.reveal(id, 0, below, width, now)
				}
			})
		})
		return
	}
	// Clear of the toolbar on the left and the prompt bar at the bottom.
	in.reveal(id, 110, below, sx, height-100)
}

func (in *inspector) buildEdgeView(e form.Edge, capab, from, to string, tables []string, ctl []edgeform.Control, haveSchema bool) {
	ev := &in.edges
	old := ev.sc
	s := newScope(in.loop)
	ev.sc = s
	frag := document.Call("createDocumentFragment")

	sec := s.el("section", "sc-sec", "aria-label", "What it grants")
	sec.Call("appendChild", s.text("h3", "", "What it grants"))
	summary := s.text("p", "sc-edge-summary", "", "id", "sc-edge-summary", "role", "status")
	sec.Call("appendChild", summary)
	frag.Call("appendChild", sec)
	// Changed elsewhere: a shown grant field moved on the server under the
	// person's changed draft (review F6). Like a held node field, the person
	// answers before anything is saved.
	id := e.ID
	ev.elsewhere = s.el("div", "sc-edge-elsewhere", "role", "alert", "id", "sc-edge-elsewhere")
	ev.elsewhereMsg = s.el("p", "")
	apply := s.text("button", "sc-btn primary", "Apply mine", "type", "button", "id", "sc-edge-apply")
	discard := s.text("button", "sc-btn", "Discard mine", "type", "button", "id", "sc-edge-discard")
	s.listen(apply, "click", func(js.Value) { in.edges.editor.ApplyMine(id); in.update() })
	s.listen(discard, "click", func(js.Value) { in.edges.editor.DiscardMine(id); in.update() })
	row := s.el("div", "sc-add-row")
	appendAll(row, apply, discard)
	appendAll(ev.elsewhere, ev.elsewhereMsg, row)
	ev.elsewhere.Set("hidden", true)
	frag.Call("appendChild", ev.elsewhere)

	set := s.el("section", "sc-sec", "aria-label", "Settings")
	set.Call("appendChild", s.text("h3", "", "Settings"))
	switch {
	case !haveSchema:
		set.Call("appendChild", s.text("div", "sc-help", "Loading settings..."))
	case len(ctl) == 0:
		set.Call("appendChild", s.text("div", "sc-empty", "This connection has no settings."))
	}
	// The controls belong to this edge: their reads, edits and Save go to its
	// own state, never to whichever edge is selected when they fire.
	ev.ctl = buildEdgeControls(s, set, ctl, "sc-edge-", to, true,
		func() edgeform.Draft {
			if st := in.edges.editor.State(id); st != nil {
				return st.Draft
			}
			return edgeform.Draft{Enums: map[string]string{}}
		},
		func(d edgeform.Draft) {
			in.edges.editor.Edit(id, d)
			in.update()
		})
	ev.ctl.summary = summary
	if !ev.saveBtn.IsUndefined() {
		ev.saveBtn.Call("remove")
	}
	ev.saveBtn, ev.problem = js.Undefined(), js.Undefined()
	if len(ctl) > 0 && haveSchema {
		ev.saveBtn = s.text("button", "sc-btn primary", "Save", "id", "sc-edge-save", "type", "button")
		s.listen(ev.saveBtn, "click", func(js.Value) { in.saveEdge(id) })
		ev.problem = s.el("div", "sc-problem", "role", "alert", "id", "sc-edge-problem")
		set.Call("appendChild", ev.problem)
		ev.footRow.Call("insertBefore", ev.saveBtn, ev.startBtn)
	}
	frag.Call("appendChild", set)
	in.body.Call("replaceChildren", frag)
	if old != nil {
		old.close()
	}
}

func (in *inspector) syncEdge(e form.Edge, st *edgeform.EdgeState, capab, from, to string, tables []string, ctl []edgeform.Control) {
	ev := &in.edges
	if ev.ctl == nil {
		return
	}
	waiting := st.Waiting(in.model.Revision)
	ev.ctl.show(st.Draft, st.Saving || waiting)
	ev.ctl.summary.Set("textContent", edgeform.Summary(capab, from, to, st.Draft, tables))
	ev.elsewhere.Set("hidden", !st.Elsewhere())
	if st.Elsewhere() {
		ev.elsewhereMsg.Set("textContent", "Changed elsewhere. Now: "+edgeform.Summary(capab, from, to, st.Now, tables)+
			" The form shows your changes. Apply yours anyway?")
	}
	for _, c := range ctl {
		chip, why := ev.ctl.chips[c.Key], ev.ctl.whys[c.Key]
		if chip.IsUndefined() {
			continue
		}
		row, known := in.model.RowFor(e.ID, c.Path)
		src := row.Source
		if !known {
			src = "unknown"
		}
		chip.Set("textContent", src)
		chip.Set("className", "sc-chip sc-src-"+sanitize(src))
		chip.Call("setAttribute", "aria-label", "Source: "+src)
		showWhy := src == "llm" && row.Rationale != ""
		why.Set("hidden", !showWhy)
		why.Set("textContent", "Why: "+row.Rationale)
	}
	if !ev.saveBtn.IsUndefined() {
		label := "Save"
		switch {
		case st.Saving:
			label = "Saving..."
		case waiting:
			label = "Saved"
		}
		ev.saveBtn.Set("textContent", label)
		ev.saveBtn.Set("disabled", st.Saving || waiting || st.Elsewhere() || !st.Dirty())
		ev.problem.Set("textContent", st.Err)
	}
}

// saveEdge sends the edge's draft as one edge.configure merge patch from its
// own base, made against the revision that base came from. The answer goes
// to that edge's state, whichever edge is on screen by then.
func (in *inspector) saveEdge(id string) {
	ev := &in.edges
	req, ok := ev.editor.Save(id)
	if !ok {
		return
	}
	in.update()
	ops := []form.Op{{Type: "edge.configure", Args: map[string]any{"id": req.ID, "patch": req.Patch}}}
	go func() {
		status, text, err := in.live.sendEdit(ops, req.BaseRev)
		in.loop.post(func() {
			var res edgeform.Result
			if err == nil && status == 200 {
				var ans struct {
					Revision int64 `json:"revision"`
					Seq      int64 `json:"seq"`
				}
				_ = json.Unmarshal([]byte(text), &ans)
				res = edgeform.Result{OK: true, Rev: ans.Revision}
				if ans.Seq == 0 || in.hook.Snapshot().Live != "open" {
					in.live.refresh()
				}
			} else {
				p := form.ParseProblem(status, []byte(text))
				if err != nil {
					p = form.ParseProblem(0, nil)
				}
				res = edgeform.Result{Err: p.Message, Stale: p.Stale()}
				if p.Stale() {
					in.live.refresh() // the form shows the latest settings again
				}
			}
			ev.editor.Done(req, res)
			in.update()
		})
	}()
}

// ---- controls shared with the Link tool's connect step ----------------------

// edgeControls are the DOM controls of an edge config form.
type edgeControls struct {
	all     js.Value
	boxes   []js.Value // one per table, in the provider's order
	names   []string
	selects map[string]js.Value
	chips   map[string]js.Value // source chips by key (the inspector only)
	whys    map[string]js.Value
	summary js.Value
}

// buildEdgeControls lays out the controls of an edge config form in parent.
// read returns the draft the controls edit; write takes the changed draft.
func buildEdgeControls(s *scope, parent js.Value, ctl []edgeform.Control, prefix, provider string, chips bool,
	read func() edgeform.Draft, write func(edgeform.Draft)) *edgeControls {
	ec := &edgeControls{all: js.Undefined(), selects: map[string]js.Value{}, chips: map[string]js.Value{}, whys: map[string]js.Value{}, summary: js.Undefined()}
	label := func(row js.Value, c edgeform.Control) {
		if !chips {
			return
		}
		ec.chips[c.Key] = s.el("span", "sc-chip", "id", prefix+"src-"+sanitize(c.Key))
		ec.whys[c.Key] = s.el("span", "sc-why")
		ec.whys[c.Key].Set("hidden", true)
		appendAll(row, ec.chips[c.Key], ec.whys[c.Key])
	}
	for _, c := range ctl {
		c := c
		switch c.Type {
		case edgeform.Checks:
			fs := s.el("fieldset", "sc-group sc-edge-tables", "id", prefix+"tables")
			legend := s.el("legend", "sc-flabel")
			legend.Call("appendChild", s.text("span", "sc-flabel-text", c.Label))
			label(legend, c)
			fs.Call("appendChild", legend)
			box, wrap := checkbox(s, prefix+"all-tables", "All tables, also ones added later")
			ec.all = box
			fs.Call("appendChild", wrap)
			s.listen(box, "change", func(js.Value) {
				d := read().Clone()
				d.AllTables = box.Get("checked").Bool()
				if !d.AllTables {
					d.Tables = append([]string{}, ec.names...) // start from what "all" granted
				}
				write(d)
			})
			if len(c.Options) == 0 {
				fs.Call("appendChild", s.text("div", "sc-help", provider+" has no tables yet."))
			}
			list := s.el("div", "sc-edge-table-list")
			fs.Call("appendChild", list)
			for _, o := range c.Options {
				name := o.Value
				// The ID comes from the table's place, not its name: "sales.eu"
				// and "sales-eu" would share a sanitized one (review F4).
				b, w := checkbox(s, prefix+"table-"+o.Key, o.Label)
				w.Get("classList").Call("add", "sc-edge-table")
				b.Call("setAttribute", "data-table", name)
				ec.boxes = append(ec.boxes, b)
				ec.names = append(ec.names, name)
				list.Call("appendChild", w)
				s.listen(b, "change", func(js.Value) {
					d := read().Clone()
					d.AllTables, d.Tables = false, []string{}
					for i, bx := range ec.boxes {
						if bx.Get("checked").Bool() {
							d.Tables = append(d.Tables, ec.names[i])
						}
					}
					write(d)
				})
			}
			parent.Call("appendChild", fs)
		case edgeform.Select:
			wrap := s.el("div", "sc-field sc-edge-select")
			row := s.el("div", "sc-flabel")
			id := prefix + sanitize(c.Key)
			row.Call("appendChild", s.text("label", "", c.Label, "for", id))
			label(row, c)
			sel := s.el("select", "", "id", id)
			for _, o := range c.Options {
				sel.Call("appendChild", s.text("option", "", o.Label, "value", o.Value))
			}
			ec.selects[c.Key] = sel
			appendAll(wrap, row, sel)
			if c.Help != "" {
				wrap.Call("appendChild", s.text("div", "sc-help", c.Help))
			}
			parent.Call("appendChild", wrap)
			s.listen(sel, "change", func(js.Value) {
				d := read().Clone()
				d.Enums[c.Key] = sel.Get("value").String()
				write(d)
			})
		default:
			wrap := s.el("div", "sc-field")
			row := s.el("div", "sc-flabel")
			row.Call("appendChild", s.text("span", "sc-flabel-text", c.Label))
			label(row, c)
			appendAll(wrap, row, s.text("div", "sc-help", "Change this through the API or a prompt."))
			parent.Call("appendChild", wrap)
		}
	}
	return ec
}

// checkbox is a 44 px checkbox with its label.
func checkbox(s *scope, id, text string) (box, wrap js.Value) {
	wrap = s.el("label", "sc-check", "for", id)
	box = s.el("input", "", "type", "checkbox", "id", id)
	appendAll(wrap, box, s.text("span", "", text))
	return box, wrap
}

// show puts the draft into the controls. A focused select keeps what the
// person is choosing.
func (ec *edgeControls) show(d edgeform.Draft, disabled bool) {
	if !ec.all.IsUndefined() {
		ec.all.Set("checked", d.AllTables)
		ec.all.Set("disabled", disabled)
	}
	for i, b := range ec.boxes {
		b.Set("checked", d.Granted(ec.names[i]))
		b.Set("disabled", disabled || d.AllTables)
	}
	for k, sel := range ec.selects {
		if !isActive(sel) {
			sel.Set("value", d.Enums[k])
		}
		sel.Set("disabled", disabled)
	}
}

// ---- delete -----------------------------------------------------------------

// mountDelete adds the delete footer under the sheet's body.
func (in *inspector) mountDelete() {
	ev := &in.edges
	s := in.hdr
	document.Get("head").Call("appendChild", el("style", "", edgeCSS))
	ev.foot = s.el("div", "sc-sheet-foot", "id", "sc-delete-foot")
	ev.startBtn = s.text("button", "sc-btn danger", "Delete…", "id", "sc-delete", "type", "button")
	ev.confirmBox = s.el("div", "sc-confirm", "role", "alertdialog", "aria-labelledby", "sc-delete-question", "aria-describedby", "sc-delete-detail")
	ev.question = s.text("strong", "", "", "id", "sc-delete-question")
	ev.detail = s.text("p", "", "", "id", "sc-delete-detail")
	ev.confirmBtn = s.text("button", "sc-btn danger solid", "Delete", "id", "sc-delete-confirm", "type", "button")
	ev.cancelBtn = s.text("button", "sc-btn", "Cancel", "id", "sc-delete-cancel", "type", "button")
	ev.delProblem = s.el("div", "sc-problem", "role", "alert", "id", "sc-delete-problem")
	row := s.el("div", "sc-add-row")
	appendAll(row, ev.confirmBtn, ev.cancelBtn)
	appendAll(ev.confirmBox, ev.question, ev.detail, row)
	ev.footRow = s.el("div", "sc-foot-row")
	ev.footRow.Call("appendChild", ev.startBtn)
	ev.saveBtn, ev.problem = js.Undefined(), js.Undefined()
	appendAll(ev.foot, ev.footRow, ev.confirmBox, ev.delProblem)
	in.sheet.Call("appendChild", ev.foot)
	s.listen(ev.startBtn, "click", func(js.Value) { in.askDelete() })
	s.listen(ev.cancelBtn, "click", func(js.Value) {
		ev.confirming = false
		in.syncDelete()
		ev.startBtn.Call("focus")
	})
	s.listen(ev.confirmBtn, "click", func(js.Value) { in.confirmDelete() })
	in.syncDelete()
}

// deletePlan is the delete of what the sheet shows: the edge, else the block.
func (in *inspector) deletePlan() (delmodel.Plan, string, bool) {
	if !in.haveModel || (in.edges.id == "" && in.sel != in.root) {
		return delmodel.Plan{}, "", false
	}
	var nodes []delmodel.Node
	for _, n := range in.model.Nodes {
		nodes = append(nodes, delmodel.Node{ID: n.ID, Parent: n.Parent, Kind: n.Kind, Name: blockLabel(n), Config: n.Config})
	}
	var edges []delmodel.Edge
	for _, e := range in.model.Edges {
		edges = append(edges, delmodel.Edge{ID: e.ID, From: e.From, To: e.To, Capability: proj.Capability(e.ToPort)})
	}
	if id := in.edges.id; id != "" {
		p, ok := delmodel.ForEdge(id, nodes, edges)
		return p, id, ok
	}
	p, ok := delmodel.ForBlock(in.sel, nodes, edges)
	return p, in.sel, ok
}

// syncDelete shows the footer for what the sheet shows, and closes an open
// confirmation when that changes.
func (in *inspector) syncDelete() {
	ev := &in.edges
	if ev.foot.IsUndefined() {
		return
	}
	p, target, ok := in.deletePlan()
	if !ok || !in.shown {
		ev.foot.Set("hidden", true)
		ev.confirming, ev.planFor = false, ""
		return
	}
	if target != ev.planFor {
		ev.confirming, ev.planFor = false, target
		ev.delProblem.Set("textContent", "")
	}
	ev.plan = p
	ev.foot.Set("hidden", false)
	ev.startBtn.Set("textContent", p.Button)
	ev.startBtn.Set("hidden", ev.confirming)
	ev.footRow.Set("hidden", ev.confirming)
	ev.confirmBox.Set("hidden", !ev.confirming)
	ev.question.Set("textContent", p.Question)
	ev.detail.Set("textContent", p.Detail)
	label := p.Confirm
	if ev.deleting {
		label = "Deleting..."
	}
	ev.confirmBtn.Set("textContent", label)
	ev.confirmBtn.Set("disabled", ev.deleting)
	ev.cancelBtn.Set("disabled", ev.deleting)
}

// askDelete opens the confirmation for what the sheet shows (the Delete
// control, or the Delete key on the canvas). The focus goes to Cancel, so a
// second key press never deletes.
func (in *inspector) askDelete() {
	ev := &in.edges
	if in.dismissed && (in.sel != "" || ev.id != "") {
		in.dismissed = false
		in.update()
	}
	if _, _, ok := in.deletePlan(); !ok || !in.shown || ev.deleting {
		return
	}
	ev.confirming = true
	ev.delProblem.Set("textContent", "")
	in.syncDelete()
	ev.cancelBtn.Call("focus", map[string]any{"preventScroll": true})
	ev.foot.Call("scrollIntoView", js.ValueOf(map[string]any{"block": "nearest"}))
	in.publishControls()
}

// confirmDelete sends the delete. The block's unsent typing goes with it.
// Afterwards the selection clears and the sheet closes.
func (in *inspector) confirmDelete() {
	ev := &in.edges
	p, target, ok := in.deletePlan()
	if !ok || ev.deleting || target != ev.planFor {
		return
	}
	if target == in.sel {
		for k := range in.st.dirty {
			in.st.clearDirty(k)
		}
	}
	ev.deleting = true
	in.syncDelete()
	base := in.model.Revision
	go func() {
		status, text, err := in.live.sendEdit([]form.Op{p.Op}, base)
		in.loop.post(func() {
			ev.deleting = false
			if err == nil && status == 200 {
				ev.confirming = false
				in.toast(p.Done)
				var res struct {
					Seq int64 `json:"seq"`
				}
				_ = json.Unmarshal([]byte(text), &res)
				if res.Seq == 0 || in.hook.Snapshot().Live != "open" {
					in.live.refresh()
				}
				in.close()
				return
			}
			pr := form.ParseProblem(status, []byte(text))
			if err != nil {
				pr = form.ParseProblem(0, nil)
			}
			ev.delProblem.Set("textContent", pr.Message)
			if pr.Stale() {
				in.live.refresh()
			}
			in.syncDelete()
			in.publishControls()
		})
	}()
}

// installDeleteKey lets Delete or Backspace on the canvas open the delete
// confirmation of the selection. The decision is made inside the event, so a
// key meant for a field, a button or a dialog never reaches it.
func (in *inspector) installDeleteKey() {
	in.hdr.listenNow(document, "keydown", func(e js.Value) {
		k := delmodel.Key{
			Key:       e.Get("key").String(),
			Target:    keyTarget(e.Get("target")),
			Mod:       e.Get("ctrlKey").Bool() || e.Get("metaKey").Bool() || e.Get("altKey").Bool(),
			Repeat:    e.Get("repeat").Bool(),
			Composing: e.Get("isComposing").Bool(),
			Dialog:    !document.Call("querySelector", ".sc-overlay.open").IsNull(),
		}
		if !delmodel.DeleteKey(k) {
			return
		}
		e.Call("preventDefault")
		in.loop.post(in.askDelete)
	})
}

// keyTarget classifies the element a key press goes to. Gio keeps a hidden
// text area beside its canvas for typed input; it counts as the canvas.
func keyTarget(el js.Value) delmodel.Target {
	if el.IsNull() || el.IsUndefined() {
		return delmodel.Page
	}
	switch el.Get("tagName").String() {
	case "BODY", "HTML":
		return delmodel.Page
	case "CANVAS":
		return delmodel.Canvas
	case "TEXTAREA":
		if p := el.Get("parentElement"); el.Get("id").String() == "" && !p.IsNull() && !p.Call("querySelector", "canvas").IsNull() {
			return delmodel.Canvas
		}
	}
	if editableField(el) || isPromptInput(el) {
		return delmodel.Field
	}
	return delmodel.Control
}

// edgeCSS styles the edge form and the delete footer. Targets stay 44 px.
const edgeCSS = `
.sc-sheet-foot { flex: none; padding: 8px 14px 10px; border-top: 2px solid #2b2b2b; }
.sc-sheet-foot[hidden], .sc-confirm[hidden], .sc-sheet-foot .sc-btn[hidden] { display: none; }
.sc-edge-elsewhere { margin: 8px 0; padding: 8px 10px; border: 2px solid #b45309; border-radius: 8px; background: #fff3cd; }
.sc-edge-elsewhere[hidden] { display: none; }
.sc-edge-elsewhere p { margin: 0 0 4px; font-size: 14px; line-height: 1.35; }
.sc-foot-row { display: flex; gap: 8px; }
.sc-foot-row[hidden] { display: none; }
.sc-foot-row > .sc-btn { flex: 1 1 0; min-width: 0; }
.sc-btn.danger { border-color: #b91c1c; color: #b91c1c; }
.sc-btn.danger.solid { background: #b91c1c; color: #fff; }
.sc-confirm { padding: 8px 10px; border: 2px solid #b91c1c; border-radius: 8px; background: #fef2f2; }
.sc-confirm p { margin: 4px 0 0; font-size: 14px; line-height: 1.35; }
.sc-edge-summary { margin: 4px 0; padding: 8px 10px; border: 2px solid #2b2b2b; border-radius: 8px; background: #fff; font-size: 15px; line-height: 1.35; }
.sc-edge-tables { display: flex; flex-direction: column; gap: 2px; }
.sc-edge-table-list { display: flex; flex-wrap: wrap; gap: 0 16px; padding-left: 24px; }
@media (max-width: 600px) {
  .sc-sheet.sc-edge-view h3 { display: none; }
  .sc-sheet.sc-edge-view .sc-edge-summary { margin: 8px 0 4px; padding: 6px 10px; font-size: 14px; }
  .sc-sheet.sc-edge-view .sc-group { margin: 6px 0; }
  .sc-sheet.sc-edge-view .sc-edge-select { display: flex; align-items: center; gap: 8px; margin: 6px 0; }
  .sc-sheet.sc-edge-view .sc-edge-select .sc-flabel { flex: none; margin: 0; }
  .sc-sheet.sc-edge-view .sc-edge-select select { flex: 1; width: auto; min-width: 0; }
  .sc-sheet.sc-edge-view .sc-sheet-foot { padding: 6px 16px 8px; }
  #sc-palette .sc-connect-body .sc-edge-summary { margin: 4px 0; padding: 6px 10px; font-size: 14px; }
  #sc-palette .sc-connect-body .sc-edge-select { display: flex; align-items: center; gap: 8px; }
  #sc-palette .sc-connect-body .sc-edge-select select { flex: 1; width: auto; min-width: 0; }
}
.sc-edge-tables .sc-check input:disabled + span { color: #5b5648; }
#sc-palette .sc-check { font: 15px system-ui, sans-serif; }
#sc-palette .sc-connect-body { flex: 1 1 auto; min-height: 0; overflow-y: auto; overscroll-behavior: contain; }
#sc-palette .sc-connect-foot { flex: none; padding-top: 8px; border-top: 2px solid #2b2b2b; }
#sc-palette .sc-connect-foot > .sc-btn { flex: 1 1 0; text-align: center; }
#sc-palette .sc-group { margin: 4px 0; padding: 4px 10px 6px; border: 2px solid #cfc8b4; border-radius: 8px; }
#sc-palette .sc-flabel { display: flex; align-items: center; gap: 8px; min-height: 28px; font-weight: 600; }
#sc-palette .sc-help { font-size: 12px; color: #5b5648; }
`
