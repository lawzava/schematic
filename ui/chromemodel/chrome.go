// Package chromemodel holds the app chrome's viewport, tools, history and
// temporary editing state. It has no browser, network or clock dependencies.
package chromemodel

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/proj"
)

// Layout is the chrome geometry in CSS px. Top is the top bar's height; the
// toolbar, sheets and panels start below it. Left is where the left panels
// start, right of the toolbar, and PromptLeft where the prompt bar and its
// result start. Crowded means the right sheet does not fit beside a left
// panel or a narrowed prompt result, so only one of them is open.
type Layout struct {
	Phone, Crowded                                                bool
	Top, ToolSize, ToolbarHeight, SheetBottom, SheetTop, SheetMax float64
	Left, PromptLeft                                              float64
	width                                                         float64
}

// The regions that share the width with the right sheet (384 px wide, 8 px
// from the edge, 8 px clear of its neighbour): a left panel 320 px wide, and
// the prompt bar narrowed beside the sheet, which needs 340 px for its
// controls and leaves 404 px for the sheet.
const (
	panelWidth   = 320
	sheetRoom    = 8 + 384 + 8
	promptNeeds  = 340
	promptBeside = 404
)

// LayoutFor is the layout before the top bar has been measured.
func LayoutFor(width, height float64) Layout { return MeasuredLayout(width, height, 0) }

// MeasuredLayout places the chrome below the top bar's measured height
// (header, CSS px; 0 when not measured yet). The top bar wraps its buttons
// onto more rows when the viewport is narrow, so a fixed offset would put the
// toolbar over them.
func MeasuredLayout(width, height, header float64) Layout {
	l := Layout{Top: 64, ToolSize: 44, SheetBottom: 16, Left: 100, PromptLeft: 176, width: width}
	l.crowd()
	if width <= 600 {
		l.Phone = true
		l.Top = 88 // project and connection above one row of 44 px controls
		l.ToolbarHeight = 64
		l.SheetBottom = 72
	}
	if header > 0 {
		l.Top = math.Ceil(header)
	}
	l.SheetTop = l.Top + 8
	l.fitSheet(height)
	return l
}

func (l *Layout) crowd() {
	l.Crowded = l.width < max(l.Left+panelWidth+sheetRoom, l.PromptLeft+promptNeeds+promptBeside)
}

// BesideToolbar moves the left panels and the prompt bar right of the
// toolbar's measured right edge: on a short screen the toolbar wraps its
// tools into more columns. A one-column toolbar (right edge 97) keeps the
// defaults, 100 and 176.
func (l Layout) BesideToolbar(toolbarRight float64) Layout {
	l.Left = max(100, math.Ceil(toolbarRight)+3)
	l.PromptLeft = max(176, l.Left+8)
	l.crowd()
	return l
}

func (l *Layout) fitSheet(height float64) {
	l.SheetMax = max(0, height-l.SheetTop-l.SheetBottom-8)
	if l.Phone {
		l.SheetMax = min(l.SheetMax, .60*height)
	}
}

// Box is a rectangle in viewport CSS px.
type Box struct{ X, Y, W, H float64 }

// SheetLeft is the left edge of the block sheet: up to 384 px wide, 8 px from
// the right edge and at least 8 px right of the left regions, so it narrows
// beside a wide short-screen toolbar (on a phone it spans the width).
func (l Layout) SheetLeft(width float64) float64 {
	if l.Phone {
		return 0
	}
	return width - 8 - min(384, width-l.Left-16)
}

// PanelColumn is the horizontal extent of an open left panel: right of the
// toolbar, or the full width less 4 px on a phone.
func (l Layout) PanelColumn(width float64) (left, right float64) {
	if l.Phone {
		return 4, width - 4
	}
	return l.Left, l.Left + min(panelWidth, width-l.Left-20)
}

// BelowNotices moves the sheet and panel top below each floating notice on
// screen (the chrome notice, the upgrade notice, the toast) that reaches into
// the sheet's column, or the open panel's column when panelOpen, so a notice
// never hides behind them or covers them. headerTop is the top bar's measured
// top, the safe-area inset that the CSS adds to --sc-sheet-top itself.
func (l Layout) BelowNotices(width, height, headerTop float64, panelOpen bool, notices []Box) Layout {
	sheetLeft := l.SheetLeft(width)
	panelLeft, panelRight := l.PanelColumn(width)
	for _, n := range notices {
		if n.W <= 0 || n.H <= 0 {
			continue
		}
		inSheet := n.X+n.W > sheetLeft
		inPanel := panelOpen && n.X < panelRight && n.X+n.W > panelLeft
		if inSheet || inPanel {
			l.SheetTop = max(l.SheetTop, math.Ceil(n.Y+n.H-headerTop)+8)
		}
	}
	l.fitSheet(height)
	return l
}

