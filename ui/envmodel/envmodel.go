// Package envmodel is the model of the Environment panel (M4.6): the values
// and secrets of the draft environment, as the API lists them. It parses the
// API's answers, builds the paths and bodies of the panel's requests and
// words what a row says. It has no browser or network dependency, so go test
// covers it.
//
// A secret is write-only: the API never returns one, and nothing in this
// package could show one. A row shows at most the hint the server sends (the
// last four characters of a long secret).
package envmodel

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Env is the environment the panel edits.
const Env = "draft"

// MaxName is the longest name the server accepts.
const MaxName = 64

var nameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

// Entry is one value as the API lists it.
type Entry struct {
	Name   string `json:"name"`
	Secret bool   `json:"secret"`
	Set    bool   `json:"set"`
	Value  string `json:"value"`
	Hint   string `json:"hint"`
}

// ParseList reads the answer of the list endpoint.
func ParseList(body []byte) ([]Entry, error) {
	var v struct {
		Values []Entry `json:"values"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, fmt.Errorf("unreadable environment values: %w", err)
	}
	for _, e := range v.Values {
		if !nameRE.MatchString(e.Name) {
			return nil, fmt.Errorf("the server listed a value with an unusable name")
		}
	}
	return v.Values, nil
}

// Names lists the names, in the order the API gave them, for the credential
// pickers of the inspector.
func Names(list []Entry) []string {
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.Name
	}
	return out
}

// Line is what a row says under its name: the kind and the state.
func Line(e Entry) string {
	if e.Secret {
		if e.Hint != "" {
			return "Secret · set · " + e.Hint
		}
		return "Secret · set"
	}
	v := e.Value
	if r := []rune(v); len(r) > 60 {
		v = string(r[:60]) + "…"
	}
	if v == "" {
		return "Value · empty"
	}
	return "Value · " + v
}

func base(project, env string) string {
	return "/api/projects/" + url.PathEscape(project) + "/environments/" + env + "/values"
}

// ListPath is the URL of the list.
func ListPath(project string) string { return base(project, Env) }

// ListPathFor is ListPath for an environment (draft or prod).
func ListPathFor(project, env string) string { return base(project, env) }

// ValuePath is the URL of one value.
func ValuePath(project, name string) string { return ValuePathFor(project, Env, name) }

// ValuePathFor is ValuePath for an environment (draft or prod).
func ValuePathFor(project, env, name string) string {
	return base(project, env) + "/" + url.PathEscape(name)
}

type actor struct {
	Type    string `json:"type"`
	Session string `json:"session"`
}

// DeleteBody is the body that removes a value: the writes carry the user
// actor of this tab, like a change does.
func DeleteBody(session string) []byte {
	b, _ := json.Marshal(struct {
		Actor actor `json:"actor"`
	}{actor{"user", session}})
	return b
}

// SetBody is the body that sets a value or a secret.
func SetBody(session, value string, secret bool) []byte {
	b, _ := json.Marshal(struct {
		Actor  actor  `json:"actor"`
		Value  string `json:"value"`
		Secret bool   `json:"secret"`
	}{actor{"user", session}, value, secret})
	return b
}

// Request is a write, fully built: the method, the URL and the body.
type Request struct{ Method, URL, Body string }

// SetRequest builds the write of a value or secret. Build it when the button
// is pressed: it carries its own environment, project, name and value, so
// nothing the panel changes afterwards can redirect it.
func SetRequest(project, env, name, session, value string, secret bool) Request {
	return Request{"PUT", ValuePathFor(project, env, name), string(SetBody(session, value, secret))}
}

// DeleteRequest builds the removal of a value, like SetRequest.
func DeleteRequest(project, env, name, session string) Request {
	return Request{"DELETE", ValuePathFor(project, env, name), string(DeleteBody(session))}
}

// Validate checks a form before it is sent and returns what to tell the
// person, or "" if it can go. The server checks again.
func Validate(name, value string, secret bool) string {
	switch {
	case !nameRE.MatchString(name):
		return "A name starts with a letter and holds letters, digits and underscores (64 at most)."
	case secret && value == "":
		return "A secret cannot be empty."
	case len(value) > 8<<10:
		return "A value may be 8 KB at most."
	case strings.ContainsRune(value, 0):
		return "A value cannot hold a NUL character."
	}
	return ""
}

// ErrorMessage words a failed request without ever quoting a value.
func ErrorMessage(status int, body string) string {
	var a struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(body), &a) == nil && a.Error != "" {
		return a.Error
	}
	if status == 0 {
		return "Cannot reach the server. Try again."
	}
	return fmt.Sprintf("The server answered HTTP %d.", status)
}
