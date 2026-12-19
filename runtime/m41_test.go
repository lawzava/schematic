package runtime_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile/caddy"
	adapter "github.com/lawzava/schematic/reconcile/sqlite"
	"github.com/lawzava/schematic/runtime"
	"github.com/lawzava/schematic/runtime/auth"
)

const (
	adaPW = "pw-" + "ada-secret-1"
	bobPW = "pw-" + "bob-secret-2"
)

// userRef is the compiled form of a column with ref "users.user".
const userRef = `"ref":{"nodeId":"users1","name":"users.user"}`

func specOf(name, read, write, extra string) string {
	return `{"id":"t-` + name + `","name":"` + name + `","columns":[
		{"id":"` + name + `-id","name":"id","type":"INTEGER","nullable":false,"primary":true},
		{"id":"` + name + `-body","name":"body","type":"TEXT","nullable":true}` + extra + `],
		"indexes":[],"access":{"read":"` + read + `","write":"` + write + `"}}`
}

var m41Tables = []string{
	// Rows belong to the user in owner_id.
	specOf("notes", "owner", "owner", `,{"id":"n-owner","name":"owner_id","type":"TEXT","nullable":true,`+userRef+`}`),
	specOf("board", "authenticated", "authenticated", ""),
	specOf("posts", "public", "authenticated", ""),
	specOf("guestbook", "public", "public", ""),
	// Owner rule without an owner column, and with one that names another users block.
	specOf("orphans", "owner", "owner", ""),
	specOf("strays", "owner", "owner", `,{"id":"s-owner","name":"owner_id","type":"TEXT","nullable":true,"ref":{"nodeId":"users2","name":"users.user"}}`),
	// Read is owner, write is any signed-in user: a write must not echo foreign rows.
	specOf("inbox", "owner", "authenticated", `,{"id":"i-owner","name":"owner_id","type":"TEXT","nullable":true,`+userRef+`}`),
	specOf("vault", "logic-only", "logic-only", ""),
}

var m41Names = []string{"notes", "board", "posts", "guestbook", "orphans", "strays", "inbox", "vault"}

type m41Fixture struct {
	api   *runtime.DataAPI
	svc   *auth.Service
	files *runtime.Files
	clock *testClock
	ada   string // session cookie values
	bob   string
	adaID string
	bobID string
}

type testClock struct{ t time.Time }

func (c *testClock) Now() time.Time { return c.t }

