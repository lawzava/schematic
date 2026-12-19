package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

var (
	tabUser = model.Actor{Type: model.ActorUser, ID: "founder", Session: "tab-1"}
	tabLLM  = model.Actor{Type: model.ActorLLM, ID: "in-app", Session: "tab-1"}
)

// env is a model store, an event log and an HTTP server on a temp directory.
type env struct {
	t       *testing.T
	dir     string
	opts    []LiveOption
	store   *model.Store
	live    *Live
	srv     *httptest.Server
	project string
	keys    atomic.Int64
}

func newEnv(t *testing.T, opts ...LiveOption) *env {
	t.Helper()
	e := &env{t: t, dir: t.TempDir(), opts: opts}
	e.start()
	p, err := e.store.CreateProject(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	e.project = p.ID
	if err := e.live.Recover(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.stop)
	return e
}

func (e *env) start() {
	e.t.Helper()
	var err error
	if e.store, err = model.Open(filepath.Join(e.dir, "schematic.db")); err != nil {
		e.t.Fatal(err)
	}
	if e.live, err = OpenLive(filepath.Join(e.dir, "events.db"), e.store, e.opts...); err != nil {
		e.t.Fatal(err)
	}
	e.srv = httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live}))
}

func (e *env) stop() {
	if e.srv == nil {
		return
	}
	e.live.Shutdown()
	e.srv.Close()
	e.live.Close()
	e.store.Close()
	e.srv = nil
}

func (e *env) restart() {
	e.t.Helper()
	e.stop()
	e.start()
	if err := e.live.Recover(context.Background(), e.project); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) url(suffix string) string { return e.srv.URL + "/api/projects/" + e.project + suffix }

func (e *env) change(actor model.Actor, base int64, ops ...model.Op) model.Change {
	return model.Change{
		ProjectID:      e.project,
		BaseRevision:   base,
		IdempotencyKey: "k-" + strconv.FormatInt(e.keys.Add(1), 10),
		Actor:          actor,
		Ops:            ops,
	}
}

type changeResp struct {
	ChangeID string   `json:"changeId"`
	Revision int64    `json:"revision"`
	Replayed bool     `json:"replayed"`
	IDs      []string `json:"ids"`
	Seq      int64    `json:"seq"`
	Pending  bool     `json:"pending"`
	// error fields
	Error  string `json:"error"`
	Code   string `json:"code"`
	Head   int64  `json:"head"`
	Fields json.RawMessage
}

// post sends a change and returns the status and decoded body.
func (e *env) post(ch model.Change) (int, changeResp, []byte) {
	e.t.Helper()
	b, err := json.Marshal(ch)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.postRaw(string(b))
}

