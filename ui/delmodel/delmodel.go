// Package delmodel is the pure part of deleting from the canvas (issue #112):
// the confirmation that names what a delete removes, the operation it sends,
// and when the Delete key may start one. It does no I/O and no DOM work.
package delmodel

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lawzava/schematic/ui/edgeform"
	"github.com/lawzava/schematic/ui/form"
)

// Node is a node as the delete step reads it.
type Node struct {
	ID, Parent, Kind, Name string
	Config                 json.RawMessage
}

// Edge is an edge as the delete step reads it.
type Edge struct{ ID, From, To, Capability string }

// Plan is one delete: the operation and the words of its confirmation.
type Plan struct {
	Op       form.Op
	Button   string // the control that starts the confirmation
	Question string
	Detail   string
	Confirm  string // the destructive button of the confirmation
	Done     string // the notice once it is done
}

// ForBlock plans the removal of a top-level block. node.remove takes the
// block's inner steps, its edges, notes and layout with it; the confirmation
// counts them. A data block's tables go too, and the draft holds back every
// table drop until the person confirms the plan (oracle M10).
func ForBlock(id string, nodes []Node, edges []Edge) (Plan, bool) {
	var block *Node
	children := map[string][]string{}
	for i, n := range nodes {
		if n.ID == id {
			block = &nodes[i]
		}
		children[n.Parent] = append(children[n.Parent], n.ID)
	}
	if block == nil || block.Parent != "" {
		return Plan{}, false
	}
	// The block and its descendants, as model NodeRemove collects them; every
	// edge with an end among them goes, each counted once.
	subtree := map[string]bool{id: true}
	inner := 0
	for queue := children[id]; len(queue) > 0; queue = queue[1:] {
		inner++
		subtree[queue[0]] = true
		queue = append(queue, children[queue[0]]...)
	}
	links := 0
	for _, e := range edges {
		if subtree[e.From] || subtree[e.To] {
			links++
		}
	}
	var parts []string
	if links > 0 {
		parts = append(parts, count(links, "connection"))
	}
	if inner > 0 {
		parts = append(parts, count(inner, "inner step"))
	}
	detail := "Nothing else is connected to it."
	if len(parts) > 0 {
		detail = "This also removes " + strings.Join(parts, " and ") + "."
	}
	if block.Kind == "data" {
		if tables := edgeform.TableNames(block.Config); len(tables) > 0 {
			detail += " Its tables go too: " + andList(tables) + ". The draft drops them, with their rows, only after you confirm (Draft · confirm changes)."
		}
	}
	return Plan{
		Op:       form.Op{Type: "node.remove", Args: map[string]string{"id": id}},
		Button:   "Delete block…",
		Question: "Delete “" + block.Name + "”?",
		Detail:   detail,
		Confirm:  "Delete block",
		Done:     "Deleted “" + block.Name + "”.",
	}, true
}

// ForEdge plans the removal of an edge. Edges are permissions: the detail says
// what the consumer loses.
func ForEdge(id string, nodes []Node, edges []Edge) (Plan, bool) {
	name := map[string]string{}
	for _, n := range nodes {
		name[n.ID] = n.Name
	}
	for _, e := range edges {
		if e.ID != id || id == "" {
			continue
		}
		from, to := name[e.From], name[e.To]
		return Plan{
			Op:       form.Op{Type: "edge.disconnect", Args: map[string]string{"id": id}},
			Button:   "Disconnect…",
			Question: "Disconnect " + from + " → " + to + "?",
			Detail:   from + " loses " + strings.ToLower(edgeform.CapabilityLabel(e.Capability)) + " to " + to + ".",
			Confirm:  "Disconnect",
			Done:     "Disconnected " + from + " → " + to + ".",
		}, true
	}
	return Plan{}, false
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func andList(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// Target is where a key press happens.
type Target int

const (
	Page    Target = iota // the page itself: nothing has the focus
	Canvas                // the canvas, or the input Gio keeps for it
	Field                 // a control that takes typed text
	Control               // a button, link or other control
)

// Key is a key press.
type Key struct {
	Key    string
	Target Target
	// Mod is any of Ctrl, Meta and Alt; Repeat a key held down; Composing an
	// input method composing text; Dialog a modal dialog open.
	Mod, Repeat, Composing, Dialog bool
}

// DeleteKey reports whether a key press starts deleting the selection: Delete
// or Backspace with nothing else held, on the canvas, never while a text field
// or another control has the focus or a dialog is open. It only opens the
// confirmation; it never removes anything by itself.
func DeleteKey(k Key) bool {
	if k.Key != "Delete" && k.Key != "Backspace" {
		return false
	}
	if k.Mod || k.Repeat || k.Composing || k.Dialog {
		return false
	}
	return k.Target == Page || k.Target == Canvas
}
