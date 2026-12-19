package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/lawzava/schematic/model"
)

// `schematic report` (M5.7, docs/prototype-plan.md section 2: measurement
// without telemetry). It reads the data directory read-only and prints counts
// a tester can paste into an issue: promotions, schema changes, edits by
// surface and actor type, sessions and activity dates. It never prints a
// name, slug, intent, note, prompt, email, user, actor or session ID, or a
// config value, and it makes no network calls: this file imports no
// networking package (TestM57ReportMakesNoNetworkCalls).

// runReport is the report subcommand with the process's output and version.
func runReport(ctx context.Context, args []string, getenv func(string) string, w io.Writer) error {
	return report(ctx, args, getenv, w, buildVersion())
}

// reportData is the report; -json prints it as is.
type reportData struct {
	Version string `json:"version"`
	// Since is the -since date; empty means all recorded activity.
	Since         string          `json:"since,omitempty"`
	FirstActivity string          `json:"firstActivity,omitempty"`
	LastActivity  string          `json:"lastActivity,omitempty"`
	ActiveDays    int             `json:"activeDays"`
	Edits         editCounts      `json:"edits"`
	Promotions    promotionCounts `json:"promotions"`
	Schema        schemaCounts    `json:"schemaChanges"`
	Draft         draftCounts     `json:"draft"`
}

type editCounts struct {
	Ops         int64     `json:"ops"`
	Changes     int64     `json:"changes"`
	Sessions    int       `json:"sessions"`
	BySurface   []editRow `json:"bySurface"`
	ByActorType []editRow `json:"byActorType"`
}

// editRow counts the ops, changes and distinct sessions of one surface or
// actor type; Share is its percent of all ops, to one decimal.
type editRow struct {
	Name     string  `json:"name"`
	Ops      int64   `json:"ops"`
	Changes  int64   `json:"changes"`
	Sessions int     `json:"sessions"`
	Share    float64 `json:"sharePercent"`
}

type statusCounts struct {
	Applied int `json:"applied"`
	Failed  int `json:"failed"`
	// Unfinished counts planned or applying generations.
	Unfinished int `json:"unfinished"`
}

func (c *statusCounts) add(s model.GenerationStatus) {
	switch s {
	case model.GenerationApplied:
		c.Applied++
	case model.GenerationFailed:
		c.Failed++
	default:
		c.Unfinished++
	}
}

// promotionCounts sorts prod generations by kind: a promote, a stack upgrade
// (a promote that also moves the stack) or a rollback.
type promotionCounts struct {
	Promotes      statusCounts `json:"promotes"`
	StackUpgrades statusCounts `json:"stackUpgrades"`
	Rollbacks     statusCounts `json:"rollbacks"`
	Total         int          `json:"total"`
}

// schemaCounts are the table and column steps of applied prod generations.
type schemaCounts struct {
	TablesCreated          int `json:"tablesCreated"`
	ColumnsAdded           int `json:"columnsAdded"`
	TablesAltered          int `json:"tablesAltered"`
	TablesDropped          int `json:"tablesDropped"`
	NonDestructive         int `json:"nonDestructive"`
	Destructive            int `json:"destructive"`
	DestructiveGenerations int `json:"destructiveGenerations"`
}

// draftCounts are the draft's generations: it records one for every pass that
// applies a changed model, and one per stack upgrade.
type draftCounts struct {
	Generations statusCounts `json:"generations"`
	// Applies counts the applied generations that are not stack upgrades.
	Applies       int `json:"applies"`
	StackUpgrades int `json:"stackUpgrades"`
}

// draftPinPlan starts the plan of a draft generation that an older binary's
// stack pin wrote: its first generation (the first apply) and one per stack
// upgrade. A draft pass that applies an upgrade says so in its plan
// (draftUpgradePlan, reconcile/loop passPlan).
const (
	draftPinPlan     = "Draft runs stack "
	draftUpgradePlan = "\nUpgrade the stack from "
)

func (d *draftCounts) add(g model.Generation) {
	d.Generations.add(g.Status)
	if g.Status != model.GenerationApplied {
		return
	}
	if strings.Contains(g.Plan, draftUpgradePlan) || (g.Seq > 1 && strings.HasPrefix(g.Plan, draftPinPlan)) {
		d.StackUpgrades++
		return
	}
	d.Applies++
}

// Surfaces in report order. The HTTP API accepts only the user actor and MCP
// writes as an agent; the canvas is the user from a browser tab, whose session
// IDs start with "tab-" (ui/proj.NewSession), so any other user session is an
// HTTP API client.
var surfaces = []string{"canvas", "HTTP API", "MCP", "in-app LLM", "system"}

func surfaceOf(a model.OpActivity) string {
	switch a.ActorType {
	case model.ActorUser:
		if strings.HasPrefix(a.Session, "tab-") {
			return "canvas"
		}
		return "HTTP API"
	case model.ActorAgent:
		return "MCP"
	case model.ActorLLM:
		return "in-app LLM"
	}
	return "system"
}

