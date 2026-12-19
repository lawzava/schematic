package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/snapshot"
)

// historyDir is the default local git history of text snapshots inside the
// data directory (M5.6).
const historyDir = "history"

// history writes the text snapshot of every applied generation, draft and
// prod, as one commit to the local history repository and stores the commit
// on the generation (decision #10). One background worker does the writing:
// the apply path only wakes it and never waits, so a slow or stuck write
// cannot hold up an apply, and a failed write never fails one (the
// generation records why instead). The queue is durable: it is the applied
// generations whose git_commit is still empty, read again on every start, and
// a commit that a crash left unrecorded is found by its generation trailer
// rather than written twice.
type history struct {
	dir     string
	project string
	store   *model.Store
	log     *slog.Logger

	wake chan struct{}
	// stall, when set, runs before each write; tests use it to hold the
	// writer.
	stall atomic.Pointer[func()]

	startOnce, closeOnce sync.Once
	cancel               context.CancelFunc
	done                 chan struct{}
	repo                 *snapshot.Repo // the worker's, opened on first use
}

func newHistory(cfg config, store *model.Store, project string, log *slog.Logger) *history {
	dir := cfg.HistoryDir
	if dir == "" {
		dir = filepath.Join(cfg.DataDir, historyDir)
	}
	h := &history{dir: dir, project: project, store: store, log: log, wake: make(chan struct{}, 1), done: make(chan struct{})}
	h.enqueue() // the first pass picks up whatever an earlier run left
	return h
}

// historyRecords is the prod generation store with the history hook: a prod
// generation that finished as applied is queued for its snapshot commit.
type historyRecords struct {
	genRecords
	hist *history
}

func (r historyRecords) Finish(ctx context.Context, id int64, applied bool, result string) error {
	if err := r.genRecords.Finish(ctx, id, applied, result); err != nil {
		return err
	}
	if applied {
		r.hist.enqueue()
	}
	return nil
}

// enqueue wakes the worker. The generation is already in the queue: it is
// applied and has no commit. It never blocks; a nil history does nothing.
func (h *history) enqueue() {
	if h == nil {
		return
	}
	select {
	case h.wake <- struct{}{}:
	default: // a pass is already due and will see it
	}
}

// start runs the worker until close.
func (h *history) start() {
	h.startOnce.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		h.cancel = cancel
		go func() {
			defer close(h.done)
			for {
				select {
				case <-ctx.Done():
					return
				case <-h.wake:
					h.drain(ctx)
				}
			}
		}()
	})
}

// close stops the worker after the write in progress, if any.
func (h *history) close() {
	h.closeOnce.Do(func() {
		if h.cancel == nil {
			return // never started
		}
		h.cancel()
		<-h.done
	})
}

// drain writes every queued generation, oldest first.
func (h *history) drain(ctx context.Context) {
	// The first pass runs at startup; opening the history there resets a
	// worktree a crash left stale, even with nothing queued. A failure here
	// is recorded on each queued generation by write.
	if _, err := os.Stat(filepath.Join(h.dir, ".git")); err == nil {
		if err := h.open(); err != nil {
			h.log.Warn("history: opening the repository", "err", err)
		}
	}
	queue, err := h.store.GenerationsAwaitingCommit(ctx, h.project)
	if err != nil {
		if ctx.Err() == nil {
			h.log.Warn("history: reading the queue", "err", err)
		}
		return
	}
	for _, g := range queue {
		if ctx.Err() != nil {
			return
		}
		if stall := h.stall.Load(); stall != nil {
			(*stall)()
		}
		commit, err := h.write(ctx, g)
		if ctx.Err() != nil {
			return // shutting down: the generation stays queued
		}
		if err != nil {
			h.log.Warn("history: the text snapshot was not written", "env", g.Env, "seq", g.Seq, "err", err)
			commit = "failed: " + err.Error()
		}
		if err := h.store.SetGenerationCommit(ctx, g.ID, commit); err != nil {
			h.log.Warn("history: recording the snapshot commit", "env", g.Env, "seq", g.Seq, "err", err)
		}
	}
}

// open opens the history, which also puts a worktree a crash left behind HEAD
// back on it.
func (h *history) open() error {
	if h.repo != nil {
		return nil
	}
	repo, err := snapshot.OpenRepo(h.dir)
	if err != nil {
		return err
	}
	h.repo = repo
	return nil
}

func (h *history) write(ctx context.Context, queued model.Generation) (string, error) {
	if err := h.open(); err != nil {
		return "", err
	}
	g, err := h.store.GetGeneration(ctx, h.project, queued.Env, queued.Seq)
	if err != nil {
		return "", err
	}
	meta := snapshot.Meta{Env: g.Env, Seq: g.Seq, Revision: g.Revision, SemanticHash: g.SemanticHash, StackVersion: g.StackVersion}
	// A crash after the commit and before git_commit was stored left the
	// commit in place. Reuse it only when its tree is this generation's.
	candidates, err := h.repo.Find(g.Env, g.Seq)
	if err != nil {
		return "", err
	}
	for _, c := range candidates {
		if h.repo.Verify(c, meta) {
			return c, nil
		}
		h.log.Warn("history: ignoring a commit that claims a generation it does not hold", "env", g.Env, "seq", g.Seq, "commit", c)
	}
	var m model.Snapshot
	if err := json.Unmarshal(g.Model, &m); err != nil {
		return "", fmt.Errorf("generation model: %w", err)
	}
	// Layout and provenance are read now; they are presentation and comments,
	// not part of the generation's hashed model.
	layout, err := h.store.Layouts(ctx, h.project)
	if err != nil {
		return "", err
	}
	var prov []model.FieldSource
	owners := make([]string, 0, len(m.Nodes)+len(m.Edges))
	for _, n := range m.Nodes {
		owners = append(owners, n.ID)
	}
	for _, e := range m.Edges {
		owners = append(owners, e.ID)
	}
	for _, o := range owners {
		rows, err := h.store.FieldSources(ctx, o)
		if err != nil {
			return "", err
		}
		prov = append(prov, rows...)
	}
	tree, err := snapshot.Export(snapshot.Input{Generation: meta, Model: m, Layout: layout, Provenance: prov})
	if err != nil {
		return "", err
	}
	// The commit carries the generation's applied time, never the wall clock.
	when, err := time.Parse(time.RFC3339Nano, g.AppliedAt)
	if err != nil {
		return "", fmt.Errorf("generation applied time %q: %w", g.AppliedAt, err)
	}
	return h.repo.Commit(tree, snapshot.Message(meta), when)
}
