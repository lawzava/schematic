//go:build js

package main

import (
	"fmt"
	"strings"
	"sync"
	"syscall/js"

	"github.com/lawzava/schematic/ui/planmodel"
)

// planCSS styles the plan chip in the top bar, the confirmation dialog and the
// inspector's status line.
const planCSS = `
.sc-plan-chip { max-width: 190px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 13px; }
.sc-plan-chip[hidden] { display: none; }
.sc-plan-chip[data-state=waiting] { background: #fef3c7; border-color: #d97706; }
.sc-plan-chip[data-state=failed] { background: #fee2e2; border-color: #dc2626; }
.sc-plan-chip[data-state=applying] { border-color: #2563eb; }
.sc-plan-chip[data-state=incomplete] { background: #ede9fe; border-color: #7c3aed; }
#sc-plan-dialog h2 { margin: 0 0 8px; }
#sc-plan-dialog h3 { margin: 12px 0 4px; font-size: 14px; }
#sc-plan-dialog ul { margin: 0; padding-left: 20px; }
#sc-plan-dialog li { margin: 2px 0; overflow-wrap: anywhere; }
#sc-plan-error { min-height: 1.4em; margin: 8px 0; font-size: 13px; color: #b91c1c; }
.sc-plan-line { flex: none; padding: 8px 14px; font-size: 13px; white-space: pre-line; overflow-wrap: anywhere; border-bottom: 2px solid #2b2b2b; background: #efeadc; }
.sc-plan-line[hidden] { display: none; }
.sc-plan-line[data-state=failed] { background: #fee2e2; }
.sc-plan-line[data-state=waiting] { background: #fef3c7; }
.sc-plan-line[data-state=applied] { background: #dcfce7; }
.sc-plan-line[data-state=incomplete] { background: #ede9fe; }
#sc-plan-confirm.danger { background: #b91c1c; border-color: #b91c1c; color: #fff; }
#sc-plan-panel { position: fixed; z-index: 16; left: calc(var(--sc-left,100px) + 4px); top: calc(var(--sc-top) + 8px + env(safe-area-inset-top));
  width: min(420px, calc(100vw - 16px)); max-height: 50vh; overflow: auto; box-sizing: border-box; display: flex; flex-direction: column; gap: 6px;
  padding: 10px; border: 2px solid #2b2b2b; border-radius: 12px; background: #faf7f0; color: #2b2b2b; font: 14px/1.4 system-ui, sans-serif; box-shadow: 3px 4px 0 #2b2b2b55; }
#sc-plan-panel[hidden] { display: none; }
#sc-plan-panel p { margin: 0; overflow-wrap: break-word; }
#sc-plan-panel .sc-plan-item { display: block; width: 100%; min-height: 44px; height: auto; padding: 6px 10px; text-align: left; white-space: normal; overflow-wrap: break-word; font-weight: 400; }
#sc-plan-panel .sc-plan-item[data-state=failed] { background: #fee2e2; border-color: #dc2626; }
#sc-plan-panel .sc-plan-item[data-state=waiting] { background: #fef3c7; border-color: #d97706; }
#sc-plan-panel .sc-plan-item[data-state=incomplete] { background: #ede9fe; border-color: #7c3aed; }
@media(max-width:600px) { #sc-plan-panel { left: 8px; } }
`

// planUI shows the draft plan status: the top bar chip, the confirmation
// dialog, the inspector line and, through dot, the canvas dots. The status is
// guarded by mu because the frame loop reads it; everything else belongs to
// the UI loop.
type planUI struct {
	c  *appChrome
	s  *scope
	mu sync.Mutex
	st planmodel.Store

	dialog    planmodel.Dialog
	open      bool
	panelOpen bool

	chip, overlay, dlg, list, errEl, confirm, cancel, panel js.Value
	// rows owns the panel lines' callbacks; it is closed before each
	// render and when the panel closes, so a refresh leaks no js.Func.
	rows *scope
}

func newPlanUI(c *appChrome) *planUI {
	p := &planUI{c: c, s: c.s}
	s := p.s
	document.Get("head").Call("appendChild", s.text("style", "", planCSS))
	p.chip = s.text("button", "sc-btn sc-plan-chip", "", "id", "sc-plan-chip", "type", "button")
	p.chip.Set("hidden", true)
	p.chip.Call("setAttribute", "aria-controls", "sc-plan-panel")
	p.chip.Call("setAttribute", "aria-expanded", "false")
	s.listen(global.Call("matchMedia", "(max-width: 900px)"), "change", func(js.Value) {
		if st, ok := p.current(); ok {
			p.renderChip(st)
		}
	})
	p.panel = s.el("div", "", "id", "sc-plan-panel", "role", "region", "aria-label", "Draft status")
	p.panel.Set("hidden", true)
	document.Get("body").Call("appendChild", p.panel)
	s.listen(p.chip, "click", func(js.Value) {
		st, ok := p.current()
		if ok && st.State == planmodel.Waiting {
			p.setPanel(false)
			p.dialog.Reopen()
			p.render()
			return
		}
		p.setPanel(!p.panelOpen)
	})
	s.listen(global, "keydown", func(e js.Value) {
		if p.panelOpen && e.Get("key").String() == "Escape" {
			p.setPanel(false)
			p.chip.Call("focus")
		}
	})
	return p
}

