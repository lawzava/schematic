package chromemodel

import (
	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/scene"
)

const (
	Select  = "select"
	Hand    = "hand"
	Add     = "add"
	Connect = "connect"
	Pen     = "pen"
	Eraser  = "eraser"
	Note    = "note"
)

var ToolNames = []string{Select, Hand, Add, Connect, Pen, Eraser, Note}

// Short visible labels leave room for seven 44px targets on a phone.
func ToolLabel(mode string) string {
	switch mode {
	case Select:
		return "Select"
	case Hand:
		return "Hand"
	case Add:
		return "Add"
	case Connect:
		return "Link"
	case Pen:
		return "Pen"
	case Eraser:
		return "Erase"
	case Note:
		return "Note"
	}
	return ""
}

type Pair struct{ From, To string }
type Tools struct {
	mode     string
	source   string
	pointer  int
	contacts map[int]bool
	hand     scene.Scene
	rejected *scene.Edge
}

func (t *Tools) Mode() string {
	if t.mode == "" {
		return Select
	}
	return t.mode
}
func (t *Tools) Set(mode string) bool {
	for _, m := range ToolNames {
		if mode == m {
			t.mode = mode
			t.rejected = nil
			t.source = ""
			t.contacts = nil
			t.hand.Abort()
			return true
		}
	}
	return false
}

// Reject retains a failed attempt only while the connection tool is active.
func (t *Tools) Reject(pair Pair, reason string) {
	if t.Mode() == Connect && pair.From != "" && pair.To != "" && pair.From != pair.To {
		t.rejected = &scene.Edge{ID: "attempt", From: pair.From, To: pair.To, Invalid: true, Message: reason}
	}
}
func (t *Tools) InvalidEdge() *scene.Edge { return t.rejected }
func (t *Tools) ClearRejection()          { t.rejected = nil }

func Hit(s *scene.Scene, p camera.Point) string {
	w := s.Cam.ToWorld(p)
	for i := len(s.Blocks) - 1; i >= 0; i-- {
		b := s.Blocks[i]
		if w.X >= b.X && w.X <= b.X+b.W && w.Y >= b.Y && w.Y <= b.Y+b.H {
			return b.ID
		}
	}
	return ""
}

// Input consumes hand and connect contacts before the ink/selection router.
func (t *Tools) Input(s *scene.Scene, kind string, id int, p camera.Point) Pair {
	if kind == "blur" {
		t.source = ""
		t.contacts = nil
		t.hand.Abort()
		return Pair{}
	}
	switch t.Mode() {
	case Hand:
		t.hand.Cam = s.Cam
		switch kind {
		case "pointerdown":
			t.hand.Down(id, p)
		case "pointermove":
			t.hand.Move(id, p)
		case "pointerup":
			t.hand.Move(id, p)
			t.hand.Up(id)
		case "pointercancel", "lostpointercapture":
			t.hand.Abort()
		}
		s.Cam = t.hand.Cam
	case Connect:
		switch kind {
		case "pointerdown":
			if t.contacts == nil {
				t.contacts = map[int]bool{}
			}
			t.contacts[id] = true
			if len(t.contacts) > 1 {
				t.source = ""
				return Pair{}
			}
			if t.source == "" {
				t.source = Hit(s, p)
				t.pointer = id
			}
		case "pointerup":
			delete(t.contacts, id)
			if id == t.pointer {
				pair := Pair{t.source, Hit(s, p)}
				t.source = ""
				if pair.From != "" && pair.To != "" && pair.From != pair.To {
					return pair
				}
			}
		case "pointercancel", "lostpointercapture":
			delete(t.contacts, id)
			if id == t.pointer {
				t.source = ""
			}
		}
	}
	return Pair{}
}
