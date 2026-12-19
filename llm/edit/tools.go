package edit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/lawzava/schematic/internal/fieldpath"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/model"
)

// The tools are the model operations (design section 6.1) as function tools.
// Each takes a required short rationale, which becomes the Change's rationale
// and, through it, the rationale of every field the change sets. The wording
// follows the MCP tool descriptions in package api. Layout, ink and field.reset
// are not offered: the LLM has no business moving blocks, drawing, or undoing a
// person's choice.

const rationaleHelp = "One short sentence saying why you make this change. It is shown to the person next to every field it sets."

func obj(props map[string]any, required ...string) json.RawMessage {
	props["rationale"] = map[string]any{"type": "string", "minLength": 1, "description": rationaleHelp}
	required = append(required, "rationale")
	b, err := json.Marshal(map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false})
	if err != nil {
		panic(fmt.Sprintf("edit: tool schema: %v", err))
	}
	return b
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func free(desc string) map[string]any {
	return map[string]any{"type": "object", "description": desc}
}

const blockRef = "A block: its id, or its slug (for a block inside a logic block, \"logic-slug/child-slug\" also works). Use the slug of a block you added earlier in this conversation."

// Tools returns the function tools offered to the model.
func Tools(reg *kinds.Registry) []llm.Tool {
	var kindIDs []string
	for _, e := range reg.Palette() {
		kindIDs = append(kindIDs, e.ID)
	}
	single := singleTools(kindIDs)
	names := make([]string, len(single))
	for i, t := range single {
		names[i] = t.Name
	}
	return append([]llm.Tool{batchToolDef(names)}, single...)
}

func singleTools(kindIDs []string) []llm.Tool {
	return []llm.Tool{
		{Name: "add_block", Description: "Add a block (no parent) or a node inside a logic block (parent). Kind, parent placement and config are validated against the kind catalog.",
			Schema: obj(map[string]any{
				"kind":        map[string]any{"type": "string", "enum": kindIDs},
				"slug":        str("Short lowercase name, unique among its siblings, for example \"customers-db\"."),
				"displayName": str("Optional label shown on the canvas."),
				"parent":      str("The logic block that holds this node (content kinds such as trigger.schedule need one). " + blockRef),
				"intent":      str("Optional: why this block exists, in a sentence. It is shared memory for later sessions."),
				"config":      free("Kind config (see the kind catalog). Omit to take the defaults."),
			}, "kind", "slug")},
		{Name: "configure_block", Description: "Merge-patch a block's config (RFC 7386; null deletes a field). The result is validated against the kind schema. Arrays are replaced whole.",
			Schema: obj(map[string]any{"block": str(blockRef), "patch": free("The merge patch.")}, "block", "patch")},
		{Name: "rename_block", Description: "Rename a block's slug and optionally its display name.",
			Schema: obj(map[string]any{"block": str(blockRef), "slug": str("The new slug."), "displayName": str("Optional new label.")}, "block", "slug")},
		{Name: "remove_block", Description: "Remove a block and its children, edges, notes and layout.",
			Schema: obj(map[string]any{"block": str(blockRef)}, "block")},
		{Name: "set_intent", Description: "Record why a block exists for later sessions.",
			Schema: obj(map[string]any{"block": str(blockRef), "text": str("The intent.")}, "block", "text")},
		{Name: "connect", Description: "Connect a consumer port to a provider port of the same capability. An edge is a permission: a block reaches only what it is connected to.",
			Schema: obj(map[string]any{
				"from": str("The consuming block. " + blockRef), "fromPort": str("A consume port of that block."),
				"to": str("The providing block. " + blockRef), "toPort": str("A provide port of that block, with the same capability."),
				"config": free("Optional edge config, for example {\"tables\":[\"orders\"],\"mode\":\"read\"} on a data-api edge."),
			}, "from", "fromPort", "to", "toPort")},
		{Name: "configure_edge", Description: "Merge-patch an edge's config.",
			Schema: obj(map[string]any{"edge": str("The edge id."), "patch": free("The merge patch.")}, "edge", "patch")},
		{Name: "disconnect_edge", Description: "Remove an edge.",
			Schema: obj(map[string]any{"edge": str("The edge id.")}, "edge")},
		{Name: "add_note", Description: "Append a note to a block's thread for future sessions: a decision, unfinished work, context.",
			Schema: obj(map[string]any{"block": str(blockRef), "body": str("The note.")}, "block", "body")},
	}
}

