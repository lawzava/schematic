package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
	_ "modernc.org/sqlite"
)

var testUser = model.Actor{Type: model.ActorUser, Session: "draft-test"}

type draftEnv struct {
	t      *testing.T
	app    *app
	dir    string
	apps   string // base URL of the apps listener
	ui     *httptest.Server
	nextID int
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func newDraftEnv(t *testing.T) *draftEnv { return newDraftEnvWith(t, nil) }

// newDraftEnvWith lets a test change the config and the run options.
func newDraftEnvWith(t *testing.T, tweak func(*config), more ...runOption) *draftEnv {
	t.Helper()
	dir := t.TempDir()
	addr := freePort(t)
	opts := defaultRunOptions()
	withDraftDebounce(30 * time.Millisecond)(&opts)
	for _, o := range more {
		o(&opts)
	}
	cfg := config{DataDir: dir, AppsAddr: addr, GoCache: sharedGoCache()}
	if tweak != nil {
		tweak(&cfg)
	}
	a, err := newApp(context.Background(), cfg, "test", nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := &draftEnv{t: t, app: a, dir: dir, apps: "http://" + addr}
	e.ui = httptest.NewServer(a.handler)
	t.Cleanup(func() { e.ui.Close(); a.close() })
	return e
}

// apply writes one change as the user.
func (e *draftEnv) apply(ops ...model.Op) model.Result {
	e.t.Helper()
	e.nextID++
	res, err := e.app.live.Apply(context.Background(), model.Change{
		ProjectID: e.app.project, BaseRevision: e.head(), IdempotencyKey: fmt.Sprintf("k%d", e.nextID), Actor: testUser, Ops: ops,
	})
	if err != nil {
		e.t.Fatalf("apply: %v", err)
	}
	return res.Result
}

const ordersTable = `{"id":"t-orders","name":"orders","columns":[{"id":"c-amount","name":"amount","type":"integer","nullable":true}]}`

func tablesConfig(tables ...string) json.RawMessage {
	return json.RawMessage(`{"tables":[` + strings.Join(tables, ",") + `]}`)
}

// zipArtifact stores a one-file site where the stack expects uploads and
// returns the artifact ID that a frontend's source names.
func (e *draftEnv) zipArtifact(page string) string {
	e.t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("index.html")
	if err != nil {
		e.t.Fatal(err)
	}
	_, _ = io.WriteString(w, page)
	if err := zw.Close(); err != nil {
		e.t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	id := hex.EncodeToString(sum[:])
	dir := filepath.Join(e.dir, artifactsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id), buf.Bytes(), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func frontendConfig(artifact string) json.RawMessage {
	return json.RawMessage(`{"source":{"type":"zip","upload":"` + artifact + `"}}`)
}

func (e *draftEnv) draftDB() *sql.DB {
	e.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(e.dir, appDataDir, "draft.sqlite")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { db.Close() })
	return db
}

func (e *draftEnv) waitFor(what string, within time.Duration, ok func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			e.t.Fatalf("timed out after %v waiting for %s; plan = %+v", within, what, e.app.draft.loop.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *draftEnv) columns(table string) []string {
	db := e.draftDB()
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		out = append(out, n)
	}
	return out
}

func (e *draftEnv) get(url string, header ...string) (int, string, http.Header) {
	e.t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}).Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func (e *draftEnv) planURL(rest string) string {
	return e.ui.URL + "/api/projects/" + e.app.project + "/plan" + rest
}

// M2.6: a schema edit reaches the draft SQLite within about 3 seconds, end to
// end from the model change.
func TestM26SchemaEditReachesDraftSQLite(t *testing.T) {
	e := newDraftEnv(t)
	start := time.Now()
	res := e.apply(model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)})
	data := res.IDs[0]
	e.waitFor("the orders table", 3*time.Second, func() bool { return len(e.columns("orders")) == 1 })
	e.waitFor("applied status", 3*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "applied" && len(st.Blocks) == 1 && st.Blocks[0].ID == data
	})

	edit := time.Now()
	e.apply(model.NodeConfigure{ID: data, Patch: tablesConfig(
		`{"id":"t-orders","name":"orders","columns":[{"id":"c-amount","name":"amount","type":"integer","nullable":true},{"id":"c-note","name":"note","type":"text","nullable":true}]}`)})
	e.waitFor("the new column", 3*time.Second, func() bool { return len(e.columns("orders")) == 2 })
	if got := time.Since(edit); got > 3*time.Second {
		t.Fatalf("schema edit took %v", got)
	}
	t.Logf("create took %v, add column took %v", edit.Sub(start).Round(time.Millisecond), time.Since(edit).Round(time.Millisecond))
}

// M2.6: the Data API is reachable through Caddy for a connected frontend and
// 403 for an unconnected one; /config.json carries the Data API base URL.
func TestM26DataAPIThroughCaddyPerFrontend(t *testing.T) {
	e := newDraftEnv(t)
	art := e.zipArtifact("<h1>shop</h1>")
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
		model.NodeAdd{Kind: "frontend", Slug: "other", Config: frontendConfig(art)},
	)
	data, web := res.IDs[0], res.IDs[1]
	e.apply(model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)})

	e.waitFor("applied", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "applied" && st.Revision == 2
	})

	if code, body, _ := e.get(e.apps + "/draft/web/"); code != 200 || !strings.Contains(body, "<h1>shop</h1>") {
		t.Fatalf("site = %d %q", code, body)
	}
	code, body, _ := e.get(e.apps + "/draft/web/config.json")
	if code != 200 || !strings.Contains(body, `"dataApiBase":"/draft/web/data"`) {
		t.Fatalf("config.json = %d %q", code, body)
	}
	code, body, h := e.get(e.apps + "/draft/web/data/tables/orders")
	if code != 200 || h.Get("X-Schematic-Auth") != "" {
		t.Fatalf("connected frontend: Data API = %d %q %v", code, body, h)
	}
	// A client-supplied identity is replaced by Caddy's.
	if code, _, _ := e.get(e.apps+"/draft/other/data/tables/orders", "X-Schematic-Consumer", web); code != 403 {
		t.Fatalf("unconnected frontend: Data API = %d, want 403", code)
	}
	if code, _, _ := e.get(e.apps + "/draft/other/"); code != 200 {
		t.Fatalf("unconnected frontend still serves its site: %d", code)
	}
	// The Data API is not on the schematic listener.
	if code, _, _ := e.get(e.ui.URL + "/draft/web/data/tables/orders"); code == 200 {
		t.Fatal("Data API reachable on the UI listener")
	}
}

