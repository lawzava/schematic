// Package runsmodel is the pure model of logic runs in the UI (issue #114):
// the inspector's Runs section with its Draft / Prod switch, and the canvas
// mark of a block whose last run failed. It reads the shapes of GET
// /api/projects/{p}/environments/{env}/blocks/{b}/runs and GET
// /api/projects/{p}/environments/{env}/runs/latest (runtime/logic Run) and
// the "runs" event.
package runsmodel

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Step is one step of a run, as the server records it.
type Step struct {
	Node       string `json:"node"`
	Slug       string `json:"slug"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Error      string `json:"error"`
	ErrorClass string `json:"errorClass"`
	Attempts   int    `json:"attempts"`
	DurationMS int64  `json:"durationMs"`
}

// Run is one run of a logic block, as the server records it. A record is
// kept once the run has ended: there is no running state.
type Run struct {
	ID          string    `json:"id"`
	Block       string    `json:"block"`
	Trigger     string    `json:"trigger"`
	TriggerKind string    `json:"triggerKind"`
	Status      string    `json:"status"`
	Error       string    `json:"error"`
	StartedAt   time.Time `json:"startedAt"`
	EndedAt     time.Time `json:"endedAt"`
	DurationMS  int64     `json:"durationMs"`
	Steps       []Step    `json:"steps"`
}

// ParseList reads the runs of a block in the server's order: the run that
// finished last first. That is the order the latest outcome (Latest) follows,
// so the first row and the canvas mark always agree. Runs may overlap, so the
// order is not the order they started in, and it is not changed here.
func ParseList(body []byte) ([]Run, error) {
	var out struct {
		Runs []Run `json:"runs"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	if out.Runs == nil {
		return nil, fmt.Errorf("runs: the answer has no runs list")
	}
	return out.Runs, nil
}

// failed reports whether a run status is a failure: an error, a timeout, or an
// event dropped because too many runs were waiting.
func failed(status string) bool {
	return status == "error" || status == "timeout" || status == "rejected"
}

// Latest is the latest outcome of every block that has run, by block ID: the
// run that finished last, skipped schedule fires aside.
type Latest map[string]Run