// setPanel opens or closes the chip's panel of block status lines.
func (p *planUI) setPanel(open bool) {
	if open {
		p.c.launch.close()
	}
	p.panelOpen = open
	p.panel.Set("hidden", !open)
	p.chip.Call("setAttribute", "aria-expanded", open)
	if open {
		p.renderPanel()
	} else {
		p.closeRows()
		p.panel.Call("replaceChildren")
	}
	p.c.publishControls()
}

// renderPanel lists the blocks that are not simply applied. A line selects
// its block when the block is on the canvas.
func (p *planUI) renderPanel() {
	if !p.panelOpen {
		return
	}
	st, _ := p.current()
	v := planmodel.Panel(st, p.blockName)
	p.closeRows()
	s := newScope(p.c.a.insp.loop)
	p.rows = s
	frag := document.Call("createDocumentFragment")
	if v.Empty != "" {
		frag.Call("appendChild", s.text("p", "", v.Empty))
	}
	for i, l := range v.Lines {
		if l.Block == "" || !p.onCanvas(l.Block) {
			frag.Call("appendChild", s.text("p", "", l.Text, "data-state", string(l.State)))
			continue
		}
		id := l.Block
		b := s.text("button", "sc-btn sc-plan-item", l.Text, "type", "button", "id", fmt.Sprintf("sc-plan-item-%d", i), "data-state", string(l.State), "data-block", id)
		s.listen(b, "click", func(js.Value) { p.selectBlock(id) })
		frag.Call("appendChild", b)
	}
	p.panel.Call("replaceChildren", frag)
}

func (p *planUI) closeRows() {
	if p.rows != nil {
		p.rows.close()
		p.rows = nil
	}
}

func (p *planUI) onCanvas(id string) bool {
	a := p.c.a
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sc.Block(id) != nil
}

// selectBlock selects a block from the panel and opens its sheet, which
// shows the block's status line.
func (p *planUI) selectBlock(id string) {
	c := p.c
	c.a.mu.Lock()
	ok := c.a.sc.Block(id) != nil
	if ok {
		c.a.sc.Select(id)
	}
	c.a.mu.Unlock()
	p.setPanel(false)
	if !ok {
		return
	}
	c.a.insp.noteSelected(id)
	c.a.insp.loop.post(func() {
		c.a.insp.dismissed = false
		c.a.insp.update()
	})
	if w := global.Get("innerWidth").Float(); w > 600 {
		c.a.reveal(id, c.layout.Left+4, c.topEdge+12, w-400, global.Get("innerHeight").Float()-24)
	}
	c.a.invalidate()
}

// mountDialog adds the confirmation dialog to the page.
func (p *planUI) mountDialog() {
	s := p.s
	p.overlay = s.el("div", "sc-overlay")
	p.dlg = s.el("div", "sc-dialog", "id", "sc-plan-dialog", "role", "alertdialog", "aria-modal", "true", "aria-labelledby", "sc-plan-title")
	p.list = s.el("div", "", "id", "sc-plan-steps")
	p.errEl = s.el("div", "", "id", "sc-plan-error", "role", "alert")
	p.cancel = s.text("button", "", "Cancel", "id", "sc-plan-cancel", "type", "button")
	p.confirm = s.text("button", "danger", "Confirm", "id", "sc-plan-confirm", "type", "button")
	row := s.el("div", "sc-row")
	appendAll(row, p.cancel, p.confirm)
	appendAll(p.dlg,
		s.text("h2", "", "Confirm destructive changes", "id", "sc-plan-title"),
		s.text("p", "", "Some of these changes remove data from the draft. Confirming applies every change listed here; nothing applies until you confirm."),
		p.list, p.errEl, row)
	p.overlay.Call("appendChild", p.dlg)
	document.Get("body").Call("appendChild", p.overlay)

	s.listen(p.cancel, "click", func(js.Value) { p.cancelDialog() })
	s.listen(p.confirm, "click", func(js.Value) { p.doConfirm() })
	s.listen(global, "keydown", func(e js.Value) {
		if p.open && e.Get("key").String() == "Escape" {
			p.cancelDialog()
		}
	})
}

