// Package scene holds the canvas content (blocks, edges, camera) and turns
// pointer input into changes of it. It is pure: the Gio code feeds it
// pointer positions and draws what it holds, so the gesture logic is tested
// without a browser.
//
// All positions are in dp. Pointer positions are screen coordinates; block
// positions are world coordinates, mapped through Cam.
package scene

import (
	"math"

	"github.com/lawzava/schematic/ui/camera"
)

// Block is a node on the canvas.
type Block struct {
	ID        string
	Label     string
	Kind      string // frontend, users, data, logic, integration
	KindLabel string // display name of the kind
	Intent    string // short snippet of the intent text
	X, Y      float64
	W, H      float64
}

// Edge is an arrow on the canvas, drawn from From to To. For flow edges the
// stored direction is reversed before it gets here, so the arrow follows
// execution order.
type Edge struct {
	ID       string
	From, To string
	// Label is the capability the edge carries.
	Label string
	// Invalid marks an edge that breaks a rule; Message says why.
	Invalid bool
	Message string
}

// Look is how an edge is drawn: red or normal, with one label.
type Look struct {
	Red  bool
	Text string
}

// Look keeps the invalid marker short. The notice shows the full reason.
func (e Edge) Look() Look {
	if !e.Invalid {
		return Look{Text: e.Label}
	}
	return Look{Red: true, Text: "Invalid"}
}

// Drop is a block released after a drag: the layout to persist.
type Drop struct {
	ID         string
	X, Y, W, H float64
}

// tapSlop is how far a pointer may travel and still count as a tap, in dp.
const tapSlop = 4.0

type mode int

const (
	idle  mode = iota
	drag       // one pointer moves a block
	pan        // one pointer moves the camera
	pinch      // two pointers zoom and pan
)

// Scene is the canvas state.
type Scene struct {
	Cam    camera.Camera
	Blocks []*Block // z-order: the last block is on top
	Edges  []Edge
	// Selected is the ID of the selected block, or "".
	Selected string
	// SelectedEdge is the ID of the selected edge, or "". At most one of
	// Selected and SelectedEdge is set.
	SelectedEdge string
	// Taps counts taps on blocks and edges. A tap on the block that is
	// already selected leaves Selected as it was, so this tells it apart.
	Taps int
	// Presses counts pointers that went down on the canvas: any drag, pan,
	// pinch or tap. Follow ends when it changes.
	Presses int

	mode      mode
	dragging  *Block
	dragStart camera.Point         // world position of dragging at press
	travel    float64              // screen distance moved by the first pointer
	tap       bool                 // the gesture began with one pointer on empty canvas
	tapEdge   string               // the edge under that pointer, or ""
	drops     []Drop               // finished drags, not yet taken
	ptrs      map[int]camera.Point // active pointers, screen dp
	order     []int                // pointer ids in press order (at most 2)
}

// Hello returns the sample scene of the hello canvas.
func Hello() *Scene {
	const w, h = 150, 64
	return &Scene{
		Cam: camera.New(),
		Blocks: []*Block{
			{ID: "frontend", Label: "Frontend", Kind: "frontend", X: 40, Y: 40, W: w, H: h},
			{ID: "users", Label: "Users", Kind: "users", X: 320, Y: 40, W: w, H: h},
			{ID: "data", Label: "Data", Kind: "data", X: 320, Y: 210, W: w, H: h},
			{ID: "logic", Label: "Logic", Kind: "logic", X: 40, Y: 210, W: w, H: h},
			{ID: "email", Label: "Email", Kind: "integration", X: 40, Y: 380, W: w, H: h},
		},
		Edges: []Edge{
			{From: "frontend", To: "users"},
			{From: "frontend", To: "data"},
			{From: "logic", To: "data"},
			{From: "logic", To: "email"},
		},
	}
}

// Block returns the block with the ID, or nil.
func (s *Scene) Block(id string) *Block {
	for _, b := range s.Blocks {
		if b.ID == id {
			return b
		}
	}
	return nil
}

