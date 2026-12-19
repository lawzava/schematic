package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	adapter "github.com/lawzava/schematic/reconcile/sqlite"
)

// victim makes a directory outside the snapshot tree that looks like a
// snapshot root holding one snapshot, and returns it.
func victim(t *testing.T) string {
	t.Helper()
	out := t.TempDir()
	snap := filepath.Join(out, "g000001")
	if err := os.MkdirAll(snap, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap, "prod.sqlite"), []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	return out
}

func stillThere(t *testing.T, out string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, "g000001", "prod.sqlite"))
	if err != nil || string(b) != "precious" {
		t.Fatalf("a file outside the snapshot tree was touched: %q %v", b, err)
	}
}

// A snapshot root, or an ancestor of it, that is a symlink is refused: neither
// a snapshot nor a prune follows it out of the data directory.
func TestSnapshotsRefuseASymlinkedRoot(t *testing.T) {
	for _, level := range []string{"snapshots", "prod"} {
		t.Run(level, func(t *testing.T) {
			dir := t.TempDir()
			a, err := adapter.New(dir)
			if err != nil {
				t.Fatal(err)
			}
			db := openWAL(t, a, "prod")
			exec(t, db, `CREATE TABLE t (id INTEGER)`)
			out := victim(t)
			if level == "snapshots" {
				if err := os.Symlink(out, filepath.Join(dir, "snapshots")); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.MkdirAll(filepath.Join(dir, "snapshots"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(out, filepath.Join(dir, "snapshots", "prod")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.PruneSnapshots("prod", 0); err == nil {
				t.Error("prune followed a symlinked root")
			}
			stillThere(t, out)
			if _, err := a.Snapshot(context.Background(), "prod", "g000002"); err == nil {
				t.Error("snapshot followed a symlinked root")
			}
			stillThere(t, out)
			if _, err := os.Stat(filepath.Join(out, "g000002")); err == nil {
				t.Error("a snapshot was written through the symlink")
			}
		})
	}
}

// Inside a real root, an entry that is a symlink, or is not named g<seq>, is
// never removed and never followed.
func TestPruneIgnoresSymlinkedAndForeignEntries(t *testing.T) {
	dir := t.TempDir()
	a, err := adapter.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	db := openWAL(t, a, "prod")
	exec(t, db, `CREATE TABLE t (id INTEGER)`)
	if _, err := a.Snapshot(context.Background(), "prod", "g000001"); err != nil {
		t.Fatal(err)
	}
	out := victim(t)
	root := filepath.Join(dir, "snapshots", "prod")
	if err := os.Symlink(filepath.Join(out, "g000001"), filepath.Join(root, "g000002")); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(root, "backup")
	if err := os.MkdirAll(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, "prod.sqlite"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PruneSnapshots("prod", 0); err != nil {
		t.Fatal(err)
	}
	stillThere(t, out)
	if _, err := os.Lstat(filepath.Join(root, "g000002")); err != nil {
		t.Errorf("the symlink entry was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(foreign, "prod.sqlite")); err != nil {
		t.Errorf("a foreign directory was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "g000001")); err == nil {
		t.Error("the real, unprotected snapshot was not pruned")
	}
}
