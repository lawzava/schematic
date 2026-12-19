//go:build js

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"syscall/js"
	"time"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/chromemodel"
	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/hook"
	"github.com/lawzava/schematic/ui/uploadmodel"
)

// Control keys that are not config paths.
const (
	keyName    = "name"
	keySlug    = "slug"
	keyIntent  = "intent"
	keyNoteNew = "note:new"

	keyMapKey = "mapkey:" // + map path: the key being typed for a new entry
	keyMapVal = "mapval:" // + map path: its value

	commitDelay = 700 * time.Millisecond
)

type kindsMode int

const (
	kindsIdle kindsMode = iota
	kindsLoading
	kindsLoaded
	kindsUnavailable // the server has no schema endpoint: forms follow the saved values
	kindsFailed      // the request failed; asked again when the inspector next opens
)

type recState int

const (
	recQueued recState = iota
	recSending
	recAcked // accepted; kept until a snapshot at or past ackRev shows it
	recHeld  // conflict or unconfirmed save: wait for the person to decide
)

// editRec is one of the person's own writes, from the moment the text is
// committed until a snapshot at or past its revision shows the result. Nothing
// is applied to the screen in the meantime: the control keeps the text typed
// and says "Saving...".
//
// What is sent is made when the edit is released, from the latest snapshot:
// mk builds the change, and cur says what the server value is now, to compare
// with start, the value the person began from.
type editRec struct {
	id       uint64
	node     string
	root     string // original canvas owner, including while queued off screen
	key      string // the control it was made in
	state    recState
	ackRev   int64
	coalesce bool
	text     string // what the person typed, put back if the server refuses it
	label    string // what the control says meanwhile: "Saving...", "Removing..."

	start       string                                        // the server value when the person began
	cur         func(b form.Block) string                     // the server value now; nil: no check
	now         func(b form.Block) string                     // the server value as text, for the prompt
	mk          func(b form.Block) ([]form.Op, string, error) // the change from the latest snapshot, and the value after it
	after       string                                        // the value after this write, once sent
	apply       bool                                          // sent although the value changed: the person chose Apply
	unconfirmed bool                                          // held after the last network attempt, not a conflict override
	noPrompt    bool                                          // a changed value is an error, not a question
	nowText     string                                        // while held: what the value is now
	add         string                                        // the add form (anchor) this saves
	anchor      string                                        // the item the edit is in, by stable id (form.Anchor)
	what        string                                        // what the edit changes, for the notice when it is dropped
	where       string                                        // the block it was made in
	typed       bool                                          // text is what the control shows meanwhile
}

type fieldRef struct {
	f    *form.Field
	path string
	form string // the anchor of the list whose add form the control belongs to, or ""
}

// ctlRef finds the DOM of one control, to update it in place.
type ctlRef struct {
	node    *form.Node
	main    js.Value // input, select, textarea, checkbox or details
	chip    js.Value
	why     js.Value // the rationale of an LLM-set value, under the chip
	reset   js.Value
	problem js.Value
	sum     js.Value // item summary text
	blank   js.Value // first option of an enum
	// An add form's own parts, on the ctlRef of its list.
	save, cancel, addErr js.Value
	// status says "Saving..." while a write of the control is on its way;
	// prompt asks about a held edit, with its message.
	status, prompt, promptMsg, apply js.Value
}

