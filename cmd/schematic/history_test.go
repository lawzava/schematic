package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/lawzava/schematic/api"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/snapshot"
)

var commitHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

// generationCommit waits for a generation's text snapshot to be committed and
// returns the commit.
func (e *draftEnv) generationCommit(env string, seq int64) string {
	e.t.Helper()
	var g model.Generation
	e.waitFor(env+" generation's snapshot commit", 10*time.Second, func() bool {
		var err error
		g, err = e.app.store.GetGeneration(context.Background(), e.app.project, env, seq)
		return err == nil && g.GitCommit != ""
	})
	if !commitHash.MatchString(g.GitCommit) {
		e.t.Fatalf("%s generation %d git_commit = %q", env, seq, g.GitCommit)
	}
	return g.GitCommit
}

// draftCommits waits for the snapshot commit of every draft generation and
// returns them, oldest first. How many there are depends on how the loop's
// debounce grouped the edits.
func (e *draftEnv) draftCommits() []string {
	e.t.Helper()
	var out []string
	for _, g := range e.draftGenerations() {
		out = append(out, e.generationCommit("draft", g.Seq))
	}
	if len(out) == 0 {
		e.t.Fatal("the draft has no generation")
	}
	return out
}

// M5.6: each draft apply and each promote records a generation, and each
// generation becomes one commit of its text snapshot in <data>/history.
func TestHistoryCommitsOneSnapshotPerGeneration(t *testing.T) {
	s := newProdShop(t)
	drafts := s.draftCommits()
	draft := drafts[len(drafts)-1]
	s.promote()
	prod := s.generationCommit("prod", 1)
	dir := filepath.Join(s.dir, historyDir)
	log, err := snapshot.Log(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != len(drafts)+1 || log[0].Hash != prod || log[1].Hash != draft || log[0].Author != "schematic" {
		t.Fatalf("log = %+v, want prod %s then draft %s", log, prod, draft)
	}
	g, err := s.app.store.GetGeneration(context.Background(), s.app.project, "prod", 1)
	if err != nil {
		t.Fatal(err)
	}
	applied, _ := time.Parse(time.RFC3339Nano, g.AppliedAt)
	if !log[0].When.Equal(applied.Truncate(time.Second)) {
		t.Fatalf("commit time %v, applied at %v", log[0].When, g.AppliedAt)
	}
	tree, err := snapshot.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := snapshot.Parse(tree)
	if err != nil {
		t.Fatal(err)
	}
	if p.Generation.Env != "prod" || p.Generation.SemanticHash != g.SemanticHash {
		t.Fatalf("worktree snapshot = %+v", p.Generation)
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("history mode = %v %v", st, err)
	}
}

// A history that cannot be written never fails the apply: the generation
// records why.
func TestHistoryWriteFailureDoesNotFailTheApply(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newDraftEnvWith(t, func(c *config) { c.HistoryDir = blocked })
	e.apply(model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)})
	e.draftApplied()
	var g model.Generation
	e.waitFor("the failure to be recorded", 10*time.Second, func() bool {
		var err error
		g, err = e.app.store.GetGeneration(context.Background(), e.app.project, "draft", 1)
		return err == nil && g.GitCommit != ""
	})
	if g.Status != model.GenerationApplied || !strings.HasPrefix(g.GitCommit, "failed: ") {
		t.Fatalf("generation = %+v", g)
	}
	e.promote() // prod applies too
}

