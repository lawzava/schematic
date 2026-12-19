package inkmodel

import (
	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/scene"
)

// Route determines whether a pointer drives gestures, ink, erasing or nothing.
type Route uint8

const (
	Ignore Route = iota
	Gesture
	Draw
	Erase
)

type contact struct {
	route Route
	pen   bool
	// finger is a touch contact; held marks a finger that draws or erases
	// and can still be revoked by a second finger or a pen.
	finger, held bool
	cam          camera.Camera
	at           camera.Point // latest screen position, to hand a revoked finger to a pinch
}

// Router owns pointer lifetimes. A palm rejected at down stays rejected
// until up, including after the pen lifts. Pen down rejects existing gestures
// and finger strokes. With the Pen or Eraser tool one finger inks; a second
// finger revokes that stroke and the pair becomes the gesture.
type Router struct {
	active  map[int]contact
	pens    int
	revoked []int
	lifted  []int
}

// Down fixes the route for this contact; changing a tool mid-stroke does not
// split it. Pointer Events bit 32 is the pen eraser; bit 1 is tip/primary.
func (r *Router) Down(id int, kind string, buttons int, penTool, eraserTool bool) Route {
	return r.down(id, kind, buttons, penTool, eraserTool, true)
}

func (r *Router) down(id int, kind string, buttons int, penTool, eraserTool, penDraws bool) Route {
	if c, ok := r.active[id]; ok {
		return c.route
	}
	if r.active == nil {
		r.active = map[int]contact{}
	}
	c := contact{}
	switch kind {
	case "pen":
		if buttons&33 != 0 {
			c.pen = true
			r.pens++
			for id, active := range r.active {
				if active.held {
					r.revoked = append(r.revoked, id)
				}
				if active.route == Gesture || active.held {
					active.route, active.held = Ignore, false
					r.active[id] = active
				}
			}
			c.route = Gesture
			if penDraws {
				c.route = Draw
			}
			if eraserTool || (penDraws && buttons&32 != 0) { // the eraser end follows the tool
				c.route = Erase
			}
		}
	case "touch":
		if r.pens > 0 {
			break
		}
		c.finger, c.route = true, Gesture
		alone := true
		for id, other := range r.active {
			if !other.finger || other.route == Ignore {
				continue
			}
			alone = false
			if other.held {
				other.route, other.held = Gesture, false
				r.active[id] = other
				r.revoked = append(r.revoked, id)
			}
		}
		if alone && penTool {
			c.route = Draw
		}
		if alone && eraserTool {
			c.route = Erase
		}
		c.held = c.route != Gesture
	case "mouse":
		if buttons&1 != 0 && r.pens == 0 {
			c.route = Gesture
			if penTool {
				c.route = Draw
			}
			if eraserTool {
				c.route = Erase
			}
		}
	}
	r.active[id] = c
	return c.route
}

// Route returns the route fixed at down; unknown/hover pointers are ignored.
func (r *Router) Route(id int) Route { return r.active[id].route }

// Up releases only this contact, preserving other fingers and rejected palms.
func (r *Router) Up(id int) {
	if r.active[id].pen {
		r.pens--
	}
	delete(r.active, id)
}

// Provisional reports a finger that draws or erases. Its output must be held
// until up because a second finger or a pen can still revoke it.
func (r *Router) Provisional(id int) bool { return r.active[id].held }

// TakeRevoked returns and forgets finger contacts whose stroke or erasure was
// revoked since the last call. The caller discards their unsent output.
func (r *Router) TakeRevoked() []int {
	ids := r.revoked
	r.revoked = nil
	return ids
}

// TakeLifted returns and forgets finger contacts that lifted while their
// stroke or erasure was still valid. Only these release held output.
func (r *Router) TakeLifted() []int {
	ids := r.lifted
	r.lifted = nil
	return ids
}

// Cancel releases every contact after loss of focus or a tool switch. Fingers
// still inking are revoked, so their held output is discarded.
func (r *Router) Cancel() {
	for id, c := range r.active {
		if c.held {
			r.revoked = append(r.revoked, id)
		}
	}
	r.active = nil
	r.pens = 0
	r.lifted = nil
}

// Sample carries one browser Pointer Event without a dependency on syscall/js.
// X/Y and Width/Height are CSS canvas coordinates and bounds.
type Sample struct {
	Kind, PointerType   string
	ID, Buttons         int
	X, Y, Width, Height float64
	Point               Point
}

// Input is the frame's routing boundary. It cancels scene gestures when a
// pen lands and maps ink through the camera captured at this contact's down.
func (r *Router) Input(s *scene.Scene, e Sample, screen camera.Point, penTool, eraserTool bool) (Route, camera.Point) {
	return r.InputTool(s, e, screen, penTool, eraserTool, true)
}

// InputTool keeps physical pen identity and palm rejection even when the
// current tool uses the pen for gestures instead of drawing.
func (r *Router) InputTool(s *scene.Scene, e Sample, screen camera.Point, penTool, eraserTool, penDraws bool) (Route, camera.Point) {
	if e.Kind == "blur" {
		r.Cancel()
		s.Abort()
		return Ignore, camera.Point{}
	}
	route := r.Route(e.ID)
	if e.Kind == "pointerdown" {
		revoked := len(r.revoked)
		route = r.down(e.ID, e.PointerType, e.Buttons, penTool, eraserTool, penDraws)
		c := r.active[e.ID]
		c.cam = s.Cam
		r.active[e.ID] = c
		if c.pen {
			s.Abort()
		}
		// A finger stroke revoked by a second finger joins it in a pinch.
		for _, id := range r.revoked[revoked:] {
			if c := r.active[id]; c.route == Gesture {
				s.Down(id, c.at)
			}
		}
		if route == Gesture {
			s.Down(e.ID, screen)
		}
	}
	if c, ok := r.active[e.ID]; ok {
		c.at = screen
		r.active[e.ID] = c
	}
	world := s.Cam.ToWorld(screen)
	if route == Draw || route == Erase {
		world = r.active[e.ID].cam.ToWorld(screen)
	}
	if route == Gesture {
		switch e.Kind {
		case "pointermove":
			s.Move(e.ID, screen)
		case "pointerup":
			s.Move(e.ID, screen)
			s.Up(e.ID)
		case "pointercancel", "lostpointercapture":
			s.Abort()
		}
	}
	switch e.Kind {
	case "pointerup", "pointercancel", "lostpointercapture":
		if r.active[e.ID].held {
			if e.Kind == "pointerup" {
				r.lifted = append(r.lifted, e.ID)
			} else {
				r.revoked = append(r.revoked, e.ID)
			}
		}
		r.Up(e.ID)
	}
	return route, world
}
