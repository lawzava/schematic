package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCPSessionHeader names an attribution session, not a transport session or an
// authentication credential. Keep it stable across calls and idempotent retries.
// Values must be at most 128 bytes of [A-Za-z0-9._:-]. When omitted,
// attribution defaults to "mcp:" plus the agent id.
const MCPSessionHeader = "X-Schematic-Session"

// MCPConfig uses the same store, registry and event publisher as the canvas.
// Registry must be fully assembled before NewMCP and must match Model's validator.
type MCPConfig struct {
	Model          *model.Store
	Live           *Live
	Registry       *kinds.Registry
	DefaultProject string
	Version        string
	Logger         *slog.Logger
}

type mcpAPI struct {
	cfg MCPConfig
	log *slog.Logger
}

type mcpInput struct {
	Project        string          `json:"project"`
	BaseRevision   int64           `json:"baseRevision"`
	IdempotencyKey string          `json:"idempotencyKey"`
	Rationale      string          `json:"rationale"`
	Args           json.RawMessage `json:"args"`
	Ops            []struct {
		Type string          `json:"type"`
		Args json.RawMessage `json:"args"`
	} `json:"ops"`
	After *int64 `json:"after"`
	Limit int    `json:"limit"`
	// read_model paging: Cursor is the last block ID of the previous page.
	Cursor      string   `json:"cursor"`
	Blocks      []string `json:"blocks"`
	NotesBefore string   `json:"notesBefore"`
	EdgesAfter  string   `json:"edgesAfter"`
}

// NewMCP serves stateless Streamable HTTP (including spec 2026-07-28).
// Mount it at /mcp on the same mux as New. It keeps no MCP session map.
func NewMCP(cfg MCPConfig) http.Handler {
	if cfg.Model == nil || cfg.Live == nil || cfg.Registry == nil {
		panic("api: MCP needs model, Live and registry")
	}
	a := &mcpAPI{cfg: cfg, log: cfg.Logger}
	if a.log == nil {
		a.log = slog.Default()
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "schematic", Version: cfg.Version}, &mcp.ServerOptions{
		Instructions: "Read read_model and read_timeline before editing. Intent and threaded notes are shared memory across agent sessions: record why a block exists with set_intent and leave decisions, unfinished work and context in add_note. Re-read after a conflict and retry with a fresh baseRevision and idempotencyKey. Agents should send X-Schematic-Session on writes for per-session attribution and keep it stable across retries. Every write is attributed to an agent: clientInfo.name when present, otherwise the first User-Agent product name (without its version), otherwise unknown. Older protocols do not retain initialization clientInfo across stateless requests, so send User-Agent on every request. X-Schematic-Session and User-Agent-derived ids must be at most 128 bytes and contain only [A-Za-z0-9._:-]; invalid values cause a tool error. Without X-Schematic-Session, the session is mcp:<agent id>.",
		Logger:       a.log,
	})
	a.registerTools(s)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, Logger: a.log})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
		h.ServeHTTP(w, r)
	})
}

func mcpResult(v any, failed bool) *mcp.CallToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return mcpResult(map[string]any{"code": "internal", "error": "cannot encode tool result"}, true)
	}
	return &mcp.CallToolResult{IsError: failed, StructuredContent: v, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}

// mcpSummaryResult carries the full value as structured content and only a
// short summary as text, so large payloads are not sent twice.
func mcpSummaryResult(v any, summary string) *mcp.CallToolResult {
	return &mcp.CallToolResult{StructuredContent: v, Content: []mcp.Content{&mcp.TextContent{Text: summary}}}
}

func mcpInvalid(message string, fields ...string) *mcp.CallToolResult {
	return mcpResult(map[string]any{"code": "invalid", "error": message, "fields": fields}, true)
}

// The registry adapter preserves JSON pointer diagnostics in its error text.
// Keep those pointers machine-readable without changing model/kinds contracts.
var mcpFieldPath = regexp.MustCompile(`(?:^|[\s:])(/[^\s:]*)`)