func (e *env) postRaw(body string) (int, changeResp, []byte) {
	e.t.Helper()
	resp, err := http.Post(e.url("/changes"), "application/json", strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var r changeResp
	_ = json.Unmarshal(raw, &r)
	return resp.StatusCode, r, raw
}

// must posts a change that has to succeed.
func (e *env) must(ch model.Change) changeResp {
	e.t.Helper()
	code, r, raw := e.post(ch)
	if code != http.StatusOK {
		e.t.Fatalf("POST status = %d, body %s", code, raw)
	}
	return r
}

func (e *env) addNode(slug string) string {
	e.t.Helper()
	r := e.must(e.change(tabUser, e.head(), model.NodeAdd{Kind: "service", Slug: slug}))
	return r.IDs[0]
}

func (e *env) head() int64 {
	e.t.Helper()
	p, err := e.store.GetProject(context.Background(), e.project)
	if err != nil {
		e.t.Fatal(err)
	}
	return p.HeadRevision
}

func (e *env) get(suffix string, into any) int {
	e.t.Helper()
	resp, err := http.Get(e.url(suffix))
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if into != nil {
		if err := json.Unmarshal(raw, into); err != nil {
			e.t.Fatalf("GET %s: %v: %s", suffix, err, raw)
		}
	}
	return resp.StatusCode
}

func layoutOp(node string, x float64) model.Op {
	return model.LayoutSet{NodeID: node, X: x, Y: 2, W: 100, H: 50}
}

// sseFrame is one parsed server-sent event.
type sseFrame struct {
	ID      string
	Event   string
	Data    string
	Comment string
}

func (f sseFrame) seq(t *testing.T) int64 {
	t.Helper()
	var d struct {
		Seq int64 `json:"seq"`
	}
	if err := json.Unmarshal([]byte(f.Data), &d); err != nil {
		t.Fatalf("frame data %q: %v", f.Data, err)
	}
	return d.Seq
}

// sseClient reads frames from /events in a goroutine.
type sseClient struct {
	t      *testing.T
	resp   *http.Response
	frames chan sseFrame
	cancel context.CancelFunc
}

func (e *env) subscribe(lastEventID string, hdr ...string) *sseClient {
	e.t.Helper()
	return e.subscribeURL("/events", lastEventID, hdr...)
}

func (e *env) subscribeURL(suffix, lastEventID string, hdr ...string) *sseClient {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", e.url(suffix), nil)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultTransport.RoundTrip(req) // no transparent gzip handling
	if err != nil {
		cancel()
		e.t.Fatal(err)
	}
	c := &sseClient{t: e.t, resp: resp, frames: make(chan sseFrame, 1024), cancel: cancel}
	go func() {
		defer close(c.frames)
		rd := bufio.NewReader(resp.Body)
		var cur sseFrame
		var data []string
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if cur.ID != "" || cur.Event != "" || data != nil || cur.Comment != "" {
					cur.Data = strings.Join(data, "\n")
					c.frames <- cur
				}
				cur, data = sseFrame{}, nil
			case strings.HasPrefix(line, ":"):
				cur.Comment = strings.TrimSpace(line[1:])
			case strings.HasPrefix(line, "id:"):
				cur.ID = strings.TrimSpace(line[3:])
			case strings.HasPrefix(line, "event:"):
				cur.Event = strings.TrimSpace(line[6:])
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
	}()
	e.t.Cleanup(c.close)
	return c
}

func (c *sseClient) close() { c.cancel(); c.resp.Body.Close() }

// next returns the next frame that is not a comment.
func (c *sseClient) next(within time.Duration) sseFrame {
	c.t.Helper()
	timeout := time.After(within)
	for {
		select {
		case f, ok := <-c.frames:
			if !ok {
				c.t.Fatal("stream closed")
			}
			if f.Comment != "" && f.Event == "" && f.ID == "" {
				continue
			}
			return f
		case <-timeout:
			c.t.Fatal("no event within", within)
		}
	}
}

// expectQuiet fails when a non-comment frame arrives within d.
func (c *sseClient) expectQuiet(d time.Duration) {
	c.t.Helper()
	timeout := time.After(d)
	for {
		select {
		case f, ok := <-c.frames:
			if !ok {
				return
			}
			if f.Comment == "" || f.Event != "" {
				c.t.Fatalf("unexpected frame %+v", f)
			}
		case <-timeout:
			return
		}
	}
}

func TestChangeRoundTrip(t *testing.T) {
	e := newEnv(t)
	code, r, raw := e.post(e.change(tabUser, 0, model.NodeAdd{Kind: "service", Slug: "web", DisplayName: "Web"}))
	if code != http.StatusOK || r.Revision != 1 || len(r.IDs) != 1 || r.ChangeID == "" || r.Seq != 1 {
		t.Fatalf("POST = %d %s", code, raw)
	}
	node := r.IDs[0]
	e.must(e.change(tabUser, 1, layoutOp(node, 40)))
	e.must(e.change(tabUser, 1, model.InkAdd{Strokes: json.RawMessage(`[[1,2],[3,4]]`)}))
	e.must(e.change(tabUser, 1, model.NoteAdd{NodeID: node, Body: "check this"}))

	var snap struct {
		Project  string `json:"project"`
		Name     string `json:"name"`
		Revision int64  `json:"revision"`
		Seq      int64  `json:"seq"`
		Nodes    []struct {
			ID          string `json:"id"`
			Slug        string `json:"slug"`
			DisplayName string `json:"displayName"`
		} `json:"nodes"`
		Edges  []json.RawMessage `json:"edges"`
		Layout []struct {
			Node string  `json:"node"`
			X    float64 `json:"x"`
		} `json:"layout"`
		Ink   []struct{ ID string } `json:"ink"`
		Notes map[string][]struct {
			Body  string `json:"body"`
			Actor struct {
				Type    string `json:"type"`
				Session string `json:"session"`
			} `json:"actor"`
		} `json:"notes"`
	}
	if c := e.get("/snapshot", &snap); c != 200 {
		t.Fatalf("snapshot status %d", c)
	}
	if snap.Project != e.project || snap.Name != "demo" || snap.Revision != 1 || snap.Seq != 4 {
		t.Fatalf("snapshot header = %+v", snap)
	}
	if len(snap.Nodes) != 1 || snap.Nodes[0].Slug != "web" || snap.Edges == nil {
		t.Fatalf("nodes = %+v edges=%v", snap.Nodes, snap.Edges)
	}
	if len(snap.Layout) != 1 || snap.Layout[0].X != 40 || len(snap.Ink) != 1 {
		t.Fatalf("layout=%+v ink=%+v", snap.Layout, snap.Ink)
	}
	if n := snap.Notes[node]; len(n) != 1 || n[0].Body != "check this" || n[0].Actor.Session != "tab-1" {
		t.Fatalf("notes = %+v", snap.Notes)
	}

	var tl struct {
		Items []struct {
			ID             int64  `json:"id"`
			Type           string `json:"type"`
			ResultRevision int64  `json:"resultRevision"`
			Actor          struct {
				Type    string `json:"type"`
				Session string `json:"session"`
			} `json:"actor"`
		} `json:"items"`
		Next int64 `json:"next"`
		More bool  `json:"more"`
	}
	e.get("/timeline?limit=2", &tl)
	if len(tl.Items) != 2 || !tl.More || tl.Next != tl.Items[1].ID || tl.Items[0].Type != "node.add" || tl.Items[0].Actor.Session != "tab-1" {
		t.Fatalf("page 1 = %+v", tl)
	}
	first := tl.Next
	e.get("/timeline?limit=2&after="+strconv.FormatInt(first, 10), &tl)
	if len(tl.Items) != 2 || tl.More || tl.Items[0].Type != "ink.add" || tl.Items[1].Type != "note.add" {
		t.Fatalf("page 2 = %+v", tl)
	}
}

func TestChangeErrorStatuses(t *testing.T) {
	e := newEnv(t)
	node := e.addNode("web") // revision 1

	t.Run("conflict is 409 with the fields", func(t *testing.T) {
		patch := json.RawMessage(`{"replicas":2}`)
		e.must(e.change(tabUser, 1, model.NodeConfigure{ID: node, Patch: patch}))
		code, r, raw := e.post(e.change(model.Actor{Type: model.ActorUser, ID: "other", Session: "tab-2"}, 1,
			model.NodeConfigure{ID: node, Patch: json.RawMessage(`{"replicas":3}`)}))
		if code != http.StatusConflict || r.Code != "conflict" || r.Head != 2 {
			t.Fatalf("status=%d body=%s", code, raw)
		}
		var fields []string
		_ = json.Unmarshal(r.Fields, &fields)
		if len(fields) != 1 || fields[0] != "n/"+node+"/config/replicas" {
			t.Fatalf("fields = %s", r.Fields)
		}
	})

	t.Run("pinned field is a 422 proposal", func(t *testing.T) {
		// The LLM actor is server-internal: HTTP clients cannot send it. Take
		// the real error from the live path and check how the API reports it.
		_, err := e.live.Apply(context.Background(), e.change(tabLLM, e.head(), model.NodeConfigure{ID: node, Patch: json.RawMessage(`{"replicas":9}`)}))
		if !errors.Is(err, model.ErrPinned) {
			t.Fatalf("Apply err = %v, want a proposal", err)
		}
		rec := httptest.NewRecorder()
		(&server{log: slog.Default()}).writeModelError(rec, err)
		code, raw := rec.Code, rec.Body.Bytes()
		var r changeResp
		_ = json.Unmarshal(raw, &r)
		if code != http.StatusUnprocessableEntity || r.Code != "proposal" {
			t.Fatalf("status=%d body=%s", code, raw)
		}
		var body struct {
			Fields []struct {
				OwnerID string `json:"ownerId"`
				Path    string `json:"path"`
				Source  string `json:"source"`
			} `json:"fields"`
			Change struct {
				Ops []struct{ Type string } `json:"ops"`
			} `json:"change"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Fields) != 1 || body.Fields[0].OwnerID != node || body.Fields[0].Path != "/replicas" || body.Fields[0].Source != "user" {
			t.Fatalf("fields = %+v", body.Fields)
		}
		if len(body.Change.Ops) != 1 || body.Change.Ops[0].Type != "node.configure" {
			t.Fatalf("proposal change = %s", raw)
		}
	})

	t.Run("invalid input is 400", func(t *testing.T) {
		noKey := e.change(tabUser, 1, layoutOp(node, 1))
		noKey.IdempotencyKey = ""
		badActor := e.change(model.Actor{Type: "robot"}, 1, layoutOp(node, 1))
		for name, body := range map[string]string{
			"malformed json": `{"project":`,
			"unknown op":     `{"project":"` + e.project + `","idempotencyKey":"x","actor":{"type":"user"},"ops":[{"type":"node.explode","args":{}}]}`,
			"trailing data":  `{} {}`,
		} {
			if code, _, raw := e.postRaw(body); code != http.StatusBadRequest {
				t.Errorf("%s: status=%d body=%s", name, code, raw)
			}
		}
		for name, ch := range map[string]model.Change{"no key": noKey, "bad actor": badActor} {
			if code, r, raw := e.post(ch); code != http.StatusBadRequest || r.Error == "" {
				t.Errorf("%s: status=%d body=%s", name, code, raw)
			}
		}
	})

	t.Run("project mismatch is 400", func(t *testing.T) {
		ch := e.change(tabUser, 1, layoutOp(node, 1))
		ch.ProjectID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
		if code, _, raw := e.post(ch); code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s", code, raw)
		}
	})

	t.Run("unknown things are 404", func(t *testing.T) {
		resp, err := http.Post(e.srv.URL+"/api/projects/01ARZ3NDEKTSV4RRFFQ69G5FAV/changes", "application/json",
			strings.NewReader(`{"idempotencyKey":"x","actor":{"type":"user"},"ops":[]}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("post status = %d", resp.StatusCode)
		}
		for _, p := range []string{"/snapshot", "/timeline", "/events"} {
			resp, err := http.Get(e.srv.URL + "/api/projects/01ARZ3NDEKTSV4RRFFQ69G5FAV" + p)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("GET %s status = %d", p, resp.StatusCode)
			}
		}
		if code, _, raw := e.postRaw(`{"idempotencyKey":"x","actor":{"type":"user","session":"tab-1"},"ops":[{"type":"layout.set","args":{"node":"01ARZ3NDEKTSV4RRFFQ69G5FAV","x":1}}]}`); code != http.StatusNotFound {
			t.Fatalf("missing node: status=%d body=%s", code, raw)
		}
	})

	t.Run("idempotency", func(t *testing.T) {
		ch := e.change(tabUser, e.head(), layoutOp(node, 5))
		_, first, _ := e.post(ch)
		code, again, raw := e.post(ch)
		if code != http.StatusOK || !again.Replayed || again.ChangeID != first.ChangeID {
			t.Fatalf("replay = %d %s", code, raw)
		}
		ch.Ops = []model.Op{layoutOp(node, 6)}
		if code, r, raw := e.post(ch); code != http.StatusConflict || r.Code != "idempotency_mismatch" {
			t.Fatalf("mismatch = %d %s", code, raw)
		}
	})
}

func TestEventsDeliverAcceptedChange(t *testing.T) {
	e := newEnv(t)
	node := e.addNode("web")
	c := e.subscribe("")
	if ct := c.resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q", ct)
	}
	start := time.Now()
	r := e.must(e.change(tabUser, 1, model.NodeConfigure{ID: node, Patch: json.RawMessage(`{"a":1}`)}))
	f := c.next(time.Second)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v", d)
	}
	if f.Event != "change" || f.ID != strconv.FormatInt(r.Seq, 10) || f.ID != "2" {
		t.Fatalf("frame = %+v", f)
	}
	var ev struct {
		Seq      int64  `json:"seq"`
		Project  string `json:"project"`
		ChangeID string `json:"changeId"`
		Revision int64  `json:"revision"`
		Semantic bool   `json:"semantic"`
		Actor    struct {
			Type    string `json:"type"`
			Session string `json:"session"`
		} `json:"actor"`
		Ops []struct {
			Type   string          `json:"type"`
			Target string          `json:"target"`
			Args   json.RawMessage `json:"args"`
		} `json:"ops"`
	}
	if err := json.Unmarshal([]byte(f.Data), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Seq != 2 || ev.Project != e.project || ev.ChangeID != r.ChangeID || ev.Revision != 2 || !ev.Semantic ||
		ev.Actor.Type != "user" || ev.Actor.Session != "tab-1" ||
		len(ev.Ops) != 1 || ev.Ops[0].Type != "node.configure" || ev.Ops[0].Target != node || !bytes.Contains(ev.Ops[0].Args, []byte(`"a"`)) {
		t.Fatalf("event = %s", f.Data)
	}
}

