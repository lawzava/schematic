package fake

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lawzava/schematic/llm"
)

// The answers to the tester guide's prompts (docs/tester-guide.md steps 3, 5
// and 7), and the scripted runs that show how a result reads when calls fail
// or the turn limit stops a run (issue #116).

// StoreTables is what "store customers and orders" puts in the data block, in
// the form the model stores it (defaults filled in), so asking again finds
// nothing to change.
const StoreTables = `[` +
	`{"id":"t-customers","name":"customers","indexes":[],"columns":[` +
	`{"id":"c-customers-id","name":"id","type":"text","nullable":false,"primary":true,"unique":false},` +
	`{"id":"c-customers-email","name":"email","type":"text","nullable":false,"primary":false,"unique":true},` +
	`{"id":"c-customers-full-name","name":"full_name","type":"text","nullable":true,"primary":false,"unique":false}]},` +
	`{"id":"t-orders","name":"orders","indexes":[],"columns":[` +
	`{"id":"c-orders-id","name":"id","type":"text","nullable":false,"primary":true,"unique":false},` +
	`{"id":"c-orders-customer-id","name":"customer_id","type":"text","nullable":false,"primary":false,"unique":false,"ref":"customers.id"},` +
	`{"id":"c-orders-amount","name":"amount_cents","type":"integer","nullable":false,"primary":false,"unique":false},` +
	`{"id":"c-orders-created-at","name":"created_at","type":"text","nullable":false,"primary":false,"unique":false}]}]`

// reportSource is the Go code step of the nightly report.
const reportSource = `package main

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{ Time time.Time }) (map[string]string, error) {
	if in.Time.IsZero() {
		return nil, fmt.Errorf("scheduled time is required")
	}
	day := in.Time.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	raw, err := ctx.Data("count", "orders", map[string]any{
		"where": []string{"created_at:like:" + day + "%"},
	})
	if err != nil {
		return nil, err
	}
	var result struct{ Count int64 }
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return map[string]string{"text": fmt.Sprintf("%d orders yesterday.", result.Count)}, nil
}
`

// view is the part of the model JSON in the first user message that the
// scripts read: the blocks (the server sends an "outline", tests send
// "nodes") and the edges.
type view struct {
	nodes []viewNode
	edges []viewEdge
}

type viewNode struct {
	ID     string `json:"id"`
	Parent string `json:"parent"`
	Kind   string `json:"kind"`
	Slug   string `json:"slug"`
	// Config is set from "blocks" for the outline; tests send it in "nodes".
	Config json.RawMessage `json:"config"`
}

type viewEdge struct {
	From     string `json:"from"`
	FromPort string `json:"fromPort"`
	To       string `json:"to"`
	ToPort   string `json:"toPort"`
}

func readView(message string) view {
	const head = "Model (read-only context, JSON):\n"
	start := strings.Index(message, head)
	end := strings.Index(message, "\n\nSelection:")
	if start < 0 || end < start {
		return view{}
	}
	var ctx struct {
		Outline []viewNode `json:"outline"`
		Nodes   []viewNode `json:"nodes"`
		Blocks  []struct {
			ID     string          `json:"id"`
			Config json.RawMessage `json:"config"`
		} `json:"blocks"`
		Edges []viewEdge `json:"edges"`
	}
	if json.Unmarshal([]byte(message[start+len(head):end]), &ctx) != nil {
		return view{}
	}
	v := view{nodes: ctx.Nodes, edges: ctx.Edges}
	if len(ctx.Outline) > 0 {
		cfg := map[string]json.RawMessage{}
		for _, b := range ctx.Blocks {
			cfg[b.ID] = b.Config
		}
		v.nodes = ctx.Outline
		for i := range v.nodes {
			v.nodes[i].Config = cfg[v.nodes[i].ID]
		}
	}
	return v
}

// path is "slug" for a top-level block and "parent/slug" for a node in one.
func (v view) path(n viewNode) string {
	for _, p := range v.nodes {
		if p.ID == n.Parent && n.Parent != "" {
			return p.Slug + "/" + n.Slug
		}
	}
	return n.Slug
}

func (v view) find(path string) (viewNode, bool) {
	for _, n := range v.nodes {
		if v.path(n) == path {
			return n, true
		}
	}
	return viewNode{}, false
}

func (v view) firstTop(kind string) (viewNode, bool) {
	for _, n := range v.nodes {
		if n.Kind == kind && n.Parent == "" {
			return n, true
		}
	}
	return viewNode{}, false
}

func (v view) hasEdge(from, fromPort, to, toPort string) bool {
	f, ok1 := v.find(from)
	t, ok2 := v.find(to)
	if !ok1 || !ok2 {
		return false
	}
	for _, e := range v.edges {
		if e.From == f.ID && e.FromPort == fromPort && e.To == t.ID && e.ToPort == toPort {
			return true
		}
	}
	return false
}

// item is one operation of a scripted plan: the tool, its arguments, and
// whether the model already has what it adds.
type item struct {
	tool string
	args map[string]any
	done bool
	flow bool // a flow edge between steps
}

func (it item) call(id string) llm.ToolCall { return Call(id, it.tool, it.args) }

