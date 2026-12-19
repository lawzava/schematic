// Package uploadmodel holds what the frontend inspector needs for a zip
// upload (issue #64): when to offer it, the source an upload sets, the
// server's answer and the words the control shows. It has no browser, Gio or
// network dependencies.
package uploadmodel

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/lawzava/schematic/ui/form"
)

const (
	// Kind is the block kind that takes uploads.
	Kind = "frontend"
	// SourcePath is the config path an upload sets.
	SourcePath = "/source"
	// The upload body is the raw zip, so the actor travels in headers; they
	// match api.HeaderActorType and api.HeaderActorSession.
	HeaderActorType    = "X-Actor-Type"
	HeaderActorSession = "X-Actor-Session"
	// Accept is the file input's filter.
	Accept = ".zip,application/zip,application/x-zip-compressed"
)

// URLSuffix follows /api/projects/{p}.
const URLSuffix = "/artifacts"

// source reads a frontend config's source: set is false when there is none,
// typ and upload are "" when it is not an object with them.
func source(config json.RawMessage) (set bool, typ, upload string) {
	var c struct {
		Source json.RawMessage `json:"source"`
	}
	if len(bytes.TrimSpace(config)) > 0 && json.Unmarshal(config, &c) != nil {
		return false, "", ""
	}
	if s := bytes.TrimSpace(c.Source); len(s) == 0 || string(s) == "null" {
		return false, "", ""
	}
	var src struct {
		Type   string `json:"type"`
		Upload string `json:"upload"`
	}
	_ = json.Unmarshal(c.Source, &src)
	return true, src.Type, src.Upload
}

// CurrentZip is the artifact ID a zip source names, or "".
func CurrentZip(config json.RawMessage) string {
	if _, typ, up := source(config); typ == "zip" && validID(up) {
		return up
	}
	return ""
}

// Status is the control's line at rest: what the source is now. The upload is
// offered for every source and replaces it.
func Status(config json.RawMessage) string {
	set, typ, _ := source(config)
	switch {
	case CurrentZip(config) != "":
		return "Current zip: " + Short(CurrentZip(config)) + "."
	case !set || typ == "zip":
		return "No zip yet. Upload one to serve it in the draft."
	case typ == "git":
		return "The source is a git repository. Uploading a zip replaces it."
	case typ == "release":
		return "The source is a release download. Uploading a zip replaces it."
	}
	return "Uploading a zip replaces the source."
}

// Start is the source field when an upload began.
type Start struct {
	// Source is the source then (form.StartOf): the value the upload replaces.
	Source string
	// Typed is text in the field not committed yet, if HadTyped.
	Typed    string
	HadTyped bool
	// LastEdit is the ID of the newest local edit of the field then, 0 none.
	LastEdit uint64
}

// Begin records the source field as an upload begins.
func Begin(config json.RawMessage, typed string, hasTyped bool, lastEdit uint64) Start {
	return Start{Source: form.StartOf(config, SourcePath), Typed: typed, HadTyped: hasTyped, LastEdit: lastEdit}
}

// Field is the source field when the upload finished: the local input.
type Field struct {
	Typed    string
	HasTyped bool
	LastEdit uint64
}

// Outcome is what a finished upload does to the source.
type Outcome int

const (
	// Send queues the zip source as an edit that starts from Start.Source:
	// when it is released and the source is no longer that (another tab or
	// an agent changed it), the inspector holds it and asks.
	Send Outcome = iota
	// Keep sends nothing: the person edited the field after the upload began,
	// and that newer input wins.
	Keep
)

func (o Outcome) String() string { return [...]string{"Send", "Keep"}[o] }

// Settle decides a finished upload: newer local input (typed, or committed
// as an edit, after the upload began) wins; input from before yields.
func Settle(s Start, f Field) Outcome {
	if f.LastEdit > s.LastEdit {
		return Keep
	}
	if f.HasTyped && (!s.HadTyped || f.Typed != s.Typed) {
		return Keep
	}
	return Send
}

// Changed reports whether the source in config is no longer the one the
// upload began from: the check that holds the edit.
func Changed(s Start, config json.RawMessage) bool {
	return form.StartOf(config, SourcePath) != s.Source
}

// Tracker knows the upload in flight of each block, by generation. It lives
// apart from the inspector's per-block state, which may be evicted.
type Tracker struct {
	next uint64
	live map[string]uint64
}

