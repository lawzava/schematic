// Package hook records what the UI exposes to tests and to feedback reports:
// the first-frame time, frame count, block positions, camera, the pointer
// types seen and errors. The browser build publishes Snapshot as
// window.__schematic.
package hook

import (
	"encoding/json"
	"sync"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/scene"
)

const (
	maxPointerTypes = 8
	maxErrors       = 50
)

// BlockPos is a block's position and size in world dp.
type BlockPos struct {
	ID string  `json:"id"`
	X  float64 `json:"x"`
	Y  float64 `json:"y"`
	W  float64 `json:"w"`
	H  float64 `json:"h"`
}

// Bounds is a rectangle: top left and size.
type Bounds struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// EdgePos is an edge on the canvas: its ends and the screen point (CSS px)
// halfway along it, where a tap selects it.
type EdgePos struct {
	ID   string  `json:"id"`
	From string  `json:"from"`
	To   string  `json:"to"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
}

// CameraPos is the camera in dp.
type CameraPos struct {
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Zoom float64 `json:"zoom"`
}

// Control is the CSS px rectangle of a DOM control, relative to the viewport.
type Control struct {
	ID string  `json:"id"`
	X  float64 `json:"x"`
	Y  float64 `json:"y"`
	W  float64 `json:"w"`
	H  float64 `json:"h"`
}

// Snapshot is the shape of window.__schematic.
type Snapshot struct {
	// FirstFrameMs is performance.now() after the first drawn frame, or null.
	FirstFrameMs *float64   `json:"firstFrameMs"`
	Frames       int        `json:"frames"`
	Version      string     `json:"version"`
	Blocks       []BlockPos `json:"blocks"`
	Camera       CameraPos  `json:"camera"`
	// Canvas is the part of the viewport the chrome leaves free (top bar,
	// toolbar, prompt bar and open sheets cut away), in CSS px; CameraBounds
	// is the world rectangle it shows. A block lies fully in view when its
	// rectangle is inside CameraBounds.
	Canvas       Bounds `json:"canvas"`
	CameraBounds Bounds `json:"cameraBounds"`
	// PointerTypes lists the Pointer Events pointerType values seen, in
	// first-seen order. Gio reports a pen as touch, so this is the only pen
	// signal.
	PointerTypes    []string `json:"pointerTypes"`
	LastPointerType string   `json:"lastPointerType"`
	LastPressure    float64  `json:"lastPressure"`
	Errors          []string `json:"errors"`

	// Revision and Seq are the model revision and event sequence of the
	// snapshot on screen (0 before the first load). BlockCount and EdgeCount
	// count what the model drew. Selected is the selected block ID or "".
	Revision   int64  `json:"revision"`
	Seq        int64  `json:"seq"`
	BlockCount int    `json:"blockCount"`
	EdgeCount  int    `json:"edgeCount"`
	Selected   string `json:"selected"`
	// Edges are the edges drawn, with the point that selects each;
	// SelectedEdge is the selected edge ID or "".
	Edges        []EdgePos `json:"edges"`
	SelectedEdge string    `json:"selectedEdge"`
	// Live is the event stream state: connecting, open or reconnecting.
	Live string `json:"live"`
	// Clean is true while the clean (not hand-drawn) look is on.
	Clean bool `json:"clean"`
	// LastNotice is the last toast the inspector showed ("" before any).
	LastNotice string `json:"lastNotice"`

	// InspectorOpen is true while the block inspector sheet is shown.
	// Controls are the DOM controls on screen (the inspector's, the feedback
	// button, the look toggle) as CSS px rectangles, for the touch-target
	// check (rubric U2).
	InspectorOpen bool      `json:"inspectorOpen"`
	TimelineOpen  bool      `json:"timelineOpen"`
	ToolMode      string    `json:"toolMode"`
	Controls      []Control `json:"controls"`
}

// Hook is a goroutine-safe recorder.
type Hook struct {
	mu                sync.Mutex
	snap              Snapshot
	canvas            camera.Rect
	inspectorControls []Control
	chromeControls    []Control
}

func New() *Hook {
	return &Hook{snap: Snapshot{
		Blocks:       []BlockPos{},
		Edges:        []EdgePos{},
		PointerTypes: []string{},
		Errors:       []string{},
		Camera:       CameraPos{Zoom: 1},
		Controls:     []Control{},
		ToolMode:     "select",
	}}
}

// FrameDone records a drawn frame and reports whether it was the first.
func (h *Hook) FrameDone(nowMs float64, s *scene.Scene) (first bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.snap.FirstFrameMs == nil {
		t := nowMs
		h.snap.FirstFrameMs = &t
		first = true
	}
	h.snap.Frames++
	h.snap.Blocks = h.snap.Blocks[:0]
	for _, b := range s.Blocks {
		h.snap.Blocks = append(h.snap.Blocks, BlockPos{b.ID, b.X, b.Y, b.W, b.H})
	}
	h.snap.Camera = CameraPos{s.Cam.X, s.Cam.Y, s.Cam.Zoom}
	v := h.canvas
	h.snap.Canvas = Bounds{v.X0, v.Y0, v.X1 - v.X0, v.Y1 - v.Y0}
	tl, br := s.Cam.ToWorld(camera.Point{X: v.X0, Y: v.Y0}), s.Cam.ToWorld(camera.Point{X: v.X1, Y: v.Y1})
	h.snap.CameraBounds = Bounds{tl.X, tl.Y, br.X - tl.X, br.Y - tl.Y}
	h.snap.Selected = s.Selected
	h.snap.Edges = h.snap.Edges[:0]
	for _, e := range s.Edges {
		if p, ok := s.EdgeMid(e); ok && e.ID != "" {
			h.snap.Edges = append(h.snap.Edges, EdgePos{e.ID, e.From, e.To, p.X, p.Y})
		}
	}
	h.snap.SelectedEdge = s.SelectedEdge
	return first
}

// SetCanvas records the free canvas in screen CSS px; the next FrameDone
// reports it and the world rectangle it shows.
func (h *Hook) SetCanvas(r camera.Rect) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.canvas = r
}

// SetModel records the model on screen.
func (h *Hook) SetModel(revision, seq int64, blocks, edges int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.snap.Revision, h.snap.Seq = revision, seq
	h.snap.BlockCount, h.snap.EdgeCount = blocks, edges
}

// SetLive records the event stream state.
func (h *Hook) SetLive(state string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.snap.Live = state
}

// SetClean records the look toggle.
// SetNotice records the toast the inspector last showed.
func (h *Hook) SetNotice(msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.snap.LastNotice = msg
}

func (h *Hook) SetClean(clean bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.snap.Clean = clean
}

// NotePointer records a Pointer Events sample.
func (h *Hook) NotePointer(pointerType string, pressure float64) {
	if pointerType == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.snap.LastPointerType, h.snap.LastPressure = pointerType, pressure
	for _, t := range h.snap.PointerTypes {
		if t == pointerType {
			return
		}
	}
	if len(h.snap.PointerTypes) < maxPointerTypes {
		h.snap.PointerTypes = append(h.snap.PointerTypes, pointerType)
	}
}

// AddError records an error message. Only the first few are kept.
func (h *Hook) AddError(msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.snap.Errors) < maxErrors {
		h.snap.Errors = append(h.snap.Errors, msg)
	}
}

func (h *Hook) SetVersion(v string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.snap.Version = v
}

// Snapshot returns a copy.
func (h *Hook) Snapshot() Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.snap
	s.Blocks = append([]BlockPos{}, h.snap.Blocks...)
	s.Edges = append([]EdgePos{}, h.snap.Edges...)
	s.PointerTypes = append([]string{}, h.snap.PointerTypes...)
	s.Errors = append([]string{}, h.snap.Errors...)
	s.Controls = append([]Control{}, h.snap.Controls...)
	return s
}

// JSON encodes the snapshot.
func (h *Hook) JSON() []byte {
	b, err := json.Marshal(h.Snapshot())
	if err != nil {
		return []byte(`{"errors":["hook: cannot encode snapshot"]}`)
	}
	return b
}

// SetInspector records whether the inspector is open and where the DOM
// controls are.
func (h *Hook) SetInspector(open bool, controls []Control) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.snap.InspectorOpen = open
	h.inspectorControls = append([]Control{}, controls...)
	h.mergeControls()
}

// SetChrome records app navigation separately from the inspector's controls.
func (h *Hook) SetChrome(timelineOpen bool, toolMode string, controls []Control) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.snap.TimelineOpen, h.snap.ToolMode = timelineOpen, toolMode
	h.chromeControls = append([]Control{}, controls...)
	h.mergeControls()
}

func (h *Hook) mergeControls() {
	h.snap.Controls = append([]Control{}, h.chromeControls...)
	seen := map[string]bool{}
	for _, c := range h.snap.Controls {
		seen[c.ID] = true
	}
	for _, c := range h.inspectorControls {
		if !seen[c.ID] {
			h.snap.Controls = append(h.snap.Controls, c)
			seen[c.ID] = true
		}
	}
}
