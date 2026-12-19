package edit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lawzava/schematic/llm"
)

// batchTool takes a list of operations, so a large request does not cost one
// turn per operation (issue #116). Every item is applied as its own change,
// exactly as the single tool of the same name would be: its own rationale, its
// own proposal when it touches a pinned field, its own error.
const batchTool = "apply_changes"

// maxBatch bounds the items of one apply_changes call.
const maxBatch = 50

func batchToolDef(names []string) llm.Tool {
	schema, err := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"changes"},
		"properties": map[string]any{
			"changes": map[string]any{
				"type": "array", "minItems": 1, "maxItems": maxBatch,
				"description": "The operations, applied in this order.",
				"items": map[string]any{
					"type": "object", "additionalProperties": false, "required": []string{"tool", "args"},
					"properties": map[string]any{
						"tool": map[string]any{"type": "string", "enum": names},
						"args": map[string]any{"type": "object", "description": "The arguments of that tool, exactly as the tool takes them, rationale included."},
					},
				},
			},
		},
	})
	if err != nil {
		panic(fmt.Sprintf("edit: batch tool schema: %v", err))
	}
	return llm.Tool{Name: batchTool, Schema: schema,
		Description: "Apply several operations in one call, in order. Use it whenever a request needs more than one change: it saves turns. " +
			"Each item names one of the other tools and gives that tool's arguments. Each item is applied and answered on its own: " +
			"a failed item does not undo the others, and a later item can refer by slug to a block an earlier item added."}
}

// executeBatch runs the items of an apply_changes call through execute and
// answers with one result per item, by index.
func (s *run) executeBatch(ctx context.Context, tc llm.ToolCall, turn int) (llm.Message, []string, string, error) {
	msg := llm.Message{Role: llm.RoleTool, ToolCallID: tc.ID}
	s.r.emit(Event{Type: EventTool, Turn: turn, Text: tc.Name})
	var a struct {
		Changes []struct {
			Tool string          `json:"tool"`
			Args json.RawMessage `json:"args"`
		} `json:"changes"`
	}
	err := decode(tc.Args, &a)
	switch {
	case err == nil && len(a.Changes) == 0:
		err = invalid("changes must list at least one operation")
	case err == nil && len(a.Changes) > maxBatch:
		err = invalid("changes lists %d operations; send at most %d per call", len(a.Changes), maxBatch)
	}
	if err != nil {
		note := tc.Name + ": " + err.Error()
		s.track.failed(neverRepaired(), turn, note)
		s.r.emit(Event{Type: EventToolError, Turn: turn, Text: note})
		msg.IsError, msg.Text = true, toolJSON(map[string]any{"error": err.Error()})
		return msg, nil, note, nil
	}
	var changeIDs, failures []string
	results := make([]map[string]any, 0, len(a.Changes))
	for i, item := range a.Changes {
		sub := llm.ToolCall{ID: fmt.Sprintf("%s#%d", tc.ID, i+1), Name: item.Tool, Args: item.Args}
		if item.Tool == batchTool {
			sub.Name = "apply_changes (nested)" // build refuses it as an unknown tool
		}
		m, ids, failed, err := s.execute(ctx, sub, turn)
		if err != nil {
			return msg, changeIDs, strings.Join(failures, "; "), err
		}
		changeIDs = append(changeIDs, ids...)
		if failed != "" {
			failures = append(failures, failed)
		}
		res := map[string]any{}
		_ = json.Unmarshal([]byte(m.Text), &res)
		res["index"], res["tool"] = i+1, item.Tool
		results = append(results, res)
	}
	msg.IsError = len(failures) > 0
	msg.Text = toolJSON(map[string]any{"results": results})
	return msg, changeIDs, strings.Join(failures, "; "), nil
}

// failureTrack keeps the failed tool calls of a run that were not repaired.
type failureTrack struct{ list []trackedFailure }

type trackedFailure struct {
	intent intent
	text   string
	turn   int
	closed bool
	// open are the config paths of a failed configure call that no later
	// successful call has written yet; the failure closes when none is left.
	open []string
}

// failed records a failure. A failure of the same intent that already failed
// in an earlier turn and was not repaired is a retry: it replaces that one, so
// a call that keeps failing is listed once. For a configure call the retry
// must write every path the earlier failure still has open.
func (f *failureTrack) failed(in intent, turn int, text string) {
	if i := f.earlier(in, turn); i >= 0 {
		f.list[i].closed = true
	}
	f.list = append(f.list, trackedFailure{intent: in, text: text, turn: turn, open: append([]string(nil), in.paths...)})
}

// worked records a successful call. A success in the same turn is another
// call, not a repair. For a configure call it closes, in every earlier
// failure of the same target, the paths it writes; for any other call it
// closes the oldest earlier failure of the same intent.
func (f *failureTrack) worked(in intent, turn int) {
	if in.paths == nil {
		if i := f.earlier(in, turn); i >= 0 {
			f.list[i].closed = true
		}
		return
	}
	for i := range f.list {
		t := &f.list[i]
		if t.closed || t.turn >= turn || !t.intent.sameTarget(in) {
			continue
		}
		t.open = uncovered(t.open, in.paths)
		t.closed = len(t.open) == 0
	}
}

