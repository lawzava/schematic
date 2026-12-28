package main

import (
	"github.com/lawzava/schematic/ui/form"
)

type config = map[string]any

// journal returns the ordinary editor operations that draw the app: a logic
// block with one page and one form handler, and a private table.
func journal(newID func() string) []form.Op {
	var ops []form.Op
	node := func(parent, kind, slug, name, intent string, cfg config) string {
		id := newID()
		ops = append(ops, form.Op{Type: "node.add", Args: config{
			"id": id, "parent": parent, "kind": kind, "slug": slug, "displayName": name, "config": cfg,
		}})
		if intent != "" {
			ops = append(ops, form.SetIntent(id, intent))
		}
		return id
	}
	connect := func(from, fromPort, to, toPort string, cfg config) {
		ops = append(ops, form.Op{Type: "edge.connect", Args: config{
			"id": newID(), "from": from, "fromPort": fromPort, "to": to, "toPort": toPort, "config": cfg,
		}})
	}

	logic := node("", "logic", "deploys", "Deployments", "Log each deployment and show the latest ones. This records what happened. It deploys nothing.", config{})
	column := func(name, kind string, primary bool) config {
		return config{"id": newID(), "name": name, "type": kind, "primary": primary}
	}
	data := node("", "data", "journal", "Journal", "Keep deployment history private to the page logic.", config{
		"tables": []config{{
			"id": newID(), "name": "deployments",
			"columns": []config{
				column("id", "integer", true), column("service", "text", false), column("version", "text", false),
				column("outcome", "text", false), column("deployed_on", "text", false),
			},
			"access": config{"read": "logic-only", "write": "logic-only"},
		}},
	})
	connect(logic, "data-api", data, "data-api", config{"mode": "readwrite", "tables": []string{"deployments"}})

	trigger := func(method, slug string) string {
		return node(logic, "trigger.http", slug, method+" /log", "", config{"method": method, "path": "/log"})
	}
	step := func(prev, port, kind, slug, name string, cfg config) string {
		id := node(logic, kind, slug, name, "", cfg)
		connect(id, "in", prev, port, config{})
		return id
	}
	call := func(action string, input config) config {
		return config{"target": "journal", "action": action, "table": "deployments", "input": input}
	}
	html := config{"Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store"}

	prev := step(trigger("GET", "open"), "out", "step.call", "total", "Count all", call("count", config{}))
	for _, c := range []struct{ slug, outcome string }{{"succeeded", "succeeded"}, {"failed", "failed"}, {"rolledback", "rolled back"}} {
		prev = step(prev, "out", "step.call", c.slug, "Count "+c.outcome, call("count", config{"where": config{"outcome": c.outcome}}))
	}
	// Lists run oldest first. IDs count up from 1 and the app deletes nothing,
	// so skipping all but 20 IDs reaches the newest entries.
	prev = step(prev, "out", "step.call", "recent", "Read latest", call("list", config{"after": `=max(steps["total"].count - 20, 0)`, "limit": 500}))
	// The inspector shows map fields as plain text, so the markup that people
	// are likely to change lives here and not in the JSON-encoded page body.
	prev = step(prev, "out", "step.map", "history", "Write page parts", config{"fields": config{
		"rows": historyRows, "columns": "'<th>Date</th><th>Service</th><th>Version</th><th>Outcome</th>'", "extra": "''",
	}})
	step(prev, "out", "step.respond", "page", "Show journal", config{"headers": html, "body": page})

	valid := step(trigger("POST", "submit"), "out", "step.condition", "valid", "Check entry", config{"expression": validEntry})
	step(valid, "false", "step.respond", "retry", "Ask to retry", config{"status": 400, "headers": html, "body": retryPage})
	save := step(valid, "true", "step.call", "save", "Save entry", call("create", config{"values": config{
		"service": "=trim(trigger.form.service)", "version": "=trim(trigger.form.version)",
		"outcome": "=trigger.form.outcome", "deployed_on": "=trigger.form.deployed_on",
	}}))
	step(save, "out", "step.respond", "done", "Return to journal", config{"status": 303, "headers": config{"Location": "log"}, "body": ""})
	return ops
}

// Text is 1 to 80 characters on one line and starts with a visible one. The
// form asks for the same, but a request need not come from the form. The first
// date pattern has the days of each month, the second 29 February in leap years.
const validEntry = `trigger.form != nil` +
	` && all(["service", "version", "outcome", "deployed_on"], trigger.form[#] != nil)` +
	` && trigger.form.service matches "^[^\\pC\\pZ][^\\pC]{0,79}$"` +
	` && trigger.form.version matches "^[^\\pC\\pZ][^\\pC]{0,79}$"` +
	` && trigger.form.outcome in ["succeeded", "failed", "rolled back"]` +
	` && (trigger.form.deployed_on matches "^[0-9]{4}-((0[13578]|1[02])-(0[1-9]|[12][0-9]|3[01])|(0[469]|11)-(0[1-9]|[12][0-9]|30)|02-(0[1-9]|1[0-9]|2[0-8]))$"` +
	` || trigger.form.deployed_on matches "^([0-9]{2}(0[48]|[2468][048]|[13579][26])|([02468][048]|[13579][26])00)-02-29$")`