// Start begins an upload for block; ok is false while one is in flight.
func (t *Tracker) Start(block string) (gen uint64, ok bool) {
	if t.Busy(block) {
		return 0, false
	}
	if t.live == nil {
		t.live = map[string]uint64{}
	}
	t.next++
	t.live[block] = t.next
	return t.next, true
}

// Busy reports an upload in flight for block.
func (t *Tracker) Busy(block string) bool {
	_, ok := t.live[block]
	return ok
}

// Finish ends the upload gen of block. It is false for a completion that is
// not the one in flight: superseded or unknown; ignore it.
func (t *Tracker) Finish(block string, gen uint64) bool {
	if cur, ok := t.live[block]; !ok || cur != gen {
		return false
	}
	delete(t.live, block)
	return true
}

// Source is the source value that names an uploaded artifact.
func Source(id string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"type": "zip", "upload": id})
	return raw
}

// Answer is the server's answer to an upload.
type Answer struct {
	ID   string `json:"id"`
	Size int64  `json:"size"`
}

// ParseAnswer reads the answer to an upload; status 0 means it never reached
// the server. The error is the sentence the control shows.
func ParseAnswer(status int, body string) (Answer, error) {
	var a Answer
	var e struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &e)
	switch {
	case status == 0:
		return a, errors.New("The upload did not reach the server. Check the connection and try again.")
	case status == 200 || status == 201:
		if json.Unmarshal([]byte(body), &a) != nil || !validID(a.ID) {
			return Answer{}, errors.New("The server answered without an artifact ID.")
		}
		return a, nil
	case (e.Code == "too_large" || e.Code == "zip_limits") && e.Error != "":
		return a, errors.New(sentence(e.Error))
	case e.Code == "not_zip":
		return a, errors.New("That file is not a zip archive.")
	case e.Error != "":
		return a, fmt.Errorf("The server could not store the upload (%s).", e.Error)
	}
	return a, fmt.Errorf("The server could not store the upload (HTTP %d).", status)
}

// sentence capitalizes s and ends it with a period.
func sentence(s string) string {
	if s == "" {
		return s
	}
	if c := s[0]; c >= 'a' && c <= 'z' {
		s = string(c-'a'+'A') + s[1:]
	}
	if s[len(s)-1] != '.' {
		s += "."
	}
	return s
}

func validID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 32 && id == fmt.Sprintf("%x", b)
}

// Short is the first 12 hex digits of an artifact ID.
func Short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// Size words a byte count: "812 B", "1.5 KB", "5.0 MB".
func Size(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// Uploading is the control's line while the file is on its way.
func Uploading(name string, size int64) string {
	return fmt.Sprintf("Uploading %s (%s)...", name, Size(size))
}

// Uploaded is the control's line once the server stored the file; named says
// whether the snapshot's source names it yet.
func Uploaded(a Answer, named bool) string {
	if named {
		return fmt.Sprintf("Uploaded %s (%s). The source names it.", Short(a.ID), Size(a.Size))
	}
	return fmt.Sprintf("Uploaded %s (%s). Setting the source...", Short(a.ID), Size(a.Size))
}

// Held is the control's line while the edit waits for the person: the source
// changed elsewhere while the file was on its way.
func Held(a Answer) string {
	return fmt.Sprintf("Uploaded %s (%s). The source changed while it uploaded: apply or discard it below.", Short(a.ID), Size(a.Size))
}

// EditState is where the edit an upload queued is.
type EditState int

const (
	EditNone    EditState = iota // landed, refused or dropped: nothing pending
	EditPending                  // queued or on its way
	EditHeld                     // waiting for the person: the source changed
)

// Line is the control's line after upload a stored: it follows the edit, and
// once nothing is pending it says what the source is (a later change may
// have replaced the zip).
func Line(a Answer, config json.RawMessage, edit EditState) string {
	switch {
	case edit == EditHeld:
		return Held(a)
	case edit == EditPending:
		return Uploaded(a, false)
	case CurrentZip(config) == a.ID:
		return Uploaded(a, true)
	}
	return Status(config)
}

// NotUsed is the control's line when newer input in the field won.
func NotUsed(a Answer) string {
	return fmt.Sprintf("Uploaded %s (%s). Not used: you edited the source meanwhile. Upload again to use it.", Short(a.ID), Size(a.Size))
}
