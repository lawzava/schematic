package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func readModelRaw(t *testing.T, c *mcp.ClientSession, args map[string]any) (map[string]any, *mcp.CallToolResult) {
	t.Helper()
	r, err := c.CallTool(context.Background(), &mcp.CallToolParams{Name: "read_model", Arguments: args})
	if err != nil || r.IsError {
		t.Fatalf("read_model %v: result=%+v err=%v", args, r, err)
	}
	raw, err := json.Marshal(r.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > mcpReadBudget {
		t.Fatalf("read_model %v: %d bytes exceeds budget %d", args, len(raw), mcpReadBudget)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out, r
}

// seedLargeModel stores n data blocks and n frontend blocks, each frontend
// connected to one data block, and notes of about 2 KB on every block.
func seedLargeModel(t *testing.T, e *env, n int) {
	t.Helper()
	id := func(kind, i int) string { return fmt.Sprintf("%026d", kind*100000+i) }
	var ops []model.Op
	for i := 1; i <= n; i++ {
		ops = append(ops, model.NodeAdd{ID: id(1, i), Kind: "data", Slug: fmt.Sprintf("data-%d", i), Config: json.RawMessage(`{}`)})
		ops = append(ops, model.NodeAdd{ID: id(2, i), Kind: "frontend", Slug: fmt.Sprintf("web-%d", i)})
	}
	actor := model.Actor{Type: model.ActorAgent, ID: "seed", Session: "seed"}
	apply := func(base int64, key string, ops []model.Op) {
		t.Helper()
		if _, err := e.live.Apply(context.Background(), model.Change{ProjectID: e.project, BaseRevision: base, IdempotencyKey: key, Actor: actor, Ops: ops}); err != nil {
			t.Fatal(err)
		}
	}
	apply(0, "blocks", ops)
	ops = nil
	for i := 1; i <= n; i++ {
		ops = append(ops, model.EdgeConnect{From: id(2, i), FromPort: "data-api", To: id(1, i), ToPort: "data-api", Config: json.RawMessage(`{}`)})
	}
	apply(1, "edges", ops)
	ops = nil
	body := strings.Repeat("n", 2000)
	for i := 1; i <= n; i++ {
		for _, kind := range []int{1, 2} {
			ops = append(ops, model.NoteAdd{NodeID: id(kind, i), Body: fmt.Sprintf("note %d/%d %s", kind, i, body)})
		}
	}
	apply(2, "notes", ops)
}

func TestMCPReadModelSmallModelIsComplete(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "small-session")
	id := callMCP(t, c, "add_block_data", writeMCP(0, "data", map[string]any{"slug": "records"}), false)["ids"].([]any)[0].(string)
	callMCP(t, c, "add_note", writeMCP(1, "note", map[string]any{"node": id, "body": "Next session: add indexes"}), false)
	out, res := readModelRaw(t, c, map[string]any{})
	if out["truncated"] != false || out["nextCursor"] != nil || out["totalBlocks"] != float64(1) || len(out["nodes"].([]any)) != 1 {
		t.Fatalf("small read=%v", out)
	}
	if notes := out["notes"].(map[string]any)[id].([]any); len(notes) != 1 {
		t.Fatalf("notes=%v", out["notes"])
	}
	// The text content is a short summary, not a second copy of the payload.
	text := res.Content[0].(*mcp.TextContent).Text
	if strings.Contains(text, "Next session") || !strings.Contains(text, "records") || !strings.Contains(text, "revision 1") || len(text) > 400 {
		t.Fatalf("text=%q", text)
	}
}

func TestMCPReadModelLargeModelPagesUnderBudget(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "large-session")
	const n = 150 // 300 blocks, 150 edges, 300 notes of about 2 KB
	seedLargeModel(t, e, n)

	first, res := readModelRaw(t, c, map[string]any{})
	if first["truncated"] != true || first["nextCursor"] == "" || first["totalBlocks"] != float64(2*n) || first["hint"] == "" {
		t.Fatalf("first page not truncated: truncated=%v cursor=%v total=%v", first["truncated"], first["nextCursor"], first["totalBlocks"])
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if len(text) > 2048 || !strings.Contains(strings.ToLower(text), "truncated") || !strings.Contains(text, "cursor") {
		t.Fatalf("text summary=%q", text)
	}

	nodes, edges := map[string]bool{}, map[string]bool{}
	pages := 0
	page := first
	for {
		pages++
		for _, raw := range page["nodes"].([]any) {
			node := raw.(map[string]any)
			id := node["id"].(string)
			if nodes[id] {
				t.Fatalf("block %s repeated", id)
			}
			nodes[id] = true
			// Notes arrive complete with their block, never split.
			if notes := page["notes"].(map[string]any)[id].([]any); len(notes) != 1 {
				t.Fatalf("block %s notes=%d", id, len(notes))
			}
		}
		if len(page["notes"].(map[string]any)) != len(page["nodes"].([]any)) {
			t.Fatalf("notes for blocks outside the page")
		}
		for _, raw := range page["edges"].([]any) {
			id := raw.(map[string]any)["id"].(string)
			if edges[id] {
				t.Fatalf("edge %s repeated", id)
			}
			edges[id] = true
		}
		if page["truncated"] != true {
			break
		}
		if pages > 20 {
			t.Fatal("pagination does not terminate")
		}
		page, _ = readModelRaw(t, c, map[string]any{"cursor": page["nextCursor"]})
	}
	if pages < 2 || len(nodes) != 2*n || len(edges) != n {
		t.Fatalf("pages=%d nodes=%d edges=%d", pages, len(nodes), len(edges))
	}
	if page["nextCursor"] != nil {
		t.Fatalf("last page cursor=%v", page["nextCursor"])
	}
}

func TestMCPReadModelFetchesSpecificBlocksInFull(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "blocks-session")
	seedLargeModel(t, e, 150)
	data, front, other := fmt.Sprintf("%026d", 100001), fmt.Sprintf("%026d", 200001), fmt.Sprintf("%026d", 100002)
	out, _ := readModelRaw(t, c, map[string]any{"blocks": []any{front, data, "missing-id"}})
	if out["truncated"] != false || len(out["nodes"].([]any)) != 2 || len(out["edges"].([]any)) != 1 {
		t.Fatalf("blocks read: truncated=%v nodes=%d edges=%d", out["truncated"], len(out["nodes"].([]any)), len(out["edges"].([]any)))
	}
	if fmt.Sprint(out["missing"]) != "[missing-id]" {
		t.Fatalf("missing=%v", out["missing"])
	}
	notes := out["notes"].(map[string]any)
	if len(notes) != 2 || len(notes[data].([]any)) != 1 || len(notes[front].([]any)) != 1 {
		t.Fatalf("notes=%d", len(notes))
	}
	if _, ok := notes[other]; ok {
		t.Fatal("unrequested block returned")
	}
	// A block selection that does not fit also pages.
	var ids []any
	for i := 1; i <= 150; i++ {
		ids = append(ids, fmt.Sprintf("%026d", 100000+i))
	}
	big, _ := readModelRaw(t, c, map[string]any{"blocks": ids})
	if big["truncated"] != true || big["nextCursor"] == nil {
		t.Fatalf("large selection not truncated: %v", big["truncated"])
	}
	rest, _ := readModelRaw(t, c, map[string]any{"blocks": ids, "cursor": big["nextCursor"]})
	if len(big["nodes"].([]any))+len(rest["nodes"].([]any)) != 150 {
		t.Fatalf("selection pages=%d+%d", len(big["nodes"].([]any)), len(rest["nodes"].([]any)))
	}
}

