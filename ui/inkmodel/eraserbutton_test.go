package inkmodel

import "testing"

// The pen's eraser end follows the active tool: it erases where a pen draws
// (Select, Pen) and with the Eraser tool, and pans or links otherwise.
func TestPenEraserButtonFollowsTool(t *testing.T) {
	cases := []struct {
		name                 string
		eraserTool, penDraws bool
		want                 Route
	}{
		{"select or pen tool: eraser end erases", false, true, Erase},
		{"eraser tool: erases", true, false, Erase},
		{"hand or connect tool: eraser end gestures", false, false, Gesture},
	}
	for _, c := range cases {
		var r Router
		if got := r.down(1, "pen", 32, false, c.eraserTool, c.penDraws); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
