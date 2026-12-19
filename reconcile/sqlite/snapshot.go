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
	"regexp"
	"slices"
	"strings"
)

// Pre-promote snapshots (M5.2, decisions #21 and #32).
//
// A snapshot is a consistent copy of an environment's app database, made with
// VACUUM INTO. That statement reads through one SQLite read transaction, so the
// copy is a single committed state even while writers commit to a WAL database
// (or wait on a rollback-journal one); a raw file copy of a live database can
// miss the WAL and tear. Snapshots live in <data dir>/snapshots/<env>/g<seq>/
// and are private: directories 0700, files 0600. They are for manual recovery
// only; nothing here restores one (decision #5).
//
// Everything that creates or deletes goes through an os.Root on the snapshot
// root, opened one component at a time with each component checked to be a plain
// directory (never a symlink), so a planted symlink can neither redirect a
// snapshot nor make retention delete outside the tree.

// snapshotsDir is the directory under the adapter's data dir that holds the
// snapshots of every environment.
const snapshotsDir = "snapshots"

// labelRE is the name of a snapshot: g and a sequence number. Zero-padded
// labels sort oldest first.
var labelRE = regexp.MustCompile(`^g[0-9]+$`)

// SnapshotUse is what the snapshots of an environment take on disk.
type SnapshotUse struct {
	// Count and Bytes are what remains after the call.
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
	// Removed is how many a prune deleted. Keep is the newest-N bound it used.
	Removed int `json:"removed"`
	Keep    int `json:"keep"`
}

// openSnapshotRoot opens <data>/snapshots/<env>. Each component is checked with
// Lstat and must be a directory, not a symlink. With create, missing components
// are made 0700; without it a missing one is fs.ErrNotExist. It returns the
// root and its path as references are written.
func (a *Adapter) openSnapshotRoot(env string, create bool) (*os.Root, string, error) {
	if _, err := a.DBPath(env); err != nil {
		return nil, "", err
	}
	cur, err := os.OpenRoot(a.dataDir)
	if err != nil {
		return nil, "", err
	}
	path := a.dataDir
	for _, part := range []string{snapshotsDir, env} {
		info, err := cur.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) && create {
			if err = cur.Mkdir(part, 0o700); err == nil {
				info, err = cur.Lstat(part)
			}
		}
		if err != nil {
			cur.Close()
			return nil, "", err
		}
		if !info.IsDir() {
			cur.Close()
			return nil, "", fmt.Errorf("snapshot path %s is not a plain directory (a symlink or a file): refusing to use it", filepath.Join(path, part))
		}
		next, err := cur.OpenRoot(part)
		cur.Close()
		if err != nil {
			return nil, "", err
		}
		cur, path = next, filepath.Join(path, part)
	}
	return cur, path, nil
}

// Snapshot copies the environment's database into a new directory named label
// (g and a sequence number, zero-padded so labels sort oldest first) and returns
// that directory, the reference to store with a generation. An environment with
// no database yet has nothing to copy: the reference is empty and nothing is
// created. A label that exists is refused, and so is a snapshot root that is or
// passes through a symlink. Nothing is left behind on failure.
func (a *Adapter) Snapshot(ctx context.Context, env, label string) (string, error) {
	if !labelRE.MatchString(label) {
		return "", fmt.Errorf("snapshot label %q is not allowed", label)
	}
	if _, err := a.DBPath(env); err != nil {
		return "", err
	}
	src, _ := a.DBPath(env)
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := os.Stat(src); os.IsNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	root, rootPath, err := a.openSnapshotRoot(env, true)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if _, err := root.Lstat(label); err == nil {
		return "", fmt.Errorf("snapshot %s already exists", label)
	}
	// Build in a hidden directory and rename it into place, so a crash never
	// leaves something that looks like a finished snapshot.
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	tmp := ".partial-" + hex.EncodeToString(rnd[:])
	if err := root.Mkdir(tmp, 0o700); err != nil {
		return "", err
	}
	done := false
	defer func() {
		if !done {
			_ = root.RemoveAll(tmp)
		}
	}()
	if err := a.vacuumInto(ctx, env, root, rootPath, filepath.Join(tmp, env+".sqlite")); err != nil {
		return "", err
	}
	if err := root.Rename(tmp, label); err != nil {
		return "", err
	}
	done = true
	return filepath.Join(rootPath, label), nil
}

