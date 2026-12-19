package kinds

import (
	"encoding/json"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/model"
)

// New returns the prototype catalog. Files, containers, managed frontends, and
// integration presets other than email and http-api are deliberately absent.
func New() *Registry {
	r := NewRegistry()
	for _, d := range catalog() {
		if err := r.Register(d); err != nil {
			panic(fmt.Sprintf("invalid built-in catalog: %v", err))
		}
	}
	return r
}

func catalog() []Definition {
	column := object(map[string]*jsonschema.Schema{
		"id": text(), "name": text(),
		"type":     choice("", "text", "integer", "real", "blob", "boolean"),
		"nullable": boolean(`false`), "primary": boolean(`false`), "unique": boolean(`false`),
		"ref": refSchema(), "default": defaultSchema(),
	}, "id", "name", "type")
	const rule = `Who may %s rows of this table through a data-api edge: public (any connected block), authenticated (a signed-in user), owner (only rows whose users.user column is the signed-in user), or logic-only (only logic blocks, from step.call and Go code steps; a frontend gets 403).`
	access := object(map[string]*jsonschema.Schema{
		"read":  described(choice("", "owner", "authenticated", "public", "logic-only"), fmt.Sprintf(rule, "read")),
		"write": described(choice("", "owner", "authenticated", "public", "logic-only"), fmt.Sprintf(rule, "write")),
	})
	index := object(map[string]*jsonschema.Schema{
		"id": text(), "name": text(), "columns": array(text()), "unique": boolean(`false`),
	}, "id", "name", "columns")
	table := object(map[string]*jsonschema.Schema{
		"id": text(), "name": described(text(), `The table's name. The tables of every data block of a project share one database, so a name is unique in the whole project (letter case aside): a name another data block uses is refused.`),
		"columns": array(column), "indexes": array(index),
		"access": access, "seedHints": {Type: "string"},
	}, "id", "name")
	role := object(map[string]*jsonschema.Schema{"id": text(), "name": text()}, "id", "name")
	defs := []Definition{
		compiling(block("frontend", "Frontend", object(map[string]*jsonschema.Schema{
			"mode":       choice("opaque", "opaque"),
			"source":     frontendSourceSchema(),
			"configKeys": {Type: "array", Items: text(), UniqueItems: true},
			"domain":     text(),
		}), provides("http"), consumes("identity"), consumes("data-api"), consumes("objects"), consumes("invoke")), compileFrontend),
		withUsersCheck(withStableIDs(compiling(block("users", "Users", object(map[string]*jsonschema.Schema{
			"provider": choice("email-password", "email-password"),
			"roles":    array(role), "profileFields": array(column),
			// Role names every new user starts with. None by default: nobody,
			// including the first user, is an admin by magic.
			"signupRoles": array(text()),
		}), provides("identity"), provides("events")), compileUsers))),
		withDefaults(withRefFollow(withStableIDs(compiling(block("data", "Data", object(map[string]*jsonschema.Schema{
			"tables": array(table),
		}), consumes("identity"), provides("data-api"), provides("events")), compileData)))),
		compiling(block("logic", "Logic", object(map[string]*jsonschema.Schema{
			"retries": integer(0, 0), "timeoutSeconds": integer(30, 1),
		}), provides("http"), consumes("identity"), consumes("data-api"), consumes("objects"),
			provides("invoke"), Port{ID: "call", Capability: "invoke", Direction: Consume}, consumes("outbound"), consumes("events")), compileLogic),
		// Credentials are environment value names, never resolved values (M4.6).
		integrationDefinition(),
	}
	// Flow is internal L1 control flow. The catalog names these in/out/branch
	// ports but gives no capability name; it cannot connect to L0 capabilities.
	in := Port{ID: "in", Capability: "flow", Direction: Consume}
	out := Port{ID: "out", Capability: "flow", Direction: Provide}
	defs = append(defs,
		compiling(content("trigger.http", "HTTP trigger", object(map[string]*jsonschema.Schema{
			"method": choice("GET", "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"),
			"path": described(&jsonschema.Schema{Type: "string", Pattern: "^/", Default: json.RawMessage(`"/"`)},
				`Path under the logic block's address, matched exactly. A {name} segment matches any one segment and reaches expressions as trigger.params.name, for example /orders/{id} gives trigger.params.id. {name...} and {$} are not supported. Two triggers of one logic block with the same method cannot match the same path.`),
		}), out), compileHTTP),
		// event is "<table>.created", ".updated" or ".deleted"; "*" matches any
		// table. source is the ID of the connected data block.
		compiling(eventTrigger(content("trigger.event", "Event trigger", object(map[string]*jsonschema.Schema{"event": text(), "source": text()}), out)), compileEvent),
		compiling(content("trigger.schedule", "Schedule trigger", object(map[string]*jsonschema.Schema{
			"cron": text(), "timezone": {Type: "string", MinLength: intPtr(1), Default: json.RawMessage(`"UTC"`)},
		}), out), compileSchedule),
		compiling(content("step.condition", "Condition", object(map[string]*jsonschema.Schema{"expression": described(text(), expressionHint+` It must give true or false, for example input.qty > 0.`)}), in,
			Port{ID: "true", Capability: "flow", Direction: Provide}, Port{ID: "false", Capability: "flow", Direction: Provide}), compileStep),
		// Map fields are expressions over input, trigger and steps.
		compiling(content("step.map", "Map", object(map[string]*jsonschema.Schema{
			"fields": described(&jsonschema.Schema{Type: "object", AdditionalProperties: &jsonschema.Schema{Type: "string"}, Default: json.RawMessage(`{}`)},
				`Output field names mapped to expressions. `+expressionHint+` For example {"total":"input.qty * input.price"}.`),
		}), in, out), compileStep),
		// target names a connected block by slug or ID. For a data block,
		// action is list, count, get, create, update or delete on table, and input
		// takes id, values, limit, after and where. For a logic block, action
		// names the trigger to run. In input, a string that starts with "="
		// is an expression; any other value is literal. targetId and actionId
		// are the IDs the platform stores for target and action, so a rename
		// does not break the call (call_target.go).
		withCallTargets(compiling(content("step.call", "Call", object(map[string]*jsonschema.Schema{
			"target":   described(text(), `Slug or ID of the block to call. The logic block needs an edge to it first (or in the same change): data-api to a data block, call to a logic block's invoke port, outbound to an integration block. A step without that edge is refused, and so is removing an edge a step still uses. Without a target, the call goes through the logic block's only edge that matches port.`),
			"targetId": described(text(), `Managed by the platform: set target, not this. When the step is saved, the platform stores the ID of the block that target names here, so the call keeps working when that block's slug changes.`),
			"port":     text(),
			"action":   described(text(), `What the call does. A data block: list, count, get, create, update or delete. Count returns {"count":N} for all rows matching where, without pagination. An integration: send for the email preset, request for http-api. A logic block: the slug or ID of the trigger to run; empty runs its only trigger.`),
			"actionId": described(text(), `Managed by the platform: set action, not this. For a call to a logic block, the platform stores the ID of the trigger that action names here, so the call keeps working when that trigger's slug changes.`),
			"table":    described(text(), `For a data block: the table. The data-api edge must grant it (its tables, when set) and its mode must allow the action: list, count and get need read, create, update and delete need write (readwrite allows both).`),
			"input":    described(&jsonschema.Schema{Type: "object"}, `A string value that starts with "=" is an expression over input, trigger and steps, checked when saved, for example "=trigger.body.item"; "==" starts a literal "=". Other values are literal.`),
		}), in, out), compileStep)),
		compiling(content("step.code", "Go code", object(map[string]*jsonschema.Schema{
			"language": choice("go", "go"), "source": described(&jsonschema.Schema{Type: "string"}, "One Go file in package main that declares func Run(ctx schematic.Ctx, in In) (Out, error); In and Out are your own types, the step input decodes into In and Out is the step output. Do not declare func main: the platform adds it and calls Run. Import only the standard library and \"github.com/lawzava/schematic/sdk/schematic\"; ctx.Data, ctx.Call, ctx.Send and ctx.Request reach the blocks this logic block has edges to. Example:\npackage main\n\nimport \"github.com/lawzava/schematic/sdk/schematic\"\n\ntype In struct{ Items []struct{ Qty float64 } }\n\ntype Out struct{ Total float64 }\n\nfunc Run(ctx schematic.Ctx, in In) (Out, error) {\n\tvar t float64\n\tfor _, it := range in.Items {\n\t\tt += it.Qty\n\t}\n\treturn Out{Total: t}, nil\n}"),
		}), in, out), compileStep),
		// body and header values follow the "=" expression rule of step.call.
		compiling(content("step.respond", "Respond", object(map[string]*jsonschema.Schema{
			"status":  {Type: "integer", Minimum: floatPtr(100), Maximum: floatPtr(599), Default: json.RawMessage(`200`)},
			"headers": {Type: "object", AdditionalProperties: &jsonschema.Schema{Type: "string"}},
			"body":    {},
		}), in), compileStep),
	)
	return defs
}

