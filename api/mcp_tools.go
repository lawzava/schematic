package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/lawzava/schematic/model"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mcpObject(props map[string]*jsonschema.Schema, required ...string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Properties: props, Required: required, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}}
}
func mcpText() *jsonschema.Schema { return &jsonschema.Schema{Type: "string"} }
func mcpConst(v any) *jsonschema.Schema {
	return &jsonschema.Schema{Const: &v}
}

func mcpOpSchema[T any]() *jsonschema.Schema {
	// RawMessage is a JSON value on the wire, not its Go []byte storage.
	s, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[json.RawMessage](): {},
	}})
	if err != nil {
		panic(fmt.Sprintf("api: operation schema: %v", err))
	}
	for _, field := range []string{"config", "patch"} {
		if _, ok := s.Properties[field]; ok {
			s.Properties[field] = &jsonschema.Schema{Type: "object"}
		}
	}
	return s
}

// A merge patch is not a complete config: required fields, references and
// conditional schemas apply only after merging. Publish the registry contract
// as a schema definition, and let the transactional validator check the result.
func mcpPatchSchema(s *jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "object",
		Description: "RFC 7386 merge patch; null deletes a field. The complete config contract is in $defs/config and is validated after merging.",
		Defs:        map[string]*jsonschema.Schema{"config": s},
	}
}

func mcpWriteSchema(args *jsonschema.Schema) *jsonschema.Schema {
	return mcpObject(map[string]*jsonschema.Schema{
		"project": mcpText(), "baseRevision": {Type: "integer", Minimum: jsonschema.Ptr(float64(0))},
		"idempotencyKey": {Type: "string", MinLength: jsonschema.Ptr(1)}, "rationale": mcpText(), "args": args,
	}, "baseRevision", "idempotencyKey", "args")
}

// register uses the raw SDK API to retain structured, actionable tool errors
// for schema failures, instead of turning them into opaque JSON-RPC errors.
func (a *mcpAPI) register(s *mcp.Server, name, description string, schema *jsonschema.Schema, run func(context.Context, *mcp.CallToolRequest, mcpInput) *mcp.CallToolResult) {
	resolved, err := schema.Resolve(nil)
	if err != nil {
		panic(fmt.Sprintf("api: MCP tool %s schema: %v", name, err))
	}
	s.AddTool(&mcp.Tool{Name: name, Description: description, InputSchema: schema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var value any
		if err := json.Unmarshal(req.Params.Arguments, &value); err != nil {
			return mcpInvalid("arguments must be a JSON object", "/"), nil
		}
		if err := resolved.Validate(value); err != nil {
			fields := mcpSchemaFields(schema, value, "")
			if len(fields) == 0 {
				fields = []string{"/"}
			}
			return mcpInvalid(err.Error(), fields...), nil
		}
		var in mcpInput
		if err := json.Unmarshal(req.Params.Arguments, &in); err != nil {
			return mcpInvalid(err.Error(), "/"), nil
		}
		return run(ctx, req, in), nil
	})
}

// Pinpoint object/array fields in schema diagnostics. Full-schema validation
// above remains the acceptance oracle, including compositions and references.
func mcpSchemaFields(s *jsonschema.Schema, v any, path string) []string {
	if s == nil {
		return nil
	}
	var fields []string
	switch v := v.(type) {
	case map[string]any:
		for _, key := range s.Required {
			if _, ok := v[key]; !ok {
				fields = append(fields, path+"/"+mcpPointer(key))
			}
		}
		for key, value := range v {
			child, ok := s.Properties[key]
			if !ok {
				child = s.AdditionalProperties
			}
			if child == nil {
				continue
			}
			fields = append(fields, mcpSchemaFields(child, value, path+"/"+mcpPointer(key))...)
		}
	case []any:
		for i, value := range v {
			fields = append(fields, mcpSchemaFields(s.Items, value, path+"/"+strconv.Itoa(i))...)
		}
	}
	if len(fields) == 0 {
		resolved, err := s.Resolve(nil)
		if err == nil && resolved.Validate(v) != nil {
			fields = append(fields, path)
		}
	}
	slices.Sort(fields)
	return slices.Compact(fields)
}
func mcpPointer(v string) string {
	return strings.ReplaceAll(strings.ReplaceAll(v, "~", "~0"), "/", "~1")
}

