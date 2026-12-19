package fake

import (
	"encoding/json"
	"strings"

	"github.com/lawzava/schematic/llm"
)

// Demo is the script behind the server's -fake-llm flag, so the prompt bar,
// the rationale display and the proposal flow can be tried and screenshotted
// without an account, following docs/tester-guide.md:
//
//   - "store customers and orders" (steps 3 and 5): a data block "store" with
//     customers and orders tables. Asked again, it puts those tables back,
//     which is a proposal when a person changed them; "change it back" does
//     the same.
//   - "every night at 02:00 UTC, build a report ..." (step 7): the whole
//     nightly report in one apply_changes call.
//   - "customers, orders, nightly report": the older story, a data block, a
//     logic block with a schedule trigger, and the edge between them.
//   - "fail fast": retries and timeout of the first logic block. When a person
//     set those fields, the change comes back as a proposal.
//   - "sign in": a users block.
//   - "demo: refused calls": two of four calls fail, the text claims success.
//   - "demo: turn limit": one call per turn until the turn limit stops it,
//     with the report's flow edges missing; "continue" then finishes it.
//   - "demo: add a column": a status column on the orders table (or the
//     first table) of the first data block, sending the tables as they are
//     now, the way a real model does. After a person renamed a column it is
//     still applied: provenance is per column field (M3).
//
// It reads the blocks from the model JSON in the first user message, the way
// a real model would.
func Demo(req llm.Request) (*llm.Result, error) {
	prompt := requestText(req)
	var res *llm.Result
	switch {
	case ContainsFold(prompt, "demo: turn limit"):
		res = demoTurnLimit(req)
	case ContainsFold(prompt, "demo: refused"):
		res = demoRefused(req)
	case ContainsFold(prompt, "demo: add a column"):
		res = demoAddColumn(req)
	case strings.EqualFold(strings.Trim(strings.TrimSpace(prompt), ".!"), "continue"):
		res = demoContinue(req)
	case ContainsFold(prompt, "customers") && ContainsFold(prompt, "orders") && ContainsFold(prompt, "report"):
		res = demoReport(req)
	case ContainsFold(prompt, "every night") || ContainsFold(prompt, "report"):
		res = demoNightly(req)
	case ContainsFold(prompt, "customers") && ContainsFold(prompt, "orders"), ContainsFold(prompt, "change it back"):
		res = demoStore(req)
	case ContainsFold(prompt, "fail fast"):
		res = demoFailFast(req)
	case ContainsFold(prompt, "sign in") || ContainsFold(prompt, "sign-in"):
		if Stage(req) == 0 {
			res = &llm.Result{Text: "Adding sign-in.", ToolCalls: []llm.ToolCall{Call("u1", "add_block", map[string]any{
				"kind": "users", "slug": "users", "displayName": "Users", "intent": "People sign in with email and password.",
				"rationale": "The request asks for sign-in, which the users block provides."})}}
		} else {
			res = &llm.Result{Text: "Added a users block with email and password sign-in."}
		}
	default:
		res = &llm.Result{Text: "This is the fake model. Try: store customers and orders; every night at 02:00 UTC, build a report of yesterday's orders in Go and email it; " +
			"change it back; fail fast; sign in; demo: add a column; demo: refused calls; demo: turn limit, then continue."}
	}
	res.Usage = Usage(req, res)
	return res, nil
}

func requestText(req llm.Request) string {
	m := Prompt(req)
	if i := strings.LastIndex(m, "\nRequest: "); i >= 0 {
		return m[i+len("\nRequest: "):]
	}
	return m
}