func TestMCPReadModelLimitCapsBlocksPerPage(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "limit-session")
	for i := 0; i < 5; i++ {
		callMCP(t, c, "add_block_data", writeMCP(int64(i), fmt.Sprint("k", i), map[string]any{"slug": fmt.Sprint("b", i)}), false)
	}
	page, _ := readModelRaw(t, c, map[string]any{"limit": 2})
	if len(page["nodes"].([]any)) != 2 || page["truncated"] != true {
		t.Fatalf("limit page=%v", page)
	}
	page, _ = readModelRaw(t, c, map[string]any{"limit": 2, "cursor": page["nextCursor"]})
	page, _ = readModelRaw(t, c, map[string]any{"limit": 2, "cursor": page["nextCursor"]})
	if len(page["nodes"].([]any)) != 1 || page["truncated"] != false {
		t.Fatalf("last page=%v", page)
	}
	callMCP(t, c, "read_model", map[string]any{"limit": 0}, true)
}

func TestMCPReadModelOversizeBlockTrimsNotesAndPagesThem(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "oversize-session")
	id := callMCP(t, c, "add_block_data", writeMCP(0, "big", map[string]any{"slug": "big"}), false)["ids"].([]any)[0].(string)
	callMCP(t, c, "add_block_data", writeMCP(1, "small", map[string]any{"slug": "small"}), false)
	const total = 150 // about 2 KB each, over the budget for one block
	var ops []any
	for i := 0; i < total; i++ {
		ops = append(ops, map[string]any{"type": "note.add", "args": map[string]any{"node": id, "body": fmt.Sprintf("%03d %s", i, strings.Repeat("n", 2000))}})
	}
	callMCP(t, c, "apply_change", map[string]any{"baseRevision": 2, "idempotencyKey": "notes", "ops": ops}, false)

	page, res := readModelRaw(t, c, map[string]any{"blocks": []any{id}})
	if page["truncated"] != true || page["notesTruncated"] != true || page["totalNotes"] != float64(total) || page["notesBlock"] != id {
		t.Fatalf("oversize page: truncated=%v notesTruncated=%v total=%v", page["truncated"], page["notesTruncated"], page["totalNotes"])
	}
	if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "notesBefore") {
		t.Fatalf("summary lacks the way to read the rest: %q", res.Content[0].(*mcp.TextContent).Text)
	}
	seen := map[string]bool{}
	var bodies []string
	collect := func(page map[string]any) {
		var batch []string
		for _, raw := range page["notes"].(map[string]any)[id].([]any) {
			n := raw.(map[string]any)
			if seen[n["id"].(string)] {
				t.Fatalf("note %v repeated", n["id"])
			}
			seen[n["id"].(string)] = true
			batch = append(batch, n["body"].(string)[:3])
		}
		bodies = append(batch, bodies...)
	}
	collect(page)
	if bodies[len(bodies)-1] != fmt.Sprintf("%03d", total-1) {
		t.Fatalf("newest note missing: %v", bodies[len(bodies)-1])
	}
	for pages := 0; page["notesTruncated"] == true; pages++ {
		if pages > 10 {
			t.Fatal("notes paging does not terminate")
		}
		page, _ = readModelRaw(t, c, map[string]any{"blocks": []any{id}, "notesBefore": page["notesBeforeCursor"]})
		collect(page)
	}
	if len(bodies) != total || bodies[0] != "000" {
		t.Fatalf("notes read=%d first=%s", len(bodies), bodies[0])
	}
	for i, b := range bodies {
		if b != fmt.Sprintf("%03d", i) {
			t.Fatalf("order broken at %d: %s", i, b)
		}
	}
	// A whole-model read reports the trim and still continues to the next block.
	all, _ := readModelRaw(t, c, map[string]any{})
	if all["notesTruncated"] != true || all["truncated"] != true || all["nodes"].([]any)[0].(map[string]any)["id"] != id {
		t.Fatalf("whole read: truncated=%v", all["truncated"])
	}
	bad := callMCP(t, c, "read_model", map[string]any{"notesBefore": "x"}, true)
	if bad["code"] != "invalid" {
		t.Fatalf("notesBefore without blocks: %v", bad)
	}
	bad = callMCP(t, c, "read_model", map[string]any{"blocks": []any{id}, "notesBefore": "nope"}, true)
	if bad["code"] != "invalid" {
		t.Fatalf("unknown note: %v", bad)
	}
}

