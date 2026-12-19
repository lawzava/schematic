package sqlite_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	adapter "github.com/lawzava/schematic/reconcile/sqlite"
)

// fileSum is the SHA-256 of a file's bytes.
func fileSum(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func openEnv(t *testing.T, a *adapter.Adapter, env string) *sql.DB {
	t.Helper()
	path, err := a.DBPath(env)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// M5.4: a refresh replaces the draft database with a copy of prod's. Prod's
// rows survive byte for byte, the draft's own rows are gone, and the draft
// plan against the copy re-creates a table that only the draft has.
func TestM54CopyEnvReplacesDraftWithProdAndKeepsProd(t *testing.T) {
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	apply(t, a, "prod", resource(initial))
	prod := openEnv(t, a, "prod")
	exec(t, prod, `INSERT INTO orders(amount) VALUES (11), (22)`)
	notes := compile.Resource{Key: "data/table.notes-id", Kind: "sqlite.table", Owner: "data",
		Spec: []byte(`{"id":"notes-id","name":"notes","columns":[{"id":"body-id","name":"body","type":"TEXT","nullable":true}],"indexes":[]}`)}
	apply(t, a, "draft", resource(initial), notes)
	draft := openEnv(t, a, "draft")
	exec(t, draft, `INSERT INTO orders(amount) VALUES (99)`)
	exec(t, draft, `INSERT INTO notes(body) VALUES ('draft only')`)
	draft.Close()

	prodPath, _ := a.DBPath("prod")
	before := databaseSnapshot(t, prod)
	sumBefore := fileSum(t, prodPath)
	if err := a.CopyEnv(ctx, "prod", "draft", nil); err != nil {
		t.Fatal(err)
	}
	if got := databaseSnapshot(t, prod); got != before {
		t.Fatalf("prod rows changed:\n%s\n%s", before, got)
	}
	if got := fileSum(t, prodPath); got != sumBefore {
		t.Fatal("prod file bytes changed")
	}

	draft = openEnv(t, a, "draft")
	if got := databaseSnapshot(t, draft); got != before {
		t.Fatalf("draft is not a copy of prod:\n%s\n%s", before, got)
	}
	var check string
	if err := draft.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("integrity_check = %q %v", check, err)
	}
	draftPath, _ := a.DBPath("draft")
	if info, err := os.Stat(draftPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("draft file mode = %v %v", info, err)
	}
	// Nothing temporary is left in the directory.
	entries, _ := os.ReadDir(filepath.Dir(draftPath))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("left behind %s", e.Name())
		}
	}
	// The draft plan on top of the copy: the notes table is created again,
	// safely, and orders is unchanged.
	p, err := a.Plan(ctx, "draft", []compile.Resource{resource(initial), notes})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || p.Steps[0].Key != notes.Key || p.Destructive() {
		t.Fatalf("plan on the copy = %+v", p.Steps)
	}
	if err := a.Apply(ctx, "draft", p, false); err != nil {
		t.Fatal(err)
	}
	if n := count(t, draft, `SELECT count(*) FROM orders`); n != 2 {
		t.Fatalf("draft orders = %d, want prod's 2", n)
	}
	if n := count(t, draft, `SELECT count(*) FROM notes`); n != 0 {
		t.Fatalf("draft notes = %d, want a new empty table", n)
	}
}

// Without a prod database there is nothing to copy: the draft stays as it is.
func TestM54CopyEnvWithoutSourceIsRefused(t *testing.T) {
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	apply(t, a, "draft", resource(initial))
	draftPath, _ := a.DBPath("draft")
	sum := fileSum(t, draftPath)
	if err := a.CopyEnv(context.Background(), "prod", "draft", nil); !errors.Is(err, adapter.ErrNoSource) {
		t.Fatalf("err = %v, want ErrNoSource", err)
	}
	if fileSum(t, draftPath) != sum {
		t.Fatal("draft changed")
	}
	prodPath, _ := a.DBPath("prod")
	if _, err := os.Stat(prodPath); !os.IsNotExist(err) {
		t.Fatalf("a refused refresh created prod: %v", err)
	}
	if err := a.CopyEnv(context.Background(), "draft", "draft", nil); err == nil {
		t.Fatal("a copy onto itself was accepted")
	}
	if err := a.CopyEnv(context.Background(), "prod", "../x", nil); err == nil {
		t.Fatal("an unknown environment was accepted")
	}
}

// The check runs after the copy and before the swap; its error keeps the
// draft and leaves nothing behind.
func TestM54CopyEnvCheckFailureKeepsDraft(t *testing.T) {
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	apply(t, a, "prod", resource(initial))
	apply(t, a, "draft", resource(initial))
	exec(t, openEnv(t, a, "draft"), `INSERT INTO orders(amount) VALUES (5)`)
	draftPath, _ := a.DBPath("draft")
	sum := fileSum(t, draftPath)
	boom := errors.New("prod moved")
	called := false
	err = a.CopyEnv(context.Background(), "prod", "draft", func() error { called = true; return boom })
	if !errors.Is(err, boom) || !called {
		t.Fatalf("err = %v called = %v", err, called)
	}
	if fileSum(t, draftPath) != sum {
		t.Fatal("draft changed")
	}
	entries, _ := os.ReadDir(filepath.Dir(draftPath))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("left behind %s", e.Name())
		}
	}
}

// A draft path that is a symlink is refused: the swap never writes through it.
func TestM54CopyEnvRefusesSymlinkedTarget(t *testing.T) {
	dir := t.TempDir()
	a, err := adapter.New(filepath.Join(dir, "app"))
	if err != nil {
		t.Fatal(err)
	}
	apply(t, a, "prod", resource(initial))
	outside := filepath.Join(dir, "outside.sqlite")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	draftPath, _ := a.DBPath("draft")
	if err := os.Symlink(outside, draftPath); err != nil {
		t.Fatal(err)
	}
	if err := a.CopyEnv(context.Background(), "prod", "draft", nil); err == nil {
		t.Fatal("a symlinked draft was replaced")
	}
	if raw, _ := os.ReadFile(outside); string(raw) != "keep" {
		t.Fatalf("outside file = %q", raw)
	}
	if info, err := os.Lstat(draftPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("draft link = %v %v", info, err)
	}
}
