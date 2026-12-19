package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lawzava/schematic/model"
)

const ordersWithNote = `{"id":"t-orders","name":"orders","columns":[{"id":"c-amount","name":"amount","type":"integer","nullable":true},{"id":"c-note","name":"note","type":"text","nullable":true}]}`

func (e *draftEnv) rollbackPlan(seq int) (int, map[string]any) {
	e.t.Helper()
	return e.send("POST", e.apiURL("/rollback/plan"), map[string]any{"generation": seq})
}

func (e *draftEnv) rollbackConfirm(seq int, plan map[string]any, destructive bool) (int, map[string]any) {
	e.t.Helper()
	return e.send("POST", e.apiURL("/rollback/confirm"), map[string]any{
		"generation": seq, "planId": plan["id"], "confirmDestructive": destructive, "actor": testUser,
	})
}

// generation returns one entry of the prod generation list by sequence number.
func (e *draftEnv) generation(seq int) map[string]any {
	e.t.Helper()
	code, list := e.send("GET", e.apiURL("/generations"), nil)
	if code != 200 {
		e.t.Fatalf("generations = %d %v", code, list)
	}
	for _, g := range list["generations"].([]any) {
		if m := g.(map[string]any); m["seq"] == float64(seq) {
			return m
		}
	}
	e.t.Fatalf("no generation %d in %v", seq, list)
	return nil
}