// applyRaw writes ops straight to a validator-free store so tests can build
// blocks and edges larger than the kind schemas allow.
func applyRaw(t *testing.T, e *env, base int64, key string, ops ...model.Op) {
	t.Helper()
	actor := model.Actor{Type: model.ActorAgent, ID: "seed", Session: "seed"}
	if _, err := e.live.Apply(context.Background(), model.Change{ProjectID: e.project, BaseRevision: base, IdempotencyKey: key, Actor: actor, Ops: ops}); err != nil {
		t.Fatal(err)
	}
}

func TestMCPReadModelBlockTooLargeIsAnError(t *testing.T) {
	e := mcpEnvWith(t, kinds.New())
	c := mcpClient(t, e, "toolarge-session")
	huge, small := fmt.Sprintf("%026d", 1), fmt.Sprintf("%026d", 2)
	applyRaw(t, e, 0, "blocks",
		model.NodeAdd{ID: huge, Kind: "blob", Slug: "huge", Config: json.RawMessage(`{"x":"` + strings.Repeat("h", mcpReadBudget) + `"}`)},
		model.NodeAdd{ID: small, Kind: "blob", Slug: "small"})
	for _, args := range []map[string]any{{}, {"blocks": []any{huge}}} {
		out := callMCP(t, c, "read_model", args, true)
		if out["code"] != "block_too_large" || !strings.Contains(fmt.Sprint(out["error"]), huge) {
			t.Fatalf("%v: %v", args, out)
		}
	}
	ok, _ := readModelRaw(t, c, map[string]any{"blocks": []any{small}})
	if len(ok["nodes"].([]any)) != 1 {
		t.Fatalf("small block unreadable: %v", ok)
	}
}

