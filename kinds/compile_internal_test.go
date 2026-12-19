package kinds

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/model"
)

type accessView struct {
	target model.Node
	edge   model.Edge
}

func TestCompileDataRejectsEmptyIDs(t *testing.T) {
	for _, config := range []string{
		`{"tables":[{"id":"","name":"things","columns":[{"id":"c","name":"value","type":"text"}]}]}`,
		`{"tables":[{"id":"t","name":"things","columns":[{"id":"","name":"value","type":"text"}]}]}`,
	} {
		resources, err := compileData(model.Node{ID: "data", Config: json.RawMessage(config)}, emptyModelView{}, compile.Stack{}, compile.EnvView{})
		if err == nil || len(resources) != 0 {
			t.Errorf("empty identity accepted: resources=%+v error=%v", resources, err)
		}
	}
}

func (v accessView) Node(id string) (model.Node, bool) { return v.target, id == v.target.ID }
func (v accessView) Edges() []model.Edge               { return []model.Edge{v.edge} }

func TestCompileAccessRejectsMissingTable(t *testing.T) {
	v := accessView{
		target: model.Node{ID: "data", Kind: "data", Config: json.RawMessage(`{"tables":[{"id":"t","name":"orders"}]}`)},
		edge:   model.Edge{ID: "grant", FromNode: "front", FromPort: "data-api", ToNode: "data", ToPort: "data-api", Config: json.RawMessage(`{"tables":["missing"]}`)},
	}
	resources, err := compileAccess(model.Node{ID: "front"}, v)
	if err == nil || len(resources) != 0 || !strings.Contains(err.Error(), "grant") || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("resources=%+v error=%v", resources, err)
	}
}
