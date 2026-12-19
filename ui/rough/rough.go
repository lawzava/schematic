// Package rough generates hand-drawn looking strokes: seeded jitter, double
// strokes and slightly bowed lines. It is pure and deterministic, so the same
// seed always gives the same drawing, and tests can pin it.
//
// Every stroke is a polyline in the caller's coordinates. Jitter comes from a
// small splitmix64 generator (not math/rand), so the output does not depend on
// the Go version.
//
// The random draws for one stroke do not depend on the geometry, so dragging
// a block moves its edges smoothly instead of re-rolling their wobble.
package rough

import "math"

// Point is a 2D point.
type Point struct{ X, Y float64 }

// Stroke is a polyline.
type Stroke []Point

// Seed derives a seed from an ID (FNV-1a, 64 bit).
func Seed(id string) uint64 {
	h := uint64(0xcbf29ce484222325)
	for i := 0; i < len(id); i++ {
		h ^= uint64(id[i])
		h *= 0x100000001b3
	}
	return h
}

type rng struct{ s uint64 }

func newRNG(seed uint64) *rng { return &rng{s: seed} }

func (r *rng) next() uint64 {
	r.s += 0x9e3779b97f4a7c15
	z := r.s
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// sym returns a value in [-1, 1).
func (r *rng) sym() float64 {
	return float64(r.next()>>11)/float64(1<<52) - 1
}

// derive mixes a seed with a stream number.
func derive(seed uint64, stream uint64) uint64 {
	return newRNG(seed ^ (stream * 0xd6e8feb86659fd93)).next()
}

func jitterFor(length float64) float64 { return math.Min(2.5, 0.8+length*0.01) }
func bowFor(length float64) float64    { return math.Min(3.5, length*0.025) }

// curve samples a bowed segment from a to b. bow is the largest sideways
// deviation of the curve; noise adds a small tremor to inner points.
func curve(a, b Point, bow float64, noise *rng) Stroke {
	dx, dy := b.X-a.X, b.Y-a.Y
	l := math.Hypot(dx, dy)
	if l < 1e-9 {
		return Stroke{a, b}
	}
	nx, ny := -dy/l, dx/l
	c := Point{(a.X+b.X)/2 + nx*bow*2, (a.Y+b.Y)/2 + ny*bow*2}
	n := max(3, int(math.Ceil(l/5)))
	out := make(Stroke, 0, n+1)
	for i := 0; i <= n; i++ {
		t := float64(i) / float64(n)
		u := 1 - t
		p := Point{
			u*u*a.X + 2*u*t*c.X + t*t*b.X,
			u*u*a.Y + 2*u*t*c.Y + t*t*b.Y,
		}
		tx, ty := noise.sym(), noise.sym()
		if i > 0 && i < n {
			p.X += tx * 0.25
			p.Y += ty * 0.25
		}
		out = append(out, p)
	}
	return out
}

// pass draws one wobbly stroke from a to b using seed.
func pass(seed uint64, a, b Point) Stroke {
	r := newRNG(seed)
	l := math.Hypot(b.X-a.X, b.Y-a.Y)
	j := jitterFor(l)
	a.X += r.sym() * j
	a.Y += r.sym() * j
	b.X += r.sym() * j
	b.Y += r.sym() * j
	bow := r.sym() * bowFor(l)
	return curve(a, b, bow, newRNG(derive(seed, 99)))
}

// Line draws a hand-drawn line from a to b as two overlapping strokes.
func Line(seed uint64, a, b Point) []Stroke {
	return []Stroke{
		pass(derive(seed, 1), a, b),
		pass(derive(seed, 2), a, b),
	}
}

// Rect draws a hand-drawn rectangle as two overlapping closed outlines. Each
// outline starts at the top-left corner and overshoots it a little when it
// closes, like a pen.
func Rect(seed uint64, x, y, w, h float64) []Stroke {
	corners := [4]Point{{x, y}, {x + w, y}, {x + w, y + h}, {x, y + h}}
	out := make([]Stroke, 0, 2)
	for k := uint64(1); k <= 2; k++ {
		r := newRNG(derive(seed, 10+k))
		var j [5]Point
		for i := 0; i < 5; i++ {
			c := corners[i%4]
			amp := jitterFor(math.Min(w, h))
			j[i] = Point{c.X + r.sym()*amp, c.Y + r.sym()*amp}
		}
		var s Stroke
		for i := 0; i < 4; i++ {
			l := math.Hypot(j[i+1].X-j[i].X, j[i+1].Y-j[i].Y)
			side := curve(j[i], j[i+1], r.sym()*bowFor(l), newRNG(derive(seed, 20+k*4+uint64(i))))
			if i > 0 {
				side = side[1:] // shared corner
			}
			s = append(s, side...)
		}
		out = append(out, s)
	}
	return out
}

// CleanRect is the clean-mode rectangle: one exact closed outline.
func CleanRect(x, y, w, h float64) []Stroke {
	return []Stroke{{{x, y}, {x + w, y}, {x + w, y + h}, {x, y + h}, {x, y}}}
}

// CleanArrow is the clean-mode arrow: a straight shaft and two barbs at b.
func CleanArrow(a, b Point) []Stroke {
	out := []Stroke{{a, b}}
	dx, dy := b.X-a.X, b.Y-a.Y
	l := math.Hypot(dx, dy)
	if l < 1e-9 {
		return out
	}
	ux, uy := dx/l, dy/l
	head := math.Min(14, l*0.4)
	const spread = 0.45 // radians
	for _, sign := range []float64{1, -1} {
		sin, cos := math.Sincos(sign * spread)
		bx, by := -ux, -uy
		out = append(out, Stroke{b, {b.X + (bx*cos-by*sin)*head, b.Y + (bx*sin+by*cos)*head}})
	}
	return out
}

// Arrow draws a hand-drawn arrow from a to b: two shaft strokes then two
// barbs at b.
func Arrow(seed uint64, a, b Point) []Stroke {
	out := Line(seed, a, b)
	dx, dy := b.X-a.X, b.Y-a.Y
	l := math.Hypot(dx, dy)
	if l < 1e-9 {
		return out
	}
	ux, uy := dx/l, dy/l
	head := math.Min(14, l*0.4)
	const spread = 0.45 // radians
	for i, sign := range []float64{1, -1} {
		sin, cos := math.Sincos(sign * spread)
		// Rotate the reversed shaft direction by +-spread.
		bx, by := -ux, -uy
		end := Point{b.X + (bx*cos-by*sin)*head, b.Y + (bx*sin+by*cos)*head}
		out = append(out, pass(derive(seed, 30+uint64(i)), b, end))
	}
	return out
}