// earlier finds the oldest open failure from an earlier turn that in
// repeats: the same intent, and for a configure call every open path
// written again.
func (f *failureTrack) earlier(in intent, turn int) int {
	for i, t := range f.list {
		if t.closed || t.turn >= turn || !t.intent.same(in) {
			continue
		}
		if in.paths != nil && len(uncovered(t.open, in.paths)) > 0 {
			continue
		}
		return i
	}
	return -1
}

// uncovered returns the paths of open that writes leaves unwritten. A write
// of a path covers it and everything below it (a merge patch replaces a
// scalar, an array or a null-deleted value whole).
func uncovered(open, writes []string) []string {
	var out []string
	for _, p := range open {
		covered := false
		for _, w := range writes {
			if p == w || strings.HasPrefix(p, w+"/") {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, p)
		}
	}
	return out
}

// open returns the failures that were never repaired, in order.
func (f *failureTrack) open() []string {
	out := []string{}
	for _, t := range f.list {
		if !t.closed {
			out = append(out, t.text)
		}
	}
	return out
}

// callArgs reads the string arguments of a tool call, leniently: a call
// whose arguments do not parse yields an empty map.
func callArgs(tc llm.ToolCall) map[string]string {
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(tc.Args, &raw)
	out := map[string]string{}
	for k, v := range raw {
		var s string
		if json.Unmarshal(v, &s) == nil {
			out[k] = strings.TrimSpace(s)
		}
	}
	return out
}

// intent says what a call is for, so a later call that works can be told to
// repair an earlier one that failed. The match is conservative: when in doubt
// a failure stays listed.
type intent struct {
	tool, target string
	// names are alternative identities (add_block: slug, display name); a
	// match needs one in common.
	names []string
	// paths are the leaf paths a configure call's merge patch writes (JSON
	// pointers, as patchLeaves gives them). A success repairs a failure only
	// for the paths it writes.
	paths []string
	// never marks a call that nothing repairs (unknown tools, refused
	// secrets).
	never bool
}

// neverRepaired is the intent of a call no later call can repair.
func neverRepaired() intent { return intent{never: true} }

func intentOf(tc llm.ToolCall) intent {
	a := callArgs(tc)
	lower := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	in := intent{tool: tc.Name}
	switch tc.Name {
	case "add_block":
		// The same block: same parent, and the same slug or display name (a
		// slug clash is fixed with another slug and the same label).
		in.target = lower(a["parent"])
		for _, n := range []string{a["slug"], a["displayName"]} {
			if n = lower(n); n != "" {
				in.names = append(in.names, n)
			}
		}
		if len(in.names) == 0 {
			in.never = true
		}
	case "connect":
		in.target = strings.Join([]string{lower(a["from"]), a["fromPort"], lower(a["to"]), a["toPort"]}, "|")
	case "configure_block", "configure_edge":
		in.target = lower(a["block"] + a["edge"])
		var raw struct {
			Patch json.RawMessage `json:"patch"`
		}
		_ = json.Unmarshal(tc.Args, &raw)
		patchLeaves(raw.Patch, "", func(path string, v json.RawMessage) {
			// An object that reaches here is empty: it merges nothing, so
			// it writes no path and covers nothing below it.
			if t := bytes.TrimSpace(v); len(t) > 0 && t[0] == '{' {
				return
			}
			in.paths = append(in.paths, path)
		})
		if len(in.paths) == 0 {
			in.never = true
		}
	case "add_note":
		in.target = lower(a["block"]) + "|" + a["body"]
	case "rename_block", "remove_block", "set_intent":
		in.target = lower(a["block"])
	case "disconnect_edge":
		in.target = lower(a["edge"])
	default:
		in.never = true
	}
	if in.target == "" && tc.Name != "add_block" {
		in.never = true
	}
	return in
}

// sameTarget reports whether two calls use the same tool on the same thing.
func (in intent) sameTarget(o intent) bool {
	return !in.never && !o.never && in.tool == o.tool && in.target == o.target
}

// same reports whether two calls are for the same thing. Configure calls
// match on any common path here; earlier and worked compare the paths in
// full.
func (in intent) same(o intent) bool {
	if !in.sameTarget(o) {
		return false
	}
	overlap := func(a, b []string) bool {
		for _, x := range a {
			for _, y := range b {
				if x == y {
					return true
				}
			}
		}
		return false
	}
	switch {
	case in.names != nil || o.names != nil:
		return overlap(in.names, o.names)
	case in.paths != nil || o.paths != nil:
		return len(uncovered(in.paths, o.paths)) < len(in.paths) || len(uncovered(o.paths, in.paths)) < len(o.paths)
	}
	return true
}

// callLabel names a call for the person: "add block "store"" rather than
// the tool name alone.
func callLabel(tc llm.ToolCall) string {
	a := callArgs(tc)
	name := strings.ReplaceAll(tc.Name, "_", " ")
	switch {
	case tc.Name == "add_block" && a["slug"] != "":
		return fmt.Sprintf("%s %q", name, a["slug"])
	case tc.Name == "connect" && a["from"] != "" && a["to"] != "":
		return fmt.Sprintf("connect %q to %q", a["from"], a["to"])
	case a["block"] != "":
		return fmt.Sprintf("%s %q", name, a["block"])
	case a["edge"] != "":
		return fmt.Sprintf("%s %q", name, a["edge"])
	}
	return name
}