// vacuumInto writes a consistent copy of env's database to name inside root
// (rootPath is root's path), private (0600) and synced. The caller holds a.mu
// and removes name if this fails. Snapshots and the draft refresh share it.
func (a *Adapter) vacuumInto(ctx context.Context, env string, root *os.Root, rootPath, name string) error {
	db, err := a.open(ctx, env)
	if err != nil {
		return err
	}
	defer db.Close()
	// VACUUM INTO takes a path, so SQLite re-walks it outside os.Root: a
	// process that swaps a component for a symlink between the caller's
	// checks and this call could redirect the copy. Accepted: the data dir is
	// private to the service user, and any process able to change it can
	// already read the live database directly, so the race exposes nothing
	// new. The confined checks stop accidental and pre-existing links.
	if _, err := db.ExecContext(ctx, "VACUUM INTO "+literal(filepath.Join(rootPath, name))); err != nil {
		return fmt.Errorf("copy %s database: %w", env, err)
	}
	if err := root.Chmod(name, 0o600); err != nil {
		return err
	}
	return syncFile(root, name)
}

func syncFile(root *os.Root, name string) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// PruneSnapshots deletes every snapshot of env except the newest keep and the
// ones named in protect (references as Snapshot returned them), then reports
// what remains. Only plain directories named g<seq> that hold the environment's
// database file are considered; anything else, including a symlink, is left
// alone. A snapshot root that is or passes through a symlink is an error and
// nothing is deleted.
func (a *Adapter) PruneSnapshots(env string, keep int, protect ...string) (SnapshotUse, error) {
	use := SnapshotUse{Keep: keep}
	a.mu.Lock()
	defer a.mu.Unlock()
	root, rootPath, err := a.openSnapshotRoot(env, false)
	if errors.Is(err, fs.ErrNotExist) {
		return use, nil
	}
	if err != nil {
		return use, err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return use, err
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return use, err
	}
	var names []string
	for _, e := range entries {
		// DirEntry.Type does not follow a symlink, so a link is not a directory here.
		if !e.Type().IsDir() || !labelRE.MatchString(e.Name()) {
			continue
		}
		if info, err := root.Lstat(filepath.Join(e.Name(), env+".sqlite")); err != nil || !info.Mode().IsRegular() {
			continue
		}
		names = append(names, e.Name())
	}
	// Oldest first: a shorter label is an older sequence number.
	slices.SortFunc(names, func(x, y string) int {
		if len(x) != len(y) {
			return len(x) - len(y)
		}
		return strings.Compare(x, y)
	})
	protected := map[string]bool{}
	for _, p := range protect {
		if p != "" {
			protected[filepath.Clean(p)] = true
		}
	}
	if keep < 0 {
		keep = 0
	}
	var firstErr error
	for i, name := range names {
		if i >= len(names)-keep || protected[filepath.Join(rootPath, name)] {
			use.Count++
			use.Bytes += dirSize(root, name)
			continue
		}
		if err := root.RemoveAll(name); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			use.Count++
			use.Bytes += dirSize(root, name)
			continue
		}
		use.Removed++
	}
	return use, firstErr
}

func dirSize(root *os.Root, name string) int64 {
	d, err := root.Open(name)
	if err != nil {
		return 0
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return 0
	}
	var n int64
	for _, e := range entries {
		if info, err := e.Info(); err == nil && !e.IsDir() {
			n += info.Size()
		}
	}
	return n
}