func (it item) batchEntry() map[string]any { return map[string]any{"tool": it.tool, "args": it.args} }

func addStore() item {
	return item{tool: "add_block", args: map[string]any{
		"kind": "data", "slug": "store", "displayName": "Store", "intent": "Stores customers and their orders.",
		"rationale": "Customers and orders need tables.", "config": json.RawMessage(`{"tables":` + StoreTables + `}`)}}
}

// reportPlan is the nightly report of step 7 against the model as it is: a
// store when there is none, the email integration, the logic block with its
// schedule, three steps and the edges between them. Steps that call a block
// come after the edge that allows the call.
func reportPlan(v view) []item {
	var plan []item
	store := "store"
	if n, ok := v.firstTop("data"); ok {
		store = n.Slug
	} else {
		plan = append(plan, addStore())
	}
	mail := "mail"
	if n, ok := v.firstTop("integration"); ok {
		mail = n.Slug
	}
	const logic = "nightly-report"
	node := func(path string) bool { _, ok := v.find(path); return ok }
	add := func(kind, slug, parent, why string, cfg string) item {
		args := map[string]any{"kind": kind, "slug": slug, "rationale": why}
		if parent != "" {
			args["parent"] = parent
		}
		if cfg != "" {
			args["config"] = json.RawMessage(cfg)
		}
		path := slug
		if parent != "" {
			path = parent + "/" + slug
		}
		return item{tool: "add_block", args: args, done: node(path)}
	}
	connect := func(from, fromPort, to, toPort, why, cfg string, flow bool) item {
		args := map[string]any{"from": from, "fromPort": fromPort, "to": to, "toPort": toPort, "rationale": why}
		if cfg != "" {
			args["config"] = json.RawMessage(cfg)
		}
		return item{tool: "connect", args: args, done: v.hasEdge(from, fromPort, to, toPort), flow: flow}
	}
	mailItem := add("integration", mail, "", "The report goes out by email.", `{"preset":"email","from":"Reports <reports@example.test>"}`)
	mailItem.args["displayName"] = "Mail"
	mailItem.args["intent"] = "Sends email; the draft captures it instead."
	logicItem := add("logic", logic, "", "A report that runs on a schedule is backend logic.", "")
	logicItem.args["displayName"] = "Nightly report"
	logicItem.args["intent"] = "Every night at 02:00 UTC, builds a report of yesterday's orders and emails it."
	sendInput, _ := json.Marshal(map[string]any{"target": mail, "action": "send", "input": map[string]any{
		"to": []string{"owner@example.test"}, "subject": "Orders report", "text": "=input.text"}})
	plan = append(plan,
		mailItem,
		logicItem,
		add("trigger.schedule", "every-night", logic, "Run at 02:00 UTC, when traffic is low.", `{"cron":"0 2 * * *","timezone":"UTC"}`),
		connect(logic, "data-api", store, "data-api", "The report reads orders; an edge is the permission.", `{"tables":["orders"],"mode":"read"}`, false),
		connect(logic, "outbound", mail, "outbound", "The report sends email through the integration.", "", false),
		add("step.map", "load-orders", logic, "Pass the scheduled time to the report.", `{"fields":{"time":"trigger.time"}}`),
		add("step.code", "build-report", logic, "Count yesterday's orders in UTC and build the report.", mustJSON(map[string]string{"language": "go", "source": reportSource})),
		add("step.call", "send-report", logic, "Email the report.", string(sendInput)),
		connect(logic+"/load-orders", "in", logic+"/every-night", "out", "Start when the schedule fires.", "", true),
		connect(logic+"/build-report", "in", logic+"/load-orders", "out", "The code gets the scheduled time.", "", true),
		connect(logic+"/send-report", "in", logic+"/build-report", "out", "The email carries the built report.", "", true),
	)
	return plan
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func todo(plan []item) []item {
	var out []item
	for _, it := range plan {
		if !it.done {
			out = append(out, it)
		}
	}
	return out
}

func batch(id string, items []item) llm.ToolCall {
	entries := make([]map[string]any, len(items))
	for i, it := range items {
		entries[i] = it.batchEntry()
	}
	return Call(id, "apply_changes", map[string]any{"changes": entries})
}

// failedResults counts the failed items of the last apply_changes answer.
func failedResults(req llm.Request) int {
	n := 0
	for _, m := range ToolResults(req) {
		var res struct {
			Results []struct {
				Error string `json:"error"`
			} `json:"results"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal([]byte(m.Text), &res)
		if res.Error != "" {
			n++
		}
		for _, r := range res.Results {
			if r.Error != "" {
				n++
			}
		}
	}
	return n
}

// demoNightly answers step 7 with one batch.
func demoNightly(req llm.Request) *llm.Result {
	if Stage(req) == 0 {
		items := todo(reportPlan(readView(Prompt(req))))
		if len(items) == 0 {
			return &llm.Result{Text: "The nightly report is already there."}
		}
		return &llm.Result{Text: "Building the nightly report in one batch.", ToolCalls: []llm.ToolCall{batch("n1", items)}}
	}
	if n := failedResults(req); n > 0 {
		return &llm.Result{Text: fmt.Sprintf("Built most of the nightly report; %d parts were refused.", n)}
	}
	return &llm.Result{Text: "Added **nightly-report**: a `0 2 * * *` schedule (UTC), a step that passes the scheduled time, " +
		"a Go step that counts yesterday's orders, and a step that emails the report through **mail**.\n" +
		"- Edges: the data-api edge reads `orders`; the outbound edge sends the email.\n" +
		"- The draft captures the email instead of sending it."}
}

// demoTurnLimit acts like a model that makes one call per turn and never
// gets to the flow edges: it adds the blocks and the edges that allow calls,
// then keeps writing notes until the loop's turn limit stops it.
func demoTurnLimit(req llm.Request) *llm.Result {
	var steps []item
	for _, it := range todo(reportPlan(readView(Prompt(req)))) {
		if !it.flow {
			steps = append(steps, it)
		}
	}
	s := Stage(req)
	if s < len(steps) {
		return &llm.Result{ToolCalls: []llm.ToolCall{steps[s].call(fmt.Sprintf("t%d", s+1))}}
	}
	return &llm.Result{ToolCalls: []llm.ToolCall{Call(fmt.Sprintf("t%d", s+1), "add_note", map[string]any{
		"block": "nightly-report", "body": fmt.Sprintf("Still checking the plan (turn %d).", s+1),
		"rationale": "This scripted run never finishes, to show the turn limit."})}}
}

// demoContinue finishes the earlier request of the session, when the
// prompt names one this script knows.
func demoContinue(req llm.Request) *llm.Result {
	msg := Prompt(req)
	i := strings.Index(msg, "Earlier request in this session")
	if i < 0 {
		return &llm.Result{Text: "There is no unfinished request to continue."}
	}
	earlier := msg[i:]
	if !(ContainsFold(earlier, "turn limit") || ContainsFold(earlier, "report") || ContainsFold(earlier, "every night")) {
		return &llm.Result{Text: "This is the fake model: it can only continue the nightly report."}
	}
	if Stage(req) == 0 {
		items := todo(reportPlan(readView(msg)))
		if len(items) == 0 {
			return &llm.Result{Text: "Nothing was missing: the earlier request is complete."}
		}
		return &llm.Result{Text: "Adding what the earlier request did not get to.", ToolCalls: []llm.ToolCall{batch("c1", items)}}
	}
	return &llm.Result{Text: "Finished the nightly report: the steps are now connected from the schedule to the email."}
}

// demoStore answers steps 3 and 5: a data block with customers and orders.
// When one exists, it puts back the tables as this script wrote them, which
// is a proposal for any part a person changed since.
func demoStore(req llm.Request) *llm.Result {
	if Stage(req) > 0 {
		last := ToolResults(req)
		if len(last) > 0 && strings.Contains(last[0].Text, `"proposal":true`) {
			return &llm.Result{Text: "You changed the tables yourself, so I left them alone. The change is waiting as a proposal."}
		}
		return &llm.Result{Text: "Stored **customers** and **orders** in the `store` data block."}
	}
	v := readView(Prompt(req))
	n, ok := v.firstTop("data")
	if !ok {
		return &llm.Result{Text: "Adding a data block for customers and orders.", ToolCalls: []llm.ToolCall{addStore().call("s1")}}
	}
	if sameTables(n.Config, StoreTables) {
		return &llm.Result{Text: "The store already holds customers and orders."}
	}
	return &llm.Result{ToolCalls: []llm.ToolCall{Call("s1", "configure_block", map[string]any{
		"block": n.Slug, "rationale": "Customers and orders, as the request asks.",
		"patch": json.RawMessage(`{"tables":` + StoreTables + `}`)})}}
}

// sameTables compares the table and column names and IDs of a data block's
// config with tables.
func sameTables(config json.RawMessage, tables string) bool {
	type shape struct {
		Tables []struct {
			ID, Name string
			Columns  []struct{ ID, Name string }
		}
	}
	var a, b shape
	if json.Unmarshal(config, &a) != nil || json.Unmarshal([]byte(`{"tables":`+tables+`}`), &b) != nil {
		return false
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

// demoRefused makes four calls of which two fail (a slug clash and a port
// that does not exist), then claims success, as a real model can.
func demoRefused(req llm.Request) *llm.Result {
	if Stage(req) > 0 {
		return &llm.Result{Text: "Added the accounts block and connected it."}
	}
	return &llm.Result{ToolCalls: []llm.ToolCall{
		Call("r1", "add_block", map[string]any{"kind": "users", "slug": "accounts", "displayName": "Accounts", "intent": "People sign in with email and password.", "rationale": "People sign in."}),
		Call("r2", "add_block", map[string]any{"kind": "users", "slug": "accounts", "rationale": "People sign in (again)."}),
		Call("r3", "connect", map[string]any{"from": "accounts", "fromPort": "nope", "to": "accounts", "toPort": "identity", "rationale": "A port that does not exist."}),
		Call("r4", "add_note", map[string]any{"block": "accounts", "body": "Sign-in is email and password.", "rationale": "Record the choice."}),
	}}
}
