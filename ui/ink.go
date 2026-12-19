//go:build js

package main

import (
	"fmt"
	"image"
	"image/color"
	"math"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/inkmodel"
	"github.com/lawzava/schematic/ui/proj"
	"github.com/lawzava/schematic/ui/rough"
)

func (a *canvasApp) replaceInk(snap proj.Snapshot) {
	rows := make([]inkRow, 0, len(snap.Ink))
	present := map[string]bool{}
	for _, row := range snap.Ink {
		present[row.ID] = true
		if s, err := inkmodel.Decode(row.Strokes); err == nil {
			rows = append(rows, inkRow{row.ID, s})
		}
	}
	a.ink.rows = rows
	a.ink.local.Settle(present)
	a.ink.hold.Settle(present)
	publishedInkCount.Store(int64(len(snap.Ink)))
}

func (a *canvasApp) finishInk(s inkmodel.Stroke) {
	// Half a CSS pixel of world error, regardless of zoom. RDP retains
	// pressure peaks as well as geometric corners.
	s.Points = inkmodel.Simplify(s.Points, .5/a.sc.Cam.Zoom)
	id := inkmodel.NewID()
	a.ink.local.Keep(id, s)
	args, err := inkmodel.AddArgs(id, s)
	if err != nil {
		a.ink.local.Fail(id)
		a.hook.AddError("ink.add: " + err.Error())
		return
	}
	a.live.queueInk("ink.add", args)
	a.ink.writes = true
}

// eraseInk holds a finger's erasures until it lifts; see settleContacts.
func (a *canvasApp) eraseInk(contact int, from, to inkmodel.Point) {
	provisional := a.ink.router.Provisional(contact)
	for _, row := range a.ink.rows {
		if inkmodel.Hit(row.stroke, from, to, 8/a.sc.Cam.Zoom) && a.ink.hold.Erase(contact, row.id, provisional) {
			a.live.queueInk("ink.remove", inkmodel.RemoveArgs(row.id))
			a.ink.writes = true
		}
	}
}

// Failed additions stay visible; failed removals can be retried by erasing.
func (a *canvasApp) inkFailed(typ, id string) {
	a.mu.Lock()
	if typ == "ink.add" {
		a.ink.local.Fail(id)
	} else {
		a.ink.hold.Failed(id)
	}
	a.mu.Unlock()
	a.invalidate()
}

// drawInk keeps completed local strokes visible until their snapshot echo.
func (a *canvasApp) drawInk(gtx layout.Context, v view) {
	for _, row := range a.ink.rows {
		drawInkStroke(gtx, v, row.id, row.stroke, ink)
	}
	failed := false
	for id, s := range a.ink.local {
		c := ink
		if s.Failed {
			c, failed = danger, true
		}
		drawInkStroke(gtx, v, id, s.Stroke, c)
	}
	for id, s := range a.ink.active {
		drawInkStroke(gtx, v, fmt.Sprintf("contact-%d", id), *s, ink)
	}
	n := 0
	a.ink.hold.Each(func(id int, s inkmodel.Stroke) {
		drawInkStroke(gtx, v, fmt.Sprintf("contact-%d-%d", id, n), s, ink)
		n++
	})
	if failed {
		size := gtx.Constraints.Max
		textAt(gtx, a.th, image.Rect(12, size.Y-48, size.X-12, size.Y), "Ink not saved. Red strokes are only on this device.", 14, text.Start, 2, danger)
	}
}

func inkDot(gtx layout.Context, at f32.Point, radius float32, c color.NRGBA) {
	r := float64(radius)
	paint.FillShape(gtx.Ops, c, clip.Ellipse(image.Rect(
		int(math.Floor(float64(at.X)-r)), int(math.Floor(float64(at.Y)-r)),
		int(math.Ceil(float64(at.X)+r)), int(math.Ceil(float64(at.Y)+r)),
	)).Op(gtx.Ops))
}

func drawInkStroke(gtx layout.Context, v view, id string, s inkmodel.Stroke, colour color.NRGBA) {
	seed := rough.Seed(id)
	for i, p := range s.Points {
		if i == 0 {
			inkDot(gtx, v.pt(camera.Point{X: p.X, Y: p.Y}), v.px(inkmodel.Width(p.Pressure))/2, colour)
			continue
		}
		prev := s.Points[i-1]
		paths := rough.Line(seed+uint64(i), rough.Point{X: prev.X, Y: prev.Y}, rough.Point{X: p.X, Y: p.Y})
		if v.clean {
			paths = []rough.Stroke{{{X: prev.X, Y: prev.Y}, {X: p.X, Y: p.Y}}}
		}
		for pass, pts := range paths {
			c := colour
			if pass > 0 {
				c.A = 80
			}
			for j := 1; j < len(pts); j++ {
				t := (float64(j) - .5) / float64(len(pts)-1)
				w := inkmodel.Width(prev.Pressure)*(1-t) + inkmodel.Width(p.Pressure)*t
				a, b := pts[j-1], pts[j]
				strokePoly(gtx.Ops, []f32.Point{v.pt(camera.Point{X: a.X, Y: a.Y}), v.pt(camera.Point{X: b.X, Y: b.Y})}, v.px(w), c)
			}
		}
	}
}
