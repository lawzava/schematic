//go:build js

package main

import (
	"image"
	"image/color"
	"math"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/planmodel"
	"github.com/lawzava/schematic/ui/rough"
	"github.com/lawzava/schematic/ui/scene"
)

var (
	paper  = color.NRGBA{0xfa, 0xf7, 0xf0, 0xff}
	grid   = color.NRGBA{0x2b, 0x2b, 0x2b, 0x14}
	ink    = color.NRGBA{0x2b, 0x2b, 0x2b, 0xf0}
	muted  = color.NRGBA{0x5b, 0x56, 0x48, 0xff}
	accent = color.NRGBA{0x25, 0x63, 0xeb, 0xff}
	danger = color.NRGBA{0xdc, 0x26, 0x26, 0xff}
)

// kindFill gives each block kind a soft marker colour.
var kindFill = map[string]color.NRGBA{
	"frontend":    {0xbf, 0xdb, 0xfe, 0xff},
	"users":       {0xbb, 0xf7, 0xd0, 0xff},
	"data":        {0xfd, 0xe6, 0x8a, 0xff},
	"files":       {0xfb, 0xcf, 0xe8, 0xff},
	"logic":       {0xdd, 0xd6, 0xfe, 0xff},
	"integration": {0xfe, 0xca, 0xca, 0xff},
}

var defaultFill = color.NRGBA{0xe5, 0xe7, 0xeb, 0xff}

// view maps world dp to Gio pixels.
type view struct {
	cam   camera.Camera
	ppd   float32 // pixels per dp
	clean bool    // clean look instead of hand-drawn
}

func (v view) pt(p camera.Point) f32.Point {
	s := v.cam.ToScreen(p)
	return f32.Pt(float32(s.X)*v.ppd, float32(s.Y)*v.ppd)
}

func (v view) px(dp float64) float32 { return float32(dp*v.cam.Zoom) * v.ppd }

func (v view) poly(s rough.Stroke) []f32.Point {
	out := make([]f32.Point, 0, len(s))
	for i, p := range s {
		q := v.pt(camera.Point{X: p.X, Y: p.Y})
		if i > 0 && i < len(s)-1 {
			// Dense polylines show faint stripes in the software GL renderer; drop
			// points closer than this to the last kept one, but keep corners.
			last := out[len(out)-1]
			near := math.Hypot(float64(q.X-last.X), float64(q.Y-last.Y)) < float64(14*v.ppd)
			if near && !corner(s[i-1], p, s[i+1]) {
				continue
			}
		}
		out = append(out, q)
	}
	return out
}

// corner reports whether the polyline turns by more than about 25 degrees at b.
func corner(a, b, c rough.Point) bool {
	ux, uy := b.X-a.X, b.Y-a.Y
	vx, vy := c.X-b.X, c.Y-b.Y
	lu, lv := math.Hypot(ux, uy), math.Hypot(vx, vy)
	if lu < 1e-9 || lv < 1e-9 {
		return false
	}
	return (ux*vx+uy*vy)/(lu*lv) < 0.9
}

func path(ops *op.Ops, pts []f32.Point, closed bool) clip.PathSpec {
	var p clip.Path
	p.Begin(ops)
	if len(pts) > 0 {
		p.MoveTo(pts[0])
		for _, q := range pts[1:] {
			p.LineTo(q)
		}
		if closed {
			p.Close()
		}
	}
	return p.End()
}

func strokePoly(ops *op.Ops, pts []f32.Point, width float32, c color.NRGBA) {
	paint.FillShape(ops, c, clip.Stroke{
		Path:  path(ops, pts, false),
		Width: max(width, 1),
	}.Op())
}

func fillPoly(ops *op.Ops, pts []f32.Point, c color.NRGBA) {
	paint.FillShape(ops, c, clip.Outline{Path: path(ops, pts, true)}.Op())
}

func drawBackground(gtx layout.Context, v view) {
	paint.Fill(gtx.Ops, paper)
	// A faint grid shows panning. Double the spacing until it is not dense.
	step := 40.0
	for step*v.cam.Zoom < 24 {
		step *= 2
	}
	size := gtx.Constraints.Max
	w, h := float64(size.X)/float64(v.ppd), float64(size.Y)/float64(v.ppd)
	tl, br := v.cam.ToWorld(camera.Point{}), v.cam.ToWorld(camera.Point{X: w, Y: h})
	var p clip.Path
	p.Begin(gtx.Ops)
	for x := math.Floor(tl.X/step) * step; x <= br.X; x += step {
		a, b := v.pt(camera.Point{X: x, Y: tl.Y}), v.pt(camera.Point{X: x, Y: br.Y})
		p.MoveTo(a)
		p.LineTo(b)
	}
	for y := math.Floor(tl.Y/step) * step; y <= br.Y; y += step {
		a, b := v.pt(camera.Point{X: tl.X, Y: y}), v.pt(camera.Point{X: br.X, Y: y})
		p.MoveTo(a)
		p.LineTo(b)
	}
	paint.FillShape(gtx.Ops, grid, clip.Stroke{Path: p.End(), Width: max(1, v.ppd*0.75)}.Op())
}