func compiling(d Definition, build func(model.Node, ModelView, compile.Stack, compile.EnvView) ([]compile.Resource, error)) Definition {
	d.Build = build
	return d
}

func block(id, name string, schema *jsonschema.Schema, ports ...Port) Definition {
	return Definition{KindID: id, KindVersion: 1, Name: name, KindLayer: System, Parents: []string{""}, PortDefinitions: ports, ConfigSchema: schema}
}

func content(id, name string, schema *jsonschema.Schema, ports ...Port) Definition {
	d := block(id, name, schema, ports...)
	d.KindLayer, d.Parents = Content, []string{"logic"}
	return d
}

func provides(capability string) Port { return Port{capability, capability, Provide} }
func consumes(capability string) Port { return Port{capability, capability, Consume} }

func object(properties map[string]*jsonschema.Schema, required ...string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Properties: properties, Required: required, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}}
}

func text() *jsonschema.Schema { return &jsonschema.Schema{Type: "string", MinLength: intPtr(1)} }

// refSchema is a column ref. Its description is the field hint in the MCP tool
// schema and the LLM's kind catalog, and is there for the inspector.
func refSchema() *jsonschema.Schema {
	s := text()
	s.Description = "Another column, as table.column with the names (not the IDs) of a table in this block and its column, for example customers.id; or users.user, with the slug of a connected users block, for its user."
	return s
}

