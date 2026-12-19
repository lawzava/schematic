package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile/loop"
)

type fakePlan struct {
	mu        sync.Mutex
	status    loop.Status
	confirmed []string
	err       error
}

func (f *fakePlan) Status() loop.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func (f *fakePlan) Confirm(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.confirmed = append(f.confirmed, id)
	return f.err
}

// planServer serves the env's model with a plan source attached.
func (e *env) planServer(p PlanSource) *httptest.Server {
	srv := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, Plan: p}))
	e.t.Cleanup(srv.Close)
	return srv
}

func waitingStatus(project string) loop.Status {
	return loop.Status{
		Project: project, Env: "draft", Seq: 7, State: loop.Waiting, Revision: 3, PlanID: "abc123",
		Blocks: []loop.Block{{ID: "n1", State: loop.Waiting, Steps: []loop.Step{{Key: "n1/table.t", Action: "drop_table", Description: "Drop table orders (120 rows)"}}}},
	}
}

func doJSON(t *testing.T, method, url, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// M2.6: GET plan reports the status per block with the destructive steps.
func TestM26GetPlanReportsStatus(t *testing.T) {
	e := newEnv(t)
	srv := e.planServer(&fakePlan{status: waitingStatus(e.project)})
	code, body := doJSON(t, "GET", srv.URL+"/api/projects/"+e.project+"/plan", "")
	if code != 200 || body["state"] != "waiting" || body["planId"] != "abc123" {
		t.Fatalf("GET plan = %d %v", code, body)
	}
	blocks := body["blocks"].([]any)
	steps := blocks[0].(map[string]any)["steps"].([]any)
	if steps[0].(map[string]any)["description"] != "Drop table orders (120 rows)" {
		t.Fatalf("steps = %v", steps)
	}
	if code, _ := doJSON(t, "GET", srv.URL+"/api/projects/other/plan", ""); code != 404 {
		t.Fatalf("other project = %d, want 404", code)
	}
	// Without a plan source the endpoint does not exist.
	if code, _ := doJSON(t, "GET", e.url("/plan"), ""); code != 404 {
		t.Fatalf("no plan source = %d, want 404", code)
	}
}

func TestM26ConfirmNeedsUserActorAndExactPlan(t *testing.T) {
	e := newEnv(t)
	fp := &fakePlan{status: waitingStatus(e.project)}
	srv := e.planServer(fp)
	url := srv.URL + "/api/projects/" + e.project + "/plan/confirm"
	user := `"actor":{"type":"user","session":"tab-1"}`

	for _, c := range []struct {
		name, body string
		want       int
	}{
		{"llm actor", `{"planId":"abc123","actor":{"type":"llm","session":"s"}}`, 403},
		{"agent actor", `{"planId":"abc123","actor":{"type":"agent","session":"s"}}`, 403},
		{"no actor", `{"planId":"abc123"}`, 400},
		{"no session", `{"planId":"abc123","actor":{"type":"user"}}`, 400},
		{"no plan id", `{` + user + `}`, 400},
		{"bad json", `{`, 400},
	} {
		if code, _ := doJSON(t, "POST", url, c.body); code != c.want {
			t.Errorf("%s: status = %d, want %d", c.name, code, c.want)
		}
	}
	if len(fp.confirmed) != 0 {
		t.Fatalf("rejected requests reached the loop: %v", fp.confirmed)
	}

	code, body := doJSON(t, "POST", url, `{"planId":"abc123",`+user+`}`)
	if code != 200 || body["planId"] != "abc123" || len(fp.confirmed) != 1 || fp.confirmed[0] != "abc123" {
		t.Fatalf("confirm = %d %v %v", code, body, fp.confirmed)
	}

	fp.err = loop.ErrStale
	code, body = doJSON(t, "POST", url, `{"planId":"old",`+user+`}`)
	if code != 409 || body["code"] != "stale_plan" {
		t.Fatalf("stale confirm = %d %v", code, body)
	}

	fp.err = errors.New("boom")
	if code, _ := doJSON(t, "POST", url, `{"planId":"x",`+user+`}`); code != 500 {
		t.Fatalf("loop error = %d, want 500", code)
	}
}

// M2.6: a status change reaches the canvas as an SSE event that carries no id,
// so it never moves Last-Event-ID.
func TestM26PlanEventIsEphemeral(t *testing.T) {
	e := newEnv(t)
	c := e.subscribe("")
	e.live.Broadcast(e.project, "plan", []byte(`{"state":"applied"}`))
	f := c.next(2 * time.Second)
	if f.Event != "plan" || f.ID != "" || f.Data != `{"state":"applied"}` {
		t.Fatalf("frame = %+v", f)
	}
	// A later change event still has the next sequence number.
	e.must(e.change(tabUser, 0, model.NodeAdd{Kind: "service", Slug: "web"}))
	g := c.next(2 * time.Second)
	if g.Event != "change" || g.ID != "1" {
		t.Fatalf("frame = %+v", g)
	}
}

func TestM26OnSemanticChangeHook(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	var got []string
	e.live.SetOnSemanticChange(func(project string, revision int64) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, project)
	})
	res := e.must(e.change(tabUser, 0, model.NodeAdd{Kind: "service", Slug: "web"}))
	e.must(e.change(tabUser, 1, layoutOp(res.IDs[0], 40))) // layout is not semantic
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != e.project {
		t.Fatalf("hook calls = %v, want one for the node add", got)
	}
}
