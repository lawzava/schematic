package kinds

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/internal/routepath"
	"github.com/lawzava/schematic/model"
)

var _ compile.Registry = (*Registry)(nil)

// CompileNode adapts compiler-owned pure inputs to the existing catalog. There
// is no dependency from compile back to kinds or the model's SQLite store.
func (r *Registry) CompileNode(n compile.Node, m compile.ModelView, s compile.Stack, env compile.EnvView) ([]compile.Resource, error) {
	if r == nil {
		return nil, fmt.Errorf("Kind registry is not configured.")
	}
	v := compileView{m}
	mn := modelNode(n)
	validator := NewValidator(r)
	cfg, err := validator.ValidateNode(mn, v)
	if err != nil {
		return nil, err
	}
	mn.Config = cfg
	for _, e := range v.Edges() {
		if e.FromNode != n.ID {
			continue
		}
		start, ok := v.Node(e.FromNode)
		if !ok {
			return nil, fmt.Errorf("Edge source does not exist.")
		}
		end, ok := v.Node(e.ToNode)
		if !ok {
			return nil, fmt.Errorf("Edge destination does not exist.")
		}
		from := model.PortRef{NodeID: start.ID, Kind: start.Kind, KindVersion: start.KindVersion, Port: e.FromPort}
		to := model.PortRef{NodeID: end.ID, Kind: end.Kind, KindVersion: end.KindVersion, Port: e.ToPort}
		if _, err := validator.ValidateEdge(e, from, to, v); err != nil {
			return nil, fmt.Errorf("edge %s: %w", e.ID, err)
		}
	}
	e, err := r.lookup(n.Kind, n.KindVersion)
	if err != nil {
		return nil, err
	}
	return e.kind.Compile(mn, v, s, env)
}

type compileView struct{ compile.ModelView }

func (v compileView) Node(id string) (model.Node, bool) {
	n, ok := v.ModelView.Node(id)
	return modelNode(n), ok
}
func (v compileView) Edges() []model.Edge {
	edges := v.ModelView.Edges()
	out := make([]model.Edge, len(edges))
	for i, e := range edges {
		out[i] = model.Edge{ID: e.ID, FromNode: e.FromNode, FromPort: e.FromPort, ToNode: e.ToNode, ToPort: e.ToPort, Config: slices.Clone(e.Config)}
	}
	return out
}
func modelNode(n compile.Node) model.Node {
	return model.Node{ID: n.ID, ParentID: n.ParentID, Kind: n.Kind, KindVersion: n.KindVersion, Slug: n.Slug, Config: slices.Clone(n.Config)}
}

// Config fields stay in the spec, with SQLite types and references resolved to
// stable IDs. Reference names remain available for readability.
type tableConfig struct {
	Tables []map[string]any `json:"tables"`
}

func compileData(n model.Node, m ModelView, _ compile.Stack, _ compile.EnvView) ([]compile.Resource, error) {
	var cfg tableConfig
	if err := decodeJSON(n.Config, &cfg); err != nil {
		return nil, err
	}
	out := make([]compile.Resource, 0, len(cfg.Tables))
	tables := map[string]map[string]any{}
	for _, table := range cfg.Tables {
		id, _ := table["id"].(string)
		name, _ := table["name"].(string)
		if id == "" || strings.Contains(id, "/") || tables[sqliteName(name)] != nil {
			return nil, fmt.Errorf("Tables need unique names and stable IDs without slashes.")
		}
		tables[sqliteName(name)] = table
	}
	for _, table := range cfg.Tables {
		id := table["id"].(string)
		name := table["name"].(string)
		columns, _ := table["columns"].([]any)
		if len(columns) == 0 {
			// A new table has no column until the person adds one: the
			// table waits, the rest of the block compiles (issue #113).
			out = append(out, compile.Resource{Key: n.ID + "/table." + id, Kind: "sqlite.table", Owner: n.ID,
				Safety: &compile.Safety{DataBearing: true}, Incomplete: fmt.Sprintf("Table %q needs a column.", name)})
			continue
		}
		columnNames := map[string]map[string]any{}
		for _, item := range columns {
			column := item.(map[string]any)
			if id, _ := column["id"].(string); id == "" {
				return nil, fmt.Errorf("Table %q columns need non-empty stable IDs.", name)
			}
			name := column["name"].(string)
			if columnNames[sqliteName(name)] != nil {
				return nil, fmt.Errorf("Table %q has duplicate column %q.", table["name"], name)
			}
			columnNames[sqliteName(name)] = column
			if ref, ok := column["ref"].(string); ok {
				resolved, err := resolveDataReference(n.ID, ref, tables, m)
				if err != nil {
					return nil, err
				}
				column["ref"] = resolved
			}
			switch column["type"] {
			case "text":
				column["type"] = "TEXT"
			case "integer", "boolean":
				column["type"] = "INTEGER"
			case "real":
				column["type"] = "REAL"
			case "blob":
				column["type"] = "BLOB"
			default:
				return nil, fmt.Errorf("Unsupported SQLite column type.")
			}
		}
		indexes, _ := table["indexes"].([]any)
		for _, item := range indexes {
			index := item.(map[string]any)
			resolved := []any{}
			for _, col := range index["columns"].([]any) {
				column := columnNames[sqliteName(col.(string))]
				if column == nil {
					return nil, fmt.Errorf("Index %q names missing column %q.", index["name"], col)
				}
				resolved = append(resolved, map[string]any{"id": column["id"], "name": column["name"]})
			}
			index["columns"] = resolved
		}
		// Column order (SELECT *) and composite-index column order are semantic.
		// Preserve those arrays while sorting the outer resource graph.
		resource, err := makeResource(n.ID, "table."+id, "sqlite.table", table)
		if err != nil {
			return nil, err
		}
		resource.Safety = &compile.Safety{DataBearing: true}
		out = append(out, resource)
	}
	return out, nil
}

