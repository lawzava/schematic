package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/ui/edgeform"
	"github.com/lawzava/schematic/ui/form"
)

// edgeConfig reads an edge's config from the snapshot the canvas loads.
func (e *env) edgeConfig(id string) (json.RawMessage, int64) {
	e.t.Helper()
	var snap struct {
		Revision int64 `json:"revision"`
		Edges    []struct {
			ID     string          `json:"id"`
			Config json.RawMessage `json:"config"`
		} `json:"edges"`
	}
	if code := e.get("/snapshot", &snap); code != http.StatusOK {
		e.t.Fatalf("snapshot status %d", code)
	}
	for _, ed := range snap.Edges {
		if ed.ID == id {
			return ed.Config, snap.Revision
		}
	}
	e.t.Fatalf("edge %s not in the snapshot", id)
	return nil, 0
}

// postEdgeSave sends a save the edge inspector built, as the canvas does.
func (e *env) postEdgeSave(req edgeform.Request) (int, changeResp) {
	e.t.Helper()
	body, err := form.BuildChange("tab-ui", "grant-"+req.ID+"-"+string(rune('a'+req.Gen)), req.BaseRev,
		form.Op{Type: "edge.configure", Args: map[string]any{"id": req.ID, "patch": req.Patch}})
	if err != nil {
		e.t.Fatal(err)
	}
	code, r, _ := e.postRaw(string(body))
	return code, r
}

// The grant the inspector sends claims every shown field, whatever its old
// value: an unchanged mode, and a null "all tables" for a list the base did
// not have, both conflict with another tab's change of that field.
func TestEdgeGrantClaimsUnchangedAndNullFields(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"edgeSchemas": kinds.New().EdgeSchemas()})
	schemas, err := edgeform.ParseSchemas(raw)
	if err != nil {
		t.Fatal(err)
	}
	schema := schemas["data-api"]
	other := model.Actor{Type: model.ActorUser, ID: "founder", Session: "tab-2"}
	for _, c := range []struct {
		name, base, otherPatch string
		mine                   func(d *edgeform.Draft)
	}{
		{"unchanged mode", `{"tables":["orders"],"mode":"read"}`, `{"mode":"write"}`,
			func(d *edgeform.Draft) { d.Tables = []string{"orders", "customers"} }},
		{"null for all tables", `{"mode":"read"}`, `{"tables":["orders"]}`,
			func(d *edgeform.Draft) { d.Enums["mode"] = "readwrite" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			web, data := e.addNode("web"), e.addNode("db")
			edge := e.must(e.change(tabUser, e.head(), model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(c.base)})).IDs[0]
			var ed edgeform.Editor
			cfg, rev := e.edgeConfig(edge)
			d := ed.Sync(edge, edgeform.FromConfig(schema, cfg), string(cfg), rev).Draft.Clone()
			c.mine(&d)
			ed.Edit(edge, d)
			e.must(e.change(other, rev, model.EdgeConfigure{ID: edge, Patch: json.RawMessage(c.otherPatch)}))
			req, _ := ed.Save(edge)
			if code, resp := e.postEdgeSave(req); code != http.StatusConflict {
				got, _ := e.edgeConfig(edge)
				t.Fatalf("save %s = %d %+v; edge config now %s", req.Patch, code, resp, got)
			}
		})
	}
}

// F6 (review of #112): the person changes the mode of a grant that shows only
// "orders"; meanwhile another tab removes the table list (every table). The
// save the edge inspector builds must not turn into read and write on every
// table: the server refuses it as a conflict, and after the refresh the
// saved grant is exactly what the form shows.
func TestEdgeGrantSaveConflictsWhenAShownFieldChanged(t *testing.T) {
	e := newEnv(t)
	web, data := e.addNode("web"), e.addNode("db")
	r := e.must(e.change(tabUser, e.head(), model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api",
		Config: json.RawMessage(`{"tables":["orders"],"mode":"read"}`)}))
	edge := r.IDs[0]
	raw, _ := json.Marshal(map[string]any{"edgeSchemas": kinds.New().EdgeSchemas()})
	schemas, err := edgeform.ParseSchemas(raw)
	if err != nil {
		t.Fatal(err)
	}
	schema := schemas["data-api"]

	var ed edgeform.Editor
	cfg, rev := e.edgeConfig(edge)
	st := ed.Sync(edge, edgeform.FromConfig(schema, cfg), string(cfg), rev)
	d := st.Draft.Clone()
	d.Enums["mode"] = "readwrite"
	ed.Edit(edge, d)

	// The other tab, after the form's base revision.
	other := model.Actor{Type: model.ActorUser, ID: "founder", Session: "tab-2"}
	e.must(e.change(other, rev, model.EdgeConfigure{ID: edge, Patch: json.RawMessage(`{"tables":null}`)}))

	// The person saves before the snapshot with the other change arrives.
	req, ok := ed.Save(edge)
	if !ok {
		t.Fatal("nothing to save")
	}
	code, resp := e.postEdgeSave(req)
	if code != http.StatusConflict || resp.Code != "conflict" {
		got, _ := e.edgeConfig(edge)
		t.Fatalf("save %s at revision %d = %d %q; edge config now %s (the form showed orders only)", req.Patch, req.BaseRev, code, resp.Code, got)
	}
	ed.Done(req, edgeform.Result{Err: "conflict", Stale: true})

	// Refresh: the form shows the server's grant; the person chooses again.
	cfg, rev = e.edgeConfig(edge)
	st = ed.Sync(edge, edgeform.FromConfig(schema, cfg), string(cfg), rev)
	if st.Dirty() || !st.Draft.AllTables || st.Draft.Enums["mode"] != "read" {
		t.Fatalf("after the refresh the form shows %+v, the server has %s", st.Draft, cfg)
	}
	d = st.Draft.Clone()
	d.Enums["mode"] = "readwrite"
	ed.Edit(edge, d)
	req, _ = ed.Save(edge)
	if code, resp = e.postEdgeSave(req); code != http.StatusOK {
		t.Fatalf("second save = %d %+v", code, resp)
	}
	ed.Done(req, edgeform.Result{OK: true, Rev: resp.Revision})
	cfg, rev = e.edgeConfig(edge)
	st = ed.Sync(edge, edgeform.FromConfig(schema, cfg), string(cfg), rev)
	if _, differs := d.Patch(edgeform.FromConfig(schema, cfg)); differs || st.Dirty() {
		t.Fatalf("saved grant %s differs from what the form showed %+v", cfg, d)
	}
}
