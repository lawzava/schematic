package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

// reportFixture writes a data directory with known ops and generations over
// three days (2026-11-01 to 2026-11-03): two canvas tabs, an HTTP API script,
// two MCP agents and the in-app LLM; a promote, a failed promote, a promote
// that drops a table, a rollback with a destructive rebuild, a stack upgrade,
// a draft first pinned by an older binary, one draft apply and two draft stack
// upgrades (one pinned by an older binary, one recorded by its pass). Every
// name, slug, intent, actor and session holds the word "leak" so the report
// can be checked for it.
func reportFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	var now time.Time
	at := func(day, hour int) { now = time.Date(2026, 11, day, hour, 0, 0, 0, time.UTC) }
	at(1, 9)
	store, err := model.Open(filepath.Join(dir, modelFile), model.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	p, err := store.CreateProject(ctx, "leak project name")
	if err != nil {
		t.Fatal(err)
	}
	var rev int64
	n := 0
	edit := func(actor model.Actor, ops int) {
		t.Helper()
		var list []model.Op
		for range ops {
			n++
			list = append(list, model.NodeAdd{Kind: "data", Slug: fmt.Sprintf("leak-slug-%d", n), Config: json.RawMessage(`{"leak":"config value"}`)})
		}
		res, err := store.Apply(ctx, model.Change{ProjectID: p.ID, BaseRevision: rev, IdempotencyKey: fmt.Sprintf("leak-key-%d", n), Actor: actor, Rationale: "leak rationale", Ops: list})
		if err != nil {
			t.Fatal(err)
		}
		rev = res.Revision
	}
	gen := func(env string, status model.GenerationStatus, plan string) {
		t.Helper()
		g, err := store.CreateGeneration(ctx, model.NewGeneration{ProjectID: p.ID, Env: env, Revision: rev, SemanticHash: "h", Model: json.RawMessage(`{"leak":"model"}`), StackVersion: "v1", Plan: plan, Status: model.GenerationApplying})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.FinishGeneration(ctx, g.ID, status, "leak result"); err != nil {
			t.Fatal(err)
		}
	}
	canvasA := model.Actor{Type: model.ActorUser, ID: "leak-user", Session: "tab-leak0000000001"}
	canvasB := model.Actor{Type: model.ActorUser, Session: "tab-leak0000000002"}
	script := model.Actor{Type: model.ActorUser, ID: "leak-script", Session: "leak-api-script"}
	claude := model.Actor{Type: model.ActorAgent, ID: "leak-claude", Session: "leak-claude-session"}
	codex := model.Actor{Type: model.ActorAgent, ID: "leak-codex", Session: "mcp:leak-codex"}
	inApp := model.Actor{Type: model.ActorLLM, ID: "leak-model", Session: "tab-leak0000000001"}

	// Day 1: canvas, 3 changes and 4 ops from tab A, 1 of each from tab B; the
	// first promote creates two tables; the draft pins its stack.
	edit(canvasA, 2)
	edit(canvasA, 1)
	edit(canvasB, 1)
	edit(canvasA, 1)
	gen("draft", model.GenerationApplied, "Draft runs stack v1 (pinned at revision 1).")
	gen("prod", model.GenerationApplied, "Promote revision 4 to prod (first generation).\n\nBlock leak-shop\n  [safe] Create table leak_orders\n  [safe] Create table leak_customers\n  [safe] Deploy the files of frontend leak-web\n")
	// Day 2: the HTTP API (2 changes, 2 ops), MCP (claude 2 changes and 3 ops,
	// codex 1 and 1); the draft applies them; a promote fails, the next one
	// adds a column and drops a table.
	at(2, 10)
	edit(script, 1)
	edit(script, 1)
	edit(claude, 2)
	edit(claude, 1)
	edit(codex, 1)
	gen("draft", model.GenerationApplied, "Draft applies revision 9 with stack v1.\n\nBlock leak-shop\n  [safe] create_table leak-node/table.leak\n")
	gen("prod", model.GenerationFailed, "Promote revision 9 to prod (replaces generation 1).\n\nBlock leak-shop\n  [safe] Add a column to table leak_orders\n")
	at(2, 11)
	gen("prod", model.GenerationApplied, "Promote revision 9 to prod (replaces generation 1).\n\nBlock leak-shop\n  [safe] Add a column to table leak_orders\n  [destructive] Drop table leak_customers (4 rows)\n  [safe] Create an index on table leak_orders\n")
	// Day 3: the in-app LLM (1 change, 2 ops); a rollback to generation 1 with
	// a destructive rebuild; a stack upgrade of prod and of the draft.
	at(3, 8)
	edit(inApp, 2)
	gen("prod", model.GenerationApplied, "Roll back to generation 1 (recorded as generation 4; replaces generation 3).\n\nBlock leak-shop\n  [destructive] Rebuild table leak_orders (2 rows); removed column data is discarded\n  [safe] Create table leak_customers\n\nNotes\n  - Rolling back re-applies the configuration of generation 1 only.\n")
	gen("prod", model.GenerationApplied, "Promote revision 10 to prod (replaces generation 4).\nUpgrade the stack from v1 to v2.\nNo block changes: promoting only records the generation.\n")
	gen("draft", model.GenerationApplied, "Draft runs stack v2 (pinned at revision 10).")
	gen("draft", model.GenerationApplied, "Draft applies revision 10 with stack v3.\nUpgrade the stack from v2 to v3.\n\nBlock leak-shop\n  [safe] create_table leak-node/table.leak\n")
	return dir
}