// defaultSchema is a column default: what a person types, read by the
// column's type when it is written (kinds/defaults.go), which refuses a value
// the column cannot take. String comes first, so the inspector shows a text
// field; the other types are listed so stored configs keep validating as
// before. Its description is the hint under the field, and the LLM's.
func defaultSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Types: []string{"string", "number", "boolean", "null", "object", "array"},
		Description: `The value a new row gets when it gives none. A text column takes the text as typed (unknown is stored as the SQL literal 'unknown'); a number column a number; a boolean column true or false; NULL is no value. Leave it empty for no default.`}
}

// expressionHint describes logic expressions in the field hints of the steps
// that hold them. An expression that does not compile is refused on save.
const expressionHint = `An expression (expr-lang syntax) over input (the previous step's output), trigger (the payload that started the run; an HTTP trigger gives method, path, params, query, headers and body) and steps (outputs of earlier steps by slug); it is checked when saved.`

func described(s *jsonschema.Schema, description string) *jsonschema.Schema {
	s.Description = description
	return s
}

func boolean(def string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "boolean", Default: json.RawMessage(def)}
}
func array(item *jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "array", Items: item, Default: json.RawMessage(`[]`)}
}
func choice(def string, values ...string) *jsonschema.Schema {
	s := &jsonschema.Schema{Type: "string", Enum: make([]any, len(values))}
	for i, value := range values {
		s.Enum[i] = value
	}
	if def != "" {
		s.Default, _ = json.Marshal(def)
	}
	return s
}
func integer(def, minimum int) *jsonschema.Schema {
	raw, _ := json.Marshal(def)
	return &jsonschema.Schema{Type: "integer", Minimum: floatPtr(float64(minimum)), Default: raw}
}
func intPtr(n int) *int           { return &n }
func floatPtr(n float64) *float64 { return &n }