// Every stored value is escaped here, the only place that writes one as HTML.
const historyRows = `len(steps.recent.rows) == 0` +
	` ? '<tr><td colspan="4">No deployments logged yet. Add the first one above.</td></tr>'` +
	` : join(map(take(reverse(steps.recent.rows), 20), "<tr>" + join(map([.deployed_on, .service, .version, .outcome],` +
	` "<td>" + replace(replace(replace(string(# ?? ""), "&", "&amp;"), "<", "&lt;"), ">", "&gt;") + "</td>"), "") + "</tr>"), "")`

const page = "=`" + pageStart + `<h1>What did you ship?</h1>
<form method="post" action="log">
<label for="service">Service</label>
<input id="service" name="service" maxlength="80" autocomplete="off" required>
<label for="version">Version</label>
<input id="version" name="version" maxlength="80" autocomplete="off" required>
<label for="outcome">Outcome</label>
<select id="outcome" name="outcome" required>
<option value="">Choose one</option>
<option>succeeded</option>
<option>failed</option>
<option>rolled back</option>
</select>
<label for="deployed_on">Deployed on</label>
<input id="deployed_on" name="deployed_on" type="date" required>
` + "` + steps.history.extra + `" + `<button type="submit">Log deployment</button>
</form>
<h2>Totals</h2>
<dl><div><dt>Total</dt><dd>` + "` + string(steps.total.count) + `" + `</dd></div>
<div><dt>Succeeded</dt><dd>` + "` + string(steps.succeeded.count) + `" + `</dd></div>
<div><dt>Failed</dt><dd>` + "` + string(steps.failed.count) + `" + `</dd></div>
<div><dt>Rolled back</dt><dd>` + "` + string(steps.rolledback.count) + `" + `</dd></div></dl>
<h2 id="latest">Latest 20</h2>
<div class="scroll" role="region" aria-labelledby="latest" tabindex="0"><table>
<thead><tr>` + "` + steps.history.columns + `" + `</tr></thead>
<tbody>` + "` + steps.history.rows + `" + `</tbody></table></div></main></body></html>` + "`"

const retryPage = pageStart + `<h1>Check this entry</h1>
<p>Nothing was saved. Enter a service and version of 1 to 80 characters, an outcome and a date.
Remove any spaces at the start of the service or version.
Use your browser's Back button to keep what you typed.</p>
<a href="log">Start again</a></main></body></html>`

// The paper look of the poll and waitlist starters.
const pageStart = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<link rel="icon" href="data:,">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Deployment journal</title>
<style>
body{margin:0;background:#faf7ee;color:#192f2b;font:1rem/1.5 system-ui,sans-serif}
main{width:min(88%,42rem);margin:clamp(2rem,8vh,5rem) auto;border-top:4px solid}
.kicker,h2{font-size:.8rem;letter-spacing:.14em;text-transform:uppercase}
h1{font:normal clamp(2rem,7vw,3.5rem)/1.12 Georgia,serif;text-wrap:balance;margin:.8em 0}
h2{border-top:1px solid;padding-top:1.5rem;margin-top:3rem}
label{font-weight:bold}
input,select,button{box-sizing:border-box;width:100%;min-height:3.5rem;padding:.75rem 1rem;border:2px solid #192f2b;border-radius:.5rem;font:inherit}
input,select{margin:.5rem 0 1.25rem;background:#fff;color:inherit}
button{background:#192f2b;color:#faf7ee;font-weight:bold;cursor:pointer}
button:hover{background:#285c50}
:focus-visible{outline:3px solid #ab4317;outline-offset:4px}
dl{display:grid;grid-template-columns:repeat(auto-fit,minmax(8rem,1fr));gap:0 1.5rem}
dl div{border-bottom:1px solid;padding:.5rem 0}
dd{margin:0;font:2rem Georgia,serif}
.scroll{overflow-x:auto}
table{width:100%;border-collapse:collapse}
th,td{padding:.75rem 1rem .75rem 0;border-bottom:1px solid;text-align:left;vertical-align:top}
td{min-width:6rem;overflow-wrap:anywhere}
</style></head><body><main><p class="kicker">Deployment journal</p>
`
