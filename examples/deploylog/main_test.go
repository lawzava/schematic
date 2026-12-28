package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type obj = map[string]any

// workspace is a real schematic process with an empty data directory.
type workspace struct {
	t      *testing.T
	client *http.Client
	port   string
	editor string
	apps   string
	id     string
}

func newWorkspace(t *testing.T) *workspace {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "schematic")
	if out, err := exec.Command("go", "build", "-o", binary, "../../cmd/schematic").CombinedOutput(); err != nil {
		t.Fatalf("build schematic: %v\n%s", err, out)
	}
	var addrs, ports []string
	var held []net.Listener
	for range 2 {
		ln, err := net.Listen("tcp4", "localhost:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		held, addrs, ports = append(held, ln), append(addrs, ln.Addr().String()), append(ports, port)
	}
	for _, ln := range held { // Held together so that the ports differ.
		ln.Close()
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	w := &workspace{t: t, port: ports[0], editor: "http://localhost:" + ports[0], apps: "http://preview.localhost:" + ports[1]}
	w.client = &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: &http.Transport{
		// Resolve every .localhost name to loopback, as browsers do.
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			return new(net.Dialer).DialContext(ctx, network, "localhost:"+port)
		},
	}}
	var log bytes.Buffer
	cmd := exec.Command(binary, "-auth", "local", "-data", filepath.Join(dir, "data"), "-addr", addrs[0], "-apps-addr", addrs[1])
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		if w.t.Failed() {
			w.t.Logf("server log:\n%s", log.String())
		}
	})
	w.eventually("server", func() bool {
		resp, err := w.client.Get(w.editor + "/api/ready")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	w.api("GET", "/api/access/session", nil, nil)
	var project struct{ ID string }
	w.api("GET", "/api/project", nil, &project)
	w.id = project.ID
	return w
}

func (w *workspace) eventually(what string, ok func() bool) {
	w.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			w.t.Fatal("timed out waiting for " + what)
		}
	}
}

// api calls the editor API the way the editor page does.
func (w *workspace) api(method, path string, in, out any) {
	w.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		w.t.Fatal(err)
	}
	req, err := http.NewRequest(method, w.editor+path, bytes.NewReader(raw))
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if method == "POST" {
		req.Header.Set("Origin", w.editor)
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := w.client.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		w.t.Fatalf("%s %s = %d %s", method, path, resp.StatusCode, body)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			w.t.Fatal(err)
		}
	}
}

type node struct {
	ID, Kind, Slug string
	Config         json.RawMessage
}

func (w *workspace) snapshot() (snap struct {
	Revision int64
	Nodes    []node
}) {
	w.t.Helper()
	w.api("GET", "/api/projects/"+w.id+"/snapshot", nil, &snap)
	return snap
}

func (w *workspace) node(slug string) node {
	w.t.Helper()
	for _, n := range w.snapshot().Nodes {
		if n.Slug == slug {
			return n
		}
	}
	w.t.Fatalf("no block or step %q", slug)
	return node{}
}

func (w *workspace) applied() {
	w.t.Helper()
	w.eventually("the draft to apply", func() bool {
		var plan struct {
			State    string
			Revision int64
		}
		w.api("GET", "/api/projects/"+w.id+"/plan", nil, &plan)
		return plan.State == "applied" && plan.Revision == w.snapshot().Revision
	})
}

func (w *workspace) publish() {
	w.t.Helper()
	var plan struct{ ID string }
	w.api("POST", "/api/projects/"+w.id+"/promote/plan", obj{}, &plan)
	w.api("POST", "/api/projects/"+w.id+"/promote/confirm", obj{"planId": plan.ID, "actor": obj{"type": "user", "session": "test"}}, nil)
}

func (w *workspace) configure(slug string, patch obj) {
	w.t.Helper()
	n := w.node(slug)
	rev := w.snapshot().Revision
	w.api("POST", "/api/projects/"+w.id+"/changes", obj{
		"baseRevision": rev, "idempotencyKey": fmt.Sprintf("test-%d", rev), "actor": obj{"type": "user", "session": "test"},
		"ops": []obj{{"type": "node.configure", "args": obj{"id": n.ID, "patch": patch}}},
	}, nil)
	w.applied()
}

