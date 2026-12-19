//go:build js

package main

import (
	"image/color"

	"gioui.org/f32"
	"gioui.org/layout"

	"github.com/lawzava/schematic/ui/planmodel"
)

// drawStatusDot draws the plan status of a block as a small glyph centred on
// (cx, cy) pixels. The shape tells the state as well as the color: an empty
// circle for pending, a ring for applying, a filled circle for applied, a
// cross for failed, two bars for waiting for confirmation and a bar across an
// empty circle for incomplete.
func drawStatusDot(gtx layout.Context, v view, cx, cy float32, d planmodel.Dot) {
	col := color.NRGBA{d.Color.R, d.Color.G, d.Color.B, 0xff}
	r := max(v.px(7), 4*v.ppd)
	ops := gtx.Ops
	switch d.Shape {
	case planmodel.Hollow:
		fillPoly(ops, circle(cx, cy, r), paper)
		strokePoly(ops, circle(cx, cy, r), max(v.px(2.2), 1.5*v.ppd), col)
	case planmodel.Ring:
		fillPoly(ops, circle(cx, cy, r), col)
		fillPoly(ops, circle(cx, cy, r*0.45), paper)
		strokePoly(ops, circle(cx, cy, r), max(v.px(1.2), v.ppd), ink)
	case planmodel.Solid:
		fillPoly(ops, circle(cx, cy, r), col)
		strokePoly(ops, circle(cx, cy, r), max(v.px(1.2), v.ppd), ink)
	case planmodel.Cross:
		fillPoly(ops, circle(cx, cy, r), paper)
		strokePoly(ops, circle(cx, cy, r), max(v.px(2), 1.5*v.ppd), col)
		k := r * 0.5
		w := max(v.px(2.4), 1.5*v.ppd)
		strokePoly(ops, []f32.Point{f32.Pt(cx-k, cy-k), f32.Pt(cx+k, cy+k)}, w, col)
		strokePoly(ops, []f32.Point{f32.Pt(cx-k, cy+k), f32.Pt(cx+k, cy-k)}, w, col)
	case planmodel.Dash:
		fillPoly(ops, circle(cx, cy, r), paper)
		strokePoly(ops, circle(cx, cy, r), max(v.px(2), 1.5*v.ppd), col)
		k := r * 0.55
		strokePoly(ops, []f32.Point{f32.Pt(cx-k, cy), f32.Pt(cx+k, cy)}, max(v.px(2.4), 1.5*v.ppd), col)
	case planmodel.Pause:
		fillPoly(ops, circle(cx, cy, r), col)
		strokePoly(ops, circle(cx, cy, r), max(v.px(1.2), v.ppd), ink)
		bw, bh := r*0.26, r*0.55
		for _, dx := range []float32{-r * 0.32, r * 0.32} {
			fillPoly(ops, []f32.Point{
				f32.Pt(cx+dx-bw, cy-bh), f32.Pt(cx+dx+bw, cy-bh),
				f32.Pt(cx+dx+bw, cy+bh), f32.Pt(cx+dx-bw, cy+bh),
			}, paper)
		}
	}
}
