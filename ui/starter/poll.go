// Package starter builds ordinary editor changes for ready-to-run services.
package starter

import (
	"errors"
	"html"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lawzava/schematic/ui/form"
)

// Poll builds a single user change. The store places the two blocks in the
// first free grid cells, just as it does for other changes without layout.
func Poll(session, key string, revision int64, question string, newID func() string) ([]byte, error) {
	question, err := plainText(question, "question")
	if err != nil {
		return nil, err
	}
	g := graph{newID: newID}
	buildPoll(&g, question)
	return form.BuildChange(session, key, revision, g.ops...)
}

func plainText(text, label string) (string, error) {
	if !utf8.ValidString(text) || strings.IndexFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return "", errors.New("Use one line of plain text for the " + label + ".")
	}
	text = strings.TrimSpace(text)
	if text == "" || utf8.RuneCountInString(text) > 120 {
		return "", errors.New("Enter a " + label + " of 1 to 120 characters.")
	}
	return text, nil
}

type obj = map[string]any
type graph struct {
	newID func() string
	ops   []form.Op
}

func (g *graph) node(parent, kind, slug, name, intent string, config obj) string {
	id := g.newID()
	g.ops = append(g.ops, form.Op{Type: "node.add", Args: obj{
		"id": id, "parent": parent, "kind": kind, "slug": slug,
		"displayName": name, "config": config,
	}})
	if intent != "" {
		g.ops = append(g.ops, form.SetIntent(id, intent))
	}
	return id
}

func (g *graph) connect(from, fromPort, to, toPort string, config obj) {
	g.ops = append(g.ops, form.Op{Type: "edge.connect", Args: obj{
		"id": g.newID(), "from": from, "fromPort": fromPort, "to": to, "toPort": toPort, "config": config,
	}})
}

func buildPoll(g *graph, question string) {
	node, connect, newID := g.node, g.connect, g.newID
	poll := node("", "logic", "poll", "Poll", "Show the question and tally. Record one ballot per vote.", obj{})
	votes := node("", "data", "votes", "Votes", "Keep each ballot private to the poll logic.", obj{
		"tables": []obj{{
			"id": newID(), "name": "ballots",
			"columns": []obj{
				{"id": newID(), "name": "id", "type": "integer", "primary": true},
				{"id": newID(), "name": "choice", "type": "text"},
			},
			"access": obj{"read": "logic-only", "write": "logic-only"},
		}},
	})
	connect(poll, "data-api", votes, "data-api", obj{"mode": "readwrite", "tables": []string{"ballots"}})

	trigger := func(method, slug string) string {
		return node(poll, "trigger.http", slug, method+" /"+slug, "", obj{"method": method, "path": "/" + slug})
	}
	step := func(prev, kind, slug, name string, config obj) string {
		id := node(poll, kind, slug, name, "", config)
		connect(id, "in", prev, "out", obj{})
		return id
	}
	call := func(action, field, choice string) obj {
		return obj{"target": "votes", "action": action, "table": "ballots", "input": obj{field: obj{"choice": choice}}}
	}
	get := trigger("GET", "vote")
	yes := step(get, "step.call", "yescount", "Count Yes", call("count", "where", "yes"))
	no := step(yes, "step.call", "nocount", "Count No", call("count", "where", "no"))
	step(no, "step.respond", "page", "Show poll", obj{
		"headers": obj{"Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store"},
		"body":    pollPage(question),
	})
	for _, choice := range []string{"yes", "no"} {
		post := trigger("POST", choice)
		save := step(post, "step.call", "save"+choice, "Record "+choice, call("create", "values", choice))
		step(save, "step.respond", "after"+choice, "Return to poll", obj{"status": 303, "headers": obj{"Location": "vote"}, "body": ""})
	}
}

func pollPage(question string) string {
	// Escape for the HTML text node, then quote each literal for the expression
	// parser. Only the two counts are evaluated when the page is requested.
	return "=" + strconv.Quote(pageStart+html.EscapeString(question)+buttons) +
		` + string(steps["yescount"].count) + ` + strconv.Quote(`</dd></div><div><dt>No</dt><dd>`) +
		` + string(steps["nocount"].count) + ` + strconv.Quote(`</dd></div></dl></main></body></html>`)
}

const pageStart = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<link rel="icon" href="data:,">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Quick poll</title>
<style>
body{margin:0;background:#faf7ee;color:#192f2b;font:1rem system-ui,sans-serif}
main{width:min(88%,34rem);margin:clamp(2rem,12vh,8rem) auto;border-top:4px solid}
p,h2{font-size:.8rem;letter-spacing:.14em;text-transform:uppercase}
h1{font:normal clamp(2rem,7vw,3.5rem)/1.12 Georgia,serif;overflow-wrap:anywhere;text-wrap:balance;margin:1.2em 0}
section,dl{display:grid;grid-template-columns:1fr 1fr;gap:1rem}
button{width:100%;padding:1.2rem 0;border:2px solid #192f2b;border-radius:.5rem;background:#192f2b;color:#faf7ee;font:bold 1.25rem system-ui;cursor:pointer}
button:hover{background:#285c50}
button:focus-visible{outline:3px solid #ab4317;outline-offset:4px}
h2{border-top:1px solid;padding-top:1.5rem;margin-top:3rem}
dl div{display:flex;align-items:baseline;justify-content:space-between;border-bottom:1px solid;padding:.75rem 0}
dd{margin:0;font:2rem Georgia,serif}
</style></head><body><main><p>Quick poll</p><h1>`

const buttons = `</h1>
<section aria-label="Cast your vote">
<form method="post" action="yes"><button>Yes</button></form>
<form method="post" action="no"><button>No</button></form>
</section>
<h2>Current votes</h2><dl><div><dt>Yes</dt><dd>`