// inspector is the block inspector: a sheet beside (desktop, tablet) or above
// the bottom edge (phone) that edits the selected block. It reads the model
// from the snapshot body and writes only through user changes.
type inspector struct {
	syncStarter func()
	hook        *hook.Hook
	live        *live
	loop        *uiLoop
	deselect    func()

	// planLine gives the draft plan status line of a block and its state, "" if
	// it has none; planEl shows it under the header.
	planLine func(id string) (text, state string)
	planEl   js.Value
	// runs is the Runs section of logic blocks (inspector_runs.go).
	runs *runsPanel
	// onOpen runs when the sheet opens, so the chrome can close a panel that
	// does not fit beside it.
	onOpen func()

	sheet, titleEl, subEl, body, closeBtn, noticeEl js.Value
	toastEl                                         js.Value // a message on the page, whether or not the sheet is open
	toastTimer                                      *time.Timer
	hdr                                             *scope // lives as long as the page

	selMu    sync.Mutex
	lastSel  string
	lastTaps int

	// All of the following belongs to the UI loop goroutine.
	root      string // UI loop's copy of lastSel, the canvas selection
	sel       string // editor: root or one of its logic children
	dismissed bool
	shown     bool
	model     form.Model
	haveModel bool
	kinds     map[string]*form.Field
	mode      kindsMode

	// states holds what the person has in progress per block, so that a draft,
	// a problem or a pending note of one block never shows up in, or is cleared
	// by the completion of, another. st is the state of sel, never nil.
	states map[string]*blockState
	st     *blockState
	recent form.Recents // the blocks selected last; the state of older ones is dropped

	recs    []*editRec
	q       form.Queue
	nextRec uint64

	sc       *scope
	builtFor string
	sig      string
	fields   map[string]fieldRef
	anchors  map[string]string // list key -> the anchor of the list, for its add form
	ctl      map[string]*ctlRef
	fixed    map[string]js.Value // focus targets outside the config tree
	noteBt   js.Value
	hint     js.Value
	up       uploadCtl // the zip upload control, when the sheet shows one
	// uploads knows the zip upload in flight per block; it is kept apart from
	// states so that evicting a state can neither drop the guard nor let an
	// older completion win (inspector_upload.go).
	uploads uploadmodel.Tracker

	// reveal pans the canvas so that a block lies inside the screen rectangle
	// x0, y0, x1, y1; revealed is the block it was last asked for.
	reveal   func(id string, x0, y0, x1, y1 float64)
	revealed string
	// cam reads the camera and camBack applies camera.AfterSheetClosed. On
	// a phone the sheet's reveal saves the camera it found (camBefore) and
	// the one it left (camAfter); closing the sheet returns to camBefore
	// unless the person moved the canvas (issue #117).
	cam                 func() camera.Camera
	camBack             func(before, after camera.Camera)
	camBefore, camAfter camera.Camera
	camSaved            bool

	// edges is the edge view and the Delete control (inspector_edge.go).
	edges edgeUI
}

// blockState is one block's unsent work and the notices about it.
type blockState struct {
	starter   *starterDraft
	dirty     map[string]string // typed, not committed yet
	start     map[string]string // the server value each control was begun from
	timers    map[string]*time.Timer
	problems  map[string]string
	noteBusy  bool
	resolving map[string]bool
	resetting map[string]bool
	open      map[string]bool
	force     map[string]bool          // controls to refresh even while focused (their edit was discarded or lost)
	shown     form.Shown               // the server value each control last showed: where an edit begins
	sent      map[string]form.OwnWrite // the person's own accepted writes, until a snapshot reaches their revision
	notice    string                   // one line about a change that was dropped
	// adds are the open inline forms that add a list item, by the anchor of the
	// list (form.Anchor): they follow their parent's stable id, not a position.
	adds map[string]*addForm

	logicScroll float64 // position in the child list before drilling in
	// lists is how many items each list had when it was last shown: an item
	// beyond that is new and starts expanded (itemStartsOpen).
	lists map[string]int
	// upload is the zip upload of a frontend's source (inspector_upload.go).
	upload uploadState
	// edits is the ID of the last edit queued per control, kept after the
	// edit lands: an upload tells by it whether the field was edited since it
	// began.
	edits map[string]uint64
}

// addForm is the inline form that adds an item to a list. It lives outside the
// config; its controls hold the values, and the item exists only once Save is
// accepted and a snapshot shows it.
type addForm struct {
	item     *form.Field
	skeleton json.RawMessage
	saving   bool
	err      string
}

// maxBlockStates bounds the per-block state kept for blocks seen before.
const maxBlockStates = 32

func newBlockState() *blockState {
	return &blockState{dirty: map[string]string{}, start: map[string]string{}, shown: form.Shown{}, sent: map[string]form.OwnWrite{}, timers: map[string]*time.Timer{},
		problems: map[string]string{}, resolving: map[string]bool{}, resetting: map[string]bool{},
		open: map[string]bool{}, lists: map[string]int{}, force: map[string]bool{}, adds: map[string]*addForm{}, edits: map[string]uint64{}}
}

// state returns the state of a block, creating it.
func (in *inspector) state(id string) *blockState {
	s := in.states[id]
	if s == nil {
		s = newBlockState()
		in.states[id] = s
	}
	return s
}

