package promote

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// Issue #117: plan lines name the added column and do not repeat a kind that
// is also the block's name.
func TestPlanWordsNameTheColumnAndSkipARepeatedKind(t *testing.T) {
	s := &Service{names: map[string]string{"n1": "shop", "fe": "frontend", "dt": "data", "in": "integration", "lg": "logic"}}
	table := compile.Resource{Key: "n1/table.c", Kind: "sqlite.table", Owner: "n1", Spec: json.RawMessage(`{"name":"customers"}`)}
	add := s.word(context.Background(), nil, reconcile.Step{Key: table.Key, Action: "add_column", Safety: reconcile.Safe, Detail: "Add column email"}, table, true)
	if add.Description != "Add column email to table customers" {
		t.Errorf("add_column = %q", add.Description)
	}
	old := s.word(context.Background(), nil, reconcile.Step{Key: table.Key, Action: "add_column", Safety: reconcile.Safe, Detail: "Add column"}, table, true)
	if old.Description != "Add a column to table customers" {
		t.Errorf("add_column without a name = %q", old.Description)
	}
	deploy := s.word(context.Background(), nil, reconcile.Step{Key: "fe/site", Action: "deploy", Safety: reconcile.Safe}, compile.Resource{}, false)
	if deploy.Description != "Deploy the files of frontend" {
		t.Errorf("deploy = %q", deploy.Description)
	}
	g := compile.ResourceGraph{}
	for _, tc := range []struct {
		r    compile.Resource
		want string
	}{
		{compile.Resource{Key: "fe/route", Kind: "route", Owner: "fe", Spec: json.RawMessage(`{"pathPrefix":"/frontend/","site":"fe/site"}`)}, "Add the address /frontend/ of frontend"},
		{compile.Resource{Key: "lg/access", Kind: "access.policy", Owner: "lg", Spec: json.RawMessage(`{"consumer":"lg","data":"dt","mode":"read"}`)}, "Add the read access of logic to data"},
		{compile.Resource{Key: "in/preset", Kind: "integration.preset", Owner: "in"}, "Add integration (uses the prod credentials)"},
		{compile.Resource{Key: "lg/graph", Kind: "logic.graph", Owner: "lg"}, "Add logic"},
		{compile.Resource{Key: "n1/route", Kind: "route", Owner: "n1", Spec: json.RawMessage(`{"pathPrefix":"/shop/","site":"n1/site"}`)}, "Add the address /shop/ of frontend shop"},
	} {
		if got := s.describePublish(tc.r, "added", g); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.r.Key, got, tc.want)
		}
	}
}