// resolveDataReference resolves by resolveRef, the rule the edit-time check
// uses. Table names are unique here (compileData), so map order is irrelevant.
func resolveDataReference(owner, ref string, tables map[string]map[string]any, m ModelView) (map[string]any, error) {
	list := make([]refTable, 0, len(tables))
	for _, table := range tables {
		t := refTable{}
		t.ID, _ = table["id"].(string)
		t.Name, _ = table["name"].(string)
		columns, _ := table["columns"].([]any)
		for _, item := range columns {
			column, _ := item.(map[string]any)
			c := refColumn{}
			c.ID, _ = column["id"].(string)
			c.Name, _ = column["name"].(string)
			t.Columns = append(t.Columns, c)
		}
		list = append(list, t)
	}
	if target, ok := resolveRef(owner, ref, list, m); ok {
		if target.nodeID != "" {
			return map[string]any{"nodeId": target.nodeID, "name": ref}, nil
		}
		return map[string]any{"tableId": target.tableID, "columnId": target.columnID, "name": ref}, nil
	}
	return nil, fmt.Errorf("Reference %q does not name an existing table column or connected user entity.", ref)
}

// SQLite folds ASCII identifiers only; Unicode case folding would reject
// distinct names. Keep the original spelling in the resource specification.
func sqliteName(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, name)
}

// compileUsers emits the users.auth resource that runtime/auth serves: the
// provider, the role definitions and the roles every sign-up starts with.
func compileUsers(n model.Node, _ ModelView, _ compile.Stack, _ compile.EnvView) ([]compile.Resource, error) {
	var cfg struct {
		Provider    string
		Roles       []struct{ ID, Name string }
		SignupRoles []string
	}
	if err := decodeJSON(n.Config, &cfg); err != nil {
		return nil, err
	}
	roles := make([]map[string]string, 0, len(cfg.Roles))
	defined := map[string]bool{}
	for _, r := range cfg.Roles {
		roles = append(roles, map[string]string{"id": r.ID, "name": r.Name})
		defined[r.Name] = true
	}
	signup := cfg.SignupRoles
	if signup == nil {
		signup = []string{}
	}
	for _, name := range signup {
		if !defined[name] {
			return nil, fmt.Errorf("Signup role %q is not one of the block's roles.", name)
		}
	}
	provider := cfg.Provider
	if provider == "" {
		provider = "email-password"
	}
	r, err := makeResource(n.ID, "auth", "users.auth", map[string]any{"provider": provider, "roles": roles, "signupRoles": signup})
	if err != nil {
		return nil, err
	}
	return []compile.Resource{r}, nil
}

// identityUsers returns the users block a consumer connects to through an
// identity edge, or "" when it has none. One consumer, one users block: a
// session belongs to exactly one user store.
func identityUsers(n model.Node, m ModelView) (string, []model.Edge, error) {
	users := ""
	var edges []model.Edge
	for _, e := range m.Edges() {
		if e.FromNode != n.ID || e.FromPort != "identity" || e.ToPort != "identity" {
			continue
		}
		target, ok := m.Node(e.ToNode)
		if !ok || target.Kind != "users" {
			return "", nil, fmt.Errorf("Identity target must be a users block.")
		}
		if users != "" && users != target.ID {
			return "", nil, fmt.Errorf("Block %q connects to more than one users block; connect it to one.", n.Slug)
		}
		users = target.ID
		edges = append(edges, e)
	}
	return users, edges, nil
}