// TestM1_6ReconnectResumesWithoutLossOrDuplicates is the M1.6 oracle:
// presentation-only changes carry event ids too, and a reconnect with
// Last-Event-ID neither loses nor repeats them.
func TestM1_6ReconnectResumesWithoutLossOrDuplicates(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   func(node string) model.Op
		typ  string
	}{
		{"layout-only", func(n string) model.Op { return layoutOp(n, 77) }, "layout.set"},
		{"ink-only", func(string) model.Op { return model.InkAdd{Strokes: json.RawMessage(`[[1,1],[2,2]]`)} }, "ink.add"},
		{"note-only", func(n string) model.Op { return model.NoteAdd{NodeID: n, Body: "hi"} }, "note.add"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			node := e.addNode("web") // seq 1, revision 1
			c := e.subscribe("")
			e.must(e.change(tabUser, 1, layoutOp(node, 1)))
			f := c.next(time.Second)
			last := f.ID
			if f.ID != "2" {
				t.Fatalf("first live frame = %+v", f)
			}
			c.close() // the client goes away

			// Two presentation-only changes while disconnected; the revision does not move.
			e.must(e.change(tabUser, 1, tc.op(node)))
			e.must(e.change(tabUser, 1, tc.op(node)))
			if e.head() != 1 {
				t.Fatalf("head = %d, want 1", e.head())
			}

			c2 := e.subscribe(last)
			var got []string
			for range 2 {
				f := c2.next(time.Second)
				got = append(got, f.ID)
				if f.Event != "change" || !strings.Contains(f.Data, `"`+tc.typ+`"`) || strings.Contains(f.Data, `"semantic":true`) {
					t.Fatalf("frame = %+v", f)
				}
			}
			if strings.Join(got, ",") != "3,4" {
				t.Fatalf("replayed ids = %v, want 3,4", got)
			}
			c2.expectQuiet(150 * time.Millisecond) // no duplicates

			// Live events continue after the replayed ones, still without a gap.
			e.must(e.change(tabUser, 1, tc.op(node)))
			if f := c2.next(time.Second); f.ID != "5" {
				t.Fatalf("live after replay = %+v", f)
			}
		})
	}
}