// TopEdge is the viewport y below which sheets, panels and the prompt result
// may start: the header's bottom, or the bottom of a notice above the sheet.
func (l Layout) TopEdge(headerTop float64) float64 { return headerTop + l.SheetTop - 8 }

// Room is the most height a region may take between the top edge and a
// footer whose top is footerTop, both measured in the layout viewport, with
// 8 px clear at each end. Its bottom sits 8 px above the footer (--sc-pbar).
func Room(top, footerTop float64) float64 { return max(0, math.Floor(footerTop-top-16)) }

// Region is a chrome region that opens over the canvas.
type Region int

const (
	SheetRegion  Region = iota // the block inspector, on the right
	PanelRegion                // Timeline, Captures, Environment or Add, on the left
	ResultRegion               // the prompt result, above the prompt bar
)

func (r Region) String() string { return [...]string{"sheet", "panel", "result"}[r] }

// Exclusive reports whether opening a closes b. The left panels are one at a
// time, and a panel never shares space with the prompt result (both start
// right of the toolbar). The sheet sits beside either only where the layout
// is not crowded.
func (l Layout) Exclusive(a, b Region) bool {
	switch {
	case a == b:
		return a == PanelRegion
	case l.Crowded:
		return true
	default:
		return a != SheetRegion && b != SheetRegion
	}
}

// FooterRoom is how far above the bottom of a viewport of the given height
// panels and sheets stop: 8 px above the highest of the measured footer top
// edges (the prompt bar, the build label), or fallback when none is shown.
func FooterRoom(height, fallback float64, tops ...float64) float64 {
	if len(tops) == 0 {
		return fallback
	}
	return math.Ceil(height - slices.Min(tops) + 8)
}

type Actor struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Session string `json:"session"`
}