func (a *mcpAPI) registerTools(s *mcp.Server) {
	read := mcpObject(map[string]*jsonschema.Schema{
		"project":     mcpText(),
		"blocks":      {Type: "array", Items: mcpText(), Description: "Read only these block IDs, each with its full notes thread."},
		"cursor":      {Type: "string", Description: "Opaque nextCursor of a truncated page. If the model changed since it was issued, the call fails with stale_cursor: restart without a cursor."},
		"notesBefore": {Type: "string", Description: "With blocks:[one ID]: return only that block's notes older than this note ID, or \"end\" for its newest (the notesBeforeCursor of a page whose notesTruncated is true)."},
		"edgesAfter":  {Type: "string", Description: "With blocks:[one ID]: return only that block's edges after this cursor, or \"start\" for its first (the edgesAfterCursor of a page whose edgesTruncated is true)."},
		"limit":       {Type: "integer", Minimum: jsonschema.Ptr(float64(1)), Description: "Return at most this many blocks."},
	})
	a.register(s, "read_model", fmt.Sprintf("Read the model: blocks in ID order with intent, config and all threaded notes, plus edges. The structured content holds the data and the text content a short summary. The response stays under %d KB; when truncated is true, call again with cursor set to nextCursor for the next page, or with blocks:[ids] to read specific blocks in full. An edge arrives with its from-block (or its to-block when only that end is selected).", mcpReadBudget>>10), read, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpInput) *mcp.CallToolResult {
		project, err := a.project(ctx, in)
		if err != nil {
			return a.failure(err)
		}
		out, err := a.readModel(ctx, project, in)
		var readErr *mcpReadError
		if errors.As(err, &readErr) {
			out := map[string]any{"code": readErr.Code, "error": readErr.Msg}
			if len(readErr.Fields) > 0 {
				out["fields"] = readErr.Fields
			}
			return mcpResult(out, true)
		}
		if err != nil {
			return a.failure(err)
		}
		return mcpSummaryResult(out, out.summary())
	})
	a.register(s, "read_timeline", "Read latest N operations (limit, default 100, max 500), or oldest-first operations after an op-ID cursor. after:0 starts at the beginning; next is the forward cursor.", mcpObject(map[string]*jsonschema.Schema{"project": mcpText(), "after": {Type: "integer", Minimum: jsonschema.Ptr(float64(0))}, "limit": {Type: "integer", Minimum: jsonschema.Ptr(float64(1)), Maximum: jsonschema.Ptr(float64(maxTimelinePage))}}), func(ctx context.Context, _ *mcp.CallToolRequest, in mcpInput) *mcp.CallToolResult {
		project, err := a.project(ctx, in)
		if err != nil {
			return a.failure(err)
		}
		out, err := a.readTimeline(ctx, project, in)
		if err != nil {
			return a.failure(err)
		}
		return mcpResult(out, false)
	})
	a.register(s, "list_kinds", "List registered block kinds, ports, config schemas and edge capability schemas.", mcpObject(nil), func(context.Context, *mcp.CallToolRequest, mcpInput) *mcp.CallToolResult {
		return mcpResult(map[string]any{"palette": a.cfg.Registry.Palette(), "schemas": a.cfg.Registry.Schemas(), "edgeSchemas": a.cfg.Registry.EdgeSchemas()}, false)
	})
	var batchOps []*jsonschema.Schema
	// Names and config schemas come from the same registry used by validation.
	for _, export := range a.cfg.Registry.Schemas() {
		var config jsonschema.Schema
		if err := json.Unmarshal(export.Schema, &config); err != nil {
			panic(err)
		}
		// Preserve local $ref scope when the standalone config is embedded in
		// a tool envelope. Its registry ID supplies a distinct schema resource.
		if config.ID == "" {
			config.ID = "urn:schematic:kind:" + export.ID
		}
		add := mcpOpSchema[model.NodeAdd]()
		add.Properties["kind"] = mcpConst(export.ID)
		add.Properties["kindVersion"] = mcpConst(export.Version)
		add.Properties["config"] = &config
		batchOps = append(batchOps, mcpObject(map[string]*jsonschema.Schema{"type": mcpConst("node.add"), "args": add}, "type", "args"))
		// Kind and version are server-owned in the named convenience tool.
		namedAdd := mcpOpSchema[model.NodeAdd]()
		delete(namedAdd.Properties, "kind")
		delete(namedAdd.Properties, "kindVersion")
		namedAdd.Required = slices.DeleteFunc(namedAdd.Required, func(v string) bool { return v == "kind" || v == "kindVersion" })
		namedAdd.Properties["config"] = &config
		a.registerOp(s, "add_block_"+export.ID, "Add a "+export.ID+" block. Kind and version are supplied by the server.", "node.add", namedAdd, export.ID, export.Version, "")
		configure := mcpOpSchema[model.NodeConfigure]()
		configure.Properties["patch"] = mcpPatchSchema(&config)
		a.registerOp(s, "configure_block_"+export.ID, "Merge-patch a "+export.ID+" block config (null deletes a field).", "node.configure", configure, export.ID, export.Version, "")
	}
	for _, export := range a.cfg.Registry.EdgeSchemas() {
		var config jsonschema.Schema
		if err := json.Unmarshal(export.Schema, &config); err != nil {
			panic(err)
		}
		connect := mcpOpSchema[model.EdgeConnect]()
		connect.Properties["config"] = &config
		// Port choices derive from registry metadata, never a separate kind list.
		var fromPorts, toPorts []any
		for _, kind := range a.cfg.Registry.Palette() {
			for _, port := range kind.Ports {
				if port.Capability != export.ID {
					continue
				}
				if port.Direction == "consume" {
					fromPorts = append(fromPorts, port.ID)
				} else {
					toPorts = append(toPorts, port.ID)
				}
			}
		}
		if len(fromPorts) == 0 || len(toPorts) == 0 {
			continue
		}
		connect.Properties["fromPort"] = &jsonschema.Schema{Type: "string", Enum: fromPorts}
		connect.Properties["toPort"] = &jsonschema.Schema{Type: "string", Enum: toPorts}
		a.registerOp(s, "connect_"+export.ID, "Connect consumer to provider ports for "+export.ID+".", "edge.connect", connect, "", 0, export.ID)
		configure := mcpOpSchema[model.EdgeConfigure]()
		configure.Properties["patch"] = mcpPatchSchema(&config)
		a.registerOp(s, "configure_edge_"+export.ID, "Merge-patch a "+export.ID+" edge config.", "edge.configure", configure, "", 0, export.ID)
	}
	simple := []struct {
		name, description, op string
		schema                *jsonschema.Schema
	}{
		{"rename_block", "Rename a block slug and optional display name.", "node.rename", mcpOpSchema[model.NodeRename]()},
		{"remove_block", "Remove a block and its children, edges, notes and layout.", "node.remove", mcpOpSchema[model.NodeRemove]()},
		{"disconnect_edge", "Remove an edge.", "edge.disconnect", mcpOpSchema[model.EdgeDisconnect]()},
		{"set_intent", "Record why a block exists for later agent sessions.", "node.setIntent", mcpOpSchema[model.NodeSetIntent]()},
		{"add_note", "Append a note for future sessions to a block's thread.", "note.add", mcpOpSchema[model.NoteAdd]()},
		{"resolve_note", "Mark a threaded note resolved.", "note.resolve", mcpOpSchema[model.NoteResolve]()},
	}
	for _, tool := range simple {
		a.registerOp(s, tool.name, tool.description, tool.op, tool.schema, "", 0, "")
		batchOps = append(batchOps, mcpObject(map[string]*jsonschema.Schema{"type": mcpConst(tool.op), "args": tool.schema}, "type", "args"))
	}
	// Raw batches expose the model wire operations, including layout/ink. Their
	// actor is never decoded from caller input; the envelope rejects extra keys.
	for _, op := range []struct {
		typ    string
		schema *jsonschema.Schema
	}{
		{"node.configure", mcpOpSchema[model.NodeConfigure]()}, {"edge.connect", mcpOpSchema[model.EdgeConnect]()}, {"edge.configure", mcpOpSchema[model.EdgeConfigure]()},
		{"field.reset", mcpOpSchema[model.FieldReset]()}, {"layout.set", mcpOpSchema[model.LayoutSet]()}, {"ink.add", mcpOpSchema[model.InkAdd]()}, {"ink.remove", mcpOpSchema[model.InkRemove]()},
	} {
		batchOps = append(batchOps, mcpObject(map[string]*jsonschema.Schema{"type": mcpConst(op.typ), "args": op.schema}, "type", "args"))
	}
	batch := mcpWriteSchema(nil)
	delete(batch.Properties, "args")
	batch.Properties["ops"] = &jsonschema.Schema{Type: "array", MinItems: jsonschema.Ptr(1), Items: &jsonschema.Schema{AnyOf: batchOps}}
	batch.Required = []string{"baseRevision", "idempotencyKey", "ops"}
	a.register(s, "apply_change", "Apply an atomic raw batch {ops:[{type,args}]} at baseRevision with a stable idempotencyKey. Actor attribution is server-owned.", batch, func(ctx context.Context, req *mcp.CallToolRequest, in mcpInput) *mcp.CallToolResult {
		ops := make([]model.Op, 0, len(in.Ops))
		for i, wire := range in.Ops {
			op, err := model.DecodeOp(wire.Type, wire.Args)
			if err != nil {
				return mcpInvalid(err.Error(), fmt.Sprintf("/ops/%d/args", i))
			}
			ops = append(ops, op)
		}
		return a.apply(ctx, req, in, ops)
	})
}

