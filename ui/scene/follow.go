package scene

import (
	"time"

	"github.com/lawzava/schematic/ui/camera"
)

// Follow moves the camera for a short while without the person asking
// (issue #72): after the first snapshot it fits all blocks into the free
// canvas and refits while the chrome around it settles (the prompt bar, for
// one, appears only after a request); after a snapshot adds blocks it keeps
// them in view while a prompt result or a sheet opens beside them.
//
// Any sign of the person ends it for good, before it can move the camera
// again: a press on the canvas (Scene.Presses), activity the caller counts
// (typing or focusing a field in the chrome), a camera change it did not
// make, or a gesture in progress. Time is passed in; Follow reads no clock.
type Follow struct {
	active   bool
	fit      bool     // fit all blocks, again whenever the view changes
	ids      []string // otherwise, keep these blocks in view
	until    time.Time
	activity int           // the caller's activity count when armed
	presses  int           // Scene.Presses when armed
	cam      camera.Camera // the camera as Follow last left it
	view     camera.Rect   // the view of the last fit
}

// Fit arms the first fit: Step fits all blocks into the view, and fits again
// when the view changes, until d has passed or the person acts.
func (f *Follow) Fit(s *Scene, now time.Time, d time.Duration, activity int) {
	*f = Follow{active: true, fit: true, until: now.Add(d), activity: activity, presses: s.Presses, cam: s.Cam}
}

// Show arms keeping the blocks with the IDs in view until d has passed or
// the person acts. It replaces a fit still in progress.
func (f *Follow) Show(s *Scene, ids []string, now time.Time, d time.Duration, activity int) {
	*f = Follow{active: true, ids: append([]string(nil), ids...), until: now.Add(d), activity: activity, presses: s.Presses, cam: s.Cam}
}

// Stop ends the follow.
func (f *Follow) Stop() { f.active = false }

// Active reports whether a later Step may still move the camera.
func (f *Follow) Active() bool { return f.active }

// Step moves the camera for the follow and reports whether it moved. It
// ends the follow, without moving, once d has passed or the person has
// acted since it was armed.
func (f *Follow) Step(s *Scene, view camera.Rect, margin float64, now time.Time, activity int) bool {
	if !f.active {
		return false
	}
	if now.After(f.until) || activity != f.activity || s.Presses != f.presses || s.Cam != f.cam || !s.Idle() {
		f.active = false
		return false
	}
	before := s.Cam
	if f.fit {
		if view != f.view && len(s.Blocks) > 0 {
			s.FitViewIn(view, margin)
			f.view = view
		}
	} else {
		s.Show(f.ids, view, margin)
	}
	f.cam = s.Cam
	return s.Cam != before
}
