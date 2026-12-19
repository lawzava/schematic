package kinds

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/lawzava/schematic/internal/logicexpr"
	"github.com/lawzava/schematic/model"
)

// stepExpressions lists the expressions in a logic step's config by JSON
// pointer: a condition's expression, every map field, and the "=" strings of
// a call's input and of a respond step's headers and body ("==" is a literal).
// Other kinds have none.
func stepExpressions(kind string, raw json.RawMessage) map[string]string {
	out := map[string]string{}
	var cfg struct {
		Expression string            `json:"expression"`
		Fields     map[string]string `json:"fields"`
		Input      any               `json:"input"`
		Headers    map[string]any    `json:"headers"`
		Body       any               `json:"body"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &cfg) != nil {
		return out
	}
	switch kind {
	case "step.condition":
		if cfg.Expression != "" {
			out["/expression"] = cfg.Expression
		}
	case "step.map":
		for name, src := range cfg.Fields {
			out["/fields/"+pointerToken(name)] = src
		}
	case "step.call":
		templateExpressions("/input", cfg.Input, out)
	case "step.respond":
		for name, v := range cfg.Headers {
			templateExpressions("/headers/"+pointerToken(name), v, out)
		}
		templateExpressions("/body", cfg.Body, out)
	}
	return out
}

// templateExpressions collects the "=" strings inside a JSON value, the rule
// runtime/logic applies to call input and respond headers and body.
func templateExpressions(path string, v any, out map[string]string) {
	switch v := v.(type) {
	case string:
		if strings.HasPrefix(v, "==") {
			return
		}
		if src, ok := strings.CutPrefix(v, "="); ok {
			out[path] = src
		}
	case map[string]any:
		for k, item := range v {
			templateExpressions(path+"/"+pointerToken(k), item, out)
		}
	case []any:
		for i, item := range v {
			templateExpressions(path+"/"+strconv.Itoa(i), item, out)
		}
	}
}

func pointerToken(s string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(s)
}

// checkExpressions compiles the expressions of a logic step with the runtime's
// configuration (internal/logicexpr). It checks what the change writes: an
// expression the node already had at the same path before the change is not
// checked again, so a model stored before this check keeps loading and its
// other fields stay editable. A problem names the field and a position, never
// the expression.
func checkExpressions(n model.Node, before ModelView) []Problem {
	exprs := stepExpressions(n.Kind, n.Config)
	if len(exprs) == 0 {
		return nil
	}
	var old map[string]string
	if before != nil {
		if b, ok := before.Node(n.ID); ok && b.Kind == n.Kind {
			old = stepExpressions(b.Kind, b.Config)
		}
	}
	paths := make([]string, 0, len(exprs))
	for p := range exprs {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	var problems []Problem
	for _, p := range paths {
		src := exprs[p]
		if prev, ok := old[p]; ok && prev == src {
			continue
		}
		if err := logicexpr.Check(src); err != nil {
			problems = append(problems, Problem{NodeID: n.ID, Path: p, Message: err.Error()})
		}
	}
	return problems
}