func newM41Fixture(t *testing.T) *m41Fixture {
	t.Helper()
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var tables, policies []compile.Resource
	var ids []string
	for i, spec := range m41Tables {
		tables = append(tables, tableRes("t-"+m41Names[i], spec))
		ids = append(ids, "t-"+m41Names[i])
	}
	plan, err := a.Plan(context.Background(), "draft", tables)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Apply(context.Background(), "draft", plan, true); err != nil {
		t.Fatal(err)
	}
	pol := func(edge, consumer, users string) compile.Resource {
		spec := map[string]any{"consumer": consumer, "data": "data1", "tables": ids, "mode": "readwrite"}
		if users != "" {
			spec["users"] = users
		}
		raw, _ := json.Marshal(spec)
		return compile.Resource{Key: consumer + "/access." + edge, Kind: "access.policy", Owner: consumer, Spec: raw}
	}
	policies = append(policies, pol("e1", "fe1", "users1"), pol("e2", "anon", ""), pol("e3", "fe2", "users2"))
	g := compile.ResourceGraph{Environment: "draft", Resources: append(tables, policies...)}
	parsed, tabs, err := runtime.ParseGraph(g)
	if err != nil {
		t.Fatal(err)
	}
	clock := &testClock{t: time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)}
	svc, err := auth.New(auth.Config{Dir: t.TempDir(), Now: clock.Now, Argon: auth.Argon2Params{Memory: 1024, Time: 1, Threads: 1},
		IdleTimeout: time.Hour, AbsoluteTimeout: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	ag := compile.ResourceGraph{Environment: "draft", Resources: []compile.Resource{
		{Key: "users1/auth", Kind: "users.auth", Owner: "users1", Spec: json.RawMessage(`{"provider":"email-password"}`)},
		{Key: "users2/auth", Kind: "users.auth", Owner: "users2", Spec: json.RawMessage(`{"provider":"email-password"}`)},
		{Key: "fe1/identity.e1", Kind: "auth.binding", Owner: "fe1", Spec: json.RawMessage(`{"consumer":"fe1","users":"users1"}`)},
		{Key: "fe2/identity.e3", Kind: "auth.binding", Owner: "fe2", Spec: json.RawMessage(`{"consumer":"fe2","users":"users2"}`)},
	}}
	if err := svc.Apply(ag); err != nil {
		t.Fatal(err)
	}
	files := runtime.NewFiles(a.DBPath)
	t.Cleanup(func() { files.Close() })
	api := runtime.Handler(parsed, tabs, files.Open)
	api.SetSessions(svc)
	f := &m41Fixture{api: api, svc: svc, files: files, clock: clock}
	f.ada, f.adaID = f.signUp(t, "fe1", "ada@example.test", adaPW)
	f.bob, f.bobID = f.signUp(t, "fe1", "bob@example.test", bobPW)
	return f
}

func (f *m41Fixture) signUp(t *testing.T, consumer, email, pw string) (cookie, id string) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"email": email, "password": pw})
	req := httptest.NewRequest("POST", "/signup", strings.NewReader(string(b)))
	req.Header.Set(auth.HeaderEnvironment, "draft")
	req.Header.Set(auth.HeaderConsumer, consumer)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.svc.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("sign-up %d: %s", w.Code, w.Body)
	}
	var out struct{ User struct{ ID string } }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	for _, c := range w.Result().Cookies() {
		if strings.HasPrefix(c.Name, auth.CookiePrefix) {
			return c.Value, out.User.ID
		}
	}
	t.Fatal("no session cookie")
	return "", ""
}

func (f *m41Fixture) call(t *testing.T, consumer, cookie, method, target, body string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set(runtime.HeaderEnvironment, "draft")
	req.Header.Set(runtime.HeaderConsumer, consumer)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: auth.CookieName(consumer), Value: cookie})
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, req)
	return w
}

func rows(t *testing.T, w *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	status(t, w, 200)
	var p struct{ Rows []map[string]any }
	decode(t, w, &p)
	return p.Rows
}

