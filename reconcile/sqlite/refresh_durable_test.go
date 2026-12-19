package sqlite_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	adapter "github.com/lawzava/schematic/reconcile/sqlite"
)

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

func refreshPair(t *testing.T) (*adapter.Adapter, string) {
	t.Helper()
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	apply(t, a, "prod", resource(initial))
	exec(t, openEnv(t, a, "prod"), `INSERT INTO orders(amount) VALUES (1), (2)`)
	apply(t, a, "draft", resource(initial))
	draftPath, _ := a.DBPath("draft")
	return a, draftPath
}

// Review round 1, P1: the directory is synced after settle and before the
// rename (so a removed journal cannot come back next to the new file), and
// again after the rename.
func TestM54CopyEnvSyncsTheDirectoryBeforeAndAfterTheRename(t *testing.T) {
	a, draftPath := refreshPair(t)
	old := inode(t, draftPath)
	var before, after int
	restore := adapter.SetSyncDir(func(string) error {
		if inode(t, draftPath) == old {
			before++
		} else {
			after++
		}
		return nil
	})
	defer restore()
	if err := a.CopyEnv(context.Background(), "prod", "draft", nil); err != nil {
		t.Fatal(err)
	}
	if before < 1 || after < 1 {
		t.Fatalf("directory syncs before the rename = %d, after = %d; want at least one each", before, after)
	}
}

// Review round 1, P2: a sync that fails after the rename reports that the
// database was replaced; one that fails before it leaves the draft alone.
func TestM54CopyEnvReportsAReplacementWhoseSyncFailed(t *testing.T) {
	boom := errors.New("sync failed")
	t.Run("after the rename", func(t *testing.T) {
		a, draftPath := refreshPair(t)
		old := inode(t, draftPath)
		restore := adapter.SetSyncDir(func(string) error {
			if inode(t, draftPath) != old {
				return boom
			}
			return nil
		})
		defer restore()
		err := a.CopyEnv(context.Background(), "prod", "draft", nil)
		if !errors.Is(err, boom) || !errors.Is(err, adapter.ErrReplaced) {
			t.Fatalf("err = %v, want the sync error marked as replaced", err)
		}
		if n := count(t, openEnv(t, a, "draft"), `SELECT count(*) FROM orders`); n != 2 {
			t.Fatalf("draft rows = %d, want prod's 2", n)
		}
	})
	t.Run("before the rename", func(t *testing.T) {
		a, draftPath := refreshPair(t)
		sum := fileSum(t, draftPath)
		restore := adapter.SetSyncDir(func(string) error { return boom })
		defer restore()
		err := a.CopyEnv(context.Background(), "prod", "draft", nil)
		if !errors.Is(err, boom) || errors.Is(err, adapter.ErrReplaced) {
			t.Fatalf("err = %v, want the sync error without a replacement", err)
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
	})
}

// Review round 1, P2: a prod path that is a symlink is refused, even when it
// points at a valid database.
func TestM54CopyEnvRefusesSymlinkedSource(t *testing.T) {
	dir := t.TempDir()
	other, err := adapter.New(filepath.Join(dir, "other"))
	if err != nil {
		t.Fatal(err)
	}
	apply(t, other, "prod", resource(initial))
	exec(t, openEnv(t, other, "prod"), `INSERT INTO orders(amount) VALUES (42)`)
	otherPath, _ := other.DBPath("prod")

	a, err := adapter.New(filepath.Join(dir, "app"))
	if err != nil {
		t.Fatal(err)
	}
	apply(t, a, "draft", resource(initial))
	draftPath, _ := a.DBPath("draft")
	sum := fileSum(t, draftPath)
	prodPath, _ := a.DBPath("prod")
	if err := os.Symlink(otherPath, prodPath); err != nil {
		t.Fatal(err)
	}
	err = a.CopyEnv(context.Background(), "prod", "draft", nil)
	if err == nil || errors.Is(err, adapter.ErrReplaced) {
		t.Fatalf("a symlinked prod was copied: %v", err)
	}
	if fileSum(t, draftPath) != sum {
		t.Fatal("draft changed")
	}
}