func openSnapshot(t *testing.T, ref string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(ref, "prod.sqlite")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// M5.2: a promote snapshots prod's database before any step applies; the
// snapshot holds the rows prod had at that moment, under the data directory
// with private permissions, and the generation names it.
func TestM52PromoteTakesASnapshotOfProdFirst(t *testing.T) {
	s := newProdShop(t)
	s.promote() // generation 1: creates prod's database
	for i := 1; i <= 3; i++ {
		if _, err := s.prodDB().Exec(`INSERT INTO orders (amount) VALUES (?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig(ordersWithNote)})
	s.draftApplied()
	s.promote() // generation 2 adds a column
	g := s.generation(2)
	ref, _ := g["snapshotRef"].(string)
	if ref == "" || !strings.HasPrefix(ref, filepath.Join(s.dir, appDataDir, "snapshots", "prod")) {
		t.Fatalf("generation 2 snapshotRef = %q", ref)
	}
	snap := openSnapshot(t, ref)
	if n := count(t, snap, "orders"); n != 3 {
		t.Fatalf("snapshot rows = %d, want the 3 prod had", n)
	}
	var cols int
	if err := snap.QueryRow(`SELECT count(*) FROM pragma_table_info('orders')`).Scan(&cols); err != nil || cols != 1 {
		t.Fatalf("snapshot columns = %d %v: it must predate the new column", cols, err)
	}
	for path, want := range map[string]os.FileMode{ref: 0o700, filepath.Join(ref, "prod.sqlite"): 0o600} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s = %v %v, want %v", path, st, err, want)
		}
	}
	// Generation 1 copied the (empty) database its own plan created.
	if first := s.generation(1); first["snapshotRef"] == nil || first["snapshotRef"] == ref {
		t.Errorf("generation 1 snapshotRef = %v", first["snapshotRef"])
	}
	st := s.promoteStatus()
	if u, _ := st["snapshots"].(map[string]any); u == nil || u["count"] != float64(2) || u["keep"] != float64(10) || u["bytes"].(float64) <= 0 {
		t.Fatalf("status snapshots = %v", st["snapshots"])
	}
}

// M5.2: writers that commit while the snapshot is copied do not tear it.
func TestM52SnapshotIsConsistentWhileProdIsWritten(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	db := s.prodDB()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; !stop.Load(); i++ {
			tx, err := db.Begin()
			if err != nil {
				return
			}
			// Two rows per transaction: a consistent copy has an even count.
			_, e1 := tx.Exec(`INSERT INTO orders (amount) VALUES (?)`, i)
			_, e2 := tx.Exec(`INSERT INTO orders (amount) VALUES (?)`, i)
			if e1 != nil || e2 != nil || tx.Commit() != nil {
				_ = tx.Rollback()
			}
		}
	}()
	defer func() { stop.Store(true); wg.Wait() }()
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig(ordersWithNote)})
	s.draftApplied()
	// The apply itself may lose to the writer (SQLite reports busy and the
	// promote fails whole); what this test checks is the copy, which is taken
	// either way, before any step.
	s.promoteConfirm(s.promotePlan(), false)
	ref, _ := s.generation(2)["snapshotRef"].(string)
	if ref == "" {
		t.Fatal("generation 2 has no snapshot")
	}
	snap := openSnapshot(t, ref)
	var check string
	if err := snap.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("integrity_check = %q %v", check, err)
	}
	if n := count(t, snap, "orders"); n%2 != 0 {
		t.Fatalf("snapshot has %d rows: a transaction was cut in half", n)
	}
}

// M5.2: rolling back to generation 1 after a column was added plans against
// prod as it is. Removing the column loses its data, so the plan is
// destructive; declining leaves the column, rows and generation as they were.
func TestM52RollbackAfterAddingAColumnGoesThroughTheDestructiveGate(t *testing.T) {
	s := newProdShop(t)
	s.promote() // generation 1: orders(amount)
	for i := 1; i <= 2; i++ {
		if _, err := s.prodDB().Exec(`INSERT INTO orders (amount) VALUES (?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig(ordersWithNote)})
	s.draftApplied()
	s.promote() // generation 2 adds note
	if _, err := s.prodDB().Exec(`UPDATE orders SET note = 'kept?'`); err != nil {
		t.Fatal(err)
	}

	code, plan := s.rollbackPlan(1)
	if code != 200 || plan["rollbackTo"] != float64(1) || plan["from"] != float64(2) || plan["generation"] != float64(3) || plan["destructive"] != true {
		t.Fatalf("rollback plan = %d %v", code, plan)
	}
	if steps := strings.Join(stepTexts(plan), "\n"); !strings.Contains(steps, "destructive: Rebuild table orders (2 rows); removed column data is discarded") {
		t.Fatalf("steps = %s", steps)
	}
	if notes := fmt.Sprint(plan["notes"]); !strings.Contains(notes, "Data is never restored") {
		t.Fatalf("notes = %v", plan["notes"])
	}

	code, out := s.rollbackConfirm(1, plan, false)
	if code != 400 || out["code"] != "destructive_unconfirmed" {
		t.Fatalf("rollback without consent = %d %v", code, out)
	}
	if cols := s.prodColumns("orders"); len(cols) != 2 {
		t.Fatalf("the column went without consent: %v", cols)
	}
	// A promote plan does not approve a rollback.
	if code, out := s.rollbackConfirm(1, s.promotePlan(), true); code != 409 || out["code"] != "stale_plan" {
		t.Fatalf("rollback approved by a promote plan = %d %v", code, out)
	}

	code, out = s.rollbackConfirm(1, plan, true)
	gen, _ := out["generation"].(map[string]any)
	if code != 200 || gen["seq"] != float64(3) || gen["status"] != "applied" || !strings.Contains(gen["result"].(string), "Rolled back to generation 1") {
		t.Fatalf("rollback = %d %v", code, out)
	}
	if cols := s.prodColumns("orders"); len(cols) != 1 || cols[0] != "amount" {
		t.Fatalf("prod columns = %v", cols)
	}
	if n := count(t, s.prodDB(), "orders"); n != 2 {
		t.Fatalf("rows = %d, want the 2 kept", n)
	}
	if gen["snapshotRef"] == nil || gen["snapshotRef"] == "" {
		t.Fatalf("the rollback took no snapshot: %v", gen)
	}
	// The snapshot taken before the rollback still has the column, for manual recovery.
	snap := openSnapshot(t, gen["snapshotRef"].(string))
	if n := count(t, snap, "orders WHERE note = 'kept?'"); n != 2 {
		t.Fatalf("snapshot rows with the note = %d", n)
	}
	// The new generation is generation 1's model.
	if g1 := s.generation(1); g1["semanticHash"] != gen["semanticHash"] || g1["revision"] != gen["revision"] {
		t.Fatalf("generation 3 %v is not generation 1 %v", gen, g1)
	}
	st := s.promoteStatus()
	if cur, _ := st["current"].(map[string]any); cur["seq"] != float64(3) {
		t.Fatalf("status = %v", st)
	}
}

// M5.2: rolling back past a table that was removed (with rows) recreates it
// empty and says so; the removed rows survive only in the snapshot.
func TestM52RollbackOfARemovedTableRecreatesItEmptyWithANote(t *testing.T) {
	s := newProdShop(t)
	s.promote() // generation 1 has orders
	for i := 1; i <= 3; i++ {
		if _, err := s.prodDB().Exec(`INSERT INTO orders (amount) VALUES (?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig()}) // the draft waits for its own confirm; prod does not need it
	plan := s.promotePlan()
	if code, out := s.promoteConfirm(plan, true); code != 200 {
		t.Fatalf("drop = %d %v", code, out)
	}
	if cols := s.prodColumns("orders"); len(cols) != 0 {
		t.Fatalf("setup: orders is still there: %v", cols)
	}

	code, rp := s.rollbackPlan(1)
	if code != 200 || rp["destructive"] != false {
		t.Fatalf("rollback plan = %d %v", code, rp)
	}
	if steps := strings.Join(stepTexts(rp), "\n"); !strings.Contains(steps, "safe: Create table orders") {
		t.Fatalf("steps = %s", steps)
	}
	notes := fmt.Sprint(rp["notes"])
	if !strings.Contains(notes, "starts empty") || !strings.Contains(notes, "not restored") {
		t.Fatalf("notes = %v", rp["notes"])
	}
	if text, _ := rp["text"].(string); !strings.Contains(text, "Roll back to generation 1") || !strings.Contains(text, "starts empty") {
		t.Fatalf("plan text = %q", text)
	}
	code, out := s.rollbackConfirm(1, rp, false)
	if gen, _ := out["generation"].(map[string]any); code != 200 || gen["seq"] != float64(3) || gen["status"] != "applied" {
		t.Fatalf("rollback = %d %v", code, out)
	}
	if n := count(t, s.prodDB(), "orders"); n != 0 {
		t.Fatalf("the recreated table has %d rows, want it empty", n)
	}
	// Generation 2's snapshot, taken before it dropped the table, still has the rows.
	snap := openSnapshot(t, s.generation(2)["snapshotRef"].(string))
	if n := count(t, snap, "orders"); n != 3 {
		t.Fatalf("generation 2's snapshot has %d rows, want 3", n)
	}
}

// Only an applied generation other than the current one can be rolled back to,
// and only by a user.
func TestM52RollbackRefusals(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	if code, out := s.rollbackPlan(1); code != 409 || out["code"] != "not_rollbackable" {
		t.Fatalf("rollback to the current generation = %d %v", code, out)
	}
	if code, out := s.rollbackPlan(7); code != 404 {
		t.Fatalf("rollback to an unknown generation = %d %v", code, out)
	}
	if code, out := s.send("POST", s.apiURL("/rollback/plan"), map[string]any{}); code != 400 {
		t.Fatalf("rollback plan without a generation = %d %v", code, out)
	}
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig(ordersWithNote)})
	s.draftApplied()
	s.promote() // generation 2
	_, plan := s.rollbackPlan(1)
	agent := map[string]any{"type": "agent", "session": "s1"}
	if code, out := s.send("POST", s.apiURL("/rollback/confirm"), map[string]any{"generation": 1, "planId": plan["id"], "confirmDestructive": true, "actor": agent}); code != 403 {
		t.Fatalf("an agent rolled back: %d %v", code, out)
	}
	if code, out := s.send("POST", s.apiURL("/rollback/confirm"), map[string]any{"planId": plan["id"], "actor": testUser}); code != 400 {
		t.Fatalf("confirm without a generation = %d %v", code, out)
	}
	if cols := s.prodColumns("orders"); len(cols) != 2 {
		t.Fatalf("a refused rollback changed prod: %v", cols)
	}
}