// textAt shapes s in rectangle r (pixels) and returns the size it used.
// Centred text spans the whole width of r.
func textAt(gtx layout.Context, th *text.Shaper, r image.Rectangle, s string, sp float32, align text.Alignment, maxLines int, c color.NRGBA) image.Point {
	return shapeAt(gtx, th, font.Font{}, r, s, sp, align, maxLines, c)
}

// Keep small annotations in Go Sans. Gaegu has a much smaller x-height,
// so enlarge just the hand-lettered titles and edge captions.
func (v view) lettering(sp float64) (font.Font, float32) {
	if v.clean {
		return font.Font{}, float32(sp)
	}
	return font.Font{Typeface: "Gaegu, Go"}, float32(sp * 1.5)
}

func shapeAt(gtx layout.Context, th *text.Shaper, face font.Font, r image.Rectangle, s string, sp float32, align text.Alignment, maxLines int, c color.NRGBA) image.Point {
	if s == "" || r.Dx() <= 0 || r.Dy() <= 0 || sp < 4 {
		return image.Point{}
	}
	m := op.Record(gtx.Ops)
	paint.ColorOp{Color: c}.Add(gtx.Ops)
	mat := m.Stop()
	g := gtx
	g.Constraints = layout.Constraints{Max: image.Pt(r.Dx(), r.Dy())}
	if align != text.Start {
		g.Constraints.Min.X = r.Dx()
	}
	rec := op.Record(gtx.Ops)
	dims := widget.Label{Alignment: align, MaxLines: maxLines}.Layout(g, th, face, unit.Sp(sp), s, mat)
	call := rec.Stop()
	defer op.Offset(r.Min).Push(gtx.Ops).Pop()
	call.Add(gtx.Ops)
	return dims.Size
}

func arrowStrokes(v view, id string, a, b camera.Point) []rough.Stroke {
	if v.clean {
		return rough.CleanArrow(rough.Point(a), rough.Point(b))
	}
	return rough.Arrow(rough.Seed(id), rough.Point(a), rough.Point(b))
}

// drawEdge draws the arrow; the label comes later, over the blocks. A
// selected edge gets a halo in the selection colour under an accent arrow,
// like a selected block.
func drawEdge(gtx layout.Context, v view, s *scene.Scene, e scene.Edge, selected bool) {
	a, b := s.EdgeEnds(e)
	c, w := ink, 2.2
	if e.Look().Red {
		c, w = danger, 2.8
	}
	if selected {
		strokePoly(gtx.Ops, []f32.Point{v.pt(a), v.pt(b)}, 14*v.ppd, color.NRGBA{accent.R, accent.G, accent.B, 0x40})
		c, w = accent, 3.2
	}
	for _, st := range arrowStrokes(v, e.From+"->"+e.To, a, b) {
		strokePoly(gtx.Ops, v.poly(st), v.px(w), c)
	}
}

// drawEdgeLabel puts the capability (or a short invalid marker) on
// a paper-coloured plate at the middle of the arrow, clear of the plates
// already drawn (taken, world dp), and adds its own.
func drawEdgeLabel(gtx layout.Context, th *text.Shaper, v view, s *scene.Scene, e scene.Edge, taken *[]camera.Rect) {
	look := e.Look()
	if look.Text == "" || v.cam.Zoom < 0.4 {
		return
	}
	c := muted
	if look.Red {
		c = danger
	}
	face, sp := v.lettering(camera.LabelSize(v.cam.Zoom))
	maxW := int(v.px(220))
	// Measure first, on a scratch macro, then draw the plate and the text.
	scratch := op.Record(gtx.Ops)
	size := shapeAt(gtx, th, face, image.Rect(0, 0, maxW, maxW), look.Text, sp, text.Start, 2, c)
	scratch.Stop()
	if size.X == 0 {
		return
	}
	pad := int(v.px(4))
	// The plate goes along the arrow to where it covers no block title
	// (issue #95); its size in world dp is the pixel size over the zoom.
	world := func(px int) float64 { return float64(px) / float64(v.ppd) / v.cam.Zoom }
	ww, wh := world(size.X+2*pad), world(size.Y+2*pad)
	spot := s.LabelSpot(e, ww, wh, *taken...)
	*taken = append(*taken, camera.Rect{X0: spot.X - ww/2, Y0: spot.Y - wh/2, X1: spot.X + ww/2, Y1: spot.Y + wh/2})
	mid := v.pt(spot)
	r := image.Rect(0, 0, size.X, size.Y).Add(image.Pt(int(mid.X)-size.X/2, int(mid.Y)-size.Y/2))
	plate := r.Inset(-pad)
	paint.FillShape(gtx.Ops, paper, clip.Rect(plate).Op())
	if look.Red {
		strokePoly(gtx.Ops, []f32.Point{
			f32.Pt(float32(plate.Min.X), float32(plate.Min.Y)), f32.Pt(float32(plate.Max.X), float32(plate.Min.Y)),
			f32.Pt(float32(plate.Max.X), float32(plate.Max.Y)), f32.Pt(float32(plate.Min.X), float32(plate.Max.Y)),
			f32.Pt(float32(plate.Min.X), float32(plate.Min.Y)),
		}, v.px(1.5), danger)
	}
	shapeAt(gtx, th, face, image.Rectangle{Min: r.Min, Max: r.Min.Add(image.Pt(maxW, maxW))}, look.Text, sp, text.Start, 2, c)
}