// Bounds returns the world rectangle around all blocks: x, y, w, h.
func (s *Scene) Bounds() (x, y, w, h float64) {
	if len(s.Blocks) == 0 {
		return 0, 0, 0, 0
	}
	x0, y0 := s.Blocks[0].X, s.Blocks[0].Y
	x1, y1 := x0, y0
	for _, b := range s.Blocks {
		x0, y0 = min(x0, b.X), min(y0, b.Y)
		x1, y1 = max(x1, b.X+b.W), max(y1, b.Y+b.H)
	}
	return x0, y0, x1 - x0, y1 - y0
}

// EdgeEnds returns the world points where the edge leaves its source block
// and meets its target block. An edge with a missing block gives two zero
// points.
func (s *Scene) EdgeEnds(e Edge) (from, to camera.Point) {
	a, b := s.Block(e.From), s.Block(e.To)
	if a == nil || b == nil {
		return camera.Point{}, camera.Point{}
	}
	ca := camera.Point{X: a.X + a.W/2, Y: a.Y + a.H/2}
	cb := camera.Point{X: b.X + b.W/2, Y: b.Y + b.H/2}
	o := s.parallelOffset(e, a, b)
	if o == 0 {
		return borderPoint(a, ca, cb), borderPoint(b, cb, ca)
	}
	// One of several edges between the same blocks: shift the line sideways,
	// the same way for both directions, so each one is seen and tapped.
	lo, hi := ca, cb
	if e.To < e.From {
		lo, hi = cb, ca
	}
	dx, dy := hi.X-lo.X, hi.Y-lo.Y
	l := math.Hypot(dx, dy)
	if l == 0 {
		return borderPoint(a, ca, cb), borderPoint(b, cb, ca)
	}
	nx, ny := -dy/l*o, dx/l*o
	pa, pb := camera.Point{X: ca.X + nx, Y: ca.Y + ny}, camera.Point{X: cb.X + nx, Y: cb.Y + ny}
	return exitPoint(a, pa, pb), exitPoint(b, pb, pa)
}

// ParallelGap is the distance between the lines of edges that join the same
// two blocks, in world dp: more than a finger's EdgeHitSlop apart at zoom 1.
const ParallelGap = 26.0

// parallel returns the edge's place k among the n edges of the scene that
// join its two blocks, in either direction. An edge the scene does not hold
// (a refused attempt) takes the place after them.
func (s *Scene) parallel(e Edge) (k, n int) {
	k = -1
	for _, o := range s.Edges {
		if !(o.From == e.From && o.To == e.To) && !(o.From == e.To && o.To == e.From) {
			continue
		}
		if k < 0 && (o.ID != "" && o.ID == e.ID || o.ID == "" && e.ID == "" && o == e) {
			k = n
		}
		n++
	}
	if k < 0 {
		k, n = n, n+1
	}
	return k, n
}

// parallelOffset is how far the edge's line lies beside the line between the
// block centres: 0 for a lone edge, else spaced ParallelGap apart around it,
// closer when the blocks are too small to hold the spread.
func (s *Scene) parallelOffset(e Edge, a, b *Block) float64 {
	k, n := s.parallel(e)
	if n < 2 {
		return 0
	}
	half := float64(n-1) / 2
	gap := ParallelGap
	room := min(a.W, a.H, b.W, b.H)/2 - 4
	if room <= 0 {
		return 0
	}
	if half*gap > room {
		gap = room / half
	}
	return (float64(k) - half) * gap
}

// exitPoint returns where the segment from p (inside b) toward q leaves b.
func exitPoint(b *Block, p, q camera.Point) camera.Point {
	dx, dy := q.X-p.X, q.Y-p.Y
	t := math.Inf(1)
	switch {
	case dx > 0:
		t = min(t, (b.X+b.W-p.X)/dx)
	case dx < 0:
		t = min(t, (b.X-p.X)/dx)
	}
	switch {
	case dy > 0:
		t = min(t, (b.Y+b.H-p.Y)/dy)
	case dy < 0:
		t = min(t, (b.Y-p.Y)/dy)
	}
	if math.IsInf(t, 1) || t < 0 {
		return p
	}
	t = min(t, 1)
	return camera.Point{X: p.X + dx*t, Y: p.Y + dy*t}
}