func TestEventIDsSurviveRestart(t *testing.T) {
	e := newEnv(t)
	node := e.addNode("web")                        // 1
	e.must(e.change(tabUser, 1, layoutOp(node, 1))) // 2
	e.restart()
	r := e.must(e.change(tabUser, 1, layoutOp(node, 2)))
	if r.Seq != 3 {
		t.Fatalf("seq after restart = %d, want 3 (ids must not repeat)", r.Seq)
	}
	// A client that last saw 2 before the restart resumes with exactly 3.
	c := e.subscribe("2")
	if f := c.next(time.Second); f.ID != "3" || f.Event != "change" {
		t.Fatalf("resume = %+v", f)
	}
	c.expectQuiet(100 * time.Millisecond)
}

// A change that the model committed but the process never recorded (crash)
// is published after restart, once, with the next id.
func TestRecoverPublishesUnrecordedChanges(t *testing.T) {
	e := newEnv(t)
	node := e.addNode("web")                                                               // seq 1
	_, err := e.store.Apply(context.Background(), e.change(tabUser, 1, layoutOp(node, 9))) // bypasses the event log
	if err != nil {
		t.Fatal(err)
	}
	e.restart()
	c := e.subscribe("1")
	f := c.next(time.Second)
	if f.ID != "2" || !strings.Contains(f.Data, `"layout.set"`) {
		t.Fatalf("recovered = %+v", f)
	}
	if err := e.live.Recover(context.Background(), e.project); err != nil { // idempotent
		t.Fatal(err)
	}
	c.expectQuiet(100 * time.Millisecond)
}

