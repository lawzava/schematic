package sqlite

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Draft data refresh (M5.4, decisions #13, #17 and #32): the draft's app
// database is replaced by a consistent copy of prod's. The copy is a VACUUM
// INTO (the snapshot code) into a hidden file next to the target, synced, then
// renamed over the target and the directory synced, so a crash leaves either
// the old draft or the whole copy, never a mix. Every create, rename and
// remove goes through an os.Root on the data directory, and a target that is
// not a plain file (a symlink) is refused.
//
// CopyEnv does not stop other users of the target file. The caller pauses
// every handle on it (the Data API, logic and code nodes) and closes them
// before the swap, so nothing writes to the old file afterwards.

// ErrNoSource is returned by CopyEnv when the source environment has no
// database yet (prod before its first promote).
var ErrNoSource = errors.New("sqlite: the source environment has no app database yet")

// sidecars are the files SQLite keeps next to a database while it is in use
// or after a crash: a hot rollback journal and the write-ahead log.
var sidecars = []string{"-journal", "-wal"}

// CopyEnv replaces the database of env to with a consistent copy of env
// from's. from is only read. check, when set, runs after the copy is complete
// and durable and before the swap; its error cancels the swap. An error that
// wraps ErrReplaced came after the swap: the target holds the copy. On any
// other error the target is unchanged and nothing is left behind.
func (a *Adapter) CopyEnv(ctx context.Context, from, to string, check func() error) error {
	src, err := a.DBPath(from)
	if err != nil {
		return err
	}
	if _, err := a.DBPath(to); err != nil {
		return err
	}
	if from == to {
		return fmt.Errorf("cannot copy the %s database onto itself", from)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	root, err := os.OpenRoot(a.dataDir)
	if err != nil {
		return err
	}
	defer root.Close()
	// The source is opened by path outside the root (SQLite), so it must be a
	// plain file here: a symlink could point at any database.
	if info, err := root.Lstat(filepath.Base(src)); errors.Is(err, fs.ErrNotExist) {
		return ErrNoSource
	} else if err != nil {
		return err
	} else if !info.Mode().IsRegular() {
		return fmt.Errorf("the %s database is not a plain file (a symlink or a directory): refusing to copy it", from)
	}
	target := to + ".sqlite"
	if info, err := root.Lstat(target); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("the %s database is not a plain file (a symlink or a directory): refusing to replace it", to)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := ".refresh-" + hex.EncodeToString(rnd[:]) + ".sqlite"
	done := false
	defer func() {
		if !done {
			_ = root.Remove(tmp)
		}
	}()
	if err := a.vacuumInto(ctx, from, root, a.dataDir, tmp); err != nil {
		return err
	}
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	if err := a.settle(ctx, root, to); err != nil {
		return err
	}
	// Make the removal of any journal settle recovered durable before the
	// rename: a crash must not bring it back next to the new file, where
	// SQLite would replay it over the copy.
	if err := syncDir(a, func() error { return syncFile(root, ".") }); err != nil {
		return err
	}
	if err := root.Rename(tmp, target); err != nil {
		return err
	}
	done = true
	// The rename is durable once the directory is. The target is replaced
	// either way, so the caller must treat it as replaced.
	if err := syncDir(a, func() error { return syncFile(root, ".") }); err != nil {
		return fmt.Errorf("%w, but syncing the directory failed: %w", ErrReplaced, err)
	}
	return nil
}

// settle makes sure no journal or write-ahead log of the target survives the
// swap: SQLite would apply it to the new file. With every handle closed there
// is none; one left by a crash is recovered by opening the database once.
func (a *Adapter) settle(ctx context.Context, root *os.Root, env string) error {
	present := func() bool {
		for _, s := range sidecars {
			if _, err := root.Lstat(env + ".sqlite" + s); err == nil {
				return true
			}
		}
		return false
	}
	if !present() {
		return nil
	}
	db, err := a.open(ctx, env)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "SELECT count(*) FROM sqlite_schema")
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("recover the %s database before the refresh: %w", env, err)
	}
	if present() {
		return fmt.Errorf("the %s database is still in use: refusing to replace it", env)
	}
	return nil
}

// ErrReplaced marks a CopyEnv error that came after the target was replaced.
var ErrReplaced = errors.New("sqlite: the database was replaced")

// syncDir syncs the data directory; tests replace it to observe or fail one.
var syncDir = func(_ *Adapter, sync func() error) error { return sync() }