// queueKey is the identity of a control across blocks.
func queueKey(block, key string) string { return block + "|" + key }

func splitQueueKey(k string) (block, key string) {
	block, key, _ = strings.Cut(k, "|")
	return
}

func newInspector(h *hook.Hook, l *live, deselect func()) *inspector {
	in := &inspector{hook: h, live: l, deselect: deselect, states: map[string]*blockState{}, recent: form.Recents{Max: maxBlockStates},
		fields: map[string]fieldRef{}, ctl: map[string]*ctlRef{}, fixed: map[string]js.Value{}}
	in.st = in.state("")
	in.loop = newUILoop(func(msg string) {
		h.AddError(msg)
		publish(h)
		consoleError(msg)
	})
	return in
}

// mount adds the sheet to the page and starts loading the kind schemas.
func (in *inspector) mount() {
	document.Get("head").Call("appendChild", el("style", "", inspectorCSS+inspectorCSS2))
	in.hdr = newScope(in.loop)
	s := in.hdr
	in.sheet = s.el("aside", "sc-sheet", "id", "sc-inspector", "role", "region", "aria-label", "Block inspector")
	head := s.el("div", "sc-sheet-head")
	titles := s.el("div", "sc-sheet-titles")
	in.titleEl = s.text("h2", "sc-sheet-title", "", "id", "sc-inspector-title")
	in.subEl = s.text("div", "sc-sheet-sub", "")
	appendAll(titles, in.titleEl, in.subEl)
	in.closeBtn = s.text("button", "sc-btn", "×", "id", "sc-inspector-close", "type", "button", "aria-label", "Close inspector")
	in.closeBtn.Get("style").Set("fontSize", "24px")
	appendAll(head, titles, in.closeBtn)
	in.body = s.el("div", "sc-sheet-body", "id", "sc-inspector-body")
	in.noticeEl = s.el("div", "sc-notice", "role", "status", "id", "sc-inspector-notice")
	in.noticeEl.Set("hidden", true)
	in.planEl = s.el("div", "sc-plan-line", "role", "status", "id", "sc-inspector-plan")
	in.planEl.Set("hidden", true)
	appendAll(in.sheet, head, in.planEl, in.noticeEl, in.body)
	document.Get("body").Call("appendChild", in.sheet)
	in.toastEl = s.el("div", "sc-toast", "role", "status", "id", "sc-toast")
	in.toastEl.Set("hidden", true)
	document.Get("body").Call("appendChild", in.toastEl)

	s.listen(in.closeBtn, "click", func(js.Value) { in.close() })
	s.listen(in.sheet, "keydown", func(e js.Value) {
		if e.Get("key").String() == "Escape" {
			in.close()
		}
	})
	// Stop Gio's window-level contextmenu handling from blocking the paste menu.
	s.listen(in.sheet, "contextmenu", func(e js.Value) { e.Call("stopPropagation") })
	s.listen(in.body, "scroll", func(js.Value) { in.publishControls() })
	s.listen(global, "resize", func(js.Value) { in.publishControls() })
	in.watchKeyboard()
	in.mountDelete()
	in.installDeleteKey()

	// The kind schemas load when the inspector first opens, so a server
	// without the endpoint costs a page that never opens it nothing.
	in.loop.post(in.publishControls)
}

// noteSelected is called by the frame loop with the selected block's ID, "" for
// none. It may be called from any goroutine, every frame.
func (in *inspector) noteSelected(id string) { in.noteSelectedFrom(id, false) }

// noteSelectedFrom is noteSelected; canvas says a press on the canvas made
// the selection. On a phone the sheet covers the canvas, so a press only
// selects: the tap that ends it opens the sheet (noteTaps), and a drag that
// ends it leaves the sheet closed (issue #117).
func (in *inspector) noteSelectedFrom(id string, canvas bool) {
	in.selMu.Lock()
	changed := id != in.lastSel
	in.lastSel = id
	in.selMu.Unlock()
	if !changed {
		return
	}
	in.loop.post(func() {
		if id == in.root {
			return
		}
		in.flushDirty()
		in.root, in.dismissed = id, canvas && id != "" && global.Get("innerWidth").Float() <= 600
		in.selectEditor(id)
		in.update()
	})
}