// ParseLatest reads GET runs/latest.
func ParseLatest(body []byte) (Latest, error) {
	var out struct {
		Runs []Run `json:"runs"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	l := Latest{}
	for _, r := range out.Runs {
		l[r.Block] = r
	}
	return l, nil
}

// Failed reports whether the block's latest outcome is a failure: the canvas
// marks it. A later success clears it.
func (l Latest) Failed(block string) bool {
	r, ok := l[block]
	return ok && failed(r.Status)
}

// MarkerText is the label of the canvas mark. It differs from the plan
// status "Failed", which is about applying the draft, not about a run.
const MarkerText = "Last run failed"

// Row states, for styling.
const (
	StateOK      = "ok"
	StateFailed  = "failed"
	StateSkipped = "skipped"
)

// Row is a run as the inspector lists it.
type Row struct {
	ID       string
	State    string    // StateOK, StateFailed or StateSkipped
	Status   string    // OK, Failed, Timed out, Rejected (queue full), Skipped
	Trigger  string    // Schedule, HTTP, Event
	When     string    // when it finished, relative: "finished 2 min ago"
	Started  time.Time // shown in the viewer's local time by the UI
	Duration string
	// Step is the slug (or node ID) of the step that failed, "" when none did.
	Step string
	// Error is the error text the server stored (clipped there when long).
	Error string
}

var statusText = map[string]string{"ok": "OK", "error": "Failed", "timeout": "Timed out", "rejected": "Rejected (queue full)", "skipped": "Skipped"}

var triggerText = map[string]string{"trigger.schedule": "Schedule", "trigger.http": "HTTP", "trigger.event": "Event"}

// View turns a run into its row at time now.
func View(r Run, now time.Time) Row {
	ended := r.EndedAt
	if ended.IsZero() {
		ended = r.StartedAt
	}
	row := Row{ID: r.ID, Started: r.StartedAt, When: "finished " + Relative(ended, now), Duration: Duration(r.DurationMS), Error: r.Error}
	switch {
	case failed(r.Status):
		row.State = StateFailed
	case r.Status == "skipped":
		row.State = StateSkipped
	default:
		row.State = StateOK
	}
	row.Status = statusText[r.Status]
	if row.Status == "" {
		row.Status = r.Status
	}
	row.Trigger = triggerText[r.TriggerKind]
	if row.Trigger == "" {
		row.Trigger = strings.TrimPrefix(r.TriggerKind, "trigger.")
	}
	if row.Trigger == "" {
		row.Trigger = "Unknown"
	}
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if s := r.Steps[i]; s.Status == "error" {
			row.Step = s.Slug
			if row.Step == "" {
				row.Step = s.Node
			}
			break
		}
	}
	return row
}

// Relative says how long before now t was: "just now", "42 s ago", "2 min
// ago", "3 h ago", "1 day ago". A time after now (the clocks differ) is "just
// now".
func Relative(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < 10*time.Second:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%d s ago", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h ago", int(d/time.Hour))
	}
	days := int(d / (24 * time.Hour))
	if days == 1 {
		return "1 day ago"
	}
	return fmt.Sprintf("%d days ago", days)
}

// Duration is a run's duration: "420 ms", "1.5 s", "2 min 5 s".
func Duration(ms int64) string {
	switch {
	case ms < 1000:
		return fmt.Sprintf("%d ms", ms)
	case ms < 60000:
		return fmt.Sprintf("%.1f s", float64(ms)/1000)
	}
	return fmt.Sprintf("%d min %d s", ms/60000, ms%60000/1000)
}

// Notice is the data of a "runs" event: the blocks that ran and the
// environment they ran in.
type Notice struct {
	Env    string   `json:"env"`
	Blocks []string `json:"blocks"`
}

// ParseNotice reads the data of a "runs" event. An event without an
// environment is a draft one.
func ParseNotice(data string) (Notice, error) {
	var n Notice
	if err := json.Unmarshal([]byte(data), &n); err != nil {
		return Notice{}, err
	}
	switch n.Env {
	case "":
		n.Env = EnvDraft
	case EnvDraft, EnvProd:
	default:
		return Notice{}, fmt.Errorf("runs event: unknown environment %q", n.Env)
	}
	return n, nil
}

// Concerns reports whether the notice names block in env.
func (n Notice) Concerns(env, block string) bool {
	return n.Env == env && slices.Contains(n.Blocks, block)
}

// The environments whose runs the UI shows.
const (
	EnvDraft = "draft"
	EnvProd  = "prod"
)

// Switch is the Draft / Prod switch of the Runs section. It is shown once
// prod exists, after the first promote, and starts on Draft. The zero value
// is a draft without prod.
type Switch struct {
	prod bool
	env  string
}

// Shown reports whether the switch is on screen.
func (s Switch) Shown() bool { return s.prod }

// Env is the environment whose runs are listed.
func (s Switch) Env() string {
	if s.prod && s.env == EnvProd {
		return EnvProd
	}
	return EnvDraft
}

// Select chooses an environment; it reports whether the list changes. Prod
// can be chosen only while it exists.
func (s *Switch) Select(env string) bool {
	if env != EnvDraft && (env != EnvProd || !s.prod) || env == s.Env() {
		return false
	}
	s.env = env
	return true
}

// SetProd says whether prod exists; it reports whether the list changes. When
// prod goes away the list falls back to draft, and stays there when prod
// comes back.
func (s *Switch) SetProd(exists bool) bool {
	before := s.Env()
	s.prod = exists
	if !exists {
		s.env = EnvDraft
	}
	return s.Env() != before
}

// ListPath is the path, under the project, of the recent runs of block in env.
func ListPath(env, block string, limit int) string {
	return "/environments/" + env + "/blocks/" + url.PathEscape(block) + "/runs?limit=" + strconv.Itoa(limit)
}

// LatestPath is the path, under the project, of the latest outcomes in env.
func LatestPath(env string) string { return "/environments/" + env + "/runs/latest" }

// envWord is the environment as the list names it.
func envWord(env string) string {
	if env == EnvProd {
		return "Prod"
	}
	return "Draft"
}

// StatusText is the status line of a loaded list; clock is the local time it
// loaded.
func StatusText(env, clock string) string { return envWord(env) + " runs. Updated " + clock + "." }

// EmptyText says that env has no runs of the block.
func EmptyText(env string) string { return "No " + strings.ToLower(envWord(env)) + " runs yet." }

// ProdMarkerText is the label of the canvas mark of a block whose latest prod
// run failed.
const ProdMarkerText = "Last prod run failed"

// Marker is the label of the canvas mark of block, or "" when it has none. A
// failed latest prod run wins over a failed draft run: prod is what users
// reach. Either map may be nil.
func Marker(draft, prod Latest, block string) string {
	switch {
	case prod.Failed(block):
		return ProdMarkerText
	case draft.Failed(block):
		return MarkerText
	}
	return ""
}
