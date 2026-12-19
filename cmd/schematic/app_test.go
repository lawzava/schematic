package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
)

func getJSON(t *testing.T, h http.Handler, target string, into any) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
	if into != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatalf("GET %s: %v: %s", target, err, rec.Body)
		}
	}
	return rec.Code
}

func TestAppCreatesDefaultProjectOnFirstStartOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data") // does not exist yet
	cfg := config{DataDir: dir}

	a, err := newApp(context.Background(), cfg, "test", nil, defaultRunOptions())
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if code := getJSON(t, a.handler, "/api/project", &p); code != 200 || p.ID == "" || p.Name == "" {
		t.Fatalf("GET /api/project = %d %+v", code, p)
	}
	var snap struct {
		Revision int64 `json:"revision"`
		Seq      int64 `json:"seq"`
	}
	if code := getJSON(t, a.handler, "/api/projects/"+p.ID+"/snapshot", &snap); code != 200 || snap.Revision != 0 {
		t.Fatalf("snapshot = %d %+v", code, snap)
	}
	if _, err := os.Stat(filepath.Join(dir, "schematic.db")); err != nil {
		t.Fatalf("model store not at <data>/schematic.db: %v", err)
	}
	a.close()

	b, err := newApp(context.Background(), cfg, "test", nil, defaultRunOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	var again struct{ ID string }
	getJSON(t, b.handler, "/api/project", &again)
	if again.ID != p.ID {
		t.Fatalf("second start created project %s, want the existing %s", again.ID, p.ID)
	}
}

// Start-up recovery covers every project in the store, not only the default
// one, and the default is deterministic: the first project created.
func TestAppRecoversEveryProjectAndDefaultsToTheFirst(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := config{DataDir: dir}
	a, err := newApp(ctx, cfg, "test", nil, defaultRunOptions())
	if err != nil {
		t.Fatal(err)
	}
	first := a.project
	if a.live.Seq() != 0 {
		t.Fatalf("seq = %d on an empty store", a.live.Seq())
	}
	a.close()

	// Another project gains a change that never reached the event log, as
	// after a crash between the model commit and the event write.
	store, err := model.Open(filepath.Join(dir, modelFile))
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateProject(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Apply(ctx, model.Change{
		ProjectID: other.ID, IdempotencyKey: "k1",
		Actor: model.Actor{Type: model.ActorUser, Session: "tab"},
		Ops:   []model.Op{model.NodeAdd{Kind: "service", Slug: "web"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	store.Close()

	b, err := newApp(ctx, cfg, "test", nil, defaultRunOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	if b.project != first {
		t.Fatalf("default project = %s, want the first created %s", b.project, first)
	}
	if got := b.live.Seq(); got != 1 {
		t.Fatalf("seq after start = %d, want 1: the other project's change was not recovered", got)
	}
}

// rejectAll stands in for the kind registry to prove the validator seam.
type rejectAll struct{ model.NopValidator }

func (rejectAll) ValidateNode(model.Node, model.ModelView) (json.RawMessage, error) {
	return nil, errors.New("no such kind")
}

func TestAppUsesTheGivenValidator(t *testing.T) {
	opts := defaultRunOptions()
	withValidator(rejectAll{})(&opts)
	a, err := newApp(context.Background(), config{DataDir: t.TempDir()}, "test", nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	body := `{"idempotencyKey":"k1","actor":{"type":"user","session":"tab"},"ops":[{"type":"node.add","args":{"kind":"x","slug":"web"}}]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/projects/"+a.project+"/changes", strings.NewReader(body))
	a.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
}

// The default wiring uses the kind registry, so an unknown kind is rejected.
func TestAppRejectsUnknownKindByDefault(t *testing.T) {
	a, err := newApp(context.Background(), config{DataDir: t.TempDir()}, "test", nil, defaultRunOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	body := `{"idempotencyKey":"k1","actor":{"type":"user","session":"tab"},"ops":[{"type":"node.add","args":{"kind":"no-such-kind","slug":"web"}}]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/projects/"+a.project+"/changes", strings.NewReader(body))
	a.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
}