func ActorLabel(a Actor, session string) string {
	switch a.Type {
	case "user":
		if session != "" && a.Session == session {
			return "you"
		}
		if a.Session != "" {
			return "person · " + string([]rune(a.Session)[:min(8, len([]rune(a.Session)))])
		}
		return "person"
	case "agent":
		name := a.ID
		if name == "" {
			name = "agent"
		}
		if a.Session != "" {
			return name + " · " + a.Session
		}
		return name
	case "llm":
		if a.ID != "" {
			return "llm · " + string([]rune(a.ID)[:min(24, len([]rune(a.ID)))])
		}
		return "llm"
	case "system":
		return "system"
	}
	return "unknown"
}
func RelativeTime(stamp string, now time.Time) string {
	t, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return "time unavailable"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

type Entry struct {
	ID        int64           `json:"id"`
	Actor     Actor           `json:"actor"`
	Type      string          `json:"type"`
	Target    string          `json:"target"`
	Owner     string          `json:"owner,omitempty"`
	Args      json.RawMessage `json:"args"`
	CreatedAt string          `json:"createdAt"`
	// Rationale is why the change was made, when its author gave one (the
	// in-app LLM always does).
	Rationale string `json:"rationale,omitempty"`
}

func (e Entry) BlockID() string {
	if e.Owner != "" {
		return e.Owner
	}
	var a struct {
		Node, ID, From string
		Owner          string
	}
	_ = json.Unmarshal(e.Args, &a)
	switch {
	case e.Type == "layout.set" || e.Type == "note.add":
		return a.Node
	case strings.HasPrefix(e.Type, "node."):
		return e.Target
	case strings.HasPrefix(e.Type, "edge."):
		return a.From
	case e.Type == "field.reset":
		return a.Owner
	}
	return ""
}

// opWords words every op the model defines; the timeline shows the actor
// before them. TestTimelineWordsEveryOpType keeps the table complete. An
// unknown type (a newer server) keeps its spaced-out name.
var opWords = map[string]string{
	"node.add":           "added a block",
	"node.remove":        "removed a block",
	"node.rename":        "renamed a block",
	"node.configure":     "changed a block's settings",
	"node.replaceConfig": "replaced a block's settings",
	"node.setIntent":     "changed a block's intent",
	"note.add":           "added a note",
	"note.resolve":       "resolved a note",
	"ink.add":            "drew on the canvas",
	"ink.remove":         "erased a drawing",
	"edge.connect":       "connected two blocks",
	"edge.configure":     "changed a connection's settings",
	"edge.disconnect":    "removed a connection",
	"field.reset":        "reset a setting to its suggested value",
	"layout.set":         "moved a block",
}

func (e Entry) Summary() string {
	if e.Type == "node.add" {
		// A step or a trigger is added inside a logic block.
		var a struct{ Kind, Parent string }
		_ = json.Unmarshal(e.Args, &a)
		switch {
		case a.Parent != "" && strings.HasPrefix(a.Kind, "step."):
			return "added a step"
		case a.Parent != "" && strings.HasPrefix(a.Kind, "trigger."):
			return "added a trigger"
		}
	}
	if w, ok := opWords[e.Type]; ok {
		return w
	}
	return strings.ReplaceAll(e.Type, ".", " ")
}

type Page struct {
	Items []Entry `json:"items"`
	Next  int64   `json:"next"`
	More  bool    `json:"more"`
}
type Timeline struct {
	Items         map[int64]Entry
	Before        int64
	More, Loading bool
	open          bool
	generation    uint64
}

func (t *Timeline) merge(entries []Entry) {
	if t.Items == nil {
		t.Items = map[int64]Entry{}
	}
	for _, e := range entries {
		if e.ID <= 0 {
			continue
		}
		if _, ok := t.Items[e.ID]; !ok {
			t.Items[e.ID] = e
		}
	}
	if len(t.Items) > TimelineLimit {
		newest := t.Latest(TimelineLimit)
		t.Items = make(map[int64]Entry, len(newest))
		for _, e := range newest {
			t.Items[e.ID] = e
		}
	}
}
func (t *Timeline) Latest(limit int) []Entry {
	ids := make([]int64, 0, len(t.Items))
	for id := range t.Items {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	if limit > 0 && len(ids) > limit {
		ids = ids[:limit]
	}
	out := make([]Entry, 0, len(ids))
	for _, id := range ids {
		out = append(out, t.Items[id])
	}
	return out
}

type Badge struct {
	Block, Text string
	Until       time.Time
}
type Badges map[string]Badge

const BadgeDuration = 5 * time.Second

func (b Badges) Touch(block string, a Actor, now time.Time) {
	if block != "" && a.Type == "agent" {
		name := a.ID
		if name == "" {
			name = "agent"
		}
		b[block] = Badge{block, name + " editing", now.Add(BadgeDuration)}
	}
}
func (b Badges) Active(now time.Time) []Badge {
	var out []Badge
	for id, badge := range b {
		if !now.Before(badge.Until) {
			delete(b, id)
		} else {
			out = append(out, badge)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Block < out[j].Block })
	return out
}

type Port struct {
	ID         string `json:"id"`
	Capability string `json:"capability"`
	Direction  string `json:"direction"`
}
type Kind struct {
	ID          string `json:"id"`
	Version     int    `json:"version"`
	DisplayName string `json:"displayName"`
	Layer       string `json:"layer"`
	Ports       []Port `json:"ports"`
}
type Connection struct{ FromPort, ToPort, Capability string }

// Connections offers compatible port pairs. If none match, one deterministic
// attempt lets the server explain the invalid block pairing immediately.
func Connections(a, b Kind) []Connection {
	var good, mismatch, bad []Connection
	for _, p := range a.Ports {
		for _, q := range b.Ports {
			c := Connection{p.ID, q.ID, p.Capability}
			if p.Direction == "consume" && q.Direction == "provide" && p.Capability == q.Capability {
				good = append(good, c)
			} else if p.Direction == "consume" && q.Direction == "provide" {
				mismatch = append(mismatch, c)
			} else {
				bad = append(bad, c)
			}
		}
	}
	if len(good) > 0 {
		return good
	}
	if len(mismatch) > 0 {
		return mismatch[:1]
	}
	if len(bad) > 0 {
		return bad[:1]
	}
	return nil
}

// ConnectReason words a refused chrome write (connect, add) for the notice and
// the red edge label, without the model's internal error prefix.
func ConnectReason(status int, body string) string {
	var p struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(body), &p) == nil && p.Error != "" {
		if msg := form.Reason(p.Error); msg != "" {
			r := []rune(msg)
			if r[0] >= 'a' && r[0] <= 'z' {
				r[0] -= 'a' - 'A'
			}
			return string(r)
		}
	}
	if status == 0 {
		return "Cannot reach the server. Try again."
	}
	return fmt.Sprintf("Connection refused (HTTP %d).", status)
}

// AddChange adds a block of kind k with the slug (see SlugFor) and its
// layout at the world point at, the block's top left (see scene.FreeSpot).
func AddChange(session, key string, rev int64, id string, k Kind, slug string, at camera.Point) ([]byte, error) {
	return form.BuildChange(session, key, rev,
		form.Op{Type: "node.add", Args: map[string]any{"id": id, "kind": k.ID, "kindVersion": k.Version, "slug": slug, "displayName": k.DisplayName}},
		form.Op{Type: "layout.set", Args: map[string]any{"node": id, "x": at.X, "y": at.Y, "w": proj.DefaultW, "h": proj.DefaultH}})
}