var actorTypes = []model.ActorType{model.ActorUser, model.ActorAgent, model.ActorLLM, model.ActorSystem}

// planStep is one step line of a stored plan text (reconcile/promote
// planText): "  [safety] description".
var planStep = regexp.MustCompile(`^  \[(safe|disruptive|destructive)\] (.+)$`)

// schemaStep classifies a step description worded by reconcile/promote (word)
// or the SQLite adapter (Describe). Other steps (indexes, metadata, files,
// schedules) are not schema changes.
func (c *schemaCounts) step(safety, desc string) bool {
	switch {
	case strings.HasPrefix(desc, "Create table "):
		c.TablesCreated++
	case strings.HasPrefix(desc, "Add a column to table "),
		// Since issue #117 the step names the column; older plans did not.
		strings.HasPrefix(desc, "Add column ") && strings.Contains(desc, " to table "):
		c.ColumnsAdded++
	case strings.HasPrefix(desc, "Rebuild table "), strings.HasPrefix(desc, "Rename table to "), strings.HasPrefix(desc, "Rename columns of table "):
		c.TablesAltered++
	case strings.HasPrefix(desc, "Drop table "):
		c.TablesDropped++
	default:
		return false
	}
	if safety == "destructive" {
		c.Destructive++
		return true
	}
	c.NonDestructive++
	return false
}

func (c *schemaCounts) plan(text string) {
	destructive := false
	for _, line := range strings.Split(text, "\n") {
		if m := planStep.FindStringSubmatch(line); m != nil && c.step(m[1], m[2]) {
			destructive = true
		}
	}
	if destructive {
		c.DestructiveGenerations++
	}
}

func (p *promotionCounts) add(g model.Generation) {
	p.Total++
	switch {
	case strings.HasPrefix(g.Plan, "Roll back to generation "):
		p.Rollbacks.add(g.Status)
	case strings.Contains(g.Plan, "\nUpgrade the stack from "):
		p.StackUpgrades.add(g.Status)
	default:
		p.Promotes.add(g.Status)
	}
}

func share(n, total int64) float64 {
	if total == 0 {
		return 0
	}
	return math.Round(float64(n)*1000/float64(total)) / 10
}

// report parses the flags, reads the data directory and writes the report.
func report(ctx context.Context, args []string, getenv func(string) string, w io.Writer, version string) error {
	dataDefault := getenv("SCHEMATIC_DATA")
	if dataDefault == "" {
		dataDefault = "./data"
	}
	fset := flag.NewFlagSet("schematic report", flag.ContinueOnError)
	fset.SetOutput(io.Discard)
	dir := fset.String("data", dataDefault, "data directory of the server (env SCHEMATIC_DATA)")
	since := fset.String("since", "", "count only what was recorded on or after this UTC date, as YYYY-MM-DD")
	asJSON := fset.Bool("json", false, "print the same numbers as JSON")
	if err := fset.Parse(args); err != nil {
		return fmt.Errorf("report: %w\n\nusage: schematic report [-data DIR] [-since YYYY-MM-DD] [-json]\n%s", err, usage(fset))
	}
	if fset.NArg() > 0 {
		return fmt.Errorf("report: unexpected argument %q", fset.Arg(0))
	}
	if *since != "" {
		if _, err := time.Parse(time.DateOnly, *since); err != nil {
			return fmt.Errorf("report: -since must be a UTC date as YYYY-MM-DD, got %q", *since)
		}
	}
	store, err := model.OpenReadOnly(filepath.Join(*dir, modelFile))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("report: no schematic data in %s (it has no %s): pass the server's data directory with -data DIR or SCHEMATIC_DATA", *dir, modelFile)
	}
	if err != nil {
		return fmt.Errorf("report: %w", err)
	}
	defer store.Close()
	r, err := collect(ctx, store, *since, version)
	if err != nil {
		return fmt.Errorf("report: %w", err)
	}
	if *asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}
	return r.writeText(w)
}

