package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lawzava/schematic/model"
)

func (e *draftEnv) refreshURL() string { return e.apiURL("/environments/draft/refresh") }

func (e *draftEnv) refresh(gen int64) (int, map[string]any) {
	e.t.Helper()
	return e.send("POST", e.refreshURL(), map[string]any{"actor": testUser, "generation": gen, "confirm": true})
}

// rowsSum is a checksum of a database's schema, ownership metadata and the
// rows of table, byte for byte as SQLite returns them.
func rowsSum(t *testing.T, db *sql.DB, table string) string {
	t.Helper()
	h := sha256.New()
	for _, q := range []string{
		`SELECT type, name, tbl_name, sql FROM sqlite_schema ORDER BY type, name`,
		`SELECT * FROM _schematic_owned ORDER BY resource_key`,
		`SELECT rowid, * FROM ` + table + ` ORDER BY rowid`,
	} {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(h, "%#v\n", vals)
		}
		rows.Close()
	}
	return hex.EncodeToString(h.Sum(nil))
}

func fileSum(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func amounts(t *testing.T, db *sql.DB) []int {
	t.Helper()
	rows, err := db.Query(`SELECT amount FROM orders ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var n int
		_ = rows.Scan(&n)
		out = append(out, n)
	}
	return out
}

// M5.4: before the first promote there is no prod data, and the refresh is
// refused with the reason; the draft keeps its data.
func TestM54RefreshBeforeTheFirstPromoteIsRefused(t *testing.T) {
	s := newProdShop(t)
	if _, err := s.draftDB().Exec(`INSERT INTO orders (amount) VALUES (7)`); err != nil {
		t.Fatal(err)
	}
	code, out := s.send("GET", s.refreshURL(), nil)
	if code != 200 || out["available"] != false || out["text"] != "Promote first; draft data starts empty." {
		t.Fatalf("preview = %d %v", code, out)
	}
	code, out = s.refresh(1)
	if code != 409 || out["code"] != "no_prod_data" || out["error"] != "Promote first; draft data starts empty." {
		t.Fatalf("refresh = %d %v", code, out)
	}
	if got := amounts(t, s.draftDB()); len(got) != 1 || got[0] != 7 {
		t.Fatalf("draft rows = %v", got)
	}
}

// M5.4: a refresh copies prod's rows into the draft, re-creates the table
// only the draft has on top of the copy, serves the copy through the draft
// Data API, and leaves prod byte for byte as it was.
func TestM54RefreshCopiesProdAndReplansTheDraft(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	if _, err := s.prodDB().Exec(`INSERT INTO orders (amount) VALUES (11), (22)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.draftDB().Exec(`INSERT INTO orders (amount) VALUES (99)`); err != nil {
		t.Fatal(err)
	}
	// The draft moves on: a notes table prod does not have.
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig(ordersTable,
		`{"id":"t-notes","name":"notes","columns":[{"id":"c-body","name":"body","type":"text","nullable":true}]}`)})
	s.draftApplied()
	if _, err := s.draftDB().Exec(`INSERT INTO notes (body) VALUES ('draft only')`); err != nil {
		t.Fatal(err)
	}

	code, out := s.send("GET", s.refreshURL(), nil)
	if code != 200 || out["available"] != true || out["generation"] != float64(1) ||
		out["text"] != "Replaces draft data with a copy of prod generation 1; draft changes to data are lost." {
		t.Fatalf("preview = %d %v", code, out)
	}
	prodPath := filepath.Join(s.dir, appDataDir, "prod.sqlite")
	rowsBefore, fileBefore := rowsSum(t, s.prodDB(), "orders"), fileSum(t, prodPath)

	if code, out := s.refresh(2); code != 409 || out["code"] != "stale_refresh" {
		t.Fatalf("refresh of another generation = %d %v", code, out)
	}
	code, out = s.refresh(1)
	plan, _ := out["plan"].(map[string]any)
	if code != 200 || plan["state"] != "applied" {
		t.Fatalf("refresh = %d %v", code, out)
	}
	if got := amounts(t, s.draftDB()); len(got) != 2 || got[0] != 11 || got[1] != 22 {
		t.Fatalf("draft rows = %v, want prod's 11 and 22", got)
	}
	if cols := s.columns("notes"); len(cols) != 1 || cols[0] != "body" {
		t.Fatalf("draft notes columns = %v, want the table re-created", cols)
	}
	if n := count(t, s.draftDB(), "notes"); n != 0 {
		t.Fatalf("draft notes = %d rows, want an empty new table", n)
	}
	code, body, _ := s.get(s.apps + "/draft/web/data/tables/orders")
	if code != 200 || !strings.Contains(body, `"amount":11`) || strings.Contains(body, `"amount":99`) {
		t.Fatalf("draft Data API = %d %q", code, body)
	}
	if got := rowsSum(t, s.prodDB(), "orders"); got != rowsBefore {
		t.Fatal("prod rows changed")
	}
	if got := fileSum(t, prodPath); got != fileBefore {
		t.Fatal("prod file bytes changed")
	}
	// The draft Data API writes to the copy.
	if code, body := s.post(s.apps+"/draft/web/data/tables/orders", `{"amount":33}`); code != 201 {
		t.Fatalf("draft write after the refresh = %d %s", code, body)
	}
	if got := amounts(t, s.draftDB()); len(got) != 3 || got[2] != 33 {
		t.Fatalf("draft rows after a write = %v", got)
	}
	if got := rowsSum(t, s.prodDB(), "orders"); got != rowsBefore {
		t.Fatal("a draft write reached prod")
	}
	// Only the user actor refreshes.
	if code, out := s.send("POST", s.refreshURL(), map[string]any{"actor": model.Actor{Type: model.ActorLLM, Session: "x"}, "generation": 1, "confirm": true}); code != 403 {
		t.Fatalf("llm refresh = %d %v", code, out)
	}
}

