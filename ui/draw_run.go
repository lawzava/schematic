//go:build js

package main

import (
	"image"
	"image/color"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/scene"
)

var (
	runFailedFill = color.NRGBA{0xfe, 0xe2, 0xe2, 0xff}
	runFailedText = color.NRGBA{0x7f, 0x1d, 0x1d, 0xff}
)

// drawRunFailed marks a block whose last logic run failed (issue #114): a tab
// on the bottom edge, at the left, with a warning triangle and label, the
// words of runsmodel.Marker: "Last run failed" for draft, "Last prod run
// failed" for prod. The plan status is a dot in the top right corner; this
// mark differs in place, shape and words, so a failed run is never read as a
// failed apply or the other way round.
func drawRunFailed(gtx layout.Context, th *text.Shaper, v view, b *scene.Block, label string) {
	z := v.cam.Zoom
	bl := v.pt(camera.Point{X: b.X, Y: b.Y + b.H})
	h := v.px(22)
	left := bl.X + v.px(10)
	top := bl.Y - h/2
	icon := v.px(14)
	pad := v.px(6)
	var size image.Point
	// At least 10 px, so the words stay legible on a zoomed-out phone canvas.
	sp := float32(max(12*z, 10))
	if z >= 0.5 {
		scratch := op.Record(gtx.Ops)
		size = textAt(gtx, th, image.Rect(0, 0, int(v.px(160)), int(h)), label, sp, text.Start, 1, runFailedText)
		scratch.Stop()
	}
	textW := size.X
	w := pad + icon + pad
	if textW > 0 {
		w += float32(textW) + pad
	}
	plate := []f32.Point{
		f32.Pt(left, top), f32.Pt(left+w, top), f32.Pt(left+w, top+h), f32.Pt(left, top+h), f32.Pt(left, top),
	}
	fillPoly(gtx.Ops, plate, runFailedFill)
	strokePoly(gtx.Ops, plate, max(v.px(1.6), v.ppd), danger)

	// The triangle with an exclamation mark.
	cx, cy := left+pad+icon/2, top+h/2
	tri := []f32.Point{f32.Pt(cx, cy-icon/2), f32.Pt(cx+icon/2, cy+icon/2.2), f32.Pt(cx-icon/2, cy+icon/2.2)}
	fillPoly(gtx.Ops, tri, danger)
	bar := max(v.px(1.6), v.ppd)
	paint.FillShape(gtx.Ops, paper, clip.Rect{
		Min: image.Pt(int(cx-bar/2), int(cy-icon*0.18)), Max: image.Pt(int(cx+bar/2+0.5), int(cy+icon*0.16)),
	}.Op())
	fillPoly(gtx.Ops, circle(cx, cy+icon*0.3, bar*0.6), paper)

	if textW > 0 {
		x := int(left + pad + icon + pad)
		y := int(top + (h-float32(size.Y))/2)
		textAt(gtx, th, image.Rect(x, y, x+textW+1, y+size.Y+1), label, sp, text.Start, 1, runFailedText)
	}
}