func TestMCPReadModelOversizeEdgesPageWithEdgesAfter(t *testing.T) {
	e := mcpEnvWith(t, kinds.New())
	c := mcpClient(t, e, "edges-session")
	hub, spoke := fmt.Sprintf("%026d", 1), fmt.Sprintf("%026d", 2)
	const total = 3000 // about 150 bytes each: more than one budget
	ops := []model.Op{
		model.NodeAdd{ID: hub, Kind: "blob", Slug: "hub"},
		model.NodeAdd{ID: spoke, Kind: "blob", Slug: "spoke"},
	}
	for i := 0; i < total; i++ {
		ops = append(ops, model.EdgeConnect{From: hub, FromPort: fmt.Sprintf("out-%04d", i), To: spoke, ToPort: "in"})
	}
	applyRaw(t, e, 0, "graph", ops...)

	page, _ := readModelRaw(t, c, map[string]any{"blocks": []any{hub}})
	if page["edgesTruncated"] != true || page["truncated"] != true || page["totalEdges"] != float64(total) || page["edgesBlock"] != hub || page["edgesAfterCursor"] == nil {
		t.Fatalf("hub page: %v %v %v", page["edgesTruncated"], page["totalEdges"], page["edgesAfterCursor"])
	}
	seen := map[string]bool{}
	collect := func(page map[string]any) {
		for _, raw := range page["edges"].([]any) {
			id := raw.(map[string]any)["id"].(string)
			if seen[id] {
				t.Fatalf("edge %s repeated", id)
			}
			seen[id] = true
		}
	}
	collect(page)
	for pages := 0; page["edgesTruncated"] == true; pages++ {
		if pages > 10 {
			t.Fatal("edge paging does not terminate")
		}
		page, _ = readModelRaw(t, c, map[string]any{"blocks": []any{hub}, "edgesAfter": page["edgesAfterCursor"]})
		if len(page["nodes"].([]any)) != 0 {
			t.Fatalf("edge page carries block fields")
		}
		collect(page)
	}
	if len(seen) != total {
		t.Fatalf("edges read=%d want %d", len(seen), total)
	}
	// The whole-model read pages past the hub instead of exceeding the budget.
	all, _ := readModelRaw(t, c, map[string]any{})
	if all["edgesTruncated"] != true || all["nextCursor"] == nil {
		t.Fatalf("whole read: %v", all["hint"])
	}
	bad := callMCP(t, c, "read_model", map[string]any{"edgesAfter": "start"}, true)
	if bad["code"] != "invalid" {
		t.Fatalf("edgesAfter without blocks: %v", bad)
	}
}