// M4.1: the owner rule returns only the signed-in user's rows and refuses
// writes to other people's rows.
func TestM41OwnerRule(t *testing.T) {
	f := newM41Fixture(t)
	// Creating a row stamps the signed-in user as its owner.
	w := f.call(t, "fe1", f.ada, "POST", "/tables/notes", `{"body":"ada one"}`)
	status(t, w, 201)
	var row map[string]any
	decode(t, w, &row)
	if row["owner_id"] != f.adaID {
		t.Fatalf("owner_id %v, want the signed-in user %s", row["owner_id"], f.adaID)
	}
	status(t, f.call(t, "fe1", f.ada, "POST", "/tables/notes", `{"body":"ada two","owner_id":"`+f.adaID+`"}`), 201)
	w = f.call(t, "fe1", f.bob, "POST", "/tables/notes", `{"body":"bob one"}`)
	status(t, w, 201)
	var bobRow map[string]any
	decode(t, w, &bobRow)
	bobKey := "/tables/notes/" + jsonInt(bobRow["id"])

	// A user cannot write a row for someone else.
	w = f.call(t, "fe1", f.ada, "POST", "/tables/notes", `{"body":"forged","owner_id":"`+f.bobID+`"}`)
	status(t, w, 403)
	if !strings.Contains(reason(w), "signed-in user") {
		t.Fatalf("reason %q", reason(w))
	}

	// Reads see only your own rows.
	got := rows(t, f.call(t, "fe1", f.ada, "GET", "/tables/notes", ""))
	if len(got) != 2 {
		t.Fatalf("ada sees %v", got)
	}
	for _, r := range got {
		if r["owner_id"] != f.adaID {
			t.Fatalf("foreign row in list: %v", r)
		}
	}
	if got := rows(t, f.call(t, "fe1", f.bob, "GET", "/tables/notes", "")); len(got) != 1 || got[0]["body"] != "bob one" {
		t.Fatalf("bob sees %v", got)
	}
	// A filter cannot reach past the owner scope.
	if got := rows(t, f.call(t, "fe1", f.ada, "GET", "/tables/notes?where=owner_id:eq:"+f.bobID, "")); len(got) != 0 {
		t.Fatalf("filter escaped the owner scope: %v", got)
	}
	if got := rows(t, f.call(t, "fe1", f.ada, "GET", "/tables/notes?where=body:like:%25", "")); len(got) != 2 {
		t.Fatalf("like filter: %v", got)
	}
	// Someone else's row does not exist for you: get, patch and delete are 404.
	status(t, f.call(t, "fe1", f.ada, "GET", bobKey, ""), 404)
	status(t, f.call(t, "fe1", f.ada, "PATCH", bobKey, `{"body":"hijacked"}`), 404)
	status(t, f.call(t, "fe1", f.ada, "DELETE", bobKey, ""), 404)
	w = f.call(t, "fe1", f.bob, "GET", bobKey, "")
	status(t, w, 200)
	decode(t, w, &row)
	if row["body"] != "bob one" {
		t.Fatalf("bob's row changed: %v", row)
	}
	// Your own rows work; you cannot hand a row away.
	adaKey := "/tables/notes/" + jsonInt(got0(t, f, "fe1", f.ada)["id"])
	status(t, f.call(t, "fe1", f.ada, "PATCH", adaKey, `{"body":"edited"}`), 200)
	status(t, f.call(t, "fe1", f.ada, "PATCH", adaKey, `{"owner_id":"`+f.bobID+`"}`), 403)
	status(t, f.call(t, "fe1", f.ada, "PATCH", adaKey, `{"owner_id":"`+f.adaID+`"}`), 200)
	status(t, f.call(t, "fe1", f.ada, "DELETE", adaKey, ""), 204)
	status(t, f.call(t, "fe1", f.ada, "GET", adaKey, ""), 404)

	// No session: 401, not an empty list.
	status(t, f.call(t, "fe1", "", "GET", "/tables/notes", ""), 401)
	status(t, f.call(t, "fe1", "", "POST", "/tables/notes", `{"body":"x"}`), 401)
	status(t, f.call(t, "fe1", "forged-token", "GET", "/tables/notes", ""), 401)
}

func got0(t *testing.T, f *m41Fixture, consumer, cookie string) map[string]any {
	t.Helper()
	r := rows(t, f.call(t, consumer, cookie, "GET", "/tables/notes", ""))
	if len(r) == 0 {
		t.Fatal("no rows")
	}
	return r[0]
}

func jsonInt(v any) string {
	f, _ := v.(float64)
	b, _ := json.Marshal(int64(f))
	return string(b)
}

// M4.1: authenticated needs any signed-in user; public needs none.
func TestM41AuthenticatedAndPublic(t *testing.T) {
	f := newM41Fixture(t)
	status(t, f.call(t, "fe1", "", "GET", "/tables/board", ""), 401)
	status(t, f.call(t, "fe1", "", "POST", "/tables/board", `{"body":"x"}`), 401)
	status(t, f.call(t, "fe1", "garbage", "GET", "/tables/board", ""), 401)
	status(t, f.call(t, "fe1", f.ada, "POST", "/tables/board", `{"body":"from ada"}`), 201)
	// Any signed-in user reads it, whoever wrote it.
	if got := rows(t, f.call(t, "fe1", f.bob, "GET", "/tables/board", "")); len(got) != 1 {
		t.Fatalf("bob sees %v", got)
	}
	// A session of another users block is not a session here.
	other, _ := f.signUp(t, "fe2", "carol@example.test", "pw-"+"carol-secret-3")
	status(t, f.call(t, "fe1", other, "GET", "/tables/board", ""), 401)

	// public read: no session needed. public/authenticated mix.
	status(t, f.call(t, "fe1", "", "GET", "/tables/posts", ""), 200)
	status(t, f.call(t, "fe1", "", "POST", "/tables/posts", `{"body":"x"}`), 401)
	status(t, f.call(t, "fe1", f.bob, "POST", "/tables/posts", `{"body":"x"}`), 201)
	// public/public: anyone, even an anonymous consumer without an identity edge.
	status(t, f.call(t, "anon", "", "POST", "/tables/guestbook", `{"body":"hi"}`), 201)
	if got := rows(t, f.call(t, "anon", "", "GET", "/tables/guestbook", "")); len(got) != 1 {
		t.Fatalf("guestbook %v", got)
	}
	// logic-only stays closed, signed in or not.
	status(t, f.call(t, "fe1", f.ada, "GET", "/tables/vault", ""), 403)
	status(t, f.call(t, "fe1", f.ada, "POST", "/tables/vault", `{"body":"x"}`), 403)
}

