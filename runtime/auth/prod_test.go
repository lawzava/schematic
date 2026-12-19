package auth_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/runtime/auth"
)

// M5.1: a Service built for prod serves the prod environment only, keeps its
// users in its own files, and shares no user or session with the draft's.
func TestM51ProdServiceHasSeparateUsersAndSessions(t *testing.T) {
	dir := t.TempDir()
	cfg := auth.Config{Dir: dir, Now: func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) },
		Argon: auth.Argon2Params{Memory: 1024, Time: 1, Threads: 1}}
	draft, err := auth.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer draft.Close()
	pcfg := cfg
	pcfg.Env = "prod"
	prod, err := auth.New(pcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer prod.Close()

	if err := draft.Apply(graph()); err != nil {
		t.Fatal(err)
	}
	// A draft graph is not a prod graph.
	if err := prod.Apply(graph()); err == nil {
		t.Fatal("the prod service accepted a draft graph")
	}
	pg := graph()
	pg.Environment = "prod"
	if err := prod.Apply(pg); err != nil {
		t.Fatal(err)
	}

	send := func(s *auth.Service, env, path, body string, ck *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://apps.test"+path, strings.NewReader(body))
		req.Header.Set(auth.HeaderEnvironment, env)
		req.Header.Set(auth.HeaderConsumer, "fe1")
		req.Header.Set(auth.HeaderMount, "/"+env+"/web")
		req.Header.Set(auth.HeaderScheme, "http")
		req.Header.Set(auth.HeaderClient, "198.51.100.7")
		req.Header.Set("Content-Type", "application/json")
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w
	}
	w := send(draft, "draft", "/signup", creds("ada@example.test", goodPW), nil)
	if w.Code != 201 {
		t.Fatalf("draft sign-up = %d %s", w.Code, w.Body)
	}
	draftCookie := sessionCookie(w)
	// The draft user does not exist in prod, and the draft cookie is no prod session.
	if w := send(prod, "prod", "/signin", creds("ada@example.test", goodPW), nil); w.Code != 401 {
		t.Fatalf("prod sign-in with a draft user = %d, want 401", w.Code)
	}
	if _, ok := prod.Session("prod", "users1", "fe1", reqWithCookie("fe1", draftCookie.Value)); ok {
		t.Fatal("a draft session opened prod")
	}
	// Each service refuses the other's header.
	if w := send(prod, "draft", "/signup", creds("bob@example.test", goodPW), nil); w.Code != 403 {
		t.Fatalf("prod service with the draft header = %d, want 403", w.Code)
	}
	if w := send(draft, "prod", "/signup", creds("bob@example.test", goodPW), nil); w.Code != 403 {
		t.Fatalf("draft service with the prod header = %d, want 403", w.Code)
	}
	w = send(prod, "prod", "/signup", creds("ada@example.test", goodPW), nil)
	if w.Code != 201 {
		t.Fatalf("prod sign-up = %d %s", w.Code, w.Body)
	}
	if _, ok := prod.Session("prod", "users1", "fe1", reqWithCookie("fe1", sessionCookie(w).Value)); !ok {
		t.Fatal("the prod session does not resolve in prod")
	}
	if _, ok := prod.Session("draft", "users1", "fe1", reqWithCookie("fe1", sessionCookie(w).Value)); ok {
		t.Fatal("a prod service resolved a draft session")
	}
	for _, env := range []string{"draft", "prod"} {
		if _, err := os.Stat(filepath.Join(dir, env, "users1.sqlite")); err != nil {
			t.Errorf("no users database for %s: %v", env, err)
		}
	}
}
