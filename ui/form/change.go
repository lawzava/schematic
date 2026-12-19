package form

import (
	"encoding/json"
	"errors"
	"regexp"
)

// Op is one operation of a change (block-catalog-and-model.md section 6.1).
type Op struct {
	Type string `json:"type"`
	Args any    `json:"args"`
}

type renameArgs struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	DisplayName string `json:"displayName,omitempty"`
}

type configureArgs struct {
	ID    string          `json:"id"`
	Patch json.RawMessage `json:"patch"`
}

type intentArgs struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type noteAddArgs struct {
	Node string `json:"node"`
	Body string `json:"body"`
}

type idArgs struct {
	ID string `json:"id"`
}

type resetArgs struct {
	Owner string `json:"owner"`
	Path  string `json:"path"`
}

func Rename(id, slug, displayName string) Op {
	return Op{"node.rename", renameArgs{id, slug, displayName}}
}
func Configure(id string, patch json.RawMessage) Op {
	return Op{"node.configure", configureArgs{id, patch}}
}
func SetIntent(id, text string) Op { return Op{"node.setIntent", intentArgs{id, text}} }
func NoteAdd(node, body string) Op { return Op{"note.add", noteAddArgs{node, body}} }
func NoteResolve(id string) Op     { return Op{"note.resolve", idArgs{id}} }
func FieldReset(owner, path string) Op {
	return Op{"field.reset", resetArgs{owner, path}}
}

type actor struct {
	Type    string `json:"type"`
	Session string `json:"session"`
}

type change struct {
	BaseRevision   int64  `json:"baseRevision"`
	IdempotencyKey string `json:"idempotencyKey"`
	Actor          actor  `json:"actor"`
	Ops            []Op   `json:"ops"`
}

// BuildChange builds the body of POST /api/projects/{p}/changes: the ops as
// one change from the user actor of this tab.
func BuildChange(session, key string, baseRevision int64, ops ...Op) ([]byte, error) {
	switch {
	case session == "":
		return nil, errors.New("a user change needs a session")
	case key == "":
		return nil, errors.New("a change needs an idempotency key")
	case len(ops) == 0:
		return nil, errors.New("a change needs an operation")
	}
	return json.Marshal(change{baseRevision, key, actor{"user", session}, ops})
}

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// SlugOK reports whether s is a valid slug.
func SlugOK(s string) bool { return slugRE.MatchString(s) }
