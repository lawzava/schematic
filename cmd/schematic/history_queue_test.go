package main

import (
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/snapshot"
)

// reopen closes e's app and starts a new one on the same data directory, as
// after a crash or a restart.
func (e *draftEnv) reopen(historyDir string) *draftEnv {
	e.t.Helper()
	e.ui.Close()
	e.app.close()
	addr := freePort(e.t)
	opts := defaultRunOptions()
	withDraftDebounce(30 * time.Millisecond)(&opts)
	a, err := newApp(context.Background(), config{DataDir: e.dir, AppsAddr: addr, GoCache: sharedGoCache(), HistoryDir: historyDir}, "test", nil, opts)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(a.close)
	return &draftEnv{t: e.t, app: a, dir: e.dir, apps: "http://" + addr}
}

// forgetCommits clears every generation's git_commit while the app is closed:
// the state a crash leaves when it hits before the commit was recorded.
func forgetCommits(t *testing.T, dir string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, modelFile)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE generation SET git_commit = NULL`); err != nil {
		t.Fatal(err)
	}
}

// promoted is a shop promoted once: its draft generations and prod generation
// 1, all committed. It returns the commits of the last draft generation and
// of prod generation 1.
func promoted(t *testing.T) (*prodShop, string, string) {
	s := newProdShop(t)
	drafts := s.draftCommits()
	s.promote()
	return s, drafts[len(drafts)-1], s.generationCommit("prod", 1)
}

// A crash before the commit: applied generations without a commit are the
// queue, and the next start writes them, oldest first.
func TestHistoryWritesWhatACrashLeftBeforeTheCommit(t *testing.T) {
	s, _, _ := promoted(t)
	s.ui.Close()
	s.app.close()
	forgetCommits(t, s.dir)
	fresh := filepath.Join(t.TempDir(), "history") // the commits never happened
	b := s.reopen(fresh)
	drafts := b.draftCommits()
	prod := b.generationCommit("prod", 1)
	log, err := snapshot.Log(fresh)
	if err != nil || len(log) != len(drafts)+1 || log[0].Hash != prod || log[1].Hash != drafts[len(drafts)-1] {
		t.Fatalf("log = %+v %v", log, err)
	}
}

// A crash after the commit but before git_commit was stored: the next start
// finds the commits by their generation trailer and makes no duplicate.
func TestHistoryFindsWhatACrashLeftAfterTheCommit(t *testing.T) {
	s, draft, prod := promoted(t)
	s.ui.Close()
	s.app.close()
	forgetCommits(t, s.dir)
	b := s.reopen("")
	drafts := b.draftCommits()
	if got := drafts[len(drafts)-1]; got != draft {
		t.Fatalf("draft commit %s, want %s", got, draft)
	}
	if got := b.generationCommit("prod", 1); got != prod {
		t.Fatalf("prod commit %s, want %s", got, prod)
	}
	if log, err := snapshot.Log(filepath.Join(s.dir, historyDir)); err != nil || len(log) != len(drafts)+1 {
		t.Fatalf("log = %+v %v", log, err)
	}
}

// The apply path only enqueues: a stalled writer does not hold up a promote,
// and the commit follows once the writer moves again.
func TestHistoryStalledWriterDoesNotBlockTheApply(t *testing.T) {
	s := newProdShop(t)
	s.generationCommit("draft", 1)
	release := make(chan struct{})
	stalled := make(chan struct{}, 1)
	hook := func() {
		select {
		case stalled <- struct{}{}:
		default:
		}
		<-release
	}
	s.app.draft.hist.stall.Store(&hook)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	done := make(chan map[string]any, 1)
	go func() { done <- s.promote() }()
	select {
	case out := <-done:
		g := out["generation"].(map[string]any)
		if g["status"] != "applied" {
			t.Fatalf("promote = %v", out)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the promote waited for the history writer")
	}
	select {
	case <-stalled:
	case <-time.After(10 * time.Second):
		t.Fatal("the writer never picked up the prod generation")
	}
	g, err := s.app.store.GetGeneration(context.Background(), s.app.project, "prod", 1)
	if err != nil || g.Status != model.GenerationApplied || g.GitCommit != "" {
		t.Fatalf("prod generation while the writer stalls = %+v %v", g, err)
	}
	close(release)
	s.generationCommit("prod", 1)
}

// The server holds the data directory for its lifetime: restore refuses while
// it runs and works once it stopped, and a server does not start while a
// restore holds the directory.
func TestDataDirLockKeepsRestoreAndServerApart(t *testing.T) {
	s, _, prod := promoted(t)
	history := filepath.Join(s.dir, historyDir)
	err := runRestore(context.Background(), []string{"-data", s.dir, "-history", history, "-from", prod}, env(nil), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("restore with the server running: %v", err)
	}
	other := filepath.Join(t.TempDir(), "other")
	if _, err := newApp(context.Background(), config{DataDir: s.dir, AppsAddr: "", HistoryDir: other}, "test", nil, defaultRunOptions()); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("a second server on the same directory: %v", err)
	}
	s.ui.Close()
	s.app.close()
	if err := runRestore(context.Background(), []string{"-data", s.dir, "-history", history, "-from", prod}, env(nil), io.Discard); err != nil {
		t.Fatalf("restore with the server stopped: %v", err)
	}
	unlock, err := lockDataDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newApp(context.Background(), config{DataDir: s.dir}, "test", nil, defaultRunOptions()); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("a server while a restore holds the directory: %v", err)
	}
	unlock()
}