// built is a tool call turned into a change.
type built struct {
	ops       []model.Op
	rationale string
	summary   string
	base      int64
	newID     string // the ID of the block this call adds
}

// decode reads args into dst, rejecting unknown fields.
func decode(args json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: invalid arguments: %v", model.ErrInvalid, err)
	}
	if _, err := dec.Token(); err == nil {
		return fmt.Errorf("%w: invalid arguments: trailing data", model.ErrInvalid)
	}
	return nil
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{model.ErrInvalid}, a...)...)
}

// object returns raw when it is a JSON object, nil when it is absent or null.
func object(raw json.RawMessage, field string) (json.RawMessage, error) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return nil, nil
	}
	if t[0] != '{' {
		return nil, invalid("%s must be a JSON object", field)
	}
	return raw, nil
}

func (r *Runner) build(ctx context.Context, project string, tc llm.ToolCall) (built, error) {
	snap, err := r.Host.Snapshot(ctx, project)
	if err != nil {
		return built{}, err
	}
	b := built{base: snap.Revision}
	var common struct {
		Rationale string `json:"rationale"`
	}
	// The rationale is read first so a missing one is reported before any
	// other problem with the call.
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(tc.Args, &generic); err != nil {
		return built{}, invalid("%s: arguments must be a JSON object", tc.Name)
	}
	if raw, ok := generic["rationale"]; ok {
		_ = json.Unmarshal(raw, &common.Rationale)
	}
	b.rationale = strings.TrimSpace(common.Rationale)
	if b.rationale == "" {
		return built{}, invalid("every tool call needs a rationale: one short sentence saying why")
	}
	delete(generic, "rationale")
	args, _ := json.Marshal(generic)
	nodeRef := func(ref string) (model.Node, error) { return resolve(snap, ref) }
	label := func(n model.Node) string { return fmt.Sprintf("%q", n.Slug) }
	// in names the parent of an inner block, so two steps with one slug in
	// different logic blocks read apart.
	in := func(n model.Node) string {
		for _, p := range snap.Nodes {
			if n.ParentID != "" && p.ID == n.ParentID {
				return fmt.Sprintf(" in %q", p.Slug)
			}
		}
		return ""
	}
	inner := func(n model.Node) string { return label(n) + in(n) }

	switch tc.Name {
	case "add_block":
		var a struct {
			Kind, Slug, DisplayName, Parent, Intent string
			Config                                  json.RawMessage
		}
		if err := decode(args, &a); err != nil {
			return built{}, err
		}
		version := 0
		for _, e := range r.Registry.Palette() {
			if e.ID == a.Kind {
				version = e.Version
			}
		}
		if version == 0 {
			return built{}, invalid("unknown kind %q; the kinds are: %s", a.Kind, strings.Join(kindList(r.Registry), ", "))
		}
		cfg, err := object(a.Config, "config")
		if err != nil {
			return built{}, err
		}
		add := model.NodeAdd{Kind: a.Kind, KindVersion: version, Slug: a.Slug, DisplayName: a.DisplayName, Config: cfg}
		b.summary = fmt.Sprintf("Add %s block %q", a.Kind, a.Slug)
		if a.Parent != "" {
			parent, err := nodeRef(a.Parent)
			if err != nil {
				return built{}, err
			}
			add.Parent = parent.ID
			b.summary += " in " + label(parent)
		}
		if add.ID, err = r.Host.NewID(); err != nil {
			return built{}, err
		}
		b.newID = add.ID
		b.ops = []model.Op{add}
		if strings.TrimSpace(a.Intent) != "" {
			b.ops = append(b.ops, model.NodeSetIntent{ID: add.ID, Text: a.Intent})
		}
	case "configure_block":
		var a struct {
			Block string
			Patch json.RawMessage
		}
		if err := decode(args, &a); err != nil {
			return built{}, err
		}
		n, err := nodeRef(a.Block)
		if err != nil {
			return built{}, err
		}
		patch, err := object(a.Patch, "patch")
		if err != nil || patch == nil {
			return built{}, invalid("patch must be a JSON object")
		}
		b.ops = []model.Op{model.NodeConfigure{ID: n.ID, Patch: patch}}
		b.summary = fmt.Sprintf("Configure %s: %s", inner(n), strings.Join(patchKeys(patch), ", "))
	case "rename_block":
		var a struct{ Block, Slug, DisplayName string }
		if err := decode(args, &a); err != nil {
			return built{}, err
		}
		n, err := nodeRef(a.Block)
		if err != nil {
			return built{}, err
		}
		b.ops = []model.Op{model.NodeRename{ID: n.ID, Slug: a.Slug, DisplayName: a.DisplayName}}
		b.summary = fmt.Sprintf("Rename %s to %q", inner(n), a.Slug)
	case "remove_block":
		var a struct{ Block string }
		if err := decode(args, &a); err != nil {
			return built{}, err
		}
		n, err := nodeRef(a.Block)
		if err != nil {
			return built{}, err
		}
		b.ops = []model.Op{model.NodeRemove{ID: n.ID}}
		b.summary = "Remove " + inner(n)
	case "set_intent":
		var a struct{ Block, Text string }
		if err := decode(args, &a); err != nil {
			return built{}, err
		}
		n, err := nodeRef(a.Block)
		if err != nil {
			return built{}, err
		}
		b.ops = []model.Op{model.NodeSetIntent{ID: n.ID, Text: a.Text}}
		b.summary = "Set the intent of " + inner(n)
	case "connect":
		var a struct {
			From, FromPort, To, ToPort string
			Config                     json.RawMessage
		}
		if err := decode(args, &a); err != nil {
			return built{}, err
		}
		from, err := nodeRef(a.From)
		if err != nil {
			return built{}, err
		}
		to, err := nodeRef(a.To)
		if err != nil {
			return built{}, err
		}
		cfg, err := object(a.Config, "config")
		if err != nil {
			return built{}, err
		}
		b.ops = []model.Op{model.EdgeConnect{From: from.ID, FromPort: a.FromPort, To: to.ID, ToPort: a.ToPort, Config: cfg}}
		b.summary = fmt.Sprintf("Connect %s to %s (%s)", label(from), label(to), a.ToPort)
		if a.FromPort == "in" {
			// A flow edge: "in" is the flow input of a step (the only port
			// of that name), so the provider runs first. Word it in
			// execution order, naming a branch port.
			branch := ""
			if a.ToPort != "out" {
				branch = " (" + a.ToPort + ")"
			}
			b.summary = fmt.Sprintf("Connect %s%s → %s%s", label(to), branch, label(from), in(from))
		}
	case "configure_edge":
		var a struct {
			Edge  string
			Patch json.RawMessage
		}
		if err := decode(args, &a); err != nil {
			return built{}, err
		}
		e, err := edgeRef(snap, a.Edge)
		if err != nil {
			return built{}, err
		}
		patch, err := object(a.Patch, "patch")
		if err != nil || patch == nil {
			return built{}, invalid("patch must be a JSON object")
		}
		b.ops = []model.Op{model.EdgeConfigure{ID: e.ID, Patch: patch}}
		b.summary = "Configure the edge " + edgeLabel(snap, e)
	case "disconnect_edge":
		var a struct{ Edge string }
		if err := decode(args, &a); err != nil {
			return built{}, err
		}
		e, err := edgeRef(snap, a.Edge)
		if err != nil {
			return built{}, err
		}
		b.ops = []model.Op{model.EdgeDisconnect{ID: e.ID}}
		b.summary = "Remove the edge " + edgeLabel(snap, e)
	case "add_note":
		var a struct{ Block, Body string }
		if err := decode(args, &a); err != nil {
			return built{}, err
		}
		n, err := nodeRef(a.Block)
		if err != nil {
			return built{}, err
		}
		b.ops = []model.Op{model.NoteAdd{NodeID: n.ID, Body: a.Body}}
		b.summary = "Add a note to " + label(n)
	default:
		names := make([]string, 0, 9)
		for _, t := range Tools(r.Registry) {
			names = append(names, t.Name)
		}
		return built{}, invalid("unknown tool %q; the tools are: %s", tc.Name, strings.Join(names, ", "))
	}
	return b, nil
}

