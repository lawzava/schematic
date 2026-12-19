package camera

import "testing"

// Review of #117 (F2): closing the phone sheet returns the camera the sheet's
// reveal moved, but never overrides a pan the person made while it was open,
// and nothing else moves it afterwards.
func TestAfterSheetClosed(t *testing.T) {
	before := Camera{X: 0, Y: 240, Zoom: 0.75}
	after := Camera{X: 0, Y: -100, Zoom: 0.75}
	panned := Camera{X: -300, Y: -100, Zoom: 0.75}
	cases := []struct {
		name  string
		saved bool
		now   Camera
		want  Camera
	}{
		{"untouched: back to before the reveal", true, after, before},
		{"panned while open: left alone", true, panned, panned},
		{"no reveal saved: left alone", false, after, after},
	}
	for _, c := range cases {
		if got := AfterSheetClosed(c.saved, before, after, c.now); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}