func (w *workspace) page(env string) string {
	w.t.Helper()
	resp, err := w.client.Get(w.apps + "/" + env + "/deploys/log")
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") || resp.Header.Get("Cache-Control") != "no-store" {
		w.t.Fatalf("%s page = %d %v %s", env, resp.StatusCode, resp.Header, body)
	}
	return string(body)
}

// submit returns the first answer, before any redirect.
func (w *workspace) submit(env, contentType, body string) (int, string, string) {
	w.t.Helper()
	client := *w.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Post(w.apps+"/"+env+"/deploys/log", contentType, strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(out)
}

const formType = "application/x-www-form-urlencoded"

func (w *workspace) log(env string, extra ...string) {
	w.t.Helper()
	form := entry(extra...)
	if code, to, body := w.submit(env, formType, form.Encode()); code != 303 || to != "log" {
		w.t.Fatalf("log %v = %d %q %s", form, code, to, body)
	}
}

// entry is a valid submission with the given name and value pairs replaced.
func entry(pairs ...string) url.Values {
	form := url.Values{"service": {"checkout"}, "version": {"v1.4.2"}, "outcome": {"succeeded"}, "deployed_on": {"2026-01-31"}}
	for i := 0; i < len(pairs); i += 2 {
		form.Set(pairs[i], pairs[i+1])
	}
	return form
}

func (w *workspace) rows(env string) []obj {
	w.t.Helper()
	data := w.node("journal")
	var cfg struct{ Tables []struct{ ID, Name string } }
	if err := json.Unmarshal(data.Config, &cfg); err != nil || len(cfg.Tables) != 1 || cfg.Tables[0].Name != "deployments" {
		w.t.Fatalf("journal config: %s", data.Config)
	}
	var out struct{ Rows []obj }
	w.api("GET", "/api/rows?env="+env+"&block="+data.ID+"&table="+cfg.Tables[0].ID, nil, &out)
	return out.Rows
}

func want(t *testing.T, body string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(body, text) {
			t.Fatalf("missing %q in %s", text, body)
		}
	}
}

func total(label string, n int) string { return fmt.Sprintf("<dt>%s</dt><dd>%d</dd>", label, n) }