// borderPoint returns where the segment from c (the centre of b) toward t
// leaves b.
func borderPoint(b *Block, c, t camera.Point) camera.Point {
	dx, dy := t.X-c.X, t.Y-c.Y
	s := math.Inf(1)
	if dx != 0 {
		s = math.Min(s, b.W/2/math.Abs(dx))
	}
	if dy != 0 {
		s = math.Min(s, b.H/2/math.Abs(dy))
	}
	if math.IsInf(s, 1) {
		return c
	}
	return camera.Point{X: c.X + dx*s, Y: c.Y + dy*s}
}

// hit returns the topmost block under the screen point.
func (s *Scene) hit(screen camera.Point) *Block {
	p := s.Cam.ToWorld(screen)
	for i := len(s.Blocks) - 1; i >= 0; i-- {
		b := s.Blocks[i]
		if p.X >= b.X && p.X <= b.X+b.W && p.Y >= b.Y && p.Y <= b.Y+b.H {
			return b
		}
	}
	return nil
}

func (s *Scene) raise(b *Block) {
	for i, o := range s.Blocks {
		if o == b {
			copy(s.Blocks[i:], s.Blocks[i+1:])
			s.Blocks[len(s.Blocks)-1] = b
			return
		}
	}
}

// Down starts a pointer. The first pointer drags the block under it or pans
// the camera; a second pointer turns the gesture into a pinch; more are
// ignored.
func (s *Scene) Down(id int, p camera.Point) {
	if _, ok := s.ptrs[id]; ok {
		return
	}
	if s.ptrs == nil {
		s.ptrs = map[int]camera.Point{}
	}
	switch len(s.ptrs) {
	case 0:
		s.travel = 0
		if b := s.hit(p); b != nil {
			s.mode, s.dragging = drag, b
			s.dragStart = camera.Point{X: b.X, Y: b.Y}
			s.Selected, s.SelectedEdge = b.ID, ""
			s.tap = false
			s.raise(b)
		} else {
			// A press on an edge pans like empty canvas; only a tap selects it.
			s.mode, s.tap, s.tapEdge = pan, true, s.EdgeAt(p)
		}
	case 1:
		s.finishDrag()
		s.mode, s.dragging, s.tap = pinch, nil, false
	default:
		return
	}
	s.ptrs[id] = p
	s.order = append(s.order, id)
	s.Presses++
}

// Move updates a pointer that is down. Pointers that are not down (hover)
// are ignored.
func (s *Scene) Move(id int, p camera.Point) {
	old, ok := s.ptrs[id]
	if !ok {
		return
	}
	if len(s.order) > 0 && id == s.order[0] {
		s.travel += math.Hypot(p.X-old.X, p.Y-old.Y)
	}
	switch s.mode {
	case drag:
		if s.dragging != nil {
			s.dragging.X += (p.X - old.X) / s.Cam.Zoom
			s.dragging.Y += (p.Y - old.Y) / s.Cam.Zoom
		}
	case pan:
		s.Cam = s.Cam.Panned(p.X-old.X, p.Y-old.Y)
	case pinch:
		a, b := s.order[0], s.order[1]
		a0, b0 := s.ptrs[a], s.ptrs[b]
		a1, b1 := a0, b0
		if id == a {
			a1 = p
		} else {
			b1 = p
		}
		s.Cam = s.Cam.Pinch(a0, b0, a1, b1)
	}
	s.ptrs[id] = p
}

