package camera

import "math"

// Contain moves the camera as little as it can so that the world rectangle r
// lies inside view (screen), margin clear of its edges. When r fits at the
// current zoom the camera only pans, and only along an axis where r is out of
// view. Otherwise it zooms out, never below floor, to the largest zoom that
// fits and centres r. It never zooms in. ok is false, and the camera is
// unchanged, when the view is empty or r does not fit even at floor.
func (c Camera) Contain(r, view Rect, margin, floor float64) (Camera, bool) {
	vw, vh := view.X1-view.X0-2*margin, view.Y1-view.Y0-2*margin
	w, h := r.X1-r.X0, r.Y1-r.Y0
	if vw <= 0 || vh <= 0 {
		return c, false
	}
	// Content already in view stays put, also when rounding puts an edge a
	// hair outside the margin after an earlier Contain.
	const eps = 1e-6
	tl, br := c.ToScreen(Point{r.X0, r.Y0}), c.ToScreen(Point{r.X1, r.Y1})
	if tl.X >= view.X0+margin-eps && tl.Y >= view.Y0+margin-eps && br.X <= view.X1-margin+eps && br.Y <= view.Y1-margin+eps {
		return c, true
	}
	if w*c.Zoom <= vw && h*c.Zoom <= vh {
		return c.Reveal(Point{r.X0, r.Y0}, Point{w, h}, view, margin), true
	}
	z := c.Zoom
	if w > 0 {
		z = math.Min(z, vw/w)
	}
	if h > 0 {
		z = math.Min(z, vh/h)
	}
	if z < floor {
		return c, false
	}
	return Camera{
		X:    (view.X0+view.X1)/2 - (r.X0+w/2)*z,
		Y:    (view.Y0+view.Y1)/2 - (r.Y0+h/2)*z,
		Zoom: z,
	}, true
}

// FitIn is FitReadable for a view that does not start at the screen origin:
// the part of the canvas that the chrome leaves free.
func FitIn(r, view Rect, margin float64) Camera {
	c := FitReadable(r.X0, r.Y0, r.X1-r.X0, r.Y1-r.Y0, view.X1-view.X0, view.Y1-view.Y0, margin)
	c.X += view.X0
	c.Y += view.Y0
	return c
}
