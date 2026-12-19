package starter

import (
	"html"
	"strconv"

	"github.com/lawzava/schematic/ui/form"
)

// Waitlist creates an ordinary HTTP logic block and private signups table.
func Waitlist(session, key string, revision int64, heading string, newID func() string) ([]byte, error) {
	heading, err := plainText(heading, "heading")
	if err != nil {
		return nil, err
	}
	g := graph{newID: newID}
	logic := g.node("", "logic", "waitlist", "Waitlist", "Collect an email address for each signup.", obj{})
	data := g.node("", "data", "responses", "Responses", "Keep signup addresses private.", obj{
		"tables": []obj{{
			"id": newID(), "name": "signups",
			"columns": []obj{
				{"id": newID(), "name": "id", "type": "integer", "primary": true},
				{"id": newID(), "name": "email", "type": "text"},
			},
			"access": obj{"read": "logic-only", "write": "logic-only"},
		}},
	})
	g.connect(logic, "data-api", data, "data-api", obj{"mode": "write", "tables": []string{"signups"}})
	trigger := func(method, slug string) string {
		return g.node(logic, "trigger.http", slug, method+" /join", "", obj{"method": method, "path": "/join"})
	}
	step := func(prev, port, kind, slug, name string, config obj) string {
		id := g.node(logic, kind, slug, name, "", config)
		g.connect(id, "in", prev, port, obj{})
		return id
	}
	page := func(prev, port, slug, name string, status int, body string) {
		step(prev, port, "step.respond", slug, name, obj{
			"status": status, "headers": obj{"Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store"}, "body": body,
		})
	}
	get := trigger("GET", "join")
	joined := step(get, "out", "step.condition", "joined", "After signup?", obj{"expression": `trigger.query.joined == "1"`})
	page(joined, "false", "page", "Show form", 200, waitlistPage(heading))
	page(joined, "true", "thanks", "Thank visitor", 200, waitlistStart+`Thanks for joining!</h1></main></body></html>`)
	post := trigger("POST", "signup")
	valid := step(post, "out", "step.condition", "valid", "Check email", obj{"expression": validEmail})
	page(valid, "false", "retry", "Ask to retry", 400, waitlistStart+`Check your email address</h1><a href="join">Try again</a></main></body></html>`)
	save := step(valid, "true", "step.call", "save", "Save signup", obj{
		"target": "responses", "action": "create", "table": "signups", "input": obj{"values": obj{"email": "=trigger.form.email"}},
	})
	step(save, "out", "step.respond", "redirect", "Return to waitlist", obj{
		"status": 303, "headers": obj{"Location": "join?joined=1"}, "body": "",
	})
	return form.BuildChange(session, key, revision, g.ops...)
}

// A single ASCII mailbox, with dot-separated local atoms and DNS labels.
const atom = "[a-zA-Z0-9!#$%&'*+/=?^_`{|}~-]+"
const domainLabel = `[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?`
const mailbox = `^` + atom + `(?:\.` + atom + `)*@(?:` + domainLabel + `\.)+[A-Za-z]{2,63}$`

var validEmail = `trigger.form != nil && len(trigger.form) == 1 && trigger.form.email != nil && len(trigger.form.email) <= 254 && trigger.form.email matches "^.{1,64}@" && trigger.form.email matches ` + strconv.Quote(mailbox)

func waitlistPage(heading string) string {
	return waitlistStart + html.EscapeString(heading) + `</h1>
<form method="post" action="join">
<label for="email">Email address</label>
<input id="email" name="email" type="email" autocomplete="email" maxlength="254" required>
<button type="submit">Join the waitlist</button>
</form></main></body></html>`
}

const waitlistStart = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<link rel="icon" href="data:,">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Waitlist</title>
<style>
body{margin:0;background:#faf7ee;color:#192f2b;font:1rem system-ui,sans-serif}
main{width:min(88%,34rem);margin:clamp(2rem,12vh,8rem) auto;border-top:4px solid}
p{font-size:.8rem;letter-spacing:.14em;text-transform:uppercase}
h1{font:normal clamp(2rem,7vw,3.5rem)/1.12 Georgia,serif;overflow-wrap:anywhere;text-wrap:balance;margin:1.2em 0}
input,button{box-sizing:border-box;width:100%;padding:1rem;border:2px solid #192f2b;border-radius:.5rem;font:inherit}
input{margin:.5rem 0 1rem}
button{background:#192f2b;color:#faf7ee;font-weight:bold;cursor:pointer}
button:hover{background:#285c50}
:focus-visible{outline:3px solid #ab4317;outline-offset:4px}
</style></head><body><main><p>Waitlist</p><h1>`