func darken(c color.NRGBA, f float32) color.NRGBA {
	return color.NRGBA{uint8(float32(c.R) * f), uint8(float32(c.G) * f), uint8(float32(c.B) * f), c.A}
}

func circle(cx, cy, r float32) []f32.Point {
	const n = 16
	out := make([]f32.Point, n+1)
	for i := 0; i <= n; i++ {
		a := 2 * math.Pi * float64(i) / n
		out[i] = f32.Pt(cx+r*float32(math.Cos(a)), cy+r*float32(math.Sin(a)))
	}
	return out
}

func rectStrokes(v view, id string, x, y, w, h float64) []rough.Stroke {
	if v.clean {
		return rough.CleanRect(x, y, w, h)
	}
	return rough.Rect(rough.Seed(id), x, y, w, h)
}

func drawSelection(gtx layout.Context, v view, b *scene.Block) {
	const m = 7.0
	outline := rough.CleanRect(b.X-m, b.Y-m, b.W+2*m, b.H+2*m)[0]
	pts := v.poly(outline)
	fillPoly(gtx.Ops, pts, color.NRGBA{accent.R, accent.G, accent.B, 0x26})
	strokePoly(gtx.Ops, pts, v.px(3), accent)
}

func drawBlock(gtx layout.Context, th *text.Shaper, v view, b *scene.Block, selected bool, dot *planmodel.Dot) {
	if selected {
		drawSelection(gtx, v, b)
	}
	strokes := rectStrokes(v, b.ID, b.X, b.Y, b.W, b.H)
	fill, ok := kindFill[b.Kind]
	if !ok {
		fill = defaultFill
	}
	fillPoly(gtx.Ops, v.poly(strokes[len(strokes)-1]), fill)
	line, w := ink, 2.2
	if selected {
		line, w = accent, 2.8
	}
	for _, st := range strokes {
		strokePoly(gtx.Ops, v.poly(st), v.px(w), line)
	}

	tl := v.pt(camera.Point{X: b.X, Y: b.Y})
	br := v.pt(camera.Point{X: b.X + b.W, Y: b.Y + b.H})
	pad := v.px(10)
	left, right := int(tl.X+pad), int(br.X-pad)
	// Text keeps a floor size on screen; lines that do not fit at it are left
	// out (issue #106).
	t := camera.BlockTextLayout(v.cam.Zoom, b.W, b.H)
	scr := func(dp float64) float32 { return float32(dp) * v.ppd } // screen dp to pixels
	rows := func(l camera.TextLine) (top, bottom int) {
		y := tl.Y + scr(l.Top)
		return int(y), int(math.Ceil(float64(y + scr(l.Height))))
	}

	// Plan status: a dot in the top right corner, clear of the kind label.
	labelRight := right
	if dot != nil {
		drawStatusDot(gtx, v, br.X-v.px(18), tl.Y+v.px(17), *dot)
		labelRight = int(br.X - v.px(34))
	}
	// Kind: a dot as the icon placeholder and the kind's name, both sized
	// with the label.
	if k := t.Kind; k.Lines > 0 {
		em := scr(k.Size / camera.BlockSmallSize) // one world dp at the label's size
		rad := 6 * em
		cx, cy := float32(left)+rad+v.px(1), tl.Y+scr(k.Top)+8*em
		fillPoly(gtx.Ops, circle(cx, cy, rad), darken(fill, 0.6))
		strokePoly(gtx.Ops, circle(cx, cy, rad), 1.4*em, ink)
		top, bottom := rows(k)
		textAt(gtx, th, image.Rect(int(cx+rad+6*em), top, labelRight, bottom), b.KindLabel, float32(k.Size), text.Start, 1, muted)
	}
	// Name. Without the kind row it is centred and stays clear of the dot.
	nameRight := right
	if t.Kind.Lines == 0 {
		nameRight = labelRight
	}
	top, bottom := rows(t.Name)
	face, sp := v.lettering(t.Name.Size)
	extra := int(scr((float64(sp) - t.Name.Size) * camera.LineHeight / 2))
	shapeAt(gtx, th, face, image.Rect(left, top-extra, nameRight, bottom+extra), b.Label, sp, text.Middle, 1, ink)
	// Intent snippet.
	if t.Intent.Lines > 0 && b.Intent != "" {
		top, bottom := rows(t.Intent)
		textAt(gtx, th, image.Rect(left, top, right, bottom), b.Intent, float32(t.Intent.Size), text.Middle, t.Intent.Lines, muted)
	}
}

// drawEmpty says so when the model has no blocks.
func drawEmpty(gtx layout.Context, th *text.Shaper, msg string) {
	size := gtx.Constraints.Max
	r := image.Rect(0, size.Y/2-40, size.X, size.Y/2+40)
	textAt(gtx, th, r, msg, 16, text.Middle, 2, muted)
}