// collect counts the store. Session IDs are only compared, never kept.
func collect(ctx context.Context, store *model.Store, since, version string) (reportData, error) {
	r := reportData{Version: version, Since: since}
	acts, err := store.OpActivity(ctx, since)
	if err != nil {
		return r, err
	}
	days, err := store.ActivityDays(ctx, since)
	if err != nil {
		return r, err
	}
	gens, err := store.GenerationsSince(ctx, since)
	if err != nil {
		return r, err
	}
	bySurface, byType := map[string]*editRow{}, map[model.ActorType]*editRow{}
	for _, s := range surfaces {
		bySurface[s] = &editRow{Name: s}
	}
	for _, t := range actorTypes {
		byType[t] = &editRow{Name: string(t)}
	}
	for _, a := range acts {
		r.Edits.Ops += a.Ops
		r.Edits.Changes += a.Changes
		r.Edits.Sessions++
		for _, row := range []*editRow{bySurface[surfaceOf(a)], byType[a.ActorType]} {
			if row == nil { // an actor type this binary does not know
				continue
			}
			row.Ops += a.Ops
			row.Changes += a.Changes
			row.Sessions++
		}
	}
	for _, s := range surfaces {
		row := bySurface[s]
		row.Share = share(row.Ops, r.Edits.Ops)
		r.Edits.BySurface = append(r.Edits.BySurface, *row)
	}
	for _, t := range actorTypes {
		row := byType[t]
		row.Share = share(row.Ops, r.Edits.Ops)
		r.Edits.ByActorType = append(r.Edits.ByActorType, *row)
	}

	active := map[string]bool{}
	for _, d := range days {
		active[d] = true
	}
	for _, g := range gens {
		if len(g.CreatedAt) >= len(time.DateOnly) {
			active[g.CreatedAt[:len(time.DateOnly)]] = true
		}
		switch g.Env {
		case envProd:
			r.Promotions.add(g)
			if g.Status == model.GenerationApplied {
				r.Schema.plan(g.Plan)
			}
		case envDraft:
			r.Draft.add(g)
		}
	}
	r.ActiveDays = len(active)
	for d := range active {
		if r.FirstActivity == "" || d < r.FirstActivity {
			r.FirstActivity = d
		}
		if d > r.LastActivity {
			r.LastActivity = d
		}
	}
	return r, nil
}

func (r reportData) writeText(w io.Writer) error {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	p("schematic report\n")
	p("Version: %s\n", r.Version)
	if r.Since != "" {
		p("Period: since %s (UTC)\n", r.Since)
	} else {
		p("Period: all recorded activity (UTC dates)\n")
	}
	p("Counts and dates only: no project, block or table names, intents, notes,\n")
	p("prompts, emails, user, actor or session IDs, or config values. Read from\n")
	p("the local data directory; nothing was sent anywhere. Paste it as is.\n")

	p("\nActivity\n")
	p("  %-36s %s\n", "first activity", orNone(r.FirstActivity))
	p("  %-36s %s\n", "last activity", orNone(r.LastActivity))
	p("  %-36s %d\n", "active days", r.ActiveDays)

	table := func(title string, rows []editRow) {
		p("\n%-20s %6s %7s %9s %8s\n", title, "ops", "changes", "sessions", "share")
		for _, row := range rows {
			p("  %-18s %6d %7d %9d %8s\n", row.Name, row.Ops, row.Changes, row.Sessions, percent(row.Share, r.Edits.Ops))
		}
		p("  %-18s %6d %7d %9d %8s\n", "total", r.Edits.Ops, r.Edits.Changes, r.Edits.Sessions, percent(100, r.Edits.Ops))
	}
	table("Edits by surface", r.Edits.BySurface)
	table("Edits by actor type", r.Edits.ByActorType)
	if r.Edits.Ops == 0 {
		p("No edits recorded.\n")
	}
	p("\nCanvas is the browser UI, HTTP API any other client writing as the user,\n")
	p("MCP the agents, in-app LLM the edit-time model. Ops include layout and ink.\n")

	p("\n%-20s %7s %7s %11s\n", "Prod generations", "applied", "failed", "unfinished")
	for _, row := range []struct {
		name string
		c    statusCounts
	}{{"promotes", r.Promotions.Promotes}, {"stack upgrades", r.Promotions.StackUpgrades}, {"rollbacks", r.Promotions.Rollbacks}} {
		p("  %-18s %7d %7d %11d\n", row.name, row.c.Applied, row.c.Failed, row.c.Unfinished)
	}
	p("  %-18s %7d\n", "total", r.Promotions.Total)

	s := r.Schema
	p("\nSchema changes (steps of applied prod generations)\n")
	p("  %-36s %d\n", "tables created", s.TablesCreated)
	p("  %-36s %d\n", "columns added", s.ColumnsAdded)
	p("  %-36s %d\n", "tables altered (rebuilt or renamed)", s.TablesAltered)
	p("  %-36s %d\n", "tables dropped", s.TablesDropped)
	p("  %-36s %d\n", "non-destructive steps", s.NonDestructive)
	p("  %-36s %d\n", "destructive steps", s.Destructive)
	p("  %-36s %d\n", "generations with a destructive step", s.DestructiveGenerations)

	d := r.Draft
	p("\nDraft\n")
	p("  %-36s %d\n", "generations recorded", d.Generations.Applied+d.Generations.Failed+d.Generations.Unfinished)
	p("  %-36s %d\n", "applies (changed models)", d.Applies)
	p("  %-36s %d\n", "stack upgrades", d.StackUpgrades)
	_, err := io.WriteString(w, b.String())
	return err
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func percent(v float64, total int64) string {
	if total == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", v)
}
