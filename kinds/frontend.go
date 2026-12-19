package kinds

import "github.com/google/jsonschema-go/jsonschema"

func frontendSourceSchema() *jsonschema.Schema {
	https := func() *jsonschema.Schema {
		return &jsonschema.Schema{Type: "string", Pattern: `^https://[^/@?#\\\s]+([/?#][^\\\s]*)?$`}
	}
	return &jsonschema.Schema{OneOf: []*jsonschema.Schema{
		object(map[string]*jsonschema.Schema{
			"type": choice("", "zip"), "upload": {Type: "string", Pattern: `^[A-Za-z0-9_-]+$`},
		}, "type", "upload"),
		object(map[string]*jsonschema.Schema{
			"type": choice("", "git"), "repo": https(), "ref": text(),
			"dir": {Type: "string", Pattern: `^[^/\\:]+(/[^\\:]+)*$`, Not: &jsonschema.Schema{Pattern: `(^|/)\.\.(/|$)`}},
		}, "type", "repo", "ref", "dir"),
		object(map[string]*jsonschema.Schema{
			"type": choice("", "release"), "url": https(),
			// Early compiler snapshots carry this label; the URL is the asset itself.
			"asset": text(),
		}, "type", "url"),
	}}
}