func (a *mcpAPI) failure(err error) *mcp.CallToolResult {
	out := map[string]any{"error": err.Error()}
	var conflict *model.ConflictError
	switch {
	case errors.As(err, &conflict):
		out["code"], out["baseRevision"], out["head"], out["fields"] = "conflict", conflict.BaseRevision, conflict.Head, conflict.Fields
	case errors.Is(err, model.ErrInvalid):
		out["code"] = "invalid"
		fields := []string{}
		for _, match := range mcpFieldPath.FindAllStringSubmatch(err.Error(), -1) {
			fields = append(fields, match[1])
		}
		if len(fields) == 0 {
			fields = append(fields, "/args")
		}
		out["fields"] = fields
	case errors.Is(err, model.ErrNotFound):
		out["code"] = "not_found"
	case errors.Is(err, model.ErrDuplicate):
		out["code"] = "duplicate"
	case errors.Is(err, model.ErrIdempotencyMismatch):
		out["code"] = "idempotency_mismatch"
	case errors.Is(err, ErrEventsBehind):
		out["code"], out["error"] = "events_unavailable", "the event log is catching up; retry shortly"
	case errors.Is(err, ErrWritesPaused):
		out["code"], out["error"] = "writes_paused", "a destructive draft change is being applied; retry shortly"
	default:
		a.log.Error("MCP tool", "err", err)
		out["code"], out["error"] = "internal", "internal error"
	}
	return mcpResult(out, true)
}

func (a *mcpAPI) project(ctx context.Context, in mcpInput) (string, error) {
	id := in.Project
	if id == "" {
		id = a.cfg.DefaultProject
	}
	if id == "" {
		return "", fmt.Errorf("%w: provide project (no default project)", model.ErrInvalid)
	}
	_, err := a.cfg.Model.GetProject(ctx, id)
	return id, err
}

// mcpReadBudget bounds the structured read_model payload in bytes. A block is
// never split across pages; a lone block that alone passes the budget keeps its
// newest notes that fit and is paged with notesBefore. A block whose own fields
// and edges pass the budget is returned without notes.
const mcpReadBudget = 256 << 10

// mcpModelView is the read_model payload: one page of blocks with their notes,
// and the edges attached to those blocks (see readModel).
type mcpModelView struct {
	Project     string                `json:"project"`
	Name        string                `json:"name"`
	Revision    int64                 `json:"revision"`
	Seq         int64                 `json:"seq"`
	TotalBlocks int                   `json:"totalBlocks"`
	Nodes       []model.Node          `json:"nodes"`
	Edges       []model.Edge          `json:"edges"`
	Notes       map[string][]noteView `json:"notes"`
	Truncated   bool                  `json:"truncated"`
	NextCursor  string                `json:"nextCursor,omitempty"`
	Missing     []string              `json:"missing,omitempty"`
	Hint        string                `json:"hint,omitempty"`
	// A lone block over budget returns only the edges and then the newest notes
	// that fit. NotesBlock names it, TotalNotes is its thread length and
	// NotesBeforeCursor is the notesBefore value that reads the notes older than
	// those returned ("end" when none fit). Edges work the same way with
	// edgesAfter ("start" when none fit).
	NotesTruncated    bool   `json:"notesTruncated,omitempty"`
	NotesBlock        string `json:"notesBlock,omitempty"`
	TotalNotes        int    `json:"totalNotes,omitempty"`
	NotesBeforeCursor string `json:"notesBeforeCursor,omitempty"`
	EdgesTruncated    bool   `json:"edgesTruncated,omitempty"`
	EdgesBlock        string `json:"edgesBlock,omitempty"`
	TotalEdges        int    `json:"totalEdges,omitempty"`
	EdgesAfterCursor  string `json:"edgesAfterCursor,omitempty"`
}

// summary is the short text content that accompanies the structured payload.
func (v mcpModelView) summary() string {
	const listed = 20
	var b strings.Builder
	if len(v.Nodes) == 0 && v.TotalBlocks > 0 {
		// A notesBefore or edgesAfter page: no block fields.
		count := 0
		for _, nv := range v.Notes {
			count += len(nv)
		}
		fmt.Fprintf(&b, "Model %q at revision %d (seq %d): continuation page with %d notes and %d edges.", v.Name, v.Revision, v.Seq, count, len(v.Edges))
	} else {
		fmt.Fprintf(&b, "Model %q at revision %d (seq %d): %d of %d blocks, %d edges.", v.Name, v.Revision, v.Seq, len(v.Nodes), v.TotalBlocks, len(v.Edges))
	}
	if len(v.Nodes) > 0 {
		b.WriteString(" Blocks: ")
		for i, n := range v.Nodes {
			if i == listed {
				fmt.Fprintf(&b, ", and %d more", len(v.Nodes)-listed)
				break
			}
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(n.Slug)
		}
		b.WriteString(".")
	}
	if len(v.Missing) > 0 {
		fmt.Fprintf(&b, " Not found: %s.", strings.Join(v.Missing, ", "))
	}
	if v.Truncated {
		fmt.Fprintf(&b, " Truncated: %s", v.Hint)
	}
	b.WriteString(" Notes and block data are in the structured content.")
	return b.String()
}

