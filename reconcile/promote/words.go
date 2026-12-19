package promote

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// blockOf is the block part of a resource key (owner/name).
func blockOf(key string) string {
	owner, _, _ := strings.Cut(key, "/")
	return owner
}

// named is "kind slug", or the kind alone when the block is named after its
// kind ("frontend frontend" reads as a typo).
func named(kind, slug string) string {
	if strings.EqualFold(strings.TrimSuffix(kind, " block"), slug) {
		return kind
	}
	return kind + " " + slug
}

// specString reads one string member of a resource spec.
func specString(r compile.Resource, member string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(r.Spec, &m) != nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(m[member], &s)
	return s
}

// word turns an adapter step into a readable plan line.
func (s *Service) word(ctx context.Context, a reconcile.Adapter, st reconcile.Step, res compile.Resource, inGraph bool) Step {
	block := blockOf(st.Key)
	out := Step{Block: block, Name: s.nameOf(block), Key: st.Key, Action: st.Action, Safety: st.Safety.String()}
	fallback := cmp.Or(st.Detail, st.Action+" "+st.Key)
	if d, ok := a.(Describer); ok {
		if t := d.Describe(ctx, Env, st); t != "" && t != fallback {
			out.Description, out.Reason = t, reasonFor(st)
			return out
		}
	}
	name := ""
	if inGraph {
		name = specString(res, "name")
	}
	slug := cmp.Or(out.Name, block)
	switch st.Action {
	case "create_table":
		out.Description = "Create table " + cmp.Or(name, "(new)")
	case "add_column":
		out.Description = "Add a column to table " + cmp.Or(name, st.Key)
		if col, ok := strings.CutPrefix(st.Detail, "Add column "); ok && col != "" {
			out.Description = "Add column " + col + " to table " + cmp.Or(name, st.Key)
		}
	case "rename_table":
		out.Description = "Rename table to " + cmp.Or(name, st.Key)
	case "rename_column":
		out.Description = "Rename columns of table " + cmp.Or(name, st.Key)
	case "create_index":
		out.Description = "Create an index on table " + cmp.Or(name, st.Key)
	case "drop_index":
		out.Description = "Drop an index of table " + cmp.Or(name, st.Key)
	case "update_metadata":
		out.Description = "Record the new definition of table " + cmp.Or(name, st.Key)
	case "rebuild_table":
		out.Description = "Rebuild table " + cmp.Or(name, st.Key)
	case "drop_table":
		out.Description = "Drop table " + cmp.Or(name, st.Key)
	case "deploy":
		out.Description = "Deploy the files of " + named("frontend", slug)
	case "remove":
		out.Description = "Remove the files of " + named("frontend", slug)
	case "register", "unregister", "reschedule":
		out.Description = st.Detail
	default:
		out.Description = st.Detail
		if out.Description == "" || strings.HasPrefix(out.Description, "{") {
			out.Description = st.Action + " " + st.Key
		}
	}
	out.Reason = reasonFor(st)
	return out
}

// reasonFor says why a step has its safety class.
func reasonFor(st reconcile.Step) string {
	switch st.Action {
	case "drop_table":
		return "Removes the table and all of its rows. This cannot be undone."
	case "rebuild_table":
		// Added column names follow "; adds required "; they are free text.
		cause, _, _ := strings.Cut(st.Detail, "; adds required ")
		switch {
		case strings.Contains(cause, "removed column data is discarded"):
			return "A removed column's data is discarded. This cannot be undone."
		case st.Safety == reconcile.Destructive:
			return "Column values are converted to the new type; values that do not fit change."
		}
		return "The table is rebuilt and keeps its rows; writes wait while it runs."
	case "add_column":
		return "Adds an empty column; existing rows are kept."
	case "create_table":
		return "Creates an empty table."
	case "rename_table", "rename_column":
		return "Renames in place; no data changes."
	case "create_index":
		return "Adds an index; no data changes."
	case "drop_index":
		return "Removes an index; no data changes."
	case "update_metadata":
		return "Records the new definition; no data changes."
	case "deploy":
		return "Switches the site to the new files in one step; nothing is lost."
	case "remove":
		return "The site stops being served."
	case "register":
		return "Starts a new schedule."
	case "unregister":
		return "The schedule stops running."
	case "reschedule":
		return "The schedule restarts with the new time."
	}
	switch st.Safety {
	case reconcile.Destructive:
		return "Data is lost and cannot be restored."
	case reconcile.Disruptive:
		return "Something that is running changes or stops."
	}
	return "No data is lost and nothing running stops."
}