// current returns the status held. It is safe from any goroutine.
func (p *planUI) current() (planmodel.Status, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.st.Current()
}

// line is the inspector's status line for a block and its state.
func (p *planUI) line(id string) (text, state string) {
	st, ok := p.current()
	if !ok {
		return "", ""
	}
	b, ok := st.Block(id)
	if !ok {
		return "", ""
	}
	return st.BlockLine(id), string(b.State)
}

// onPlan receives a status from the event stream or a fetch. It may be called
// from any goroutine and never blocks.
func (p *planUI) onPlan(data string, fetched bool, eventsBefore int) {
	st, err := planmodel.Parse([]byte(data))
	if err != nil {
		consoleError("plan:", err.Error())
		return
	}
	p.c.a.insp.loop.post(func() {
		// A fetch replaces what is held only when no event arrived while it
		// was on its way; otherwise the event is newer.
		replace := fetched && p.c.a.live.planEventCount() == eventsBefore
		p.mu.Lock()
		if replace {
			p.st.Replace(st)
		} else if !p.st.Merge(st) {
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()
		p.render()
		p.c.launch.refresh()
		if p.c.upgrade != nil {
			p.c.upgrade.render()
		}
	})
}

// blockName is the display name of a block on the canvas, or the last name
// a snapshot gave it (a block being removed is no longer on the canvas), or
// "".
func (p *planUI) blockName(id string) string {
	a := p.c.a
	a.mu.Lock()
	b := a.sc.Block(id)
	label := ""
	if b != nil {
		label = b.Label
	}
	a.mu.Unlock()
	if label != "" {
		return label
	}
	return p.c.targets.Name(id)
}

// render brings the chip, the dialog, the inspector and the canvas in line
// with the status. Call it on the UI loop.
func (p *planUI) render() {
	st, ok := p.current()
	if !ok {
		p.chip.Set("hidden", true)
		p.showDialog(planmodel.DialogView{})
		return
	}
	p.renderChip(st)
	p.renderPanel()
	p.showDialog(p.dialog.View(st, p.blockName))
	p.c.a.insp.syncPlan()
	p.c.a.invalidate()
	p.c.publishControls()
}

func (p *planUI) renderChip(st planmodel.Status) {
	text := planmodel.ChipText(st)
	if global.Get("innerWidth").Float() <= 900 {
		text = strings.Replace(text, " · ", "\n", 1)
	}
	p.chip.Set("hidden", false)
	p.chip.Set("textContent", text)
	p.chip.Call("setAttribute", "data-state", string(st.State))
	p.chip.Call("setAttribute", "title", planmodel.ChipTitle(st))
	p.chip.Call("setAttribute", "aria-label", planmodel.ChipTitle(st))
}

func (p *planUI) showDialog(v planmodel.DialogView) {
	if !p.overlay.Truthy() {
		return
	}
	if !v.Open {
		if p.open {
			p.open = false
			p.overlay.Get("classList").Call("remove", "open")
		}
		return
	}
	frag := document.Call("createDocumentFragment")
	for _, g := range v.Groups {
		sec := p.s.el("section", "sc-plan-group", "aria-label", g.Title)
		sec.Call("appendChild", p.s.text("h3", "", g.Title))
		ul := p.s.el("ul", "")
		for _, step := range g.Steps {
			ul.Call("appendChild", p.s.text("li", "", step))
		}
		sec.Call("appendChild", ul)
		frag.Call("appendChild", sec)
	}
	p.list.Call("replaceChildren", frag)
	p.errEl.Set("textContent", v.Error)
	p.confirm.Set("disabled", !v.ConfirmEnabled)
	p.confirm.Set("textContent", v.ConfirmLabel)
	if !p.open {
		p.open = true
		p.overlay.Get("classList").Call("add", "open")
		p.cancel.Call("focus") // the safe choice has the focus
	}
}

func (p *planUI) cancelDialog() {
	if st, ok := p.current(); ok {
		p.dialog.Cancel(st)
	}
	p.render()
}

// doConfirm sends the confirmation of the plan on screen.
func (p *planUI) doConfirm() {
	st, ok := p.current()
	if !ok {
		return
	}
	id, ok := p.dialog.Begin(st)
	if !ok {
		return
	}
	p.render()
	go func() {
		status, body := p.c.a.live.confirmPlan(id)
		p.c.a.insp.loop.post(func() {
			p.dialog.Finish(status, body)
			switch status {
			case 200:
				p.onPlan(body, false, 0)
			case 409:
				go p.c.a.live.fetchPlan()
			}
			p.render()
		})
	}()
}
