package edit_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// The tester guide's prompts, as the -fake-llm server answers them (issue
// #116 g).
const (
	guideStore  = "store customers and orders"
	guideReport = "every night at 02:00 UTC, build a report of yesterday's orders in Go and email it"
)

func (r *rig) demo(prompt string, prev *edit.Previous) *edit.Outcome {
	r.t.Helper()
	out, err := r.runner(fake.New(fake.Demo)).Run(context.Background(), edit.Request{Project: r.project, Prompt: prompt, Session: "tab-1", Previous: prev})
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func tableNames(t *testing.T, n model.Node) map[string][]string {
	t.Helper()
	var cfg struct {
		Tables []struct {
			Name    string
			Columns []struct{ Name string }
		}
	}
	if err := json.Unmarshal(n.Config, &cfg); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, tb := range cfg.Tables {
		for _, c := range tb.Columns {
			out[tb.Name] = append(out[tb.Name], c.Name)
		}
	}
	return out
}

func TestDemoAnswersTheGuideStorePrompt(t *testing.T) {
	r := newRig(t)
	out := r.demo(guideStore, nil)
	if out.Stop != edit.StopDone || len(out.Applied) != 1 || len(out.Errors) != 0 || strings.Contains(out.Text, "fake model") {
		t.Fatalf("outcome = %+v", out)
	}
	tables := tableNames(t, r.node("store"))
	if len(tables["customers"]) == 0 || len(tables["orders"]) == 0 {
		t.Errorf("tables = %v", tables)
	}
	// The fake writes the tables in their stored form, so putting them back
	// changes nothing that a person did not change.
	var stored, sent any
	_ = json.Unmarshal(r.node("store").Config, &stored)
	_ = json.Unmarshal([]byte(`{"tables":`+fake.StoreTables+`}`), &sent)
	if !reflect.DeepEqual(stored, sent) {
		t.Errorf("stored %s\nsent    %s", r.node("store").Config, fake.StoreTables)
	}
	// Step 5 sends it again: nothing to add.
	again := r.demo(guideStore, nil)
	if len(again.Applied) != 0 || len(again.Proposals) != 0 || len(again.Errors) != 0 {
		t.Errorf("second run = %+v", again)
	}
}

// Step 5: a person renames a column, then asks the fake to change it back.
// The change comes back as a proposal (M3).
func TestM3DemoChangeBackIsAProposal(t *testing.T) {
	r := newRig(t)
	r.demo(guideStore, nil)
	n := r.node("store")
	renamed := strings.Replace(string(n.Config), `"name":"full_name"`, `"name":"name"`, 1)
	if renamed == string(n.Config) {
		t.Fatalf("no full_name column in %s", n.Config)
	}
	r.write(you, model.NodeConfigure{ID: n.ID, Patch: json.RawMessage(renamed)})
	out := r.demo("change it back", nil)
	if len(out.Applied) != 0 || len(out.Proposals) != 1 {
		t.Fatalf("outcome = %+v", out)
	}
	fields, changes := edit.ProposalView(r.snapshot(), out.Proposals[0])
	if !changes || len(fields) == 0 {
		t.Fatalf("proposal view = %+v", fields)
	}
}

type graph struct {
	slugs map[string]model.Node // "parent-slug/slug" or "slug"
	edges map[string]bool       // "from:port>to:port" by path
}

func (r *rig) graph() graph {
	snap := r.snapshot()
	byID := map[string]model.Node{}
	for _, n := range snap.Nodes {
		byID[n.ID] = n
	}
	path := func(n model.Node) string {
		if p, ok := byID[n.ParentID]; ok {
			return p.Slug + "/" + n.Slug
		}
		return n.Slug
	}
	g := graph{slugs: map[string]model.Node{}, edges: map[string]bool{}}
	for _, n := range snap.Nodes {
		g.slugs[path(n)] = n
	}
	for _, e := range snap.Edges {
		g.edges[path(byID[e.FromNode])+":"+e.FromPort+">"+path(byID[e.ToNode])+":"+e.ToPort] = true
	}
	return g
}

var reportEdges = []string{
	"nightly-report:data-api>store:data-api",
	"nightly-report:outbound>mail:outbound",
	"nightly-report/load-orders:in>nightly-report/every-night:out",
	"nightly-report/build-report:in>nightly-report/load-orders:out",
	"nightly-report/send-report:in>nightly-report/build-report:out",
}

func (g graph) missing() []string {
	var out []string
	for _, s := range []string{"store", "mail", "nightly-report", "nightly-report/every-night", "nightly-report/load-orders", "nightly-report/build-report", "nightly-report/send-report"} {
		if _, ok := g.slugs[s]; !ok {
			out = append(out, s)
		}
	}
	for _, e := range reportEdges {
		if !g.edges[e] {
			out = append(out, e)
		}
	}
	return out
}

// Step 7 builds the whole report graph in one apply_changes call.
func TestDemoAnswersTheGuideReportPromptInOneBatch(t *testing.T) {
	r := newRig(t)
	r.demo(guideStore, nil)
	out := r.demo(guideReport, nil)
	if out.Stop != edit.StopDone || len(out.Errors) != 0 || out.Turns != 2 || len(out.Applied) != 11 {
		t.Fatalf("stop %s turns %d applied %d errors %q", out.Stop, out.Turns, len(out.Applied), out.Errors)
	}
	if m := r.graph().missing(); len(m) != 0 {
		t.Errorf("missing %v", m)
	}
}

func TestDemoReportAddsTheStoreWhenThereIsNone(t *testing.T) {
	r := newRig(t)
	out := r.demo(guideReport, nil)
	if len(out.Errors) != 0 || len(out.Applied) != 12 {
		t.Fatalf("applied %d errors %q", len(out.Applied), out.Errors)
	}
	if m := r.graph().missing(); len(m) != 0 {
		t.Errorf("missing %v", m)
	}
}

// The scripted turn-limit run stops with the steps in place and no flow
// edges, like the real run in issue #116; "continue" with the earlier request
// finishes the graph.
func TestDemoTurnLimitThenContinueFinishes(t *testing.T) {
	r := newRig(t)
	r.demo(guideStore, nil)
	out := r.demo("demo: turn limit", nil)
	if out.Stop != edit.StopMaxTurns || len(out.Errors) != 0 {
		t.Fatalf("stop %s errors %q", out.Stop, out.Errors)
	}
	missing := r.graph().missing()
	if len(missing) != 3 || !strings.Contains(strings.Join(missing, " "), "load-orders:in") {
		t.Fatalf("missing after the stop = %v", missing)
	}
	var applied []string
	for _, a := range out.Applied {
		applied = append(applied, a.Summary)
	}
	cont := r.demo("continue", &edit.Previous{Prompt: "demo: turn limit", Stop: out.Stop, Applied: applied})
	if cont.Stop != edit.StopDone || len(cont.Errors) != 0 || len(cont.Applied) != 3 {
		t.Fatalf("continue = %+v", cont)
	}
	if m := r.graph().missing(); len(m) != 0 {
		t.Errorf("missing after continue = %v", m)
	}
}

// The scripted refused calls: two of four calls fail and the closing text
// claims success, so only the outcome's error list tells.
func TestDemoRefusedCallsAreListed(t *testing.T) {
	r := newRig(t)
	out := r.demo("demo: refused calls", nil)
	if out.Stop != edit.StopDone || len(out.Applied) != 2 || len(out.Errors) != 2 {
		t.Fatalf("outcome = %+v", out)
	}
}

// The old story prompt keeps its answer.
func TestDemoKeepsTheStoryPrompt(t *testing.T) {
	r := newRig(t)
	if out := r.demo("customers, orders, nightly report", nil); len(out.Applied) != 4 {
		t.Errorf("applied %d", len(out.Applied))
	}
}