func demoReport(req llm.Request) *llm.Result {
	switch Stage(req) {
	case 0:
		return &llm.Result{Text: "Adding storage for customers and orders, and a job for the report.", ToolCalls: []llm.ToolCall{
			Call("d1", "add_block", map[string]any{
				"kind": "data", "slug": "data", "displayName": "Data",
				"intent":    "Stores customers and their orders.",
				"rationale": "Customers and orders are the data the report reads.",
				"config": json.RawMessage(`{"tables":[` +
					`{"id":"t-customers","name":"customers","columns":[{"id":"c-customers-id","name":"id","type":"text","primary":true},{"id":"c-customers-email","name":"email","type":"text","unique":true}]},` +
					`{"id":"t-orders","name":"orders","columns":[{"id":"c-orders-id","name":"id","type":"text","primary":true},{"id":"c-orders-customer","name":"customer_id","type":"text","ref":"customers.id"},{"id":"c-orders-amount","name":"amount_cents","type":"integer"}]}]}`),
			}),
			Call("d2", "add_block", map[string]any{
				"kind": "logic", "slug": "nightly-report", "displayName": "Nightly report",
				"intent":    "Builds the nightly sales report from orders.",
				"rationale": "A report that runs on a schedule is backend logic.",
			}),
		}}
	case 1:
		return &llm.Result{ToolCalls: []llm.ToolCall{
			Call("d3", "add_block", map[string]any{
				"kind": "trigger.schedule", "slug": "every-night", "parent": "nightly-report",
				"rationale": "Run the report at 02:00 UTC, when traffic is low.",
				"config":    json.RawMessage(`{"cron":"0 2 * * *","timezone":"UTC"}`),
			}),
			Call("d4", "connect", map[string]any{
				"from": "nightly-report", "fromPort": "data-api", "to": "data", "toPort": "data-api",
				"rationale": "The report needs to read orders; an edge is the permission.",
				"config":    json.RawMessage(`{"tables":["orders","customers"],"mode":"read"}`),
			}),
		}}
	}
	return &llm.Result{Text: "Added a data block with customers and orders, a nightly report with a 02:00 schedule, and the read edge between them."}
}

// demoAddColumn adds a status column to a table of the first data block.
func demoAddColumn(req llm.Request) *llm.Result {
	if Stage(req) > 0 {
		last := ToolResults(req)
		if len(last) > 0 && strings.Contains(last[0].Text, `"proposal":true`) {
			return &llm.Result{Text: "That table holds your own changes, so the column is waiting as a proposal."}
		}
		return &llm.Result{Text: "Added a **status** column."}
	}
	n, ok := readView(Prompt(req)).firstTop("data")
	if !ok {
		return &llm.Result{Text: "There is no data block yet. Try: store customers and orders."}
	}
	var cfg struct {
		Tables []map[string]json.RawMessage `json:"tables"`
	}
	if json.Unmarshal(n.Config, &cfg) != nil || len(cfg.Tables) == 0 {
		return &llm.Result{Text: "The data block has no table to add a column to."}
	}
	pick := 0
	for i, t := range cfg.Tables {
		if string(t["name"]) == `"orders"` {
			pick = i
		}
	}
	t := cfg.Tables[pick]
	var cols []json.RawMessage
	_ = json.Unmarshal(t["columns"], &cols)
	var tableID string
	_ = json.Unmarshal(t["id"], &tableID)
	for _, c := range cols {
		if strings.Contains(string(c), `"name":"status"`) {
			return &llm.Result{Text: "That table already has a status column."}
		}
	}
	cols = append(cols, json.RawMessage(`{"id":"c-`+strings.TrimPrefix(tableID, "t-")+`-status","name":"status","type":"text"}`))
	t["columns"], _ = json.Marshal(cols)
	tables, _ := json.Marshal(cfg.Tables)
	return &llm.Result{ToolCalls: []llm.ToolCall{Call("c1", "configure_block", map[string]any{
		"block": n.Slug, "rationale": "Orders need a status to follow delivery.",
		"patch": json.RawMessage(`{"tables":` + string(tables) + `}`)})}}
}

func demoFailFast(req llm.Request) *llm.Result {
	if Stage(req) > 0 {
		last := ToolResults(req)
		if len(last) > 0 && strings.Contains(last[0].Text, `"proposal":true`) {
			return &llm.Result{Text: "Those fields are yours, so I left them alone. The change is waiting as a proposal."}
		}
		return &llm.Result{Text: "Set one retry and a 10 second timeout."}
	}
	slug := firstLogicSlug(Prompt(req))
	if slug == "" {
		return &llm.Result{Text: "There is no logic block to change yet."}
	}
	return &llm.Result{ToolCalls: []llm.ToolCall{Call("f1", "configure_block", map[string]any{
		"block": slug, "rationale": "Fail fast: one retry and a short timeout keep a broken job from piling up.",
		"patch": json.RawMessage(`{"retries":1,"timeoutSeconds":10}`),
	})}}
}

// firstLogicSlug finds the first logic block in the "outline" of the model
// JSON that the first user message carries.
func firstLogicSlug(message string) string {
	start := strings.Index(message, "{")
	end := strings.Index(message, "\n\nSelection:")
	if start < 0 || end < start {
		return ""
	}
	var ctx struct {
		Outline []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
			Slug string `json:"slug"`
		} `json:"outline"`
	}
	if json.Unmarshal([]byte(message[start:end]), &ctx) != nil {
		return ""
	}
	for _, n := range ctx.Outline {
		if n.Kind == "logic" {
			return n.ID
		}
	}
	return ""
}