func TestResyncWhenGapIsTooOldOrIDUnknown(t *testing.T) {
	e := newEnv(t, WithRetention(3))
	node := e.addNode("web") // seq 1
	for i := range 8 {
		e.must(e.change(tabUser, 1, layoutOp(node, float64(i)))) // seq 2..9
	}
	for _, last := range []string{"1", "5", "1000"} {
		c := e.subscribe(last)
		f := c.next(time.Second)
		if f.Event != "resync" || f.ID != "9" {
			t.Fatalf("Last-Event-ID %s: frame = %+v", last, f)
		}
		c.close()
	}
	// Inside the retained window there is no resync.
	c := e.subscribe("7")
	if f := c.next(time.Second); f.Event != "change" || f.ID != "8" {
		t.Fatalf("within window: %+v", f)
	}
	if f := c.next(time.Second); f.ID != "9" {
		t.Fatalf("within window: %+v", f)
	}
	// A client that is up to date gets nothing.
	c3 := e.subscribe("9")
	c3.expectQuiet(100 * time.Millisecond)
}

func TestSlowClientDoesNotBlockWriters(t *testing.T) {
	e := newEnv(t, WithSubscriberBuffer(2))
	node := e.addNode("web") // seq 1
	// A subscriber that never drains its queue, as a stalled client would
	// leave it, next to a connected SSE client that is never read.
	stalled, _ := e.live.subscribe(e.project)
	idle := e.subscribe("")
	_ = idle
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 60 {
			e.must(e.change(tabUser, 1, layoutOp(node, float64(i)))) // seq 2..61
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("writers blocked by a slow client")
	}
	// The stalled subscriber was dropped: its queue holds 2 events, then closes.
	n := 0
	for range stalled.ch {
		n++
	}
	if n != 2 {
		t.Fatalf("stalled subscriber got %d events before being dropped, want 2", n)
	}
	// A dropped client reconnects and catches up from the log without a gap.
	c := e.subscribe("1")
	for want := int64(2); want <= 61; want++ {
		if f := c.next(2 * time.Second); f.Event != "change" || f.seq(t) != want {
			t.Fatalf("catch-up: want seq %d, got %+v", want, f)
		}
	}
}