// publishSteps words the changes that Publish makes: the resources no adapter
// owns (routes, permissions, users, logic, integrations), by comparing the
// desired graph with the one prod runs. Added and changed resources are safe;
// a removed one is disruptive (something stops answering).
func (s *Service) publishSteps(prev *compile.ResourceGraph, next compile.ResourceGraph, handled map[string]bool) []Step {
	old := map[string]compile.Resource{}
	if prev != nil {
		for _, r := range prev.Resources {
			old[r.Key] = r
		}
	}
	want := map[string]compile.Resource{}
	for _, r := range next.Resources {
		want[r.Key] = r
	}
	// Logic is several resources per block: report it once per block.
	group := func(r compile.Resource) string {
		switch r.Kind {
		case "logic.graph", "logic.step", "event.trigger":
			return r.Owner + "\x00logic"
		}
		return r.Key
	}
	type change struct {
		res  compile.Resource
		old  *compile.Resource
		kind string // added, changed, removed
	}
	groups := map[string]*change{}
	var order []string
	note := func(g string, r compile.Resource, o *compile.Resource, kind string) {
		if c := groups[g]; c != nil {
			// A group already added or removed keeps that; otherwise changed.
			if c.kind != kind {
				c.kind = "changed"
			}
			// The line is worded from the group's lowest key, whatever order
			// the resources came in.
			if r.Key < c.res.Key {
				c.res, c.old = r, o
			}
			return
		}
		groups[g] = &change{res: r, old: o, kind: kind}
		order = append(order, g)
	}
	for _, r := range next.Resources {
		if handled[r.Kind] {
			continue
		}
		o, had := old[r.Key]
		switch {
		case !had:
			note(group(r), r, nil, "added")
		case !bytes.Equal(o.Spec, r.Spec):
			oc := o
			note(group(r), r, &oc, "changed")
		}
	}
	oldKeys := make([]string, 0, len(old))
	for k := range old {
		oldKeys = append(oldKeys, k)
	}
	slices.Sort(oldKeys)
	for _, k := range oldKeys {
		o := old[k]
		if handled[o.Kind] {
			continue
		}
		if _, still := want[o.Key]; !still {
			oc := o
			note(group(o), o, &oc, "removed")
		}
	}
	slices.Sort(order)
	var steps []Step
	for _, g := range order {
		c := groups[g]
		desc := s.describePublish(c.res, c.kind, next)
		if desc == "" {
			continue
		}
		safety := reconcile.Safe
		reason := "Takes effect when the plan finishes; no data is lost."
		if c.kind == "removed" {
			safety = reconcile.Disruptive
			reason = "Something that was answering stops."
		}
		block := c.res.Owner
		steps = append(steps, Step{
			Block: block, Name: s.nameOf(block), Key: c.res.Key, Action: "publish",
			Safety: safety.String(), Description: desc, Reason: reason,
		})
	}
	slices.SortStableFunc(steps, func(a, b Step) int { return cmp.Compare(a.Block, b.Block) })
	return steps
}

func (s *Service) describePublish(r compile.Resource, kind string, g compile.ResourceGraph) string {
	verb := map[string]string{"added": "Add", "changed": "Update", "removed": "Remove"}[kind]
	slug := cmp.Or(s.nameOf(r.Owner), r.Owner)
	switch r.Kind {
	case "route":
		prefix := specString(r, "pathPrefix")
		switch {
		case specString(r, "site") != "":
			return fmt.Sprintf("%s the address %s of %s", verb, prefix, named("frontend", slug))
		case specString(r, "logic") != "":
			m := specString(r, "method")
			if m == "" {
				m = "ANY"
			}
			return fmt.Sprintf("%s the HTTP trigger %s %s of %s", verb, m, prefix, named("logic", slug))
		}
		return fmt.Sprintf("%s the route %s", verb, prefix)
	case "access.policy":
		consumer := cmp.Or(s.nameOf(specString(r, "consumer")), specString(r, "consumer"))
		data := cmp.Or(s.nameOf(specString(r, "data")), specString(r, "data"))
		mode := specString(r, "mode")
		if kind == "removed" {
			return fmt.Sprintf("Remove the %s access of %s to %s", mode, consumer, named("data", data))
		}
		return fmt.Sprintf("%s the %s access of %s to %s", verb, mode, consumer, named("data", data))
	case "users.auth":
		if kind == "removed" {
			return fmt.Sprintf("Remove %s (its users database file is kept)", named("users block", slug))
		}
		return fmt.Sprintf("%s %s (email and password sign-in)", verb, named("users block", slug))
	case "auth.binding":
		return fmt.Sprintf("%s sign-in for %s", verb, named("frontend", cmp.Or(s.nameOf(specString(r, "consumer")), slug)))
	case "logic.graph", "logic.step", "event.trigger":
		return fmt.Sprintf("%s %s", verb, named("logic", slug))
	case "integration.preset":
		return fmt.Sprintf("%s %s (uses the prod credentials)", verb, named("integration", slug))
	}
	return fmt.Sprintf("%s %s of block %s", verb, r.Kind, slug)
}