func kindList(reg *kinds.Registry) []string {
	var out []string
	for _, e := range reg.Palette() {
		out = append(out, e.ID)
	}
	return out
}

func patchKeys(patch json.RawMessage) []string {
	var m map[string]json.RawMessage
	if json.Unmarshal(patch, &m) != nil {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// resolve finds a node by ID, by slug path ("logic/child"), or by a slug that
// names exactly one node.
func resolve(snap *model.Snapshot, ref string) (model.Node, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return model.Node{}, invalid("a block reference is empty")
	}
	for _, n := range snap.Nodes {
		if n.ID == ref {
			return n, nil
		}
	}
	if path := strings.Split(ref, "/"); len(path) > 1 {
		parent := ""
		var found model.Node
		ok := true
		for _, slug := range path {
			ok = false
			for _, n := range snap.Nodes {
				if n.ParentID == parent && n.Slug == slug {
					found, ok, parent = n, true, n.ID
					break
				}
			}
			if !ok {
				break
			}
		}
		if ok {
			return found, nil
		}
	}
	var matches []model.Node
	for _, n := range snap.Nodes {
		if n.Slug == ref {
			matches = append(matches, n)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return model.Node{}, fmt.Errorf("%w: no block %q; use an id or slug from the model", model.ErrNotFound, ref)
	}
	return model.Node{}, invalid("the slug %q names %d blocks; use an id", ref, len(matches))
}

func edgeRef(snap *model.Snapshot, id string) (model.Edge, error) {
	for _, e := range snap.Edges {
		if e.ID == id {
			return e, nil
		}
	}
	return model.Edge{}, fmt.Errorf("%w: no edge %q; use an edge id from the model", model.ErrNotFound, id)
}

func edgeLabel(snap *model.Snapshot, e model.Edge) string {
	name := func(id string) string {
		for _, n := range snap.Nodes {
			if n.ID == id {
				return fmt.Sprintf("%q", n.Slug)
			}
		}
		return id
	}
	return name(e.FromNode) + " to " + name(e.ToNode)
}

// FieldView is one pinned field of a proposal with the value it holds now and
// the value the proposal would set.
type FieldView struct {
	OwnerID string `json:"ownerId"`
	Block   string `json:"block,omitempty"` // slug of the owning block, when known
	Path    string `json:"path"`
	// Label is the path for people when it names list items by id: each item
	// by its name ("tables › orders › columns › total › name").
	Label  string       `json:"label,omitempty"`
	Source model.Source `json:"source"`
	// Current is the value in the model now; Proposed is the value the
	// proposal sets, or null when it removes the field or the block. Either is
	// omitted when it cannot be told.
	Current  json.RawMessage `json:"current,omitempty"`
	Proposed json.RawMessage `json:"proposed,omitempty"`
}

// ProposalFields describes the pinned fields of a proposal against the model
// as it is now.
func ProposalFields(snap *model.Snapshot, p Proposal) []FieldView {
	configOf := map[string]json.RawMessage{}
	slugOf := map[string]string{}
	for _, n := range snap.Nodes {
		configOf[n.ID], slugOf[n.ID] = n.Config, n.Slug
	}
	for _, e := range snap.Edges {
		configOf[e.ID] = e.Config
	}
	patchOf := map[string]json.RawMessage{}
	removed := map[string]bool{}
	for _, op := range p.Change.Ops {
		switch op := op.(type) {
		case model.NodeConfigure:
			patchOf[op.ID] = op.Patch
		case model.EdgeConfigure:
			patchOf[op.ID] = op.Patch
		case model.NodeRemove:
			removed[op.ID] = true
		case model.EdgeDisconnect:
			removed[op.ID] = true
		}
	}
	out := make([]FieldView, 0, len(p.Fields))
	for _, f := range p.Fields {
		v := FieldView{OwnerID: f.OwnerID, Block: slugOf[f.OwnerID], Path: f.Path, Source: f.Source,
			Label: readable(f.Path, configOf[f.OwnerID], patchOf[f.OwnerID])}
		if cfg, ok := configOf[f.OwnerID]; ok {
			v.Current, _ = pointer(cfg, f.Path)
		}
		switch {
		case removed[f.OwnerID]:
			v.Proposed = json.RawMessage("null")
		case patchOf[f.OwnerID] != nil:
			v.Proposed, _ = pointer(patchOf[f.OwnerID], f.Path)
		}
		out = append(out, v)
	}
	return out
}

// pointer reads the value at a JSON pointer. A path that runs past a value
// the document does not have yields (nil, false).
func pointer(doc json.RawMessage, path string) (json.RawMessage, bool) {
	cur := doc
	if path == "" {
		return cur, true
	}
	segs, err := fieldpath.Split(path)
	if err != nil {
		return nil, false
	}
	for _, s := range segs {
		seg := s.Key
		switch t := bytes.TrimSpace(cur); {
		case len(t) > 0 && t[0] == '{':
			var m map[string]json.RawMessage
			if s.IsID || json.Unmarshal(t, &m) != nil {
				return nil, false
			}
			next, ok := m[seg]
			if !ok {
				return nil, false
			}
			cur = next
		case len(t) > 0 && t[0] == '[':
			var a []json.RawMessage
			if json.Unmarshal(t, &a) != nil {
				return nil, false
			}
			i := -1
			if s.IsID {
				// The item with that stable id (provenance paths, package
				// fieldpath).
				for j, raw := range a {
					var item struct {
						ID *string `json:"id"`
					}
					if json.Unmarshal(raw, &item) == nil && item.ID != nil && *item.ID == s.ID {
						i = j
						break
					}
				}
			} else if _, err := fmt.Sscanf(seg, "%d", &i); err != nil {
				i = -1
			}
			if i < 0 || i >= len(a) {
				return nil, false
			}
			cur = a[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

// ProposalView describes a proposal against the model as it is now: the fields
// the operation would change, and whether it would change anything at all.
//
// Whether it changes anything is decided by applying the operation to a copy
// of the current config, with JSON merge patch semantics as the model applies
// them, and comparing the whole result with the current value. Removals are
// always changes. For display it lists the pinned fields whose value would
// differ, then every leaf of each patch whose value would differ and that no
// listed field already covers. A leaf is a scalar, an array or an object the
// patch creates, so a real change is never hidden: when it cannot be named
// more finely, the enclosing path is listed with its current and proposed
// values.
func ProposalView(snap *model.Snapshot, p Proposal) (fields []FieldView, changes bool) {
	return ProposalViewNormalized(snap, p, nil)
}

// ProposalViewNormalized is ProposalView judged on the configs the store
// would write: each node config the proposal merges is normalized by v (the
// store's own validator, kinds.Validator), so defaults the LLM left out are
// not shown as removed, and the per-item details come from the same
// normalized candidate the store compares (package fieldpath). A config v
// refuses is shown as merged. With a nil v it is ProposalView.
func ProposalViewNormalized(snap *model.Snapshot, p Proposal, v model.Validator) (fields []FieldView, changes bool) {
	configOf := map[string]json.RawMessage{}
	slugOf := map[string]string{}
	for _, n := range snap.Nodes {
		configOf[n.ID], slugOf[n.ID] = n.Config, n.Slug
	}
	for _, e := range snap.Edges {
		configOf[e.ID] = e.Config
	}
	// Apply the operations in order to copies, as the model does in one change.
	merged := map[string]any{}
	current := func(owner string) any {
		if m, ok := merged[owner]; ok {
			return m
		}
		var v any = map[string]any{}
		if raw := configOf[owner]; len(raw) > 0 {
			_ = json.Unmarshal(raw, &v)
		}
		return v
	}
	var patches []struct {
		owner string
		patch json.RawMessage
	}
	// implied are the fields normalization writes beyond the patch, by owner
	// (model.ImpliedWriter: one of a step.call name and ID pair).
	implied := map[string][]string{}
	for _, op := range p.Change.Ops {
		var owner string
		var patch json.RawMessage
		switch op := op.(type) {
		case model.NodeConfigure:
			owner, patch = op.ID, op.Patch
		case model.EdgeConfigure:
			owner, patch = op.ID, op.Patch
		default:
			changes = true // a removal or any other operation is a change in itself
			continue
		}
		var pv any
		if json.Unmarshal(patch, &pv) != nil {
			changes = true // unreadable: do not hide it
			continue
		}
		before := current(owner)
		// The candidate stays apart from merged until it is normalized: the
		// validator sees the graph as it is just before this operation, the
		// owner's config before the patch included, as the store's does.
		cand := mergePatch(deepCopy(before), pv)
		if n, ok := nodeOf(snap, owner); ok && v != nil {
			if norm, ok := normalized(snap, n, cand, merged, v); ok {
				cand = norm
				implied[owner] = append(implied[owner], impliedPaths(snap, n, cand, merged, v)...)
			}
		}
		merged[owner] = cand
		if !reflect.DeepEqual(before, merged[owner]) {
			changes = true
		}
		patches = append(patches, struct {
			owner string
			patch json.RawMessage
		}{owner, patch})
	}
	if !changes {
		return []FieldView{}, false
	}

	// Fields to list, from what is merged.
	proposedAt := func(owner, path string) (json.RawMessage, bool) {
		raw, err := json.Marshal(merged[owner])
		if err != nil {
			return nil, false
		}
		return pointer(raw, path)
	}
	fields = []FieldView{}
	listed := func(owner, path string) bool {
		for _, f := range fields {
			if f.OwnerID == owner && (f.Path == path || strings.HasPrefix(path, f.Path+"/")) {
				return true
			}
		}
		return false
	}
	add := func(owner, path string, source model.Source) {
		fv := FieldView{OwnerID: owner, Block: slugOf[owner], Path: path, Source: source}
		if raw, err := json.Marshal(merged[owner]); err == nil {
			fv.Label = readable(path, configOf[owner], raw)
		}
		cur, curOK := pointer(configOf[owner], path)
		if curOK {
			fv.Current = cur
		}
		prop, propOK := proposedAt(owner, path)
		if propOK {
			fv.Proposed = prop
		} else {
			fv.Proposed = json.RawMessage("null")
		}
		if curOK == propOK && (!curOK || sameJSON(cur, prop)) {
			return // this field keeps its value
		}
		fields = append(fields, fv)
	}
	for _, f := range p.Fields {
		if _, edited := merged[f.OwnerID]; edited {
			add(f.OwnerID, f.Path, f.Source)
		} else {
			// A removal: the field goes with its owner.
			fv := FieldView{OwnerID: f.OwnerID, Block: slugOf[f.OwnerID], Path: f.Path, Source: f.Source, Proposed: json.RawMessage("null"),
				Label: readable(f.Path, configOf[f.OwnerID])}
			fv.Current, _ = pointer(configOf[f.OwnerID], f.Path)
			fields = append(fields, fv)
		}
	}
	for _, pt := range patches {
		patchLeaves(pt.patch, "", func(path string, _ json.RawMessage) {
			for _, p := range itemPaths(configOf[pt.owner], merged[pt.owner], path) {
				if !listed(pt.owner, p) {
					add(pt.owner, p, "")
				}
			}
		})
	}
	for _, pt := range patches {
		for _, p := range implied[pt.owner] {
			if !listed(pt.owner, p) {
				add(pt.owner, p, "")
			}
		}
	}
	// Backstop: an owner whose merged config differs but has no listed field
	// (for example an object created only by null deletes) shows its whole
	// config, so a real change is never hidden from review.
	for _, pt := range patches {
		if hasField(fields, pt.owner) || reflect.DeepEqual(current(pt.owner), mergedFrom(configOf[pt.owner])) {
			continue
		}
		fv := FieldView{OwnerID: pt.owner, Block: slugOf[pt.owner], Path: "", Current: configOf[pt.owner]}
		if fv.Current == nil {
			fv.Current = json.RawMessage("{}")
		}
		if raw, err := json.Marshal(merged[pt.owner]); err == nil {
			fv.Proposed = raw
		}
		fields = append(fields, fv)
	}
	return fields, true
}

func nodeOf(snap *model.Snapshot, id string) (model.Node, bool) {
	for _, n := range snap.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return model.Node{}, false
}

// normalized runs v over node n with the candidate config cand, against the
// snapshot with the configs merged before this operation (merged does not
// hold cand yet), the way the store validates a write against the graph
// before it.
func normalized(snap *model.Snapshot, n model.Node, cand any, merged map[string]any, v model.Validator) (any, bool) {
	raw, err := json.Marshal(cand)
	if err != nil {
		return nil, false
	}
	n.Config = raw
	out, err := v.ValidateNode(n, mergedView{snap: snap, merged: merged})
	if err != nil {
		return nil, false
	}
	var cfg any
	if json.Unmarshal(out, &cfg) != nil {
		return nil, false
	}
	return cfg, true
}

// impliedPaths are the fields that writing the normalized config cand of n
// changes beyond its patch, as the store asks its validator
// (model.ImpliedWriter), against the graph before the write.
func impliedPaths(snap *model.Snapshot, n model.Node, cand any, merged map[string]any, v model.Validator) []string {
	w, ok := v.(model.ImpliedWriter)
	if !ok {
		return nil
	}
	raw, err := json.Marshal(cand)
	if err != nil {
		return nil
	}
	n.Config = raw
	return w.ImpliedWrites(n, mergedView{snap: snap, merged: merged})
}

// mergedView is a snapshot whose nodes carry the configs merged so far.
type mergedView struct {
	snap   *model.Snapshot
	merged map[string]any
}

func (m mergedView) Node(id string) (model.Node, bool) {
	n, ok := nodeOf(m.snap, id)
	if cfg, edited := m.merged[id]; ok && edited {
		if raw, err := json.Marshal(cfg); err == nil {
			n.Config = raw
		}
	}
	return n, ok
}

func (m mergedView) Edges() []model.Edge { return m.snap.Edges }

// Nodes returns every node with its merged config, as the store's view does,
// so that the validator can find a block or a trigger by slug.
func (m mergedView) Nodes() []model.Node {
	out := make([]model.Node, 0, len(m.snap.Nodes))
	for _, n := range m.snap.Nodes {
		if merged, ok := m.Node(n.ID); ok {
			out = append(out, merged)
		}
	}
	return out
}

// readable is FieldView.Label: empty unless path names a list item by id,
// else the path with items named from the first of docs that holds them.
func readable(path string, docs ...json.RawMessage) string {
	if !fieldpath.HasID(path) {
		return ""
	}
	roots := make([]any, 0, len(docs))
	for _, d := range docs {
		var v any
		if len(d) > 0 && json.Unmarshal(d, &v) == nil {
			roots = append(roots, v)
		}
	}
	return fieldpath.Readable(path, " › ", roots...)
}

// itemPaths names what a patch leaf at path changes, for review. A write of
// an id-keyed array (package fieldpath) is named item by item, as provenance
// is: each changed field of a kept item, each added or removed item whole.
// Anything else, and an array whose items only moved, is the path itself.
func itemPaths(current json.RawMessage, merged any, path string) []string {
	var cur any = map[string]any{}
	if len(current) > 0 {
		_ = json.Unmarshal(current, &cur)
	}
	cv, cok := fieldpath.Get(cur, path)
	pv, pok := fieldpath.Get(merged, path)
	arr, isArray := pv.([]any)
	if !pok || !isArray || !fieldpath.Pair(cv, cok, arr) {
		return []string{path}
	}
	var out []string
	for _, l := range fieldpath.Diff(path, cv, cok, pv, pok) {
		p := l.Path
		// An added item is shown whole: stop at the first id segment the
		// current config does not hold.
		raw := strings.Split(strings.TrimPrefix(p[len(path):], "/"), "/")
		prefix := path
		for _, seg := range raw {
			prefix += "/" + seg
			if segs, _ := fieldpath.Split("/" + seg); len(segs) == 1 && segs[0].IsID {
				if _, ok := fieldpath.Get(cur, prefix); !ok {
					p = prefix
					break
				}
			}
		}
		if len(out) == 0 || out[len(out)-1] != p {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{path} // only the order changed
	}
	return out
}

// mergePatch applies an RFC 7386 merge patch to target and returns the result.
func mergePatch(target, patch any) any {
	pm, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	tm, ok := target.(map[string]any)
	if !ok {
		tm = map[string]any{}
	}
	for k, v := range pm {
		if v == nil {
			delete(tm, k)
			continue
		}
		tm[k] = mergePatch(tm[k], v)
	}
	return tm
}

func deepCopy(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

// patchLeaves calls fn for every leaf of a merge patch: a scalar, an array, or
// null (which deletes). Objects are walked, as RFC 7386 merges them.
func patchLeaves(patch json.RawMessage, prefix string, fn func(path string, v json.RawMessage)) {
	var m map[string]json.RawMessage
	if json.Unmarshal(patch, &m) != nil {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := m[k]
		path := prefix + "/" + strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
		if t := bytes.TrimSpace(v); len(t) > 2 && t[0] == '{' {
			patchLeaves(v, path, fn)
			continue
		}
		fn(path, v)
	}
}

// ChangedFields drops the fields whose proposed value equals the current one.
// A field whose proposed value is unknown stays.
func ChangedFields(fields []FieldView) []FieldView {
	out := make([]FieldView, 0, len(fields))
	for _, f := range fields {
		if len(f.Proposed) > 0 && sameJSON(f.Current, f.Proposed) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// sameJSON reports whether two JSON values are equal, ignoring key order and
// spacing.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// hasField reports whether fields lists anything for owner.
func hasField(fields []FieldView, owner string) bool {
	for _, f := range fields {
		if f.OwnerID == owner {
			return true
		}
	}
	return false
}

// mergedFrom decodes a stored config the way ProposalView reads it, so it
// compares with a merged copy.
func mergedFrom(raw json.RawMessage) any {
	var v any = map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &v)
	}
	return v
}
