package launchmodel

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/starter"
)

func TestRevertWhilePageSaveUnconfirmed(t *testing.T) {
	page := Page{Text: "Original"}
	if !page.KeepDraft("Original", "Submitted") {
		t.Fatal("reverting while waiting for the submitted text lost the local edit")
	}
	if page.KeepDraft("Original", "") || !page.KeepDraft("Edited", "") {
		t.Fatal("ordinary edits must still compare against the displayed page")
	}
	page.Text = "Submitted"
	if !page.KeepDraft("Original", "") {
		t.Fatal("delayed receipt must leave the reversion unsaved")
	}
}

func TestEditOnlyOriginalStarterPage(t *testing.T) {
	for kind, build := range map[string]func(string, string, int64, string, func() string) ([]byte, error){
		"poll": starter.Poll, "waitlist": starter.Waitlist,
	} {
		n := 0
		body, err := build("session", "key", 1, "Original", func() string { n++; return strconv.Itoa(n) })
		if err != nil {
			t.Fatal(err)
		}
		var change struct {
			Ops []struct {
				Type string
				Args form.Block
			}
		}
		if err := json.Unmarshal(body, &change); err != nil {
			t.Fatal(err)
		}
		m := form.Model{Nodes: map[string]form.Block{}}
		for _, op := range change.Ops {
			if op.Type == "node.add" {
				m.Nodes[op.Args.ID] = op.Args
			}
		}
		page := FindPage(m, "1")
		if page.Kind != kind || page.Text != "Original" {
			t.Fatalf("missing %s page", kind)
		}
		ops, err := page.Edit(m, "New & improved")
		if err != nil || len(ops) != 1 || ops[0].Type != "node.configure" {
			t.Fatalf("edit: %v %v", ops, err)
		}
		raw, _ := json.Marshal(ops[0].Args)
		var args struct {
			ID    string
			Patch map[string]string
		}
		if json.Unmarshal(raw, &args) != nil || args.ID != page.ID || len(args.Patch) != 1 {
			t.Fatalf("not a body-only patch: %s", raw)
		}
		if k, text, ok := starter.PageText(args.Patch["body"]); !ok || k != kind || text != "New & improved" {
			t.Fatalf("wrong page: %s", raw)
		}
		step := m.Nodes[page.ID]
		duplicate := step
		duplicate.ID = "copy"
		m.Nodes[duplicate.ID] = duplicate
		if _, err := page.Edit(m, "Ambiguous"); err == nil {
			t.Fatal("edited with two matching pages")
		}
		delete(m.Nodes, duplicate.ID)
		m.Revision++
		if _, err := page.Edit(m, "Another version"); err != nil {
			t.Fatal("rejected unrelated revision", err)
		}
		for _, value := range []string{"custom", args.Patch["body"]} {
			step.Config, _ = json.Marshal(map[string]string{"body": value})
			m.Nodes[page.ID] = step
			if _, err := page.Edit(m, "Overwrite"); err == nil {
				t.Fatal("replaced a changed page")
			}
		}
		step.Parent = "other"
		m.Nodes[page.ID] = step
		if FindPage(m, "1").ID != "" {
			t.Fatal("matched detached step")
		}
	}
}
