package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M5.7: the report reads the store without migrating or writing it.

func TestOpenReadOnlyRefusesAMissingFileAndCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "schematic.db")
	if _, err := OpenReadOnly(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenReadOnly(missing) = %v, want ErrNotExist", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("OpenReadOnly created %v", entries)
	}
}

func TestOpenReadOnlyCannotWrite(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, NodeAdd{Kind: "data", Slug: "a"})
	ro, err := OpenReadOnly(dbPath(t, f.Store))
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.db.Exec(`DELETE FROM op`); err == nil || !strings.Contains(err.Error(), "readonly") {
		t.Fatalf("delete on a read-only store = %v, want a readonly error", err)
	}
	if _, err := ro.CreateProject(context.Background(), "x"); err == nil {
		t.Fatal("a read-only store created a project")
	}
}

func TestOpActivityGroupsByActorTypeAndSession(t *testing.T) {
	f := newFixture(t)
	r := f.apply(user, 0, NodeAdd{Kind: "data", Slug: "a"}, NodeAdd{Kind: "data", Slug: "b"})
	r = f.apply(agentA, r.Revision, NodeAdd{Kind: "data", Slug: "c"})
	r = f.apply(agentA, r.Revision, NodeAdd{Kind: "data", Slug: "d"})
	f.apply(agentB, r.Revision, NodeAdd{Kind: "data", Slug: "e"})
	ro, err := OpenReadOnly(dbPath(t, f.Store))
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	got, err := ro.OpActivity(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	want := []OpActivity{
		{ActorType: ActorAgent, Session: "session-a", Ops: 2, Changes: 2, First: "2026-11-01T12:00:03Z", Last: "2026-11-01T12:00:04Z"},
		{ActorType: ActorAgent, Session: "session-b", Ops: 1, Changes: 1, First: "2026-11-01T12:00:05Z", Last: "2026-11-01T12:00:05Z"},
		{ActorType: ActorUser, Session: "tab-1", Ops: 2, Changes: 1, First: "2026-11-01T12:00:02Z", Last: "2026-11-01T12:00:02Z"},
	}
	if len(got) != len(want) {
		t.Fatalf("activity = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("activity[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	since, err := ro.OpActivity(context.Background(), "2026-11-01T12:00:04Z")
	if err != nil {
		t.Fatal(err)
	}
	if len(since) != 2 || since[0].Ops != 1 || since[1].Session != "session-b" {
		t.Fatalf("activity since = %+v", since)
	}
}

func TestGenerationsSinceListsEveryEnvironmentWithoutModels(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, env := range []string{"prod", "draft", "prod"} {
		g, err := f.CreateGeneration(ctx, NewGeneration{ProjectID: f.project, Env: env, Model: json.RawMessage(`{"secret":1}`), StackVersion: "v1", Plan: "plan " + env})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.FinishGeneration(ctx, g.ID, GenerationFailed, "no"); err != nil {
			t.Fatal(err)
		}
	}
	ro, err := OpenReadOnly(dbPath(t, f.Store))
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	all, err := ro.GenerationsSince(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].Env != "draft" || all[1].Env != "prod" || all[1].Seq != 1 || all[2].Seq != 2 {
		t.Fatalf("generations = %+v", all)
	}
	for _, g := range all {
		if len(g.Model) != 0 || g.Status != GenerationFailed || g.Plan != "plan "+g.Env {
			t.Fatalf("generation = %+v", g)
		}
	}
	later, err := ro.GenerationsSince(ctx, all[2].CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(later) != 1 || later[0].Seq != 2 || later[0].Env != "prod" {
		t.Fatalf("generations since = %+v", later)
	}
}

// A writer holding an open write transaction does not stop the report: it
// reads the last committed state.
func TestOpenReadOnlyReadsWhileAWriterHoldsTheLock(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, NodeAdd{Kind: "data", Slug: "a"})
	path := dbPath(t, f.Store)
	w, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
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
	if _, err := conn.ExecContext(ctx, `DELETE FROM op`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(ctx, `ROLLBACK`)
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	got, err := ro.OpActivity(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Ops != 1 {
		t.Fatalf("activity under a write lock = %+v", got)
	}
}

// dbPath returns the file behind a store.
func dbPath(t *testing.T, s *Store) string {
	t.Helper()
	var seq int
	var name, file string
	if err := s.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	return file
}
