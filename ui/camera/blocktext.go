package camera

import "math"

// The text of a block (issue #106). Each line is drawn at its world size
// times the zoom, but never smaller than a floor on screen, so the text stays
// legible at any zoom a fit can choose (ReadableZoom) and below it. Text never
// grows past its world size times the zoom. Sizes are in screen dp, which
// are CSS px in the browser.
const (
	// BlockNameSize and BlockSmallSize are the world sizes of the name and of
	// the kind label and intent snippet.
	BlockNameSize  = 15
	BlockSmallSize = 11
	// MinBlockNameSize and MinBlockSmallSize are the floors on screen.
	MinBlockNameSize  = 12
	MinBlockSmallSize = 11
	// LineHeight is the height of a line over its text size; it is Gio's
	// default line height scale.
	LineHeight = 1.2
	// IntentLines is the most lines the intent snippet takes.
	IntentLines = 2
)

// TextLine places one text line of a block, in screen dp from the block's
// top left corner. Lines is 0 when the line is not drawn.
type TextLine struct {
	Size   float64 // text size
	Top    float64
	Height float64 // Lines line heights
	Lines  int
}

// BlockText is where a block's kind label, name and intent snippet go.
type BlockText struct {
	Kind, Name, Intent TextLine
}

// BlockTextLayout lays out the text of a w by h dp block at the zoom. At zoom
// 1 and above it is the world layout scaled: kind label at 9 dp, name at
// 31 dp, intent at 56 dp, at most two intent lines above a 6 dp bottom
// margin. Below that the lines keep their floor sizes; the rows close up when
// that keeps more intent lines, and when a line does not fit the block the
// intent snippet goes first, then the kind label. The name always stays; on
// its own it is centred.
func BlockTextLayout(zoom, w, h float64) BlockText {
	z := zoom
	kind := math.Max(BlockSmallSize*z, MinBlockSmallSize)
	name := math.Max(BlockNameSize*z, MinBlockNameSize)
	intent := kind
	bottom := (h - 6) * z

	lay := func(spread bool) BlockText {
		// row is the distance from one line's top to the next: the world
		// distance when the rows are spread, else the line and a small gap.
		row := func(world, size float64) float64 {
			r := LineHeight*size + 2*z
			if spread {
				r = math.Max(world*z, r)
			}
			return r
		}
		t := BlockText{
			Kind: TextLine{Size: kind, Top: 9 * z, Height: LineHeight * kind, Lines: 1},
			Name: TextLine{Size: name, Height: LineHeight * name, Lines: 1},
		}
		t.Name.Top = t.Kind.Top + row(22, kind)
		top := t.Name.Top + row(25, name)
		if n := min(IntentLines, int(math.Floor((bottom-top)/(LineHeight*intent)+1e-9))); n > 0 {
			t.Intent = TextLine{Size: intent, Top: top, Height: float64(n) * LineHeight * intent, Lines: n}
		}
		return t
	}
	t := lay(true)
	// The rows close up only below zoom 1; at 1 and above nothing moves.
	if c := lay(false); z < 1 && c.Intent.Lines > t.Intent.Lines {
		t = c
	}
	if t.Name.Top+t.Name.Height > bottom+1e-9 {
		t.Kind, t.Intent = TextLine{}, TextLine{}
		t.Name.Top = (h*z - t.Name.Height) / 2
	}
	return t
}
