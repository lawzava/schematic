// Package inkmodel contains the pure geometry and pointer policy for
// non-semantic canvas annotations. Coordinates are world dp.
package inkmodel

import (
	"encoding/json"
	"fmt"
	"math"
)

// Point retains the Pointer Events pressure and tilt for one sample.
type Point struct {
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Pressure float64 `json:"pressure"`
	TiltX    float64 `json:"tiltX"`
	TiltY    float64 `json:"tiltY"`
}

// Stroke is the UI-owned encoding of one ink row's opaque strokes field.
type Stroke struct {
	Points []Point `json:"points"`
}

// MaxPoints bounds raw sampling, simplification work and each ink.add body.
const MaxPoints = 2000

// Append splits a long contact into bounded strokes. The shared endpoint
// joins adjacent chunks without losing pressure or tilt at the seam.
func (s *Stroke) Append(p Point) (Stroke, bool) {
	if len(s.Points) >= MaxPoints {
		completed := *s
		s.Points = []Point{s.Points[len(s.Points)-1], p}
		return completed, true
	}
	s.Points = append(s.Points, p)
	return Stroke{}, false
}

// Width is the full line width in world dp, weighted by normalized pressure.
func Width(pressure float64) float64 {
	if math.IsNaN(pressure) {
		pressure = .5
	}
	return 1 + 3*max(0, min(1, pressure))
}

// Decode validates a stored stroke. Other clients may store opaque encodings;
// unsupported rows are left in the model and are not rendered by this UI.
func Decode(b []byte) (Stroke, error) {
	var s Stroke
	if err := json.Unmarshal(b, &s); err != nil {
		return Stroke{}, err
	}
	if len(s.Points) == 0 {
		return Stroke{}, fmt.Errorf("ink: missing points")
	}
	for _, p := range s.Points {
		for _, v := range []float64{p.X, p.Y, p.Pressure, p.TiltX, p.TiltY} {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return Stroke{}, fmt.Errorf("ink: non-finite point")
			}
		}
		if p.Pressure < 0 || p.Pressure > 1 || math.Abs(p.TiltX) > 90 || math.Abs(p.TiltY) > 90 {
			return Stroke{}, fmt.Errorf("ink: invalid pressure or tilt")
		}
	}
	return s, nil
}

func distance(p, a, b Point) (float64, float64) {
	dx, dy := b.X-a.X, b.Y-a.Y
	t := 0.0
	if d := dx*dx + dy*dy; d > 0 {
		t = max(0, min(1, ((p.X-a.X)*dx+(p.Y-a.Y)*dy)/d))
	}
	return math.Hypot(p.X-a.X-t*dx, p.Y-a.Y-t*dy), t
}

// Simplify uses Ramer-Douglas-Peucker, retaining endpoints, corners and
// pressure peaks whose width differs by more than .25 dp from interpolation.
// An explicit stack avoids recursive overflow on long scribbles.
func Simplify(points []Point, tolerance float64) []Point {
	if len(points) < 3 {
		return append([]Point(nil), points...)
	}
	keep := make([]bool, len(points))
	keep[0], keep[len(points)-1] = true, true
	stack := [][2]int{{0, len(points) - 1}}
	tolerance = max(tolerance, 1e-9)
	for len(stack) > 0 {
		ends := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		a, b := ends[0], ends[1]
		best, idx := 1.0, -1
		for i := a + 1; i < b; i++ {
			d, t := distance(points[i], points[a], points[b])
			interpolated := Width(points[a].Pressure)*(1-t) + Width(points[b].Pressure)*t
			score := max(d/tolerance, math.Abs(Width(points[i].Pressure)-interpolated)/.25)
			if score > best {
				best, idx = score, i
			}
		}
		if idx >= 0 {
			keep[idx] = true
			stack = append(stack, [2]int{a, idx}, [2]int{idx, b})
		}
	}
	out := make([]Point, 0, len(points))
	for i, p := range points {
		if keep[i] {
			out = append(out, p)
		}
	}
	return out
}

func segments(a, b, c, d Point) float64 {
	ux, uy := b.X-a.X, b.Y-a.Y
	vx, vy := d.X-c.X, d.Y-c.Y
	cross := ux*vy - uy*vx
	if cross != 0 {
		wx, wy := c.X-a.X, c.Y-a.Y
		t, u := (wx*vy-wy*vx)/cross, (wx*uy-wy*ux)/cross
		if t >= 0 && t <= 1 && u >= 0 && u <= 1 {
			return 0
		}
	}
	d1, _ := distance(a, c, d)
	d2, _ := distance(b, c, d)
	d3, _ := distance(c, a, b)
	d4, _ := distance(d, a, b)
	return min(d1, d2, d3, d4)
}

// Hit tests the whole swept eraser segment, including the stroke's pressure
// width. Fast motion cannot skip a thin line between samples.
func Hit(s Stroke, from, to Point, radius float64) bool {
	for i, p := range s.Points {
		q := p
		if i > 0 {
			q = s.Points[i-1]
		}
		if segments(from, to, p, q) <= max(0, radius)+max(Width(p.Pressure), Width(q.Pressure))/2 {
			return true
		}
	}
	return false
}