func TestJournal(t *testing.T) {
	w := newWorkspace(t)
	var out bytes.Buffer
	if err := run(t.Context(), []string{"-port", w.port}, &out); err != nil {
		t.Fatal(err)
	}
	want(t, out.String(), w.editor)
	w.applied()
	seeded := w.snapshot()

	page := w.page("draft")
	want(t, page, `method="post" action="log"`, `for="service"`, `for="version"`, `for="outcome"`, `for="deployed_on"`,
		"No deployments logged yet", total("Total", 0))

	hostile := `<script>alert("x")</script> & 'co'`
	w.log("draft")
	w.log("draft", "service", hostile, "outcome", "failed")
	w.log("draft", "version", "=1+1", "outcome", "rolled back")
	page = w.page("draft")
	want(t, page, total("Total", 3), total("Succeeded", 1), total("Failed", 1), total("Rolled back", 1),
		"&lt;script&gt;alert(", " &amp; ", "=1+1")
	if strings.Contains(page, "<script>") || strings.Contains(page, "No deployments logged yet") {
		t.Fatalf("unsafe or stale page: %s", page)
	}
	if strings.Index(page, "=1+1") > strings.Index(page, "&lt;script") {
		t.Fatal("history is not newest first")
	}

	long := strings.Repeat("x", 81)
	for name, body := range map[string]string{
		"empty": "", "no service": "version=v1&outcome=failed&deployed_on=2026-01-31",
		"blank service": entry("service", "   ").Encode(), "long service": entry("service", long).Encode(),
		"control character": entry("service", "a\nb").Encode(), "long version": entry("version", long).Encode(),
		"unknown outcome": entry("outcome", "<b>great</b>").Encode(), "bad date": entry("deployed_on", "2026-13-01").Encode(),
		"date with suffix": entry("deployed_on", "2026-01-31<b>").Encode(), "duplicate": entry().Encode() + "&service=other",
	} {
		code, _, answer := w.submit("draft", formType, body)
		if code != 400 || strings.Contains(answer, "<b>") || !strings.Contains(answer, `href="log"`) {
			t.Fatalf("%s = %d %s", name, code, answer)
		}
	}
	for _, date := range []string{"2026-02-29", "1900-02-29", "2024-02-30", "2026-02-31", "2026-04-31", "2026-11-31", "2026-01-32", "2026-01-00", "2026-00-10"} {
		if code, _, _ := w.submit("draft", formType, entry("deployed_on", date).Encode()); code != 400 {
			t.Errorf("impossible date %s = %d", date, code)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	if code, _, _ := w.submit("draft", "application/json", `{"service":"x"}`); code != 400 {
		t.Fatalf("JSON = %d", code)
	}
	rows := w.rows("draft")
	if len(rows) != 3 || rows[1]["service"] != hostile || rows[2]["outcome"] != "rolled back" || rows[0]["deployed_on"] != "2026-01-31" {
		t.Fatalf("draft rows: %v", rows)
	}

	// A second run must leave the workspace alone.
	if err := run(t.Context(), []string{"-port", w.port}, io.Discard); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("second run: %v", err)
	}
	if got := w.snapshot(); got.Revision != seeded.Revision || len(got.Nodes) != len(seeded.Nodes) {
		t.Fatalf("second run changed the workspace: %+v", got)
	}

	// Seeding publishes nothing; publishing starts with an empty journal.
	var links struct{ Routes []struct{ Env string } }
	w.api("GET", "/api/links", nil, &links)
	for _, r := range links.Routes {
		if r.Env != "draft" {
			t.Fatalf("published without asking: %+v", links)
		}
	}
	w.publish()
	want(t, w.page("prod"), total("Total", 0))
	w.log("prod", "version", "v2.0.0")

	addNote(t, w)
	w.publish()
	page = w.page("prod")
	want(t, page, total("Total", 1), "v2.0.0", `name="note"`, "<th>Note</th>")
	w.log("prod", "note", "Cache <warm>")
	want(t, w.page("prod"), total("Total", 2), "v2.0.0", "<td>Cache &lt;warm&gt;</td>")
	if code, _, _ := w.submit("prod", formType, entry("note", strings.Repeat("x", 201)).Encode()); code != 400 {
		t.Fatalf("long note = %d", code)
	}
	rows = w.rows("prod")
	if len(rows) != 2 || rows[0]["version"] != "v2.0.0" || rows[0]["note"] != nil || rows[1]["note"] != "Cache <warm>" {
		t.Fatalf("live rows: %v", rows)
	}
	if rows = w.rows("draft"); len(rows) != 3 || rows[0]["note"] != nil {
		t.Fatalf("draft history changed: %v", rows)
	}

	// Past the page size the newest entries stay visible.
	dates := []string{"2024-02-29", "2000-02-29", "2023-02-28", "2026-04-30", "2026-12-31"}
	for i := range 20 {
		w.log("draft", "version", fmt.Sprintf("build-%02d", i), "deployed_on", dates[i%len(dates)])
	}
	page = w.page("draft")
	want(t, page, total("Total", 23), "build-00", "build-19")
	if strings.Contains(page, "=1+1") {
		t.Fatal("history is not limited to 20 entries")
	}
}

// addNote makes the README's second change, with the README's own snippets.
func addNote(t *testing.T, w *workspace) {
	t.Helper()
	raw, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	var snippets []string
	for i, part := range strings.Split(string(raw), "```") {
		if lang, text, _ := strings.Cut(part, "\n"); i%2 == 1 && lang == "text" {
			snippets = append(snippets, strings.TrimSpace(text))
		}
	}
	if len(snippets) != 5 {
		t.Fatalf("README has %d text snippets, want 5", len(snippets))
	}
	length, value, cell, field, heading := snippets[0], snippets[1], snippets[2], snippets[3], snippets[4]
	replace := func(s, old, new string) string {
		t.Helper()
		if strings.Count(s, old) != 1 {
			t.Fatalf("%q is not in %s exactly once", old, s)
		}
		return strings.Replace(s, old, new, 1)
	}
	config := func(slug string, out any) {
		t.Helper()
		if err := json.Unmarshal(w.node(slug).Config, out); err != nil {
			t.Fatal(err)
		}
	}

	var data struct{ Tables []obj }
	config("journal", &data)
	data.Tables[0]["columns"] = append(data.Tables[0]["columns"].([]any),
		obj{"id": "note-column", "name": "note", "type": "text", "nullable": true})
	w.configure("journal", obj{"tables": data.Tables})

	var valid struct{ Expression string }
	config("valid", &valid)
	w.configure("valid", obj{"expression": valid.Expression + " " + length})

	var input obj
	if err := json.Unmarshal([]byte(value), &input); err != nil {
		t.Fatal(err)
	}
	w.configure("save", obj{"input": input})

	var history struct{ Fields map[string]string }
	config("history", &history)
	// The editor shows these values in one-line inputs, which drop newlines.
	for _, text := range []string{valid.Expression, history.Fields["rows"], history.Fields["columns"], length, cell, field, heading} {
		if text == "" || strings.Contains(text, "\n") {
			t.Fatalf("not one line of text: %q", text)
		}
	}
	w.configure("history", obj{"fields": obj{
		"rows":    replace(history.Fields["rows"], ".outcome", ".outcome, "+cell),
		"columns": replace(history.Fields["columns"], "<th>Outcome</th>", "<th>Outcome</th>"+heading),
		"extra":   field,
	}})
}

// Each server below must see no write.
func TestRefusesOtherServers(t *testing.T) {
	const emptyProject = `{"id":"p","revision":0}`
	for name, tc := range map[string]struct {
		access            string
		session           int
		project, snapshot string
		redirect          bool
		want              string
	}{
		"protected":            {"signed-out", 200, emptyProject, `{}`, false, "local"},
		"redirecting":          {"local", 204, emptyProject, `{}`, true, "302"},
		"has blocks":           {"local", 204, emptyProject, `{"project":"p","revision":0,"nodes":[{"id":"n"}]}`, false, "empty"},
		"has history":          {"local", 204, `{"id":"p","revision":4}`, `{"project":"p","revision":4}`, false, "empty"},
		"has ink":              {"local", 204, emptyProject, `{"project":"p","revision":0,"ink":[{"id":"i"}]}`, false, "empty"},
		"has edges":            {"local", 204, emptyProject, `{"project":"p","revision":0,"edges":[{"id":"e"}]}`, false, "empty"},
		"has layout":           {"local", 204, emptyProject, `{"project":"p","revision":0,"layout":[{"node":"n"}]}`, false, "empty"},
		"has notes":            {"local", 204, emptyProject, `{"project":"p","revision":0,"notes":{"n":[{"id":"t"}]}}`, false, "empty"},
		"no snapshot revision": {"local", 204, emptyProject, `{"project":"p"}`, false, "snapshot"},
		"no project revision":  {"local", 204, `{"id":"p"}`, `{"project":"p","revision":0}`, false, "revision"},
		"other project":        {"local", 204, emptyProject, `{"project":"q","revision":0}`, false, "snapshot"},
		"no snapshot project":  {"local", 204, emptyProject, `{"revision":0}`, false, "snapshot"},
	} {
		t.Run(name, func(t *testing.T) {
			followed := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method != "GET":
					t.Errorf("wrote %s %s", r.Method, r.URL)
				case r.URL.Path == "/api/access/session":
					w.Header().Set("X-Schematic-Access", tc.access)
					w.WriteHeader(tc.session)
				case r.URL.Path == "/elsewhere":
					followed = true
				case tc.redirect:
					http.Redirect(w, r, "/elsewhere", http.StatusFound)
				case r.URL.Path == "/api/project":
					io.WriteString(w, tc.project)
				default:
					io.WriteString(w, tc.snapshot)
				}
			}))
			defer srv.Close()
			_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
			err := run(t.Context(), []string{"-port", port}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) || followed {
				t.Fatalf("err = %v, followed redirect = %v", err, followed)
			}
		})
	}
}

func TestArguments(t *testing.T) {
	for _, args := range [][]string{{"-port", "0"}, {"-port", "65536"}, {"-port", "x"}, {"extra"}, {"-host", "x"}} {
		if err := run(t.Context(), args, io.Discard); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	for network, address := range map[string]string{"tcp4": net.JoinHostPort(net.IPv4bcast.String(), "80"), "tcp6": net.JoinHostPort(net.IPv6linklocalallnodes.String(), "80")} {
		if loopbackOnly(network, address, nil) == nil {
			t.Errorf("dialled %s", address)
		}
	}
}