// post sends a same-origin JSON write to the apps listener.
func (e *draftEnv) post(url, body string) (int, string) {
	e.t.Helper()
	b := newBrowser(e.t)
	code, raw, _ := b.do("POST", url, body, "Origin", e.apps)
	return code, raw
}

// M5.4: draft users are not copied: the draft users database is unchanged, a
// draft user still signs in, and a prod user cannot sign in to the draft.
func TestM54RefreshKeepsDraftUsers(t *testing.T) {
	e := newDraftEnv(t)
	art := e.zipArtifact("<h1>notes</h1>")
	res := e.apply(
		model.NodeAdd{ID: "01J00000000000000000000001", Kind: "users", Slug: "users", Config: json.RawMessage(`{"roles":[{"id":"r-admin","name":"admin"}]}`)},
		model.NodeAdd{ID: "01J00000000000000000000002", Kind: "data", Slug: "shop", Config: tablesConfig(notesTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
		// A users ref needs its identity edge by the end of the change (issue 96).
		model.EdgeConnect{From: "01J00000000000000000000002", FromPort: "identity", To: "01J00000000000000000000001", ToPort: "identity", Config: json.RawMessage(`{}`)},
	)
	users, data, web := res.IDs[0], res.IDs[1], res.IDs[2]
	e.apply(
		model.EdgeConnect{From: web, FromPort: "identity", To: users, ToPort: "identity", Config: json.RawMessage(`{}`)},
		model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)},
	)
	e.draftApplied()
	e.promote()
	draftAuth, prodAuth := e.apps+"/draft/web/auth", e.apps+"/prod/web/auth"
	bob := newBrowser(t)
	if code, body, _ := bob.do("POST", draftAuth+"/signup", `{"email":"bob@example.test","password":"`+m41BobPW+`"}`); code != 201 {
		t.Fatalf("draft sign-up = %d %s", code, body)
	}
	ada := newBrowser(t)
	if code, body, _ := ada.do("POST", prodAuth+"/signup", `{"email":"ada@example.test","password":"`+m41AdaPW+`"}`); code != 201 {
		t.Fatalf("prod sign-up = %d %s", code, body)
	}
	if code, body, _ := ada.do("POST", e.apps+"/prod/web/data/tables/notes", `{"body":"prod note"}`); code != 201 {
		t.Fatalf("prod note = %d %s", code, body)
	}
	draftUsers, _ := filepath.Glob(filepath.Join(e.dir, authDir, "draft", "*.sqlite"))
	if len(draftUsers) != 1 {
		t.Fatalf("draft users databases = %v", draftUsers)
	}
	before := fileSum(t, draftUsers[0])

	if code, out := e.refresh(1); code != 200 {
		t.Fatalf("refresh = %d %v", code, out)
	}
	if got := fileSum(t, draftUsers[0]); got != before {
		t.Fatal("the draft users database changed")
	}
	if n := count(t, e.draftDB(), "notes"); n != 1 {
		t.Fatalf("draft notes = %d, want prod's one", n)
	}
	bob2 := newBrowser(t)
	if code, body, _ := bob2.do("POST", draftAuth+"/signin", `{"email":"bob@example.test","password":"`+m41BobPW+`"}`); code != 200 {
		t.Fatalf("draft user sign-in after the refresh = %d %s", code, body)
	}
	// The prod user's row has no owner among the draft users.
	if code, body, _ := bob2.do("GET", e.apps+"/draft/web/data/tables/notes", ""); code != 200 || strings.Contains(body, "prod note") {
		t.Fatalf("draft user sees = %d %s", code, body)
	}
	if code, _, _ := newBrowser(t).do("POST", draftAuth+"/signin", `{"email":"ada@example.test","password":"`+m41AdaPW+`"}`); code != 401 {
		t.Fatalf("a prod user signed in to the draft after the refresh: %d", code)
	}
}

