package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// M3 end to end over HTTP with the fake model, the reported case: a person
// renames one column; the LLM then adds an unrelated column, which applies;
// "change it back" is a proposal naming only the person's column (by id),
// which can be dismissed or accepted.
func TestM3HandRenamedColumnDoesNotBlockAnotherColumn(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	if code, _, raw := e.prompt("store customers and orders"); code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	store := e.nodeBySlug("store")
	renamed := strings.Replace(fake.StoreTables, `"name":"full_name"`, `"name":"display_name"`, 1)
	e.userChange(model.NodeConfigure{ID: store.ID, Patch: json.RawMessage(`{"tables":` + renamed + `}`)})

	code, body, raw := e.prompt("demo: add a column")
	out, _ := body["outcome"].(map[string]any)
	if applied, _ := out["applied"].([]any); code != 200 || len(applied) != 1 {
		t.Fatalf("demo: add a column: %d %s", code, raw)
	}
	if props, _ := out["proposals"].([]any); len(props) != 0 {
		t.Fatalf("an unrelated column became a proposal: %s", raw)
	}
	cfg := string(e.nodeBySlug("store").Config)
	if !strings.Contains(cfg, `"status"`) || !strings.Contains(cfg, `"display_name"`) {
		t.Fatalf("config = %s", cfg)
	}
	const pinned = "/tables/~[t-customers]/columns/~[c-customers-full-name]/name"
	const added = "/tables/~[t-orders]/columns/~[c-orders-status]"
	sources := func() map[string]model.Source {
		t.Helper()
		rows, err := e.store.FieldSources(context.Background(), store.ID)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]model.Source{}
		for _, r := range rows {
			m[r.Path] = r.Source
		}
		return m
	}
	if s := sources(); s[pinned] != model.SourceUser || s[added+"/name"] != model.SourceLLM {
		t.Fatalf("sources = %v", s)
	}

	type field struct {
		Path     string          `json:"path"`
		Label    string          `json:"label"`
		Source   string          `json:"source"`
		Current  json.RawMessage `json:"current"`
		Proposed json.RawMessage `json:"proposed"`
	}
	var list struct {
		Proposals []struct {
			ID     string  `json:"id"`
			Fields []field `json:"fields"`
		} `json:"proposals"`
	}
	propose := func() (string, []field) {
		t.Helper()
		if code, _, raw := e.prompt("change it back"); code != 200 {
			t.Fatalf("change it back: %d %s", code, raw)
		}
		_, _, lraw := e.do("GET", e.purl("/proposals"), "")
		if err := json.Unmarshal([]byte(lraw), &list); err != nil || len(list.Proposals) != 1 {
			t.Fatalf("proposals = %s (%v)", lraw, err)
		}
		return list.Proposals[0].ID, list.Proposals[0].Fields
	}
	id, fields := propose()
	// The person's column first, then the rest of the change item by item:
	// putting the tables back also drops the LLM's own status column.
	if len(fields) != 2 || fields[0].Path != pinned || fields[0].Source != "user" ||
		fields[0].Label != "tables › customers › columns › display_name › name" || fields[1].Label != "tables › orders › columns › status" ||
		string(fields[0].Current) != `"display_name"` || string(fields[0].Proposed) != `"full_name"` ||
		fields[1].Path != added || string(fields[1].Proposed) != "null" {
		t.Fatalf("proposal fields = %+v", fields)
	}
	before := e.nodeBySlug("store").Config
	if code, _, raw := e.do("POST", e.purl("/proposals/"+id+"/dismiss"), `{"actor":`+sessionActor+`}`); code != 200 {
		t.Fatalf("dismiss: %d %s", code, raw)
	}
	if after := e.nodeBySlug("store").Config; string(after) != string(before) {
		t.Fatalf("dismiss changed the model: %s -> %s", before, after)
	}

	id, _ = propose()
	if code, _, raw := e.do("POST", e.purl("/proposals/"+id+"/accept"), `{"actor":`+sessionActor+`}`); code != 200 {
		t.Fatalf("accept: %d %s", code, raw)
	}
	cfg = string(e.nodeBySlug("store").Config)
	if !strings.Contains(cfg, `"full_name"`) || strings.Contains(cfg, `"status"`) {
		t.Fatalf("config after accept = %s", cfg)
	}
	if s := sources(); s[pinned] != model.SourceUser {
		t.Fatalf("accepted leaf source = %s", s[pinned])
	}
}