// M10 in draft: removing a table that holds rows pauses on a destructive step,
// drops nothing until the user confirms the exact plan, then drops it.
func TestM10DraftRemoveTablePausesUntilConfirmed(t *testing.T) {
	e := newDraftEnv(t)
	res := e.apply(model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)})
	data := res.IDs[0]
	e.waitFor("the orders table", 3*time.Second, func() bool { return len(e.columns("orders")) == 1 })
	db := e.draftDB()
	for i := 1; i <= 3; i++ {
		if _, err := db.Exec(`INSERT INTO orders (amount) VALUES (?)`, i); err != nil {
			t.Fatal(err)
		}
	}

	events := e.openEvents()
	e.apply(model.NodeConfigure{ID: data, Patch: json.RawMessage(`{"tables":[]}`)})
	e.waitFor("waiting for confirmation", 5*time.Second, func() bool { return e.app.draft.loop.Status().State == "waiting" })

	var st struct {
		State  string `json:"state"`
		PlanID string `json:"planId"`
		Blocks []struct {
			ID    string `json:"id"`
			State string `json:"state"`
			Steps []struct {
				Description string `json:"description"`
			} `json:"steps"`
		} `json:"blocks"`
	}
	code, body, _ := e.get(e.planURL(""))
	if code != 200 || json.Unmarshal([]byte(body), &st) != nil || st.State != "waiting" || st.PlanID == "" {
		t.Fatalf("GET plan = %d %s", code, body)
	}
	if len(st.Blocks) != 1 || st.Blocks[0].ID != data || len(st.Blocks[0].Steps) != 1 || st.Blocks[0].Steps[0].Description != "Drop table orders (3 rows)" {
		t.Fatalf("blocks = %+v", st.Blocks)
	}
	time.Sleep(200 * time.Millisecond)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM orders`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("rows before confirmation = %d, %v", n, err)
	}
	events.expect(t, "plan", `"state":"waiting"`)

	confirm := func(id string) int {
		body := fmt.Sprintf(`{"planId":%q,"actor":{"type":"user","session":"tab-1"}}`, id)
		resp, err := http.Post(e.planURL("/confirm"), "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := confirm("not-the-plan"); code != 409 {
		t.Fatalf("stale confirm = %d, want 409", code)
	}
	if err := db.QueryRow(`SELECT count(*) FROM orders`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("a stale confirmation dropped data: %d, %v", n, err)
	}
	if code := confirm(st.PlanID); code != 200 {
		t.Fatalf("confirm = %d", code)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name='orders'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("orders table still exists after confirmation: %d, %v", n, err)
	}
	if got := e.app.draft.loop.Status().State; got != "applied" {
		t.Fatalf("state after confirm = %s", got)
	}
	events.expect(t, "plan", `"state":"applied"`)
}

// sse reads the project's event stream.
type sse struct{ frames chan [2]string }

func (e *draftEnv) openEvents() *sse {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", e.ui.URL+"/api/projects/"+e.app.project+"/events", nil)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		cancel()
		e.t.Fatal(err)
	}
	s := &sse{frames: make(chan [2]string, 256)}
	go func() {
		defer close(s.frames)
		var ev string
		buf := make([]byte, 0, 4096)
		tmp := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(tmp)
			buf = append(buf, tmp[:n]...)
			for {
				i := bytes.Index(buf, []byte("\n\n"))
				if i < 0 {
					break
				}
				frame := string(buf[:i])
				buf = buf[i+2:]
				ev = ""
				data := ""
				for _, line := range strings.Split(frame, "\n") {
					if v, ok := strings.CutPrefix(line, "event: "); ok {
						ev = v
					}
					if v, ok := strings.CutPrefix(line, "data: "); ok {
						data = v
					}
				}
				if ev != "" {
					s.frames <- [2]string{ev, data}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	e.t.Cleanup(func() { cancel(); resp.Body.Close() })
	return s
}

func (s *sse) expect(t *testing.T, event, contains string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case f, ok := <-s.frames:
			if !ok {
				t.Fatalf("stream closed before %s event containing %s", event, contains)
			}
			if f[0] == event && strings.Contains(f[1], contains) {
				return
			}
		case <-timeout:
			t.Fatalf("no %s event containing %s", event, contains)
		}
	}
}

// Removing every block waits only while data would be lost; an empty draft
// applies at once.
func TestM26EmptyModelApplies(t *testing.T) {
	e := newDraftEnv(t)
	e.waitFor("first pass", 3*time.Second, func() bool { return e.app.draft.loop.Status().State == "applied" })
	if code, body, _ := e.get(e.apps + "/draft/nothing/"); code != 404 {
		t.Fatalf("unknown draft route = %d %q, want 404", code, body)
	}
}

func (e *draftEnv) head() int64 {
	e.t.Helper()
	p, err := e.app.store.GetProject(context.Background(), e.app.project)
	if err != nil {
		e.t.Fatal(err)
	}
	return p.HeadRevision
}