func (a *mcpAPI) registerOp(s *mcp.Server, name, description, typ string, schema *jsonschema.Schema, kind string, version int, capability string) {
	a.register(s, name, description, mcpWriteSchema(schema), func(ctx context.Context, req *mcp.CallToolRequest, in mcpInput) *mcp.CallToolResult {
		args := in.Args
		if typ == "node.add" {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(args, &fields); err != nil {
				return mcpInvalid(err.Error(), "/args")
			}
			fields["kind"], _ = json.Marshal(kind)
			fields["kindVersion"], _ = json.Marshal(version)
			args, _ = json.Marshal(fields)
		}
		op, err := model.DecodeOp(typ, args)
		if err != nil {
			return mcpInvalid(err.Error(), "/args")
		}
		if typ == "node.configure" || capability != "" {
			if err := a.checkTarget(ctx, in, op, kind, version, capability); err != nil {
				// A completed change may be retried after its target was removed.
				// Let Live.Apply verify and replay an existing key before checking
				// current targets; a reused key with different input still fails.
				seen, lookupErr := a.hasIdempotencyKey(ctx, in)
				if lookupErr != nil {
					return a.failure(lookupErr)
				}
				if !seen {
					return a.failure(err)
				}
			}
		}
		return a.apply(ctx, req, in, []model.Op{op})
	})
}

