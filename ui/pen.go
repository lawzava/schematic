//go:build js

package main

import (
	"syscall/js"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/inkmodel"
)

// penSample carries browser pointer identity (which differs from Gio's ID),
// CSS canvas position and the metadata Gio's Touch events cannot supply.
type penSample = inkmodel.Sample

// inkCanvas is owned by the frame loop under canvasApp.mu.
type inkCanvas struct {
	writes bool
	router inkmodel.Router
	active map[int]*inkmodel.Stroke
	last   map[int]inkmodel.Point
	hold   inkmodel.Hold // finger output that may still be revoked, and sent removals
	rows   []inkRow
	local  inkmodel.Local
}

type inkRow struct {
	id     string
	stroke inkmodel.Stroke
}

// handlePenInput consumes Pointer Events before drawing the frame. All
// gestures use the existing scene engine; Gio input retains wheel zoom only.
func (a *canvasApp) handlePenInput(ppd float64, width, height int) {
	a.settleContacts() // a tool switch cancels the router between frames
	for _, e := range a.bridge.take() {
		if e.Kind == "blur" {
			a.tools.Route(&a.ink.router, a.sc, e, camera.Point{}, false, false)
			a.ink.router.TakeRevoked()
			a.ink.hold.DropAll()
			a.ink.active = nil
			a.ink.last = nil
			a.queuePointerDrops()
			continue
		}
		if e.Width <= 0 || e.Height <= 0 {
			continue
		}
		screen := camera.Point{X: e.X * float64(width) / e.Width / ppd, Y: e.Y * float64(height) / e.Height / ppd}
		route, world, pair := a.tools.Route(&a.ink.router, a.sc, e, screen, a.penTool.Load(), a.eraserTool.Load())
		if pair.From != "" {
			a.insp.loop.post(func() { a.chrome.connect(pair) })
		}
		a.settleContacts()
		p := e.Point
		p.X, p.Y = world.X, world.Y
		if e.Kind == "pointerdown" {
			if a.ink.active == nil {
				a.ink.active = map[int]*inkmodel.Stroke{}
				a.ink.last = map[int]inkmodel.Point{}
			}
			if route == inkmodel.Draw {
				a.ink.active[e.ID] = &inkmodel.Stroke{Points: []inkmodel.Point{p}}
			}
			a.ink.last[e.ID] = p
		}
		switch route {
		case inkmodel.Draw:
			if s := a.ink.active[e.ID]; s != nil {
				if e.Kind == "pointermove" || e.Kind == "pointerup" {
					// Up has pressure zero by definition; keep the last contact pressure.
					if e.Kind == "pointerup" {
						p.Pressure = a.ink.last[e.ID].Pressure
					}
					if completed, split := s.Append(p); split && a.ink.router.Provisional(e.ID) {
						a.ink.hold.Chunk(e.ID, completed)
					} else if split {
						a.finishInk(completed)
					}
					a.ink.last[e.ID] = p
				}
				if e.Kind == "pointerup" {
					a.finishInk(*s)
				}
			}
		case inkmodel.Erase:
			if e.Kind == "pointerdown" || e.Kind == "pointermove" || e.Kind == "pointerup" {
				a.eraseInk(e.ID, a.ink.last[e.ID], p)
				a.ink.last[e.ID] = p
			}
		}
		switch e.Kind {
		case "pointercancel", "lostpointercapture":
			a.dropContact(e.ID)
		case "pointerup":
			delete(a.ink.active, e.ID)
			delete(a.ink.last, e.ID)
		}
		a.queuePointerDrops()
	}
}

// settleContacts discards revoked finger output and sends the held output of
// fingers that lifted while still valid. Nothing else releases held output.
func (a *canvasApp) settleContacts() {
	for _, id := range a.ink.router.TakeRevoked() {
		a.dropContact(id)
	}
	for _, id := range a.ink.router.TakeLifted() {
		chunks, rows := a.ink.hold.Release(id)
		for _, s := range chunks {
			a.finishInk(s)
		}
		for _, row := range rows {
			a.live.queueInk("ink.remove", inkmodel.RemoveArgs(row))
			a.ink.writes = true
		}
	}
}

// dropContact discards a contact's unsent ink: a revoked finger stroke leaves
// no ink, no half-saved prefix and no removal.
func (a *canvasApp) dropContact(id int) {
	delete(a.ink.active, id)
	delete(a.ink.last, id)
	a.ink.hold.Drop(id)
}

func (a *canvasApp) queuePointerDrops() {
	for _, d := range a.sc.TakeDrops() {
		a.live.drop(d)
		a.ink.writes = true
	}
}

// installInkTools uses DOM controls so hit targets remain 44 CSS px at any
// camera zoom and browser pixel ratio. With an ink tool one finger inks and
// two fingers gesture; touches are ignored while a pen is down.
func (a *canvasApp) installInkTools() {
	style := el("style", "", `
.sc-ink-tools { position: fixed; top: calc(64px + env(safe-area-inset-top)); left: calc(12px + env(safe-area-inset-left)); z-index: 10; display: flex; gap: 8px; }
.sc-ink-tools button { min-width: 44px; min-height: 44px; box-sizing: border-box; padding: 0 12px; border: 2px solid #2b2b2b; border-radius: 8px; background: #fff; color: #2b2b2b; font: 600 15px system-ui, sans-serif; touch-action: manipulation; cursor: pointer; }
.sc-ink-tools button[aria-pressed="true"] { background: #2b2b2b; color: #faf7f0; }
`)
	document.Get("head").Call("appendChild", style)
	bar := el("div", "sc-ink-tools", "")
	bar.Call("setAttribute", "role", "group")
	bar.Call("setAttribute", "aria-label", "Ink tools")
	pen := el("button", "", "Pen")
	eraser := el("button", "", "Eraser")
	for i, b := range []js.Value{pen, eraser} {
		b.Set("id", []string{"sc-pen", "sc-eraser"}[i])
		b.Call("setAttribute", "type", "button")
		b.Call("setAttribute", "aria-pressed", "false")
		bar.Call("appendChild", b)
	}
	on(pen, "click", func(js.Value) {
		enabled := !a.penTool.Load()
		a.penTool.Store(enabled)
		a.eraserTool.Store(false)
		pen.Call("setAttribute", "aria-pressed", enabled)
		eraser.Call("setAttribute", "aria-pressed", false)
	})
	on(eraser, "click", func(js.Value) {
		enabled := !a.eraserTool.Load()
		a.eraserTool.Store(enabled)
		a.penTool.Store(false)
		eraser.Call("setAttribute", "aria-pressed", enabled)
		pen.Call("setAttribute", "aria-pressed", false)
	})
	document.Get("body").Call("appendChild", bar)
}
