// Package camera holds the pan and zoom math of the canvas. It is pure so it
// can be tested without a browser.
//
// A camera maps world points to screen points: screen = world*Zoom + (X, Y).
// Screen units are whatever the caller feeds in (the UI uses dp).
package camera

import "math"

const (
	MinZoom = 0.2
	MaxZoom = 5.0

	// wheelSensitivity turns wheel deltaY into a zoom exponent.
	wheelSensitivity = 0.0015
)

// Point is a 2D point or vector.
type Point struct{ X, Y float64 }

func (p Point) add(q Point) Point { return Point{p.X + q.X, p.Y + q.Y} }
func (p Point) mid(q Point) Point { return Point{(p.X + q.X) / 2, (p.Y + q.Y) / 2} }
func (p Point) dist(q Point) float64 {
	return math.Hypot(p.X-q.X, p.Y-q.Y)
}

// Camera is the view transform.
type Camera struct {
	X, Y float64 // screen position of the world origin
	Zoom float64
}

// New returns the identity camera.
func New() Camera { return Camera{Zoom: 1} }

func (c Camera) ToScreen(p Point) Point {
	return Point{p.X*c.Zoom + c.X, p.Y*c.Zoom + c.Y}
}

func (c Camera) ToWorld(p Point) Point {
	return Point{(p.X - c.X) / c.Zoom, (p.Y - c.Y) / c.Zoom}
}

// Panned moves the view by a screen-space delta.
func (c Camera) Panned(dx, dy float64) Camera {
	c.X += dx
	c.Y += dy
	return c
}

func clampZoom(z float64) float64 {
	return math.Min(math.Max(z, MinZoom), MaxZoom)
}

// ZoomAt multiplies the zoom by factor, keeping the world point under the
// screen point focus where it is. The zoom is clamped to [MinZoom, MaxZoom].
func (c Camera) ZoomAt(focus Point, factor float64) Camera {
	return c.zoomTo(focus, clampZoom(c.Zoom*factor))
}

func (c Camera) zoomTo(focus Point, zoom float64) Camera {
	w := c.ToWorld(focus)
	c.Zoom = zoom
	c.X = focus.X - w.X*zoom
	c.Y = focus.Y - w.Y*zoom
	return c
}

// WheelZoom zooms about focus for a wheel delta. Negative deltaY (scrolling
// up) zooms in.
func (c Camera) WheelZoom(focus Point, deltaY float64) Camera {
	return c.ZoomAt(focus, math.Exp(-deltaY*wheelSensitivity))
}

// Fit returns a camera that shows the world rectangle (x, y, w, h) centred in
// a view of viewW by viewH, with margin on every side. It never zooms in past
// 1, so a small drawing is not blown up.
func Fit(x, y, w, h, viewW, viewH, margin float64) Camera {
	zoom := 1.0
	if w > 0 && h > 0 {
		zoom = math.Min(zoom, math.Min((viewW-2*margin)/w, (viewH-2*margin)/h))
	}
	zoom = clampZoom(zoom)
	return Camera{
		X:    (viewW-w*zoom)/2 - x*zoom,
		Y:    (viewH-h*zoom)/2 - y*zoom,
		Zoom: zoom,
	}
}

// Pinch updates the camera for a two-finger gesture. The fingers moved from
// (a0, b0) to (a1, b1). The world point that was under the old midpoint ends
// up under the new midpoint, and the zoom changes by the ratio of finger
// distances, so a pinch also pans when both fingers translate.
func (c Camera) Pinch(a0, b0, a1, b1 Point) Camera {
	m0, m1 := a0.mid(b0), a1.mid(b1)
	zoom := c.Zoom
	if d0, d1 := a0.dist(b0), a1.dist(b1); d0 > 1e-6 && d1 > 1e-6 {
		zoom = clampZoom(c.Zoom * d1 / d0)
	}
	w := c.ToWorld(m0)
	c.Zoom = zoom
	c.X = m1.X - w.X*zoom
	c.Y = m1.Y - w.Y*zoom
	return c
}
