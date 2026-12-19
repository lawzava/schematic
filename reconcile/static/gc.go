package static

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Called only with the environment flock held, after the active link switches.
// Retain the actual predecessor, independent of generation names or timestamps.
func collectGenerations(dir, active, previous string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == active || name == previous {
			continue
		}
		if strings.HasPrefix(name, "gen-") || strings.HasPrefix(name, ".stage-") {
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

func touchCached(name string) error {
	now := time.Now()
	return os.Chtimes(name, now, now)
}

// Open and touch under the shared cache flock. Once open, an eviction cannot
// invalidate this reader's descriptor, even from another environment/process.
func (a *Adapter) openCached(ctx context.Context, digest string) (*os.File, error) {
	dir := filepath.Join(a.opts.RootDir, "cache")
	unlock, err := lockFile(ctx, filepath.Join(dir, ".lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	name := filepath.Join(dir, digest)
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	if err = touchCached(name); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// The cache flock serializes publication and eviction across both environments.
// In-progress downloads/packs are private temporary files, not LRU entries.
func (a *Adapter) collectCache(published string) error {
	dir := filepath.Join(a.opts.RootDir, "cache")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type artifact struct {
		name string
		size int64
		used time.Time
	}
	var artifacts []artifact
	var total int64
	for _, entry := range entries {
		if !validSHA(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("static: invalid cache entry")
		}
		total += info.Size()
		artifacts = append(artifacts, artifact{entry.Name(), info.Size(), info.ModTime()})
	}
	slices.SortFunc(artifacts, func(a, b artifact) int {
		if c := a.used.Compare(b.used); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	for _, artifact := range artifacts {
		if total <= a.opts.MaxCacheBytes {
			break
		}
		if artifact.name == published {
			continue
		}
		if err := os.Remove(filepath.Join(dir, artifact.name)); err != nil {
			return err
		}
		total -= artifact.size
	}
	return nil
}