// Up ends a pointer. When one finger of a pinch lifts, the other keeps
// panning.
func (s *Scene) Up(id int) {
	if _, ok := s.ptrs[id]; !ok {
		return
	}
	if len(s.ptrs) == 1 {
		// A tap is the release of the only pointer of a block press that did
		// not travel. A pinch ends the block press when the second finger
		// lands, so its fingers never count.
		if s.mode == drag && s.dragging != nil && s.travel < tapSlop {
			s.Taps++
		}
		s.finishDrag()
		if s.mode == pan && s.tap && s.travel < tapSlop {
			s.Selected, s.SelectedEdge = "", s.tapEdge
			if s.tapEdge != "" {
				s.Taps++
			}
		}
	}
	delete(s.ptrs, id)
	for i, o := range s.order {
		if o == id {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	switch len(s.ptrs) {
	case 0:
		s.mode, s.dragging = idle, nil
	case 1:
		s.mode, s.dragging = pan, nil
	}
}

// Cancel drops every pointer, for example when the browser takes over a touch.
func (s *Scene) Cancel() {
	s.finishDrag()
	s.ptrs, s.order = nil, nil
	s.mode, s.dragging = idle, nil
}

// Abort rejects an unfinished gesture without persisting a layout change.
// A palm that started dragging before a pen landed restores the block.
func (s *Scene) Abort() {
	if s.dragging != nil {
		s.dragging.X, s.dragging.Y = s.dragStart.X, s.dragStart.Y
	}
	s.ptrs, s.order = nil, nil
	s.mode, s.dragging = idle, nil
}

// finishDrag ends a block drag. A drag that moved the block records a Drop; a
// tap puts the block back where it was.
func (s *Scene) finishDrag() {
	b := s.dragging
	if b == nil {
		return
	}
	s.dragging = nil
	if s.travel < tapSlop {
		b.X, b.Y = s.dragStart.X, s.dragStart.Y
		return
	}
	s.drops = append(s.drops, Drop{ID: b.ID, X: b.X, Y: b.Y, W: b.W, H: b.H})
}

// TakeDrops returns the drags that ended since the last call, oldest first.
// The caller persists each one as a layout change.
func (s *Scene) TakeDrops() []Drop {
	d := s.drops
	s.drops = nil
	return d
}

// Select selects the block with the ID; an unknown ID clears the selection.
// Either way no edge stays selected.
func (s *Scene) Select(id string) {
	if s.Block(id) == nil {
		id = ""
	}
	s.Selected, s.SelectedEdge = id, ""
}

// Replace swaps in the content of a new model snapshot without touching the
// camera, the pointers or the selection. Blocks that exist already keep
// their place in the z-order and their identity (a drag in progress goes on);
// the block being dragged keeps its live position. New blocks go on top.
// It returns the IDs of the blocks that were not on the canvas before.
func (s *Scene) Replace(blocks []*Block, edges []Edge) (added []string) {
	old := make(map[string]*Block, len(s.Blocks))
	for _, b := range s.Blocks {
		old[b.ID] = b
	}
	next := make(map[string]*Block, len(blocks))
	for _, b := range blocks {
		next[b.ID] = b
	}
	out := make([]*Block, 0, len(blocks))
	for _, b := range s.Blocks {
		n, ok := next[b.ID]
		if !ok {
			continue
		}
		x, y := n.X, n.Y
		if b == s.dragging {
			x, y = b.X, b.Y
		}
		*b = *n
		b.X, b.Y = x, y
		out = append(out, b)
	}
	for _, b := range blocks {
		if old[b.ID] == nil {
			out = append(out, b)
			added = append(added, b.ID)
		}
	}
	s.Blocks, s.Edges = out, edges
	if s.dragging != nil && next[s.dragging.ID] == nil {
		s.dragging = nil
		if s.mode == drag {
			s.mode = pan
		}
	}
	if next[s.Selected] == nil {
		s.Selected = ""
	}
	if _, ok := s.Edge(s.SelectedEdge); !ok {
		s.SelectedEdge = ""
	}
	return added
}

// Wheel zooms about the cursor. dy is the wheel delta in the browser sense:
// negative zooms in.
func (s *Scene) Wheel(at camera.Point, dy float64) {
	s.Cam = s.Cam.WheelZoom(at, dy)
}
