package camera

import "math"

// ReadableZoom is the smallest zoom a fit may use. Block text keeps a floor
// size on screen (BlockTextLayout) and edge labels never drop below
// MinLabelSize (LabelSize). It is low enough that two default blocks side by
// side (480 dp) fit the width of a 390 px phone (issue #72), and the two
// columns of the automatic grid (448 dp, model/grid) a 360 px one (#125).
const ReadableZoom = 0.75

// MinLabelSize is the smallest edge label text size, in CSS px: the floor of
// a block's small text (issue #106).
const MinLabelSize = MinBlockSmallSize

// LabelSize is the text size of an edge label at the zoom: 11 dp, but never
// less than MinLabelSize on screen, so a zoomed-out view keeps it legible.
func LabelSize(zoom float64) float64 { return math.Max(11*zoom, MinLabelSize) }

// FitReadable is Fit with a floor on the zoom. When the content fits at a
// readable zoom the result equals Fit. When it does not, the zoom stays at
// ReadableZoom and each axis that overflows the view starts at the margin
// (so the first blocks are in view and the user pans for the rest), while an
// axis that fits stays centred.
func FitReadable(x, y, w, h, viewW, viewH, margin float64) Camera {
	c := Fit(x, y, w, h, viewW, viewH, margin)
	if c.Zoom >= ReadableZoom {
		return c
	}
	z := ReadableZoom
	axis := func(start, size, view float64) float64 {
		if size*z <= view-2*margin {
			return (view-size*z)/2 - start*z
		}
		return margin - start*z
	}
	return Camera{X: axis(x, w, viewW), Y: axis(y, h, viewH), Zoom: z}
}
