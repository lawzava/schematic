package sqlite_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	adapter "github.com/lawzava/schematic/reconcile/sqlite"
	_ "modernc.org/sqlite"
)

// openWAL opens prod's database file the way a live writer does.
func openWAL(t *testing.T, a *adapter.Adapter, env string) *sql.DB {
	t.Helper()
	path, err := a.DBPath(env)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// M5.2: a snapshot is a consistent copy even while a writer commits to the live
// WAL database. Every transaction of the writer adds one row to two tables, so a
// consistent copy has equal counts and an intact database.
func TestSnapshotIsConsistentWhileWritersCommit(t *testing.T) {
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db := openWAL(t, a, "prod")
	exec(t, db, `CREATE TABLE a (id INTEGER PRIMARY KEY, v TEXT)`)
	exec(t, db, `CREATE TABLE b (id INTEGER PRIMARY KEY, v TEXT)`)
	for i := 0; i < 50; i++ {
		exec(t, db, fmt.Sprintf(`INSERT INTO a(v) VALUES('seed%d')`, i))
		exec(t, db, fmt.Sprintf(`INSERT INTO b(v) VALUES('seed%d')`, i))
	}
	var stop atomic.Bool
	var wg sync.WaitGroup
	var writes atomic.Int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; !stop.Load(); i++ {
			tx, err := db.Begin()
			if err != nil {
				return
			}
			_, e1 := tx.Exec(`INSERT INTO a(v) VALUES (?)`, fmt.Sprint("w", i))
			_, e2 := tx.Exec(`INSERT INTO b(v) VALUES (?)`, fmt.Sprint("w", i))
			if e1 != nil || e2 != nil || tx.Commit() != nil {
				_ = tx.Rollback()
				continue
			}
			writes.Add(1)
		}
	}()
	defer func() { stop.Store(true); wg.Wait() }()

	for round := 0; round < 5; round++ {
		before := writes.Load()
		ref, err := a.Snapshot(context.Background(), "prod", fmt.Sprintf("g%06d", round+1))
		if err != nil {
			t.Fatalf("snapshot %d: %v", round, err)
		}
		for writes.Load() == before { // let the writer move on between snapshots
		}
		files, err := filepath.Glob(filepath.Join(ref, "*.sqlite"))
		if err != nil || len(files) != 1 || filepath.Base(files[0]) != "prod.sqlite" {
			t.Fatalf("snapshot files = %v %v", files, err)
		}
		copyDB, err := sql.Open("sqlite", files[0])
		if err != nil {
			t.Fatal(err)
		}
		var check string
		if err := copyDB.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
			t.Fatalf("integrity_check = %q %v", check, err)
		}
		na, nb := count(t, copyDB, `SELECT count(*) FROM a`), count(t, copyDB, `SELECT count(*) FROM b`)
		copyDB.Close()
		if na != nb || na < 50 {
			t.Fatalf("snapshot %d is torn: a=%d b=%d", round, na, nb)
		}
	}
}

// The snapshot holds exactly the rows prod had when it ran, and nothing later.
func TestSnapshotEqualsTheRowsAtThatMoment(t *testing.T) {
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db := openWAL(t, a, "prod")
	exec(t, db, `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`)
	exec(t, db, `INSERT INTO t(v) VALUES ('one'), ('two')`)
	ref, err := a.Snapshot(context.Background(), "prod", "g000001")
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO t(v) VALUES ('three')`)
	exec(t, db, `DELETE FROM t WHERE v = 'one'`)

	snap, err := sql.Open("sqlite", filepath.Join(ref, "prod.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	rows, err := snap.Query(`SELECT v FROM t ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var v string
		_ = rows.Scan(&v)
		got = append(got, v)
	}
	rows.Close()
	if len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Fatalf("snapshot rows = %v", got)
	}
	// Private files: the directory 0700, the database 0600.
	for path, want := range map[string]os.FileMode{ref: 0o700, filepath.Join(ref, "prod.sqlite"): 0o600} {
		st, err := os.Stat(path)
		if err != nil || st.Mode().Perm() != want {
			t.Errorf("%s mode = %v %v, want %v", path, st, err, want)
		}
	}
	if _, err := a.Snapshot(context.Background(), "prod", "g000001"); err == nil {
		t.Error("a snapshot overwrote an earlier one with the same label")
	}
}

// A prod that has no database yet has nothing to copy: no reference, no error,
// and no file is created.
func TestSnapshotOfAMissingDatabaseIsEmpty(t *testing.T) {
	dir := t.TempDir()
	a, err := adapter.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := a.Snapshot(context.Background(), "prod", "g000001")
	if err != nil || ref != "" {
		t.Fatalf("snapshot = %q %v", ref, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "prod.sqlite")); !os.IsNotExist(err) {
		t.Errorf("the snapshot created prod.sqlite: %v", err)
	}
}

func TestSnapshotRejectsBadLabelsAndEnvironments(t *testing.T) {
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db := openWAL(t, a, "prod")
	exec(t, db, `CREATE TABLE t (id INTEGER)`)
	for _, label := range []string{"", "../escape", "a/b", ".hidden"} {
		if _, err := a.Snapshot(context.Background(), "prod", label); err == nil {
			t.Errorf("label %q accepted", label)
		}
	}
	if _, err := a.Snapshot(context.Background(), "staging", "g1"); err == nil {
		t.Error("an unknown environment was accepted")
	}
}

// Retention keeps the newest N, plus the protected snapshots, and reports what
// remains.
func TestPruneSnapshotsKeepsNewestAndProtected(t *testing.T) {
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db := openWAL(t, a, "prod")
	exec(t, db, `CREATE TABLE t (id INTEGER)`)
	var refs []string
	for i := 1; i <= 6; i++ {
		ref, err := a.Snapshot(context.Background(), "prod", fmt.Sprintf("g%06d", i))
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	use, err := a.PruneSnapshots("prod", 2, refs[0]) // protect the oldest
	if err != nil {
		t.Fatal(err)
	}
	if use.Count != 3 || use.Removed != 3 || use.Bytes <= 0 || use.Keep != 2 {
		t.Fatalf("use = %+v", use)
	}
	for i, ref := range refs {
		_, err := os.Stat(ref)
		kept := i == 0 || i >= 4
		if kept != (err == nil) {
			t.Errorf("snapshot %d kept=%v, stat err %v", i+1, kept, err)
		}
	}
	// Pruning again changes nothing; a zero keep still never removes protected.
	use, err = a.PruneSnapshots("prod", 2, refs[0])
	if err != nil || use.Count != 3 || use.Removed != 0 {
		t.Fatalf("second prune = %+v %v", use, err)
	}
	use, err = a.PruneSnapshots("prod", 0, refs[5])
	if err != nil || use.Count != 1 {
		t.Fatalf("keep 0 = %+v %v", use, err)
	}
	// A directory that is not a snapshot is left alone.
	other := filepath.Join(filepath.Dir(refs[0]), "notes")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PruneSnapshots("prod", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("prune removed a directory that is not a snapshot: %v", err)
	}
}