// M5.4: draft writes while a refresh runs answer 201 or a clean 503, the
// database stays intact, and after the refresh nothing writes to the old file
// (run with -race).
func TestM54DraftWritesDuringTheRefresh(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	if _, err := s.prodDB().Exec(`INSERT INTO orders (amount) VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	draftPath := filepath.Join(s.dir, appDataDir, "draft.sqlite")
	old := filepath.Join(s.dir, "old-draft.db")
	if err := os.Link(draftPath, old); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var wg sync.WaitGroup
	var bad atomic.Value
	url := s.apps + "/draft/web/data/tables/orders"
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b := newBrowser(t)
			for !stop.Load() {
				code, body, _ := b.do("POST", url, `{"amount":500}`, "Origin", s.apps)
				if code != 201 && code != 503 {
					bad.Store(fmt.Sprintf("%d %s", code, body))
				}
			}
		}()
	}
	code, out := s.refresh(1)
	stop.Store(true)
	wg.Wait()
	if code != 200 {
		t.Fatalf("refresh = %d %v", code, out)
	}
	if v := bad.Load(); v != nil {
		t.Fatalf("a write failed uncleanly: %v", v)
	}
	oldDB, err := sql.Open("sqlite", old)
	if err != nil {
		t.Fatal(err)
	}
	defer oldDB.Close()
	nOld := count(t, oldDB, "orders")
	for i := 0; i < 5; i++ {
		if code, body := s.post(url, `{"amount":600}`); code != 201 {
			t.Fatalf("write after the refresh = %d %s", code, body)
		}
	}
	if n := count(t, oldDB, "orders"); n != nOld {
		t.Fatalf("the old draft file grew from %d to %d rows after the swap", nOld, n)
	}
	var check string
	if err := s.draftDB().QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("draft integrity = %q %v", check, err)
	}
	got := amounts(t, s.draftDB())
	if len(got) < 6 || got[0] != 1 {
		t.Fatalf("draft rows = %v, want prod's row first and the later writes", got)
	}
	for _, a := range got[1:] {
		if a != 500 && a != 600 {
			t.Fatalf("draft rows = %v", got)
		}
	}
}