// M4.1: without an identity edge, every user-dependent rule denies.
func TestM41NoIdentityEdgeDenies(t *testing.T) {
	f := newM41Fixture(t)
	for _, c := range []struct{ m, target, body string }{
		{"GET", "/tables/board", ""},
		{"POST", "/tables/board", `{"body":"x"}`},
		{"GET", "/tables/notes", ""},
		{"POST", "/tables/notes", `{"body":"x"}`},
		{"POST", "/tables/posts", `{"body":"x"}`},
	} {
		// Even carrying a real session cookie of fe1's users block.
		w := f.call(t, "anon", f.ada, c.m, c.target, c.body)
		status(t, w, 403)
		if !strings.Contains(reason(w), "identity") {
			t.Errorf("%s %s: reason %q should name the identity edge", c.m, c.target, reason(w))
		}
	}
	status(t, f.call(t, "anon", "", "GET", "/tables/posts", ""), 200)
	// Without a session resolver, nothing user-dependent is served.
	f.api.SetSessions(nil)
	status(t, f.call(t, "fe1", f.ada, "GET", "/tables/board", ""), 403)
	status(t, f.call(t, "fe1", f.ada, "GET", "/tables/posts", ""), 200)
}

// M4.1: an owner rule needs an owner column that references the caller's users
// block; otherwise it denies.
func TestM41OwnerRuleNeedsOwnerColumn(t *testing.T) {
	f := newM41Fixture(t)
	for _, table := range []string{"orphans", "strays"} {
		w := f.call(t, "fe1", f.ada, "GET", "/tables/"+table, "")
		status(t, w, 403)
		if !strings.Contains(reason(w), "owner") {
			t.Errorf("%s: reason %q", table, reason(w))
		}
		status(t, f.call(t, "fe1", f.ada, "POST", "/tables/"+table, `{"body":"x"}`), 403)
	}
}

// A write that the read rule would hide must not echo the row back.
func TestM41WriteDoesNotEchoRowsTheReadRuleHides(t *testing.T) {
	f := newM41Fixture(t)
	w := f.call(t, "fe1", f.ada, "POST", "/tables/inbox", `{"body":"for bob","owner_id":"`+f.bobID+`"}`)
	status(t, w, 201)
	if strings.Contains(w.Body.String(), "for bob") || strings.Contains(w.Body.String(), f.bobID) {
		t.Fatalf("write echoed a row ada cannot read: %s", w.Body)
	}
	if got := rows(t, f.call(t, "fe1", f.ada, "GET", "/tables/inbox", "")); len(got) != 0 {
		t.Fatalf("ada reads bob's inbox: %v", got)
	}
	if got := rows(t, f.call(t, "fe1", f.bob, "GET", "/tables/inbox", "")); len(got) != 1 || got[0]["body"] != "for bob" {
		t.Fatalf("bob's inbox: %v", got)
	}
}

func TestM41SessionLifecycleReachesTheDataAPI(t *testing.T) {
	f := newM41Fixture(t)
	status(t, f.call(t, "fe1", f.ada, "GET", "/tables/board", ""), 200)
	// Sign-out revokes the session for the Data API too.
	req := httptest.NewRequest("POST", "/signout", nil)
	req.Header.Set(auth.HeaderEnvironment, "draft")
	req.Header.Set(auth.HeaderConsumer, "fe1")
	req.AddCookie(&http.Cookie{Name: auth.CookieName("fe1"), Value: f.ada})
	f.svc.ServeHTTP(httptest.NewRecorder(), req)
	status(t, f.call(t, "fe1", f.ada, "GET", "/tables/board", ""), 401)
	// Idle expiry.
	status(t, f.call(t, "fe1", f.bob, "GET", "/tables/board", ""), 200)
	f.clock.t = f.clock.t.Add(2 * time.Hour)
	status(t, f.call(t, "fe1", f.bob, "GET", "/tables/board", ""), 401)
}