func (in *inspector) selectEditor(id string) {
	in.sel, in.st = id, in.state(id)
	in.recent.Touch(id)
	in.evict()
}

func (in *inspector) navigate(id string) {
	if _, ok := in.model.Editor(in.root, id); !ok || in.dismissed {
		return
	}
	from := in.sel
	if from == in.root {
		in.st.logicScroll = in.body.Get("scrollTop").Float()
	}
	in.flushDirty()
	in.selectEditor(id)
	in.update()
	key := "logic:back"
	if id == in.root {
		in.body.Set("scrollTop", in.st.logicScroll)
		key = "logic:child:" + from
	}
	if btn, ok := in.fixed[key]; ok {
		btn.Call("focus", map[string]any{"preventScroll": true})
	}
}

// noteTaps is called by the frame loop with the scene's block tap count. A
// new tap on the block that is still selected reopens a sheet that was
// dismissed (a panel took its place on a narrow screen): the selection did not
// change, so noteSelected alone would leave it closed (issue #95).
func (in *inspector) noteTaps(taps int) {
	in.selMu.Lock()
	changed := taps != in.lastTaps
	in.lastTaps = taps
	in.selMu.Unlock()
	if !changed {
		return
	}
	in.loop.post(func() {
		if (in.sel != "" || in.edges.id != "") && in.dismissed {
			in.dismissed = false
			in.update()
		}
	})
}

// busy reports whether a block's state must stay: it is on screen, or a write
// or a zip upload of it is still on its way (the answer needs the state).
func (in *inspector) busy(id string) bool {
	if id == in.sel || in.uploads.Busy(id) {
		return true
	}
	for _, r := range in.recs {
		if r.node == id {
			return true
		}
	}
	return false
}

func (in *inspector) dropState(id string) {
	if st := in.states[id]; st != nil {
		for _, t := range st.timers {
			t.Stop()
		}
		delete(in.states, id)
	}
	in.recent.Drop(id)
}

// evict keeps the per-block state bounded: at most maxBlockStates recently
// used blocks, and none for a block that is gone. A block that cannot go yet
// (a write is in flight) is considered again at the next call, which runs
// after every selection, every snapshot and every finished write.
func (in *inspector) evict() {
	for _, id := range in.recent.Excess() {
		if !in.busy(id) {
			in.dropState(id)
		}
	}
	if !in.haveModel {
		return
	}
	for id := range in.states {
		if _, ok := in.model.Nodes[id]; !ok && id != "" && !in.busy(id) {
			in.dropState(id)
		}
	}
}

// modelApplied is called with the snapshot body that is now on the canvas.
func (in *inspector) modelApplied(body []byte) {
	in.loop.post(func() {
		m, err := form.ParseModel(body)
		if err != nil {
			in.hook.AddError("inspector: " + err.Error())
			publish(in.hook)
			return
		}
		// Never flush a draft into a moved child or the fallback parent.
		for id := range in.states {
			if old, ok := in.model.Nodes[id]; ok && old.Parent != "" {
				if _, valid := m.Editor(old.Parent, id); !valid {
					in.dropState(id)
				}
			}
		}
		in.model, in.haveModel = m, true
		if _, ok := m.Editor(in.root, in.sel); !ok && in.sel != in.root {
			if !in.dismissed {
				in.toast("This trigger or step was moved or removed.")
			}
			in.selectEditor(in.root)
		}
		kept := in.recs[:0]
		for _, r := range in.recs {
			if _, valid := m.Editor(r.root, r.node); !valid && r.root != r.node {
				continue // detached child: even a queued retry must not follow it
			}
			if r.state == recAcked && m.Revision >= r.ackRev {
				continue // the snapshot shows it: the control follows the snapshot again
			}
			kept = append(kept, r)
		}
		in.recs = kept
		// A held edit whose target was removed has nothing to ask about: drop it.
		for _, r := range append([]*editRec(nil), in.recs...) {
			if r.state == recHeld && targetGone(r, m) {
				in.dropGone(r)
			}
		}
		for block, st := range in.states {
			for anchor := range st.adds {
				if _, ok := form.ResolveAnchor(m.Nodes[block].Config, anchor); !ok {
					st.closeAdd(anchor) // the parent is gone
				}
			}
			for id := range st.resolving {
				for _, n := range m.Notes[block] {
					if n.ID == id && n.Resolved {
						delete(st.resolving, id)
					}
				}
			}
		}
		in.update()
		for _, st := range in.states {
			st.force = map[string]bool{} // the snapshot after a lost edit has been shown
		}
		// The controls show this snapshot: edits waiting for it may go.
		in.q.Synced(m.Revision)
		in.pump()
		in.evict()
	})
}