func TestMCPReadModelNotesPageWhenNoNoteFitsBesideTheBlock(t *testing.T) {
	e := mcpEnvWith(t, kinds.New())
	c := mcpClient(t, e, "stall-session")
	id := fmt.Sprintf("%026d", 1)
	ops := []model.Op{model.NodeAdd{ID: id, Kind: "blob", Slug: "wide", Config: json.RawMessage(`{"x":"` + strings.Repeat("w", mcpReadBudget-6000) + `"}`)}}
	const total = 12
	for i := 0; i < total; i++ {
		ops = append(ops, model.NoteAdd{NodeID: id, Body: fmt.Sprintf("%03d %s", i, strings.Repeat("n", 20000))})
	}
	applyRaw(t, e, 0, "wide", ops...)

	page, _ := readModelRaw(t, c, map[string]any{"blocks": []any{id}})
	if page["notesTruncated"] != true || page["notesBeforeCursor"] == "" || page["notesBeforeCursor"] == nil || page["totalNotes"] != float64(total) {
		t.Fatalf("block page: %v", page)
	}
	var bodies []string
	for pages := 0; ; pages++ {
		if pages > 20 {
			t.Fatal("notes paging does not terminate")
		}
		page, _ = readModelRaw(t, c, map[string]any{"blocks": []any{id}, "notesBefore": page["notesBeforeCursor"]})
		if len(page["nodes"].([]any)) != 0 || len(page["edges"].([]any)) != 0 {
			t.Fatal("notes page carries block fields or edges")
		}
		var batch []string
		for _, raw := range page["notes"].(map[string]any)[id].([]any) {
			batch = append(batch, raw.(map[string]any)["body"].(string)[:3])
		}
		if len(batch) == 0 && page["notesTruncated"] == true {
			t.Fatal("notes page without a note")
		}
		bodies = append(batch, bodies...)
		if page["notesTruncated"] != true {
			break
		}
	}
	for i, b := range bodies {
		if b != fmt.Sprintf("%03d", i) {
			t.Fatalf("order broken at %d: %v", i, bodies)
		}
	}
	// No note fit beside the block, so the notes pages carry the whole thread.
	if len(bodies) != total {
		t.Fatalf("bodies=%d", len(bodies))
	}
}

func TestMCPReadModelSingleNoteOverBudgetIsAnError(t *testing.T) {
	e := mcpEnvWith(t, kinds.New())
	c := mcpClient(t, e, "bignote-session")
	id := fmt.Sprintf("%026d", 1)
	applyRaw(t, e, 0, "blob",
		model.NodeAdd{ID: id, Kind: "blob", Slug: "b"},
		model.NoteAdd{ID: fmt.Sprintf("%026d", 9), NodeID: id, Body: strings.Repeat("z", mcpReadBudget)})
	out := callMCP(t, c, "read_model", map[string]any{"blocks": []any{id}, "notesBefore": "end"}, true)
	if out["code"] != "note_too_large" || !strings.Contains(fmt.Sprint(out["error"]), fmt.Sprintf("%026d", 9)) {
		t.Fatalf("big note: %v", out)
	}
}

func TestMCPReadModelCursorRejectedAfterModelChange(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "stale-session")
	for i := 0; i < 4; i++ {
		callMCP(t, c, "add_block_data", writeMCP(int64(i), fmt.Sprint("k", i), map[string]any{"slug": fmt.Sprint("b", i)}), false)
	}
	page, _ := readModelRaw(t, c, map[string]any{"limit": 2})
	cursor := page["nextCursor"]
	if _, ok := cursor.(string); !ok || cursor == "" {
		t.Fatalf("cursor=%v", cursor)
	}
	// Notes do not change the revision, so the cursor stays valid.
	id := page["nodes"].([]any)[0].(map[string]any)["id"]
	callMCP(t, c, "add_note", writeMCP(4, "note", map[string]any{"node": id, "body": "still fine"}), false)
	readModelRaw(t, c, map[string]any{"limit": 2, "cursor": cursor})
	callMCP(t, c, "add_block_data", writeMCP(4, "late", map[string]any{"slug": "late"}), false)
	stale := callMCP(t, c, "read_model", map[string]any{"limit": 2, "cursor": cursor}, true)
	if stale["code"] != "stale_cursor" || !strings.Contains(fmt.Sprint(stale["error"]), "restart without cursor") {
		t.Fatalf("stale=%v", stale)
	}
	// Restarting without a cursor works, and a forged cursor is invalid.
	fresh, _ := readModelRaw(t, c, map[string]any{"limit": 2})
	if fresh["nextCursor"] == cursor {
		t.Fatal("cursor does not encode the revision")
	}
	bad := callMCP(t, c, "read_model", map[string]any{"cursor": "!!!"}, true)
	if bad["code"] != "invalid" || !strings.Contains(fmt.Sprint(bad["fields"]), "/cursor") {
		t.Fatalf("bad cursor=%v", bad)
	}
}
