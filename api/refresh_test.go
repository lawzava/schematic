package api

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/reconcile/loop"
)

// fakeDraftData stands in for the draft's refresh (M5.4).
type fakeDraftData struct {
	mu        sync.Mutex
	gen       int64
	have      bool
	refreshed []int64
	err       error
}

func (f *fakeDraftData) ProdGeneration(context.Context) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gen, f.have, nil
}

func (f *fakeDraftData) RefreshDraftData(_ context.Context, gen int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if !f.have {
		return ErrNoProdData
	}
	if gen != f.gen {
		return ErrRefreshStale
	}
	f.refreshed = append(f.refreshed, gen)
	return nil
}

func (e *env) refreshServer(d DraftDataSource) *httptest.Server {
	p := &fakePlan{status: loop.Status{Project: e.project, Env: "draft", State: loop.Applied}}
	srv := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, Plan: p, DefaultProject: e.project, DraftData: d}))
	e.t.Cleanup(srv.Close)
	return srv
}

const refreshBody = `{"actor":{"type":"user","session":"s1"},"generation":%s,"confirm":true}`

func refreshReq(gen string) string { return strings.Replace(refreshBody, "%s", gen, 1) }

// M5.4: the preview names the prod generation and says what is lost and what
// is kept; the refresh needs a user actor, the confirmation and that
// generation.
func TestM54RefreshPreviewAndConfirm(t *testing.T) {
	e := newEnv(t)
	d := &fakeDraftData{gen: 3, have: true}
	srv := e.refreshServer(d)
	url := srv.URL + "/api/projects/" + e.project + "/environments/draft/refresh"

	code, out := doJSON(t, "GET", url, "")
	text, _ := out["text"].(string)
	notes, _ := out["notes"].([]any)
	joined := ""
	for _, n := range notes {
		joined += n.(string) + "\n"
	}
	if code != 200 || out["available"] != true || out["generation"] != float64(3) ||
		text != "Replaces draft data with a copy of prod generation 3; draft changes to data are lost." ||
		!strings.Contains(joined, "users are not copied") || !strings.Contains(joined, "secrets") {
		t.Fatalf("preview = %d %v", code, out)
	}

	for _, tc := range []struct {
		name, body string
		code       int
		errCode    string
	}{
		{"llm actor", `{"actor":{"type":"llm","session":"s1"},"generation":3,"confirm":true}`, 403, "forbidden_actor"},
		{"agent actor", `{"actor":{"type":"agent","session":"s1"},"generation":3,"confirm":true}`, 403, "forbidden_actor"},
		{"no session", `{"actor":{"type":"user"},"generation":3,"confirm":true}`, 400, "invalid"},
		{"no confirm", `{"actor":{"type":"user","session":"s1"},"generation":3}`, 400, "invalid"},
		{"no generation", `{"actor":{"type":"user","session":"s1"},"confirm":true}`, 400, "invalid"},
		{"stale generation", refreshReq("2"), 409, "stale_refresh"},
	} {
		code, out := doJSON(t, "POST", url, tc.body)
		if code != tc.code || out["code"] != tc.errCode {
			t.Fatalf("%s = %d %v", tc.name, code, out)
		}
	}
	if len(d.refreshed) != 0 {
		t.Fatalf("refreshed %v on a refused request", d.refreshed)
	}
	code, out = doJSON(t, "POST", url, refreshReq("3"))
	if code != 200 || out["generation"] != float64(3) || out["plan"] == nil {
		t.Fatalf("refresh = %d %v", code, out)
	}
	if len(d.refreshed) != 1 || d.refreshed[0] != 3 {
		t.Fatalf("refreshed = %v", d.refreshed)
	}
	if code, _ := doJSON(t, "GET", srv.URL+"/api/projects/nope/environments/draft/refresh", ""); code != 404 {
		t.Fatalf("other project = %d", code)
	}
}

// Before the first promote the refresh is refused with the reason.
func TestM54RefreshBeforeFirstPromoteIsRefused(t *testing.T) {
	e := newEnv(t)
	d := &fakeDraftData{}
	srv := e.refreshServer(d)
	url := srv.URL + "/api/projects/" + e.project + "/environments/draft/refresh"
	code, out := doJSON(t, "GET", url, "")
	if code != 200 || out["available"] != false || out["text"] != "Promote first; draft data starts empty." {
		t.Fatalf("preview = %d %v", code, out)
	}
	code, out = doJSON(t, "POST", url, refreshReq("1"))
	if code != 409 || out["code"] != "no_prod_data" || out["error"] != "Promote first; draft data starts empty." {
		t.Fatalf("refresh = %d %v", code, out)
	}
	d.err = ErrRefreshBusy
	d.have = true
	if code, out = doJSON(t, "POST", url, refreshReq("1")); code != 409 || out["code"] != "busy" {
		t.Fatalf("busy = %d %v", code, out)
	}
	d.err = errors.New("disk full")
	if code, out = doJSON(t, "POST", url, refreshReq("1")); code != 500 || out["code"] != "refresh_failed" {
		t.Fatalf("failure = %d %v", code, out)
	}
}