// Writes with a session are not allowed from another site.
func TestM41DataAPIWritesRefuseCrossSiteRequests(t *testing.T) {
	f := newM41Fixture(t)
	for _, h := range [][]string{{"Origin", "http://evil.test"}, {"Sec-Fetch-Site", "cross-site"}, {"Sec-Fetch-Site", "same-site"}} {
		w := f.call(t, "fe1", f.ada, "POST", "/tables/board", `{"body":"csrf"}`, h...)
		status(t, w, 403)
		if !strings.Contains(reason(w), "cross-site") {
			t.Fatalf("%v: reason %q", h, reason(w))
		}
		status(t, f.call(t, "fe1", f.ada, "PATCH", "/tables/board/1", `{"body":"csrf"}`, h...), 403)
		status(t, f.call(t, "fe1", f.ada, "DELETE", "/tables/board/1", "", h...), 403)
	}
	if got := rows(t, f.call(t, "fe1", f.ada, "GET", "/tables/board", "")); len(got) != 0 {
		t.Fatalf("a cross-site write landed: %v", got)
	}
	// Same-origin and non-browser clients are fine; reads are never blocked.
	status(t, f.call(t, "fe1", f.ada, "POST", "/tables/board", `{"body":"ok"}`, "Sec-Fetch-Site", "same-origin"), 201)
	status(t, f.call(t, "fe1", f.ada, "GET", "/tables/board", "", "Origin", "http://evil.test"), 200)
}

// The Data API no longer claims that user-aware rules are not enforced.
func TestM41NoNotEnforcedHeader(t *testing.T) {
	f := newM41Fixture(t)
	for _, w := range []*httptest.ResponseRecorder{
		f.call(t, "fe1", f.ada, "GET", "/tables/board", ""),
		f.call(t, "fe1", "", "GET", "/tables/board", ""),
		f.call(t, "ghost", "", "GET", "/tables/board", ""),
	} {
		if v := w.Header().Get("X-Schematic-Auth"); v != "" {
			t.Errorf("status %d still carries X-Schematic-Auth: %q", w.Code, v)
		}
	}
}

func TestM41ParseGraphReadsUsersAndOwnerColumns(t *testing.T) {
	g := compile.ResourceGraph{Resources: []compile.Resource{
		tableRes("t-notes", m41Tables[0]),
		{Key: "fe/access.e", Kind: "access.policy", Owner: "fe", Spec: json.RawMessage(`{"consumer":"fe","data":"data1","tables":["t-notes"],"mode":"read","users":"users1"}`)},
	}}
	pol, tabs, err := runtime.ParseGraph(g)
	if err != nil || len(pol) != 1 || len(tabs) != 1 {
		t.Fatal(pol, tabs, err)
	}
	if pol[0].Users != "users1" {
		t.Fatalf("policy %+v", pol[0])
	}
	if c := tabs[0].Columns[2]; c.Name != "owner_id" || c.UserRef != "users1" {
		t.Fatalf("column %+v", c)
	}
}

func TestM41HeaderNamesMatchCaddy(t *testing.T) {
	for _, p := range [][2]string{
		{auth.HeaderEnvironment, caddy.HeaderEnvironment}, {auth.HeaderConsumer, caddy.HeaderConsumer},
		{auth.HeaderMount, caddy.HeaderMount}, {auth.HeaderScheme, caddy.HeaderScheme}, {auth.HeaderClient, caddy.HeaderClient},
		{runtime.HeaderConsumer, caddy.HeaderConsumer},
	} {
		if p[0] != p[1] {
			t.Errorf("%q != %q", p[0], p[1])
		}
	}
}