func runReportArgs(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := report(context.Background(), args, func(string) string { return "" }, &out, "test")
	return out.String(), err
}

// M5.7: the report's counts match the fixture exactly, as text (golden) and as
// JSON, and hold nothing that identifies the project or its people.
func TestM57ReportCountsMatchTheFixture(t *testing.T) {
	dir := reportFixture(t)
	text, err := runReportArgs(t, "-data", dir)
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "report.golden")
	if *update {
		if err := os.WriteFile(golden, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if text != string(want) {
		t.Fatalf("report =\n%s\nwant =\n%s", text, want)
	}
	for _, leak := range []string{"leak", "tab-", "mcp:"} {
		if strings.Contains(text, leak) {
			t.Fatalf("report holds %q:\n%s", leak, text)
		}
	}

	raw, err := runReportArgs(t, "-data", dir, "-json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "leak") {
		t.Fatalf("JSON report leaks:\n%s", raw)
	}
	var got reportData
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("JSON report: %v\n%s", err, raw)
	}
	wantData := reportData{
		Version: "test", FirstActivity: "2026-11-01", LastActivity: "2026-11-03", ActiveDays: 3,
		Edits: editCounts{Ops: 13, Changes: 10, Sessions: 6,
			BySurface: []editRow{
				{Name: "canvas", Ops: 5, Changes: 4, Sessions: 2, Share: 38.5},
				{Name: "HTTP API", Ops: 2, Changes: 2, Sessions: 1, Share: 15.4},
				{Name: "MCP", Ops: 4, Changes: 3, Sessions: 2, Share: 30.8},
				{Name: "in-app LLM", Ops: 2, Changes: 1, Sessions: 1, Share: 15.4},
				{Name: "system", Ops: 0, Changes: 0, Sessions: 0, Share: 0},
			},
			ByActorType: []editRow{
				{Name: "user", Ops: 7, Changes: 6, Sessions: 3, Share: 53.8},
				{Name: "agent", Ops: 4, Changes: 3, Sessions: 2, Share: 30.8},
				{Name: "llm", Ops: 2, Changes: 1, Sessions: 1, Share: 15.4},
				{Name: "system", Ops: 0, Changes: 0, Sessions: 0, Share: 0},
			},
		},
		Promotions: promotionCounts{
			Promotes:      statusCounts{Applied: 2, Failed: 1},
			StackUpgrades: statusCounts{Applied: 1},
			Rollbacks:     statusCounts{Applied: 1},
			Total:         5,
		},
		Schema: schemaCounts{TablesCreated: 3, ColumnsAdded: 1, TablesAltered: 1, TablesDropped: 1, NonDestructive: 4, Destructive: 2, DestructiveGenerations: 2},
		Draft:  draftCounts{Generations: statusCounts{Applied: 4}, Applies: 2, StackUpgrades: 2},
	}
	if g, w := mustJSON(t, got), mustJSON(t, wantData); g != w {
		t.Fatalf("JSON report =\n%s\nwant\n%s", g, w)
	}
	// The text shows the same numbers as the JSON.
	for _, line := range []string{
		"  canvas                  5       4         2    38.5%",
		"  promotes                 2       1           0",
		"  tables dropped                       1",
		"  total                  13      10         6   100.0%",
	} {
		if !strings.Contains(text, line+"\n") {
			t.Fatalf("text report misses %q:\n%s", line, text)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// -since counts only what was recorded on or after that date.
func TestM57ReportSinceFilters(t *testing.T) {
	dir := reportFixture(t)
	raw, err := runReportArgs(t, "-data", dir, "-json", "-since", "2026-11-03")
	if err != nil {
		t.Fatal(err)
	}
	var got reportData
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Since != "2026-11-03" || got.FirstActivity != "2026-11-03" || got.ActiveDays != 1 ||
		got.Edits.Ops != 2 || got.Edits.Changes != 1 || got.Edits.Sessions != 1 ||
		got.Edits.BySurface[3].Ops != 2 || got.Edits.BySurface[3].Share != 100 || got.Edits.BySurface[0].Ops != 0 ||
		got.Promotions.Total != 2 || got.Promotions.Rollbacks.Applied != 1 || got.Promotions.StackUpgrades.Applied != 1 || got.Promotions.Promotes != (statusCounts{}) ||
		got.Schema != (schemaCounts{TablesCreated: 1, TablesAltered: 1, NonDestructive: 1, Destructive: 1, DestructiveGenerations: 1}) ||
		got.Draft != (draftCounts{Generations: statusCounts{Applied: 2}, StackUpgrades: 2}) {
		t.Fatalf("report since 2026-11-03 = %s", raw)
	}
	text, err := runReportArgs(t, "-data", dir, "-since", "2026-11-03")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Period: since 2026-11-03 (UTC)\n") || !strings.Contains(text, "  total                   2       1         1   100.0%\n") {
		t.Fatalf("text report since =\n%s", text)
	}
	for _, bad := range []string{"yesterday", "2026-13-01", "2026-11-03T10:00:00Z"} {
		if _, err := runReportArgs(t, "-data", dir, "-since", bad); err == nil || !strings.Contains(err.Error(), "YYYY-MM-DD") {
			t.Fatalf("-since %s = %v, want a date error", bad, err)
		}
	}
}

// A data directory without a model gives a clear message, creates nothing and
// does not panic; a fresh model reports zeros.
func TestM57ReportOnEmptyDataDir(t *testing.T) {
	empty := t.TempDir()
	for _, dir := range []string{empty, filepath.Join(empty, "missing")} {
		_, err := runReportArgs(t, "-data", dir)
		if err == nil || !strings.Contains(err.Error(), "no schematic data in "+dir) || !strings.Contains(err.Error(), "-data") {
			t.Fatalf("report on %s = %v", dir, err)
		}
	}
	// The subcommand is wired: run does not start a server for it, and the
	// environment supplies the data directory.
	env := func(k string) string {
		if k == "SCHEMATIC_DATA" {
			return empty
		}
		return ""
	}
	if err := run(context.Background(), []string{"report"}, env); err == nil || !strings.Contains(err.Error(), "no schematic data in "+empty) {
		t.Fatalf("schematic report = %v", err)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatalf("the report wrote %v", entries)
	}

	fresh := t.TempDir()
	store, err := model.Open(filepath.Join(fresh, modelFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateProject(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	store.Close()
	text, err := runReportArgs(t, "-data", fresh)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "No edits recorded.\n") || !strings.Contains(text, "  total                   0       0         0        -\n") {
		t.Fatalf("fresh report =\n%s", text)
	}
}

// A running server, and a writer holding the write lock, do not stop the
// report: it reads the last committed state and changes nothing.
func TestM57ReportWhileTheDatabaseIsLocked(t *testing.T) {
	dir := reportFixture(t)
	server, err := model.Open(filepath.Join(dir, modelFile))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	w, err := sql.Open("sqlite", "file:"+filepath.Join(dir, modelFile)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx := context.Background()
	conn, err := w.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(ctx, `ROLLBACK`)
	if _, err := conn.ExecContext(ctx, `DELETE FROM op`); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var text string
	go func() {
		defer close(done)
		text, err = runReportArgs(t, "-data", dir)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the report waits for the write lock")
	}
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "  total                  13      10         6   100.0%\n") {
		t.Fatalf("locked report =\n%s", text)
	}
}

// M5.7 oracle "no automatic telemetry": the report code path dials nothing
// (any dial fails the test), and the report files import no networking
// package.
func TestM57ReportMakesNoNetworkCalls(t *testing.T) {
	dir := reportFixture(t)
	fail := func(_ context.Context, network, addr string) (net.Conn, error) {
		t.Errorf("the report dialed %s %s", network, addr)
		return nil, fmt.Errorf("network is off in this test")
	}
	oldTransport, oldResolver := http.DefaultTransport, net.DefaultResolver
	http.DefaultTransport = &http.Transport{DialContext: fail}
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: fail}
	t.Cleanup(func() { http.DefaultTransport, net.DefaultResolver = oldTransport, oldResolver })
	for _, args := range [][]string{{"-data", dir}, {"-data", dir, "-json"}, {"-data", t.TempDir()}} {
		_, _ = runReportArgs(t, args...)
	}

	for _, file := range []string{"report.go", filepath.Join("..", "..", "model", "report.go")} {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if path == "net" || (strings.HasPrefix(path, "net/") && path != "net/url") || path == "crypto/tls" || path == "os/exec" || path == "syscall" {
				t.Fatalf("%s imports %s", file, path)
			}
		}
	}
}

// The schema-change counts follow the plan wording a real promote stores:
// create, add a column, drop (M5.7 against M5.1 and M10).
func TestM57ReportCountsRealPromotes(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig(
		`{"id":"t-orders","name":"orders","columns":[{"id":"c-amount","name":"amount","type":"integer","nullable":true},{"id":"c-note","name":"note","type":"text","nullable":true}]}`)})
	s.draftApplied()
	s.promote()
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig()})
	plan := s.promotePlan()
	if code, out := s.promoteConfirm(plan, true); code != 200 {
		t.Fatalf("destructive promote = %d %v", code, out)
	}
	raw, err := runReportArgs(t, "-data", s.dir, "-json")
	if err != nil {
		t.Fatal(err)
	}
	var got reportData
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Promotions.Promotes != (statusCounts{Applied: 3}) ||
		got.Schema != (schemaCounts{TablesCreated: 1, ColumnsAdded: 1, TablesDropped: 1, NonDestructive: 2, Destructive: 1, DestructiveGenerations: 1}) ||
		got.Draft.Applies < 2 || got.Draft.Applies != got.Draft.Generations.Applied || got.Draft.StackUpgrades != 0 || got.Edits.BySurface[1].Ops == 0 {
		t.Fatalf("report after real promotes = %s", raw)
	}
}
