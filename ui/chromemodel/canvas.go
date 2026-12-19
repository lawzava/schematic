package chromemodel

import (
	"strconv"
	"strings"

	"github.com/lawzava/schematic/ui/camera"
)

// Minimum free canvas, in CSS px, that a chrome region may leave when
// CanvasView cuts it away. A region that would leave less (a phone panel that
// covers nearly the whole canvas) is an overlay the person closes, so the
// canvas under it still counts.
const (
	minCanvasW = 160
	minCanvasH = 120
)

// CanvasView is the part of a width by height viewport that the chrome
// leaves free for the canvas: for each region on screen (top bar, toolbar,
// prompt bar, an open sheet or panel) it cuts away the side of the view that
// region sits on, keeping the larger rest. Boxes without size are hidden and
// ignored. The result is in CSS px, which are the canvas's screen dp.
func CanvasView(width, height float64, covers []Box) camera.Rect {
	r := camera.Rect{X1: width, Y1: height}
	for _, b := range covers {
		if b.W <= 0 || b.H <= 0 {
			continue
		}
		x0, y0, x1, y1 := b.X, b.Y, b.X+b.W, b.Y+b.H
		if x1 <= r.X0 || x0 >= r.X1 || y1 <= r.Y0 || y0 >= r.Y1 {
			continue
		}
		cuts := []camera.Rect{
			{X0: r.X0, Y0: max(r.Y0, y1), X1: r.X1, Y1: r.Y1}, // below the region
			{X0: r.X0, Y0: r.Y0, X1: r.X1, Y1: min(r.Y1, y0)}, // above it
			{X0: max(r.X0, x1), Y0: r.Y0, X1: r.X1, Y1: r.Y1}, // right of it
			{X0: r.X0, Y0: r.Y0, X1: min(r.X1, x0), Y1: r.Y1}, // left of it
		}
		best, area := r, -1.0
		for _, c := range cuts {
			if a := (c.X1 - c.X0) * (c.Y1 - c.Y0); a > area {
				best, area = c, a
			}
		}
		if best.X1-best.X0 >= minCanvasW && best.Y1-best.Y0 >= minCanvasH {
			r = best
		}
	}
	return r
}

// BlockRevealView uses the live sheet bounds even on the opening frame,
// before the chrome has included the inspector in its free canvas.
func BlockRevealView(width, height, below float64, sheet Box) camera.Rect {
	view := camera.Rect{Y0: below, X1: width, Y1: height}
	if width <= 600 {
		view.Y1 = sheet.Y
	} else {
		view.X1 = sheet.X
	}
	return view
}

// RevealView is the screen rectangle a reveal keeps a block or an edge in:
// the one asked for (clear of the sheet or panel that opened it), cut to the
// free canvas so the toolbar and the prompt bar never cover it, however wide
// they are (issue #126). When the free canvas is not measured yet, or the cut
// would leave less than minCanvasW by minCanvasH, the asked one stands.
func RevealView(asked, free camera.Rect) camera.Rect {
	r := camera.Rect{X0: max(asked.X0, free.X0), Y0: max(asked.Y0, free.Y0), X1: min(asked.X1, free.X1), Y1: min(asked.Y1, free.Y1)}
	if free.X1 <= free.X0 || free.Y1 <= free.Y0 || r.X1-r.X0 < minCanvasW || r.Y1-r.Y0 < minCanvasH {
		return asked
	}
	return r
}

// SlugFor derives a block slug from its display name: lower case, every run
// of other characters a single "-", trimmed. The model's slug rule is
// ^[a-z0-9][a-z0-9_-]*$. An empty result is "block". A slug in taken gets the
// first free suffix -2, -3 ...
func SlugFor(name string, taken map[string]bool) string {
	var sb strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && sb.Len() > 0 {
				sb.WriteByte('-')
			}
			sb.WriteRune(r)
			dash = false
			continue
		}
		dash = true
	}
	base := sb.String()
	if base == "" {
		base = "block"
	}
	slug := base
	for n := 2; taken[slug]; n++ {
		slug = base + "-" + strconv.Itoa(n)
	}
	return slug
}

// SlugBook remembers the slugs of accepted block adds until a snapshot has
// their blocks. A second Add before the refreshed snapshot arrives must not
// pick the same slug (review of #101).
type SlugBook struct {
	reserved map[string]string // node ID -> slug
}

// Pick is SlugFor with the reserved slugs counted as taken.
func (b *SlugBook) Pick(name string, taken map[string]bool) string {
	all := make(map[string]bool, len(taken)+len(b.reserved))
	for s := range taken {
		all[s] = true
	}
	for _, s := range b.reserved {
		all[s] = true
	}
	return SlugFor(name, all)
}

// Accept reserves the slug of the block the server accepted.
func (b *SlugBook) Accept(id, slug string) {
	if b.reserved == nil {
		b.reserved = map[string]string{}
	}
	b.reserved[id] = slug
}

// Seen drops the reservations of the blocks a snapshot has (by node ID):
// from then on the snapshot's slugs decide.
func (b *SlugBook) Seen(ids map[string]bool) {
	for id := range b.reserved {
		if ids[id] {
			delete(b.reserved, id)
		}
	}
}