// close hides the inspector and clears the canvas selection, so tapping the
// block again opens it again.
func (in *inspector) close() {
	in.flushDirty()
	in.dismissed = true
	in.update()
	in.revealFreed()
	if in.deselect != nil {
		in.deselect()
	}
}

// view is the block as the latest snapshot has it. The inspector never shows
// anything the server has not accepted.
func (in *inspector) view(id string) (form.Block, bool) {
	if id == in.sel {
		return in.model.Editor(in.root, id)
	}
	return in.model.Editor(id, id) // background frontend upload
}

// schema is the config form's schema for a block, and whether it came from
// the server.
func (in *inspector) schema(b form.Block) (*form.Field, bool) {
	if f, ok := in.kinds[b.Kind]; ok {
		return f, true
	}
	return form.Infer(b.Config), false
}

// update brings the sheet in line with the state: hide it, rebuild it when
// the shape of the content changed, or just refresh values in place.
func (in *inspector) update() {
	if in.updateEdge() {
		return
	}
	b, ok := in.view(in.sel)
	if in.sel == "" || in.dismissed || !in.haveModel || !ok {
		in.hide()
		return
	}
	if in.mode == kindsIdle || in.mode == kindsFailed {
		in.loadKinds()
	}
	f, fromServer := in.schema(b)
	// A control shows what was typed into it: typed and not yet committed, or
	// committed and not yet in a snapshot.
	override := func(key string) (string, bool) {
		if v, ok := in.st.dirty[key]; ok {
			return v, true
		}
		if r := in.recOf(in.sel, key); r != nil && r.typed {
			return r.text, true
		}
		return "", false
	}
	tree := form.BuildWith(f, b.Config, form.Options{
		Source:   func(path string) (form.SourceRow, bool) { return in.model.RowFor(b.ID, path) },
		Override: override,
	})
	// An open add form hangs under its list, as a tree of its own.
	in.anchors = map[string]string{}
	tree.Walk(func(n *form.Node) {
		if n.Type != form.NList || n.Sub != nil || n.Inline {
			return
		}
		anchor := form.Anchor(b.Config, n.Path)
		in.anchors[n.Key] = anchor
		if af := in.st.adds[anchor]; af != nil {
			n.Sub = form.BuildWith(af.item, af.skeleton, form.Options{Override: override, KeyPrefix: addPrefix(anchor)})
			n.Sub.Walk(func(x *form.Node) { x.Inline, x.Form = true, anchor })
		}
	})
	children := in.model.LogicChildren(b.ID)
	sig := in.signature(b, tree, fromServer, children)
	if !in.shown || sig != in.sig {
		in.sig = sig
		in.rebuild(b, tree, fromServer, children)
	}
	opening := !in.shown
	in.shown = true
	in.sheet.Get("classList").Call("add", "open")
	in.sync(b, tree)
	// Keep the open state only for the controls on screen.
	onScreen := func(key string) bool { _, ok := in.ctl[key]; return ok }
	form.Retain(in.st.open, onScreen)
	form.Retain(in.st.lists, onScreen)
	form.Retain(in.st.start, onScreen)
	form.Retain(in.st.shown, onScreen)
	form.Retain(in.st.sent, onScreen)
	if opening && in.onOpen != nil {
		in.onOpen()
	}
	if opening {
		in.camSaved = false
	}
	if opening || in.revealed != in.root {
		in.revealBlock()
	}
	in.syncPlan()
	in.syncDelete()
	in.publishControls()
}

// syncPlan shows the draft plan status of the selected block.
func (in *inspector) syncPlan() {
	text, state := "", ""
	if in.planLine != nil && in.sel != "" {
		text, state = in.planLine(in.sel)
	}
	in.planEl.Set("hidden", text == "")
	in.planEl.Set("textContent", text)
	in.planEl.Call("setAttribute", "data-state", state)
}

// addPrefix is the key prefix of the controls of an add form.
func addPrefix(anchor string) string { return "add:" + anchor + "|" }

