package camera

// Rect is a screen rectangle: X0, Y0 top left, X1, Y1 bottom right.
type Rect struct{ X0, Y0, X1, Y1 float64 }

// Reveal pans the view, never zooming, so that the world rectangle at origin
// with the given size lies inside view, margin away from its edges. A block
// that is already inside stays where it is; one that is larger than the view
// is aligned to its top left.
func (c Camera) Reveal(origin, size Point, view Rect, margin float64) Camera {
	if view.X1 <= view.X0 || view.Y1 <= view.Y0 {
		return c
	}
	tl := c.ToScreen(origin)
	w, h := size.X*c.Zoom, size.Y*c.Zoom
	c.X += shift(tl.X, w, view.X0+margin, view.X1-margin)
	c.Y += shift(tl.Y, h, view.Y0+margin, view.Y1-margin)
	return c
}

// shift is how far to move a span [start, start+length] to lie within [lo, hi].
func shift(start, length, lo, hi float64) float64 {
	switch {
	case length > hi-lo || start < lo:
		return lo - start
	case start+length > hi:
		return hi - (start + length)
	}
	return 0
}
