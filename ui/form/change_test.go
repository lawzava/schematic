package form

import (
	"encoding/json"
	"testing"
)

func TestBuildChange(t *testing.T) {
	body, err := BuildChange("tab-1", "tab-1-5", 9,
		SetIntent("A", "why"),
		Rename("A", "db", "Database"),
		Configure("A", raw(`{"x":1}`)),
		NoteAdd("A", "hi"),
		NoteResolve("N1"),
		FieldReset("A", "/x"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		BaseRevision   int64             `json:"baseRevision"`
		IdempotencyKey string            `json:"idempotencyKey"`
		Actor          map[string]string `json:"actor"`
		Ops            []struct {
			Type string         `json:"type"`
			Args map[string]any `json:"args"`
		} `json:"ops"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.BaseRevision != 9 || got.IdempotencyKey != "tab-1-5" || got.Actor["type"] != "user" || got.Actor["session"] != "tab-1" {
		t.Fatalf("envelope = %+v", got)
	}
	want := []struct{ typ, key, val string }{
		{"node.setIntent", "text", "why"},
		{"node.rename", "slug", "db"},
		{"node.configure", "id", "A"},
		{"note.add", "node", "A"},
		{"note.resolve", "id", "N1"},
		{"field.reset", "path", "/x"},
	}
	if len(got.Ops) != len(want) {
		t.Fatalf("ops = %d", len(got.Ops))
	}
	for i, w := range want {
		if got.Ops[i].Type != w.typ || got.Ops[i].Args[w.key] != w.val {
			t.Errorf("op %d = %+v, want %+v", i, got.Ops[i], w)
		}
	}
	if got.Ops[1].Args["displayName"] != "Database" {
		t.Error("rename lost displayName")
	}
	if p, ok := got.Ops[2].Args["patch"].(map[string]any); !ok || p["x"] != float64(1) {
		t.Errorf("patch = %v", got.Ops[2].Args["patch"])
	}
	if got.Ops[5].Args["owner"] != "A" {
		t.Error("reset owner")
	}
}

func TestBuildChangeRejects(t *testing.T) {
	if _, err := BuildChange("", "k", 0, SetIntent("A", "x")); err == nil {
		t.Error("empty session accepted")
	}
	if _, err := BuildChange("s", "", 0, SetIntent("A", "x")); err == nil {
		t.Error("empty key accepted")
	}
	if _, err := BuildChange("s", "k", 0); err == nil {
		t.Error("no ops accepted")
	}
}

func TestSlugOK(t *testing.T) {
	for s, ok := range map[string]bool{"db": true, "a-b_c1": true, "": false, "A": false, "-a": false, "a b": false} {
		if SlugOK(s) != ok {
			t.Errorf("SlugOK(%q) = %v", s, !ok)
		}
	}
}