func (in *inspector) blockView() camera.Rect {
	x, y, w, h := rect(in.sheet)
	below := 64.0
	if bar := document.Call("getElementById", "sc-topbar"); !bar.IsNull() {
		_, y, _, h := rect(bar)
		below = max(below, y+h)
	}
	return chromemodel.BlockRevealView(global.Get("innerWidth").Float(), global.Get("innerHeight").Float(), below,
		chromemodel.Box{X: x, Y: y, W: w, H: h})
}

// revealBlock keeps the selected block above the bottom sheet or left of
// the side sheet. Only the phone reveal is temporary (issue #117).
func (in *inspector) revealBlock() {
	id := in.root
	in.revealed = id
	if in.reveal == nil {
		return
	}
	view := in.blockView()
	if global.Get("innerWidth").Float() > 600 {
		in.reveal(id, view.X0, view.Y0, view.X1, view.Y1)
		return
	}
	if in.cam != nil && !in.camSaved {
		in.camBefore, in.camSaved = in.cam(), true
	}
	in.reveal(id, view.X0, view.Y0, view.X1, view.Y1)
	if in.cam == nil {
		return
	}
	in.camAfter = in.cam()
	after := in.camAfter
	// As for edges, the sheet can grow as the chrome settles. Don't undo
	// a pan or zoom made since the selection.
	time.AfterFunc(300*time.Millisecond, func() {
		in.loop.post(func() {
			if !in.shown || !in.camSaved || in.root != id || in.edges.id != "" || in.cam() != after || global.Get("innerWidth").Float() > 600 {
				return
			}
			if now := in.blockView(); now != view {
				in.reveal(id, now.X0, now.Y0, now.X1, now.Y1)
				in.camAfter = in.cam()
			}
		})
	})
}

// revealFreed returns the camera, on a narrow screen, to where it was before
// the sheet's reveal moved it; a pan the person made meanwhile stays
// (camera.AfterSheetClosed, issue #117).
func (in *inspector) revealFreed() {
	if in.camSaved && in.camBack != nil && global.Get("innerWidth").Float() <= 600 {
		in.camBack(in.camBefore, in.camAfter)
	}
	in.camSaved = false
}

func (in *inspector) signature(b form.Block, tree *form.Node, fromServer bool, children []form.LogicChild) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s|%s|%d|%v|%s|", b.ID, b.Kind, in.mode, fromServer, tree.Signature())
	if b.Kind == "data" {
		fmt.Fprintf(&sb, "%q|", rowTables(b.Config))
	}
	for _, c := range children {
		fmt.Fprintf(&sb, "%q|", c)
	}
	for _, n := range in.model.Notes[b.ID] {
		fmt.Fprintf(&sb, "%s:%v,", n.ID, n.Resolved)
	}
	return sb.String()
}

func (in *inspector) hide() {
	if !in.shown {
		return
	}
	in.shown = false
	in.syncStarter = nil
	in.sig, in.revealed = "", ""
	in.edges.confirming = false
	in.sheet.Get("classList").Call("remove", "open")
	if in.sc != nil {
		in.body.Call("replaceChildren")
		in.sc.close()
		in.sc = nil
	}
	in.publishControls()
}

// loadKinds fetches the kind schemas once. A server without the endpoint
// leaves the forms to follow the saved values.
func (in *inspector) loadKinds() {
	if in.mode == kindsLoading || in.mode == kindsLoaded || in.mode == kindsUnavailable {
		return
	}
	in.mode = kindsLoading
	go func() {
		status, text, err := fetchJSON("GET", "/api/kinds", "")
		in.loop.post(func() {
			switch {
			case err != nil:
				in.mode = kindsFailed
			case status != 200:
				in.mode = kindsUnavailable
			default:
				kinds, perr := form.ParseKinds([]byte(text))
				if perr != nil {
					consoleError("kinds:", perr.Error())
					in.mode = kindsUnavailable
				} else {
					in.kinds, in.mode = kinds, kindsLoaded
				}
			}
			if in.haveModel {
				in.update()
			}
		})
	}()
}

// publishControls exports the DOM control rectangles through the test hook.
func (in *inspector) publishControls() {
	in.hook.SetInspector(in.shown, in.collectControls())
	publish(in.hook)
}