// This indexed lookup only runs when a convenience tool's target check fails;
// replay and request-equivalence checks stay model-owned.
func (a *mcpAPI) hasIdempotencyKey(ctx context.Context, in mcpInput) (bool, error) {
	project, err := a.project(ctx, in)
	if err != nil {
		return false, err
	}
	_, err = a.cfg.Model.ChangeByIdempotencyKey(ctx, project, in.IdempotencyKey)
	if errors.Is(err, model.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Convenience tool names assert kind/capability. The model still validates
// the final transaction graph and all values; this check cannot grant authority.
func (a *mcpAPI) checkTarget(ctx context.Context, in mcpInput, op model.Op, kind string, version int, capability string) error {
	project, err := a.project(ctx, in)
	if err != nil {
		return err
	}
	snap, err := a.cfg.Model.Snapshot(ctx, project)
	if err != nil {
		return err
	}
	var nodeID, portID string
	switch op := op.(type) {
	case model.NodeConfigure:
		for _, node := range snap.Nodes {
			if node.ID == op.ID {
				if node.Kind != kind || node.KindVersion != version {
					return fmt.Errorf("%w: /args/id: block is not %s version %d", model.ErrInvalid, kind, version)
				}
				return nil
			}
		}
		// Live.Apply owns missing-target, stale-field and replay semantics.
		return nil
	case model.EdgeConnect:
		nodeID, portID = op.From, op.FromPort
	case model.EdgeConfigure:
		for _, edge := range snap.Edges {
			if edge.ID == op.ID {
				nodeID, portID = edge.FromNode, edge.FromPort
				break
			}
		}
		if nodeID == "" {
			return nil
		}
	}
	for _, node := range snap.Nodes {
		if node.ID == nodeID {
			for _, entry := range a.cfg.Registry.Palette() {
				if entry.ID == node.Kind {
					for _, port := range entry.Ports {
						if port.ID == portID && port.Capability == capability {
							return nil
						}
					}
				}
			}
			return fmt.Errorf("%w: /args: source port must have capability %s", model.ErrInvalid, capability)
		}
	}
	return nil
}