func TestEventStreamIsNotCompressedAndHeartbeats(t *testing.T) {
	e := newEnv(t, WithHeartbeat(40*time.Millisecond))
	c := e.subscribe("", "Accept-Encoding", "br, gzip")
	h := c.resp.Header
	if h.Get("Content-Encoding") != "" || !strings.Contains(h.Get("Cache-Control"), "no-cache") || !strings.Contains(h.Get("Cache-Control"), "no-transform") {
		t.Fatalf("headers = %v", h)
	}
	select {
	case f := <-c.frames:
		if f.Comment != "ping" {
			t.Fatalf("first frame = %+v", f)
		}
	case <-time.After(time.Second):
		t.Fatal("no heartbeat")
	}
}

func TestEventsAfterQueryParameter(t *testing.T) {
	e := newEnv(t)
	node := e.addNode("web")
	e.must(e.change(tabUser, 1, layoutOp(node, 1)))
	c := e.subscribeURL("/events?after=1", "")
	if f := c.next(time.Second); f.ID != "2" || f.Event != "change" {
		t.Fatalf("frame = %+v", f)
	}
}

func TestSnapshotSeqMatchesLastEvent(t *testing.T) {
	e := newEnv(t)
	node := e.addNode("web")
	for i := range 5 {
		e.must(e.change(tabUser, 1, layoutOp(node, float64(i))))
	}
	var snap struct{ Seq int64 }
	e.get("/snapshot", &snap)
	c := e.subscribe(fmt.Sprint(snap.Seq))
	c.expectQuiet(100 * time.Millisecond)
	e.must(e.change(tabUser, 1, layoutOp(node, 9)))
	if f := c.next(time.Second); f.ID != fmt.Sprint(snap.Seq+1) {
		t.Fatalf("frame after snapshot = %+v", f)
	}
}

func TestDefaultProjectEndpoint(t *testing.T) {
	e := newEnv(t)
	h := New(Config{Model: e.store, Live: e.live, DefaultProject: e.project})
	rec := do(h, "GET", "/api/project", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), e.project) || !strings.Contains(rec.Body.String(), `"demo"`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
}