// A read_model cursor is opaque: the model revision it was issued at plus the
// last block ID returned.
func encodeMCPCursor(revision int64, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(revision, 10) + ":" + id))
}

func decodeMCPCursor(cursor string) (revision int64, id string, ok bool) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, "", false
	}
	rev, id, found := strings.Cut(string(raw), ":")
	revision, err = strconv.ParseInt(rev, 10, 64)
	return revision, id, found && err == nil
}

func jsonSize(v any) int {
	raw, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(raw)
}

// mcpReadError is a read_model failure with its own tool error code.
type mcpReadError struct {
	Code, Msg string
	Fields    []string
}

func (e *mcpReadError) Error() string { return e.Msg }

var errMCPStaleCursor = &mcpReadError{Code: "stale_cursor", Msg: "model changed since this cursor; restart without cursor", Fields: []string{"/cursor"}}

// readHint tells the agent how to read what this page left out.
func (v mcpModelView) readHint() string {
	var parts []string
	if len(v.Nodes) > 0 {
		parts = append(parts, fmt.Sprintf("returned %d of %d blocks;", len(v.Nodes), v.TotalBlocks))
	}
	if v.NextCursor != "" {
		parts = append(parts, fmt.Sprintf("call read_model again with cursor %q (and the same blocks and limit) for the next page, or with blocks:[ids] to read specific blocks in full.", v.NextCursor))
	}
	if v.NotesBeforeCursor != "" {
		parts = append(parts, fmt.Sprintf("Block %s has more notes than fit: call read_model with blocks:[%q] and notesBefore %q for the notes before that one (notes only; \"end\" means from the newest).", v.NotesBlock, v.NotesBlock, v.NotesBeforeCursor))
	}
	if v.EdgesAfterCursor != "" {
		parts = append(parts, fmt.Sprintf("Block %s has more edges than fit: call read_model with blocks:[%q] and edgesAfter %q for the following edges (edges only; \"start\" means from the first; an edge may repeat one already listed with its other block).", v.EdgesBlock, v.EdgesBlock, v.EdgesAfterCursor))
	}
	return strings.Join(parts, " ")
}

// notesPage returns only notes of one block that are older than before (a note
// ID, or "end" for the whole thread), the newest that fit. At least one note
// always fits, or the page fails with note_too_large.
func (v *mcpModelView) notesPage(block string, thread []noteView, before string, used int) error {
	end := len(thread)
	if before != "end" {
		end = -1
		for i, nt := range thread {
			if nt.ID == before {
				end = i
			}
		}
		if end < 0 {
			return fmt.Errorf("%w: /notesBefore: not a note of block %s", model.ErrInvalid, block)
		}
	}
	v.TotalNotes = len(thread)
	room, keep := mcpReadBudget-used-len(block)-4-2, 0
	for i := end - 1; i >= 0; i-- {
		size := jsonSize(thread[i]) + 1
		if size > room {
			break
		}
		room -= size
		keep++
	}
	if end > 0 && keep == 0 {
		return &mcpReadError{Code: "note_too_large", Msg: fmt.Sprintf("note %s of block %s is %d bytes, over the %d byte read budget; it cannot be returned", thread[end-1].ID, block, jsonSize(thread[end-1]), mcpReadBudget)}
	}
	v.Notes[block] = append([]noteView{}, thread[end-keep:end]...)
	if keep < end {
		v.NotesTruncated, v.NotesBlock, v.NotesBeforeCursor, v.Truncated = true, block, thread[end-keep].ID, true
	}
	return nil
}

