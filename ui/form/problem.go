package form

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/robfig/cron/v3"
)

// ScheduleProblem checks syntax only. reconcile/cron supplies the separate
// timezone before gocron calls ParseStandard. Blank still clears the field.
func ScheduleProblem(text string) string {
	if text != "" {
		if _, err := cron.ParseStandard("CRON_TZ=UTC " + text); err != nil {
			return "Use minute (0-59), hour (0-23), day, month and weekday. Example: 0 9 * * * runs daily at 09:00."
		}
	}
	return ""
}

// Problem is a failed write in words for the person who made it.
type Problem struct {
	Status  int
	Code    string
	Message string
}

// Stale reports that the value on screen is out of date: the edit lost to a
// newer change and the screen must show the server's value again.
func (p Problem) Stale() bool { return p.Code == "conflict" || p.Code == "proposal" }

// Unconfirmed reports a failure after the network retries ran out.
func (p Problem) Unconfirmed() bool { return p.Status == 0 || p.Status >= 500 }

// HoldDraft keeps only the last unconfirmed edit, never newer typing.
func (p Problem) HoldDraft(id, latest uint64, dirty bool) bool {
	return p.Unconfirmed() && id == latest && !dirty
}

// ParseProblem reads an error response of POST /changes. status 0 means the
// request never got an answer.
func ParseProblem(status int, body []byte) Problem {
	var w struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(body, &w)
	p := Problem{Status: status, Code: w.Code}
	switch {
	case status == 0:
		p.Message = "Save not confirmed. Reconnect to the network and check before trying again."
	case status >= 500:
		p.Message = fmt.Sprintf("Save not confirmed (status %d). Check the value before trying again.", status)
	case w.Code == "conflict":
		p.Message = "This changed after you opened it, so your edit was not saved. The latest value is shown; edit it again to replace it."
	case w.Code == "proposal":
		p.Message = "A person or agent pinned this value, so the change was not applied."
	case w.Code == "not_found":
		p.Message = "This block or note no longer exists."
	case w.Code == "invalid":
		p.Message = capitalize(Reason(w.Error))
	case w.Code == "duplicate":
		p.Message = "That value is already used by another block."
	case w.Code == "idempotency_mismatch":
		p.Message = "The server refused a repeated change."
	default:
		p.Message = fmt.Sprintf("The server could not save this (status %d).", status)
	}
	return p
}

// invalidPrefix is how the model package wraps a validation error; the server
// passes it through in the "error" field.
const invalidPrefix = "model: invalid: "

// Reason is a server error text in words for a person: everything up to the
// last internal "model: invalid: " prefix is dropped, so
// "model: invalid: operation 0 (node.rename): model: invalid: slug ..." reads
// "slug ...". Text without the prefix is only trimmed.
func Reason(msg string) string {
	msg = strings.TrimSpace(msg)
	if i := strings.LastIndex(msg, invalidPrefix); i >= 0 {
		msg = msg[i+len(invalidPrefix):]
	}
	lines := strings.Split(msg, "\n")
	for i, l := range lines {
		lines[i] = dropLocation(l)
	}
	return strings.Join(lines, "\n")
}

// dropLocation drops where a validation problem is, which the API gives for
// agents ("node <ID> /target: "): a person reads the message, which names
// the blocks by name.
func dropLocation(line string) string {
	for _, what := range []string{"node ", "edge "} {
		if rest, ok := strings.CutPrefix(line, what); ok {
			if id, after, found := strings.Cut(rest, " "); found && len(id) == 26 && strings.Trim(id, "0123456789ABCDEFGHJKMNPQRSTVWXYZ") == "" {
				line = after
			}
		}
	}
	if pointer, after, ok := strings.Cut(line, ": "); ok && strings.HasPrefix(pointer, "/") && strings.Trim(pointer, "/~._-0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
		line = after
	}
	return line
}

func capitalize(s string) string {
	if s == "" {
		return "The server rejected this value."
	}
	r := []rune(s)
	if r[0] >= 'a' && r[0] <= 'z' {
		r[0] -= 'a' - 'A'
	}
	return string(r)
}
