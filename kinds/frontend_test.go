package kinds_test

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
)

func TestM13FrontendSources(t *testing.T) {
	for _, tc := range []struct {
		source string
		valid  bool
	}{
		{`{"type":"zip","upload":"abc"}`, true},
		{`{"type":"git","repo":"https://example.invalid/app","ref":"main","dir":"dist"}`, true},
		{`{"type":"release","url":"https://example.invalid/site.tar.gz"}`, true},
		{`{"type":"zip","upload":"../escape"}`, false},
		{`{"type":"zip"}`, false},
		{`{"type":"git","repo":"http://example.invalid/app","ref":"main","dir":"dist"}`, false},
		{`{"type":"git","repo":"https://token@example.invalid/app","ref":"main","dir":"dist"}`, false},
		{`{"type":"git","repo":"https://example.invalid/app","ref":"main","dir":"a/../dist"}`, false},
		{`{"type":"git","repo":"https://example.invalid/app","ref":"main","dir":"/dist"}`, false},
		{`{"type":"git","repo":"https://example.invalid/app","dir":"dist"}`, false},
		{`{"type":"release","url":"file:///site.zip"}`, false},
		{`{"type":"release","url":"https://name:secret@example.invalid/site.zip"}`, false},
	} {
		t.Run(tc.source, func(t *testing.T) {
			_, err := kinds.New().Config("frontend", 1, json.RawMessage(`{"source":`+tc.source+`}`))
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
		})
	}
}

func TestM13FrontendConfigNamesOnly(t *testing.T) {
	r := kinds.New()
	n := compile.Node{ID: "front", Slug: "front", Kind: "frontend", KindVersion: 1, Config: json.RawMessage(`{"source":{"type":"zip","upload":"abc"},"configKeys":["PUBLIC_API"]}`)}
	g, p := compile.Compile(compile.Snapshot{ProjectID: "project", Registry: r, Nodes: []compile.Node{n}}, compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft", Values: map[string]string{"PUBLIC_API": "private-value", "OTHER": "unused"}})
	if len(p) > 0 {
		t.Fatal(p)
	}
	for _, resource := range g.Resources {
		if resource.Kind == "static.site" {
			var spec struct {
				ConfigKeys []string
				ConfigPath string
			}
			if err := json.Unmarshal(resource.Spec, &spec); err != nil {
				t.Fatal(err)
			}
			if len(spec.ConfigKeys) != 1 || spec.ConfigKeys[0] != "PUBLIC_API" || spec.ConfigPath != "/config.json" {
				t.Fatalf("spec=%s", resource.Spec)
			}
			return
		}
	}
	t.Fatal("no site")
}