// edgesPage returns only edges of one block with an ID after the cursor (an
// edgesAfter cursor, or "start"), as many as fit. At least one edge always fits,
// or the page fails with edge_too_large.
func (v *mcpModelView) edgesPage(block string, edges []model.Edge, after string, used int) error {
	afterID := ""
	if after != "start" {
		rev, id, ok := decodeMCPCursor(after)
		if !ok {
			return fmt.Errorf("%w: /edgesAfter: not a cursor returned by read_model", model.ErrInvalid)
		}
		if rev != v.Revision {
			return errMCPStaleCursor
		}
		afterID = id
	}
	var rest []model.Edge
	for _, e := range edges {
		if e.ID > afterID {
			rest = append(rest, e)
		}
	}
	v.TotalEdges = len(edges)
	room, keep := mcpReadBudget-used-2, 0
	for _, e := range rest {
		size := jsonSize(e) + 1
		if size > room {
			break
		}
		room -= size
		keep++
	}
	if len(rest) > 0 && keep == 0 {
		return &mcpReadError{Code: "edge_too_large", Msg: fmt.Sprintf("edge %s of block %s is %d bytes, over the %d byte read budget; it cannot be returned", rest[0].ID, block, jsonSize(rest[0]), mcpReadBudget)}
	}
	v.Edges = append(v.Edges, rest[:keep]...)
	if keep < len(rest) {
		v.EdgesTruncated, v.EdgesBlock, v.EdgesAfterCursor, v.Truncated = true, block, encodeMCPCursor(v.Revision, rest[keep-1].ID), true
	}
	return nil
}

// trimBlock fits a lone first block into the budget: its edges are cut first
// (edgesAfter reads the rest), then its notes down to the newest that fit
// (notesBefore reads the rest). A block whose own fields do not fit fails with
// block_too_large.
func (v *mcpModelView) trimBlock(n model.Node, nodeCost, used int, edges []model.Edge, nv []noteView) ([]model.Edge, []noteView, error) {
	room := mcpReadBudget - used - nodeCost - 2 // 2: the brackets of the notes list
	if room < 0 {
		return nil, nil, &mcpReadError{Code: "block_too_large", Msg: fmt.Sprintf("block %s (%s) is %d bytes without edges or notes, over the %d byte read budget; read other blocks with blocks:[ids]", n.Slug, n.ID, nodeCost, mcpReadBudget)}
	}
	keepEdges := 0
	for _, e := range edges {
		size := jsonSize(e) + 1
		if size > room {
			break
		}
		room -= size
		keepEdges++
	}
	if keepEdges < len(edges) {
		cursor := "start"
		if keepEdges > 0 {
			cursor = encodeMCPCursor(v.Revision, edges[keepEdges-1].ID)
		}
		v.EdgesTruncated, v.EdgesBlock, v.TotalEdges, v.EdgesAfterCursor, v.Truncated = true, n.ID, len(edges), cursor, true
		edges = edges[:keepEdges]
	}
	keepNotes := 0
	for i := len(nv) - 1; i >= 0; i-- {
		size := jsonSize(nv[i]) + 1
		if size > room {
			break
		}
		room -= size
		keepNotes++
	}
	if keepNotes < len(nv) {
		cursor := "end"
		if keepNotes > 0 {
			cursor = nv[len(nv)-keepNotes].ID
		}
		v.NotesTruncated, v.NotesBlock, v.TotalNotes, v.NotesBeforeCursor, v.Truncated = true, n.ID, len(nv), cursor, true
		nv = nv[len(nv)-keepNotes:]
	}
	return edges, nv, nil
}