// M12 end to end: a secret set for both environments and named by an
// integration survives a draft apply, a promote, the text snapshots and a
// prompt without its value reaching the snapshot tree, any git object, the
// generation rows, the op payloads or the prompt.
func TestM12SecretStaysOutOfSnapshotsGitAndPrompts(t *testing.T) {
	e := newDraftEnv(t)
	ctx := context.Background()
	secret := "key-" + "m56-7f3a9c2e5b1d4068"
	for _, env := range []string{"draft", "prod"} {
		if err := e.app.store.SetEnvSecret(ctx, e.app.project, env, "MAIL_KEY", secret); err != nil {
			t.Fatal(err)
		}
	}
	e.apply(model.NodeAdd{Kind: "integration", Slug: "mail", Config: json.RawMessage(`{"preset":"email","from":"App <app@example.test>","credentials":{"apiKey":"MAIL_KEY"}}`)})
	e.draftApplied()
	e.generationCommit("draft", 1)
	e.promote()
	e.generationCommit("prod", 1)

	check := func(where string, b []byte) {
		t.Helper()
		if bytes.Contains(b, []byte(secret)) {
			t.Errorf("the secret value is in %s", where)
		}
	}
	// The snapshot tree names the secret only.
	dir := filepath.Join(e.dir, historyDir)
	tree, err := snapshot.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(tree[".schematic/blocks/mail.yaml"], []byte("apiKey: MAIL_KEY")) {
		t.Fatalf("mail.yaml = %s", tree[".schematic/blocks/mail.yaml"])
	}
	for p, b := range tree {
		check(p, b)
	}
	// Every git object, decompressed, and every file of the repository.
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	objs, err := repo.Storer.IterEncodedObjects(plumbing.AnyObject)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	if err := objs.ForEach(func(o plumbing.EncodedObject) error {
		rd, err := o.Reader()
		if err != nil {
			return err
		}
		defer rd.Close()
		b, err := io.ReadAll(rd)
		check("git object "+o.Hash().String(), b)
		n++
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n < 6 {
		t.Fatalf("only %d git objects", n)
	}
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		check(p, b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Every generation row, every column.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(e.dir, modelFile)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var rows string
	if err := db.QueryRow(`SELECT group_concat(id || seq || env || revision || semantic_hash || model || stack_version || plan || status || result || COALESCE(git_commit,'') || COALESCE(db_snapshot_ref,''), '|') FROM generation`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rows, "MAIL_KEY") {
		t.Fatalf("generation rows = %s", rows)
	}
	check("the generation rows", []byte(rows))
	// Op payloads.
	recs, err := e.app.store.Timeline(ctx, e.app.project, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		check("op payload", r.Payload)
	}
	// The prompt, assembled by the server's prompt loop over the same model.
	f := fake.New(fake.Demo)
	reg := kinds.New()
	srv := httptest.NewServer(api.New(api.Config{
		Version: "test", Model: e.app.store, Live: e.app.live, Registry: reg, DefaultProject: e.app.project,
		LLM: &api.LLMConfig{Fake: f},
	}))
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/api/projects/"+e.app.project+"/prompt", "application/json",
		strings.NewReader(`{"actor":{"type":"user","session":"tab-1"},"text":"sign in"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("prompt = %d %s", resp.StatusCode, body)
	}
	reqs, err := json.Marshal(f.Requests())
	if err != nil || len(f.Requests()) == 0 || !bytes.Contains(reqs, []byte("MAIL_KEY")) {
		t.Fatalf("prompt requests = %s %v", reqs, err)
	}
	check("the prompt", reqs)
	check("the prompt answer", body)
}

// `schematic restore` rebuilds a fresh data directory's model from a commit
// of another installation's history, or from a snapshot directory, and
// refuses an edited one.
func TestRestoreCommand(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	commit := s.generationCommit("prod", 1)
	g, err := s.app.store.GetGeneration(context.Background(), s.app.project, "prod", 1)
	if err != nil {
		t.Fatal(err)
	}
	history := filepath.Join(s.dir, historyDir)

	restoreInto := func(t *testing.T, args ...string) (string, string, error) {
		t.Helper()
		data := filepath.Join(t.TempDir(), "data")
		var out bytes.Buffer
		err := runRestore(context.Background(), append([]string{"-data", data}, args...), env(nil), &out)
		if err != nil {
			return "", out.String(), err
		}
		store, err := model.Open(filepath.Join(data, modelFile))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ps, err := store.ListProjects(context.Background())
		if err != nil || len(ps) != 1 {
			t.Fatalf("projects = %v %v", ps, err)
		}
		h, err := store.SemanticHash(context.Background(), ps[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		return h, out.String(), nil
	}

	t.Run("from a commit", func(t *testing.T) {
		h, out, err := restoreInto(t, "-history", history, "-from", commit[:12])
		if err != nil {
			t.Fatal(err)
		}
		if h != g.SemanticHash || !strings.Contains(out, "prod generation 1") {
			t.Fatalf("hash %s, want %s; output %q", h, g.SemanticHash, out)
		}
	})
	t.Run("from a directory", func(t *testing.T) {
		h, _, err := restoreInto(t, "-from", history)
		if err != nil || h != g.SemanticHash {
			t.Fatalf("hash %s (%v), want %s", h, err, g.SemanticHash)
		}
	})
	t.Run("an edited directory is refused", func(t *testing.T) {
		dir := t.TempDir()
		tree, err := snapshot.ReadDir(history)
		if err != nil {
			t.Fatal(err)
		}
		for p, b := range tree {
			full := filepath.Join(dir, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(p, "blocks/shop.yaml") {
				b = bytes.Replace(b, []byte("name: orders"), []byte("name: invoices"), 1)
			}
			if err := os.WriteFile(full, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		_, _, err = restoreInto(t, "-from", dir)
		if err == nil || !strings.Contains(err.Error(), ".schematic/blocks/shop.yaml was edited") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("usage", func(t *testing.T) {
		if err := runRestore(context.Background(), nil, env(nil), io.Discard); err == nil || !strings.Contains(err.Error(), "-from") {
			t.Fatalf("err = %v", err)
		}
	})
}

// draftGenerations lists the draft's generations, oldest first.
func (e *draftEnv) draftGenerations() []model.Generation {
	e.t.Helper()
	gens, err := e.app.store.ListGenerations(context.Background(), e.app.project, "draft", 200)
	if err != nil {
		e.t.Fatal(err)
	}
	slices.Reverse(gens)
	return gens
}

// M8 and section 6.3: every draft apply of a changed model records a draft
// generation, and each one becomes its own commit in <data>/history whose
// snapshot carries that generation's semantic hash.
func TestM8EveryDraftApplyRecordsAGenerationAndACommit(t *testing.T) {
	e := newDraftEnv(t)
	e.draftApplied() // the first pass applies the empty model
	if gens := e.draftGenerations(); len(gens) != 1 || gens[0].Revision != 0 {
		t.Fatalf("draft generations after the first apply = %+v", gens)
	}
	items := `{"id":"t-items","name":"items","columns":[{"id":"c-qty","name":"qty","type":"integer","nullable":true}]}`
	notes := `{"id":"t-notes","name":"notes","columns":[{"id":"c-body","name":"body","type":"text","nullable":true}]}`
	res := e.apply(model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)})
	e.draftApplied()
	e.apply(model.NodeConfigure{ID: res.IDs[0], Patch: tablesConfig(ordersTable, items)})
	e.draftApplied()
	e.apply(model.NodeConfigure{ID: res.IDs[0], Patch: tablesConfig(ordersTable, items, notes)})
	e.draftApplied()

	gens := e.draftGenerations()
	if len(gens) != 4 {
		t.Fatalf("draft generations = %+v, want 4", gens)
	}
	dir := filepath.Join(e.dir, historyDir)
	hashes := map[string]bool{}
	for i, g := range gens {
		if g.Seq != int64(i+1) || g.Revision != int64(i) || g.Status != model.GenerationApplied || g.StackVersion != compile.StackVersion || g.Plan == "" || g.Result == "" {
			t.Fatalf("draft generation %d = %+v", i+1, g)
		}
		hashes[g.SemanticHash] = true
		commit := e.generationCommit("draft", g.Seq)
		tree, err := snapshot.ReadCommit(dir, commit)
		if err != nil {
			t.Fatal(err)
		}
		p, err := snapshot.Parse(tree)
		if err != nil {
			t.Fatal(err)
		}
		if p.Generation.Env != "draft" || p.Generation.Seq != g.Seq || p.Generation.SemanticHash != g.SemanticHash {
			t.Fatalf("commit of draft generation %d holds %+v", g.Seq, p.Generation)
		}
	}
	if len(hashes) != 4 {
		t.Fatalf("draft generations share a semantic hash: %+v", gens)
	}
	if !strings.Contains(gens[1].Plan, "[safe]") || !strings.HasPrefix(gens[1].Result, "Applied ") {
		t.Fatalf("draft generation 2 plan %q, result %q", gens[1].Plan, gens[1].Result)
	}
	log, err := snapshot.Log(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != 4 {
		t.Fatalf("history has %d commits, want 4", len(log))
	}
	for i, c := range log {
		if want := fmt.Sprintf("Schematic-Generation: draft/%d\n", 4-i); !strings.Contains(c.Message, want) {
			t.Fatalf("commit %d message %q, want trailer %q", i, c.Message, want)
		}
	}
}

// M1: a layout-only change makes no revision and no draft generation, even
// when a pass runs over the unchanged model.
func TestM1LayoutOnlyChangeRecordsNoDraftGeneration(t *testing.T) {
	e := newDraftEnv(t)
	res := e.apply(model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)})
	e.draftApplied()
	before, head := e.draftGenerations(), e.head()
	e.apply(model.LayoutSet{NodeID: res.IDs[0], X: 40, Y: 80, W: 200, H: 120})
	seq := e.app.draft.loop.Status().Seq
	e.app.draft.loop.Notify()
	e.waitFor("a pass over the unchanged model", 10*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "applied" && st.Seq >= seq+2
	})
	if after := e.draftGenerations(); len(after) != len(before) || e.head() != head {
		t.Fatalf("draft generations %d then %d, head %d then %d", len(before), len(after), head, e.head())
	}
}