func compileLogic(n model.Node, m ModelView, _ compile.Stack, _ compile.EnvView) ([]compile.Resource, error) {
	return compileLogicGraph(n, m)
}

func compileAccess(n model.Node, m ModelView) ([]compile.Resource, error) {
	out := []compile.Resource{}
	users, _, err := identityUsers(n, m)
	if err != nil {
		return nil, err
	}
	for _, e := range m.Edges() {
		if e.FromNode != n.ID || e.FromPort != "data-api" || e.ToPort != "data-api" {
			continue
		}
		target, ok := m.Node(e.ToNode)
		if !ok || target.Kind != "data" {
			return nil, fmt.Errorf("Data API target must be a data block.")
		}
		var data struct {
			Tables []struct {
				ID, Name string
				Columns  []json.RawMessage
			}
		}
		if err := json.Unmarshal(target.Config, &data); err != nil {
			return nil, err
		}
		var grant struct {
			Tables []string
			Mode   string
		}
		if len(e.Config) > 0 {
			if err := json.Unmarshal(e.Config, &grant); err != nil {
				return nil, err
			}
		}
		// Omitted scope grants all tables with read access. An explicit empty tables
		// list grants no tables. The edge remains the sole permission boundary.
		if grant.Mode == "" {
			grant.Mode = "read"
		}
		if grant.Tables == nil {
			for _, t := range data.Tables {
				grant.Tables = append(grant.Tables, t.Name)
			}
		}
		selected := make(map[string]bool)
		available := make(map[string]bool)
		for _, t := range data.Tables {
			available[sqliteName(t.Name)] = true
		}
		for _, name := range grant.Tables {
			if !available[sqliteName(name)] {
				return nil, fmt.Errorf("Edge %s grants missing table %q.", e.ID, name)
			}
			selected[sqliteName(name)] = true
		}
		// A table without a column is incomplete (compileData) and not
		// reachable yet: the policy grants only complete tables and never
		// waits for one. A grant is compiled from the current edge, so it is
		// never broader than the model, also while a table is being written
		// (issue #113, review F1).
		ids := []string{}
		deps := []string{}
		for _, t := range data.Tables {
			if selected[sqliteName(t.Name)] && len(t.Columns) > 0 {
				ids = append(ids, t.ID)
				deps = append(deps, target.ID+"/table."+t.ID)
			}
		}
		slices.Sort(ids)
		spec := map[string]any{"consumer": n.ID, "data": target.ID, "tables": ids, "mode": grant.Mode}
		// The users block that signs this consumer's callers in: the Data API
		// needs it to enforce owner and authenticated table rules (M4.1).
		if users != "" {
			spec["users"] = users
		}
		resource, err := makeResource(n.ID, "access."+e.ID, "access.policy", spec)
		if err != nil {
			return nil, err
		}
		resource.DependsOn = deps
		out = append(out, resource)
	}
	return out, nil
}

func policyKeys(owner string, m ModelView) []string {
	keys := []string{}
	for _, e := range m.Edges() {
		if e.FromNode == owner && e.FromPort == "data-api" && e.ToPort == "data-api" {
			keys = append(keys, owner+"/access."+e.ID)
		}
	}
	slices.Sort(keys)
	return keys
}