// readModel returns blocks in ID order, starting after in.Cursor, restricted to
// in.Blocks when given, and never passes mcpReadBudget (or in.Limit blocks). A
// block arrives with its notes thread and edges; a lone first block that does
// not fit is trimmed (trimBlock). An edge arrives with its from-block, or with
// its to-block when only that end is selected, so across pages every edge
// appears once. With blocks:[one ID], notesBefore or edgesAfter return only that
// block's older notes or following edges.
func (a *mcpAPI) readModel(ctx context.Context, project string, in mcpInput) (mcpModelView, error) {
	var view mcpModelView
	err := a.cfg.Live.readConsistent(ctx, project, func(seq int64) error {
		p, err := a.cfg.Model.GetProject(ctx, project)
		if err != nil {
			return err
		}
		snap, err := a.cfg.Model.Snapshot(ctx, project)
		if err != nil {
			return err
		}
		notes, err := a.cfg.Model.NotesForProject(ctx, project)
		if err != nil {
			return err
		}
		// A step shows the current slug of the block it calls, not a name
		// the block had when the step was saved (kinds/call_target.go).
		snap.Nodes = kinds.CurrentCallTargets(snap.Nodes)
		view = mcpModelView{Project: project, Name: p.Name, Revision: snap.Revision, Seq: seq, Nodes: []model.Node{}, Edges: []model.Edge{}, Notes: map[string][]noteView{}}
		// A cursor pins the revision it was issued at. A write between pages could
		// add blocks below the cursor or edges to returned blocks, so a changed
		// revision must restart the read instead of silently skipping them.
		cursorID := ""
		if in.Cursor != "" {
			rev, id, ok := decodeMCPCursor(in.Cursor)
			if !ok {
				return fmt.Errorf("%w: /cursor: not a cursor returned by read_model", model.ErrInvalid)
			}
			if rev != snap.Revision {
				return errMCPStaleCursor
			}
			cursorID = id
		}
		candidates := snap.Nodes
		if len(in.Blocks) > 0 {
			want := map[string]bool{}
			for _, id := range in.Blocks {
				want[id] = true
			}
			candidates = nil
			for _, n := range snap.Nodes {
				if want[n.ID] {
					candidates = append(candidates, n)
					delete(want, n.ID)
				}
			}
			for _, id := range in.Blocks {
				if want[id] {
					view.Missing = append(view.Missing, id)
					delete(want, id)
				}
			}
		}
		view.TotalBlocks = len(candidates)
		inSet := make(map[string]bool, len(candidates))
		for _, n := range candidates {
			inSet[n.ID] = true
		}
		notesBy := map[string][]noteView{}
		for _, nt := range notes {
			notesBy[nt.NodeID] = append(notesBy[nt.NodeID], noteView{nt.ID, nt.NodeID, nt.Actor, nt.Body, nt.CreatedAt, nt.Resolved})
		}
		edgesBy := map[string][]model.Edge{}
		for _, e := range snap.Edges {
			switch {
			case inSet[e.FromNode]:
				edgesBy[e.FromNode] = append(edgesBy[e.FromNode], e)
			case inSet[e.ToNode]:
				edgesBy[e.ToNode] = append(edgesBy[e.ToNode], e)
			}
		}
		// Reserve the envelope as it looks when truncated, with worst-case fields.
		reserve := view
		worst := strings.Repeat("x", 96)
		reserve.Truncated, reserve.NextCursor, reserve.NotesTruncated, reserve.EdgesTruncated = true, worst, true, true
		reserve.NotesBlock, reserve.TotalNotes, reserve.NotesBeforeCursor = worst, 1<<30, worst
		reserve.EdgesBlock, reserve.TotalEdges, reserve.EdgesAfterCursor = worst, 1<<30, worst
		reserve.Nodes = make([]model.Node, 1) // for the "returned" part of the hint
		reserve.Hint = reserve.readHint()
		reserve.Nodes = view.Nodes
		used := jsonSize(reserve)

		if in.NotesBefore != "" || in.EdgesAfter != "" {
			field := "/notesBefore"
			if in.NotesBefore == "" {
				field = "/edgesAfter"
			} else if in.EdgesAfter != "" {
				return fmt.Errorf("%w: /edgesAfter: cannot be combined with notesBefore", model.ErrInvalid)
			}
			distinct := map[string]bool{}
			for _, id := range in.Blocks {
				distinct[id] = true
			}
			if len(distinct) != 1 {
				return fmt.Errorf("%w: %s: needs blocks with exactly one block ID", model.ErrInvalid, field)
			}
			if len(candidates) == 1 {
				id := candidates[0].ID
				if in.NotesBefore != "" {
					err = view.notesPage(id, notesBy[id], in.NotesBefore, used)
				} else {
					err = view.edgesPage(id, edgesBy[id], in.EdgesAfter, used)
				}
				if err != nil {
					return err
				}
				if view.Truncated {
					view.Hint = view.readHint()
				}
			}
			return nil
		}

		moreBlocks := false
		for _, n := range candidates {
			if n.ID <= cursorID {
				continue
			}
			nv := notesBy[n.ID]
			if nv == nil {
				nv = []noteView{}
			}
			edges := edgesBy[n.ID]
			nodeCost := jsonSize(n) + 1 + len(n.ID) + 4
			cost := nodeCost + jsonSize(nv)
			for _, e := range edges {
				cost += jsonSize(e) + 1
			}
			if len(view.Nodes) > 0 && (used+cost > mcpReadBudget || (in.Limit > 0 && len(view.Nodes) >= in.Limit)) {
				view.Truncated, moreBlocks = true, true
				break
			}
			if len(view.Nodes) == 0 && used+cost > mcpReadBudget {
				if edges, nv, err = view.trimBlock(n, nodeCost, used, edges, nv); err != nil {
					return err
				}
				cost = nodeCost + jsonSize(nv)
				for _, e := range edges {
					cost += jsonSize(e) + 1
				}
			}
			used += cost
			view.Nodes = append(view.Nodes, n)
			view.Notes[n.ID] = nv
			view.Edges = append(view.Edges, edges...)
		}
		if moreBlocks {
			view.NextCursor = encodeMCPCursor(snap.Revision, view.Nodes[len(view.Nodes)-1].ID)
		}
		if view.Truncated {
			view.Hint = view.readHint()
		}
		return nil
	})
	return view, err
}

func (a *mcpAPI) readTimeline(ctx context.Context, project string, in mcpInput) (any, error) {
	limit := in.Limit
	if limit == 0 {
		limit = defaultTimelinePage
	}
	var recs []model.OpRecord
	after := int64(0)
	more := false
	if in.After != nil {
		after = *in.After
		var err error
		recs, err = a.cfg.Model.Timeline(ctx, project, after, limit+1)
		if err != nil {
			return nil, err
		}
		more = len(recs) > limit
		if more {
			recs = recs[:limit]
		}
	} else {
		err := a.cfg.Live.readConsistent(ctx, project, func(int64) error {
			var err error
			recs, err = a.cfg.Model.LatestTimeline(ctx, project, limit)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	items := make([]timelineItem, 0, len(recs))
	next := after
	for _, rec := range recs {
		var payload opPayload
		if err := json.Unmarshal(rec.Payload, &payload); err != nil {
			return nil, err
		}
		items = append(items, timelineItem{rec.ID, rec.ChangeID, rec.Actor, rec.Type, payload.Target, payload.Args, payload.Rationale, rec.BaseRevision, rec.ResultRevision, rec.CreatedAt, payload.Owner})
		next = rec.ID
	}
	return map[string]any{"items": items, "next": next, "more": more}, nil
}

var mcpHeaderID = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

func (a *mcpAPI) apply(ctx context.Context, req *mcp.CallToolRequest, in mcpInput, ops []model.Op) *mcp.CallToolResult {
	name := "unknown"
	if info := req.ClientInfo(); info != nil && strings.TrimSpace(info.Name) != "" {
		name = info.Name
	} else if req.Extra != nil {
		// Retain only the first HTTP product name, not versions or comments.
		if products := strings.Fields(req.Extra.Header.Get("User-Agent")); len(products) > 0 {
			if product, _, _ := strings.Cut(products[0], "/"); product != "" {
				if len(product) > 128 || !mcpHeaderID.MatchString(product) {
					return mcpInvalid("User-Agent product name must be at most 128 bytes and contain only [A-Za-z0-9._:-]", "User-Agent")
				}
				name = product
			}
		}
	}
	session := ""
	if req.Extra != nil {
		session = req.Extra.Header.Get(MCPSessionHeader)
		if session != "" && (len(session) > 128 || !mcpHeaderID.MatchString(session)) {
			return mcpInvalid("X-Schematic-Session must be at most 128 bytes and contain only [A-Za-z0-9._:-]", MCPSessionHeader)
		}
	}
	if session == "" {
		session = "mcp:" + name
	}
	project, err := a.project(ctx, in)
	if err != nil {
		return a.failure(err)
	}
	res, err := a.cfg.Live.Apply(ctx, model.Change{ProjectID: project, BaseRevision: in.BaseRevision, IdempotencyKey: in.IdempotencyKey, Rationale: in.Rationale, Actor: model.Actor{Type: model.ActorAgent, ID: name, Session: session}, Ops: ops})
	if err != nil {
		return a.failure(err)
	}
	return mcpResult(map[string]any{"changeId": res.ChangeID, "revision": res.Revision, "replayed": res.Replayed, "ids": res.IDs, "seq": res.Seq, "pending": res.Pending}, false)
}