func compileFrontend(n model.Node, m ModelView, s compile.Stack, env compile.EnvView) ([]compile.Resource, error) {
	var cfg struct {
		Source     json.RawMessage
		Domain     string
		ConfigKeys []string
	}
	if err := json.Unmarshal(n.Config, &cfg); err != nil {
		return nil, err
	}
	keys := slices.Clone(cfg.ConfigKeys)
	if keys == nil {
		keys = make([]string, 0, len(env.Values))
		for key := range env.Values {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var site compile.Resource
	if len(cfg.Source) == 0 {
		// A new frontend has no source yet: its site and route wait for one
		// (issue #113). Its permissions compile as usual.
		site = compile.Resource{Key: n.ID + "/site", Kind: "static.site", Owner: n.ID,
			Incomplete: "Frontend needs a source: a zip upload, a Git repository or a release URL."}
	} else {
		var err error
		site, err = makeResource(n.ID, "site", "static.site", map[string]any{"source": cfg.Source, "configPath": "/config.json", "configKeys": keys})
		if err != nil {
			return nil, err
		}
	}
	site.DependsOn = policyKeys(n.ID, m)
	prefix, err := blockPath(n, s, env)
	if err != nil {
		return nil, err
	}
	route, err := makeResource(n.ID, "route", "route", map[string]any{"pathPrefix": prefix + "/", "site": site.Key, "domain": cfg.Domain})
	if err != nil {
		return nil, err
	}
	route.DependsOn = []string{site.Key}
	policies, err := compileAccess(n, m)
	if err != nil {
		return nil, err
	}
	// Each identity edge is a binding: reconcile/caddy adds the frontend's
	// /auth routes for it and runtime/auth serves them (M4.1).
	_, identity, err := identityUsers(n, m)
	if err != nil {
		return nil, err
	}
	for _, e := range identity {
		binding, err := makeResource(n.ID, "identity."+e.ID, "auth.binding", map[string]any{"consumer": n.ID, "users": e.ToNode})
		if err != nil {
			return nil, err
		}
		binding.DependsOn = []string{e.ToNode + "/auth"}
		policies = append(policies, binding)
	}
	return append(policies, site, route), nil
}

func compileHTTP(n model.Node, m ModelView, s compile.Stack, env compile.EnvView) ([]compile.Resource, error) {
	var cfg struct{ Method, Path string }
	if err := json.Unmarshal(n.Config, &cfg); err != nil {
		return nil, err
	}
	if path.Clean(cfg.Path) != cfg.Path || strings.ContainsAny(cfg.Path, "?#\\") {
		return nil, fmt.Errorf("HTTP trigger path must be a clean absolute path.")
	}
	// A path with {name} segments must parse, so the route can match it. Other
	// paths compile as they always have (routepath.HasBraces).
	if routepath.HasBraces(cfg.Path) {
		if _, err := routepath.Parse(cfg.Path); err != nil {
			return nil, err
		}
	}
	parent, ok := m.Node(n.ParentID)
	if !ok || parent.Kind != "logic" {
		return nil, fmt.Errorf("HTTP trigger needs a logic parent.")
	}
	prefix, err := blockPath(parent, s, env)
	if err != nil {
		return nil, err
	}
	resource, err := makeResource(parent.ID, "http."+n.ID, "route", map[string]any{"pathPrefix": prefix + cfg.Path, "method": cfg.Method, "logic": parent.ID, "trigger": n.ID, "slug": n.Slug})
	if err != nil {
		return nil, err
	}
	resource.DependsOn = policyKeys(parent.ID, m)
	return []compile.Resource{resource}, nil
}

func compileSchedule(n model.Node, m ModelView, _ compile.Stack, _ compile.EnvView) ([]compile.Resource, error) {
	var cfg struct{ Cron, Timezone string }
	if err := json.Unmarshal(n.Config, &cfg); err != nil {
		return nil, err
	}
	parent, ok := m.Node(n.ParentID)
	if !ok || parent.Kind != "logic" {
		return nil, fmt.Errorf("Schedule trigger needs a logic parent.")
	}
	if strings.TrimSpace(cfg.Cron) == "" {
		// A new schedule has no cron yet: it waits for one (issue #113), and
		// the rest of the logic block applies.
		return []compile.Resource{{Key: parent.ID + "/schedule." + n.ID, Kind: "schedule", Owner: parent.ID,
			Incomplete: "Schedule needs a cron expression."}}, nil
	}
	resource, err := makeResource(parent.ID, "schedule."+n.ID, "schedule", map[string]any{"cron": cfg.Cron, "tz": cfg.Timezone, "logic": parent.ID, "trigger": n.ID, "slug": n.Slug})
	if err != nil {
		return nil, err
	}
	resource.DependsOn = policyKeys(parent.ID, m)
	return []compile.Resource{resource}, nil
}

func blockPath(n model.Node, s compile.Stack, env compile.EnvView) (string, error) {
	if n.Slug == "" || n.Slug == "." || n.Slug == ".." || strings.ContainsAny(n.Slug, "/\\?#") {
		return "", fmt.Errorf("Block needs a URL path segment slug.")
	}
	prefix := s.Settings.DraftPathPrefix
	if env.Name == "prod" {
		prefix = s.Settings.ProdPathPrefix
	}
	return prefix + "/" + n.Slug, nil
}

func makeResource(owner, name, kind string, spec any) (compile.Resource, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return compile.Resource{}, err
	}
	return compile.Resource{Key: owner + "/" + name, Kind: kind, Owner: owner, Spec: raw}, nil
}
