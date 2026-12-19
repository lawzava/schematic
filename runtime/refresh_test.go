package runtime_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	adapter "github.com/lawzava/schematic/reconcile/sqlite"
	"github.com/lawzava/schematic/runtime"
)

// refreshFixture is a draft Data API over a draft database, with a prod
// database of the same schema to refresh from.
type refreshFixture struct {
	a     *adapter.Adapter
	api   *runtime.DataAPI
	files *runtime.Files
	dir   string
}

func newRefreshFixture(t *testing.T) *refreshFixture {
	t.Helper()
	dir := t.TempDir()
	a, err := adapter.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	tables := []compile.Resource{tableRes("t-orders", ordersSpec)}
	for _, env := range []string{"draft", "prod"} {
		p, err := a.Plan(context.Background(), env, tables)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Apply(context.Background(), env, p, true); err != nil {
			t.Fatal(err)
		}
	}
	g := compile.ResourceGraph{Environment: "draft", Resources: append(tables, policyRes("e2", "writer", "readwrite", "t-orders"))}
	pol, tabs, err := runtime.ParseGraph(g)
	if err != nil {
		t.Fatal(err)
	}
	files := runtime.NewFiles(a.DBPath)
	t.Cleanup(func() { files.Close() })
	return &refreshFixture{a: a, api: runtime.Handler(pol, tabs, files.Open), files: files, dir: dir}
}

func (f *refreshFixture) write(ctx context.Context, item string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, "POST", "/tables/orders", strings.NewReader(`{"item":"`+item+`"}`))
	req.Header.Set(runtime.HeaderEnvironment, "draft")
	req.Header.Set(runtime.HeaderConsumer, "writer")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, req)
	return w
}

// swap is the refresh as the draft runs it: close the cached handle, then
// replace the file with prod's copy. It keeps a hard link to the old file and
// returns its path.
func (f *refreshFixture) swap(t *testing.T, n int) string {
	t.Helper()
	if err := f.files.Release("draft"); err != nil {
		t.Error(err)
	}
	old := filepath.Join(f.dir, fmt.Sprintf("old-%d.db", n))
	if err := os.Link(filepath.Join(f.dir, "draft.sqlite"), old); err != nil {
		t.Error(err)
	}
	if err := f.a.CopyEnv(context.Background(), "prod", "draft", nil); err != nil {
		t.Error(err)
	}
	return old
}

func fileRows(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	return orderCount(t, db)
}

func orderCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM orders`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// M5.4: a write that arrives while the draft data is paused waits, and lands in
// the new file after the swap, never in the old one.
func TestM54WriteDuringPauseWaitsAndLandsInTheNewFile(t *testing.T) {
	f := newRefreshFixture(t)
	status(t, f.write(context.Background(), "before"), 201)
	var old string
	done := make(chan *httptest.ResponseRecorder, 1)
	err := f.api.Pause(context.Background(), func() error {
		go func() { done <- f.write(context.Background(), "during") }()
		select {
		case w := <-done:
			t.Errorf("a write went through the pause: %d %s", w.Code, w.Body)
			done <- w
		case <-time.After(150 * time.Millisecond):
		}
		old = f.swap(t, 0)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	w := <-done
	status(t, w, 201)
	if n := fileRows(t, old); n != 1 {
		t.Fatalf("old file has %d rows, want only the one before the pause", n)
	}
	if n := fileRows(t, filepath.Join(f.dir, "draft.sqlite")); n != 1 {
		t.Fatalf("new file has %d rows, want the one written after the swap", n)
	}
}

// A request that cannot wait out the pause fails cleanly with 503.
func TestM54WriteDuringPauseFailsCleanlyWhenItCannotWait(t *testing.T) {
	f := newRefreshFixture(t)
	err := f.api.Pause(context.Background(), func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		w := f.write(ctx, "late")
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(reason(w), "refresh") {
			t.Errorf("write during the pause = %d %q", w.Code, reason(w))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := fileRows(t, filepath.Join(f.dir, "draft.sqlite")); n != 0 {
		t.Fatalf("the refused write landed: %d rows", n)
	}
}

// Under concurrent writers, repeated pauses with a swap never let a write
// reach a file after it was swapped out (run with -race).
func TestM54ConcurrentWritesNeverReachTheOldFile(t *testing.T) {
	f := newRefreshFixture(t)
	var stop atomic.Bool
	var wg sync.WaitGroup
	var bad atomic.Int64
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; !stop.Load(); j++ {
				if w := f.write(context.Background(), fmt.Sprint("w", i, "-", j)); w.Code != 201 {
					bad.Add(1)
				}
			}
		}()
	}
	type swapped struct {
		path string
		n    int
	}
	var olds []swapped
	for round := 0; round < 5; round++ {
		time.Sleep(20 * time.Millisecond)
		err := f.api.Pause(context.Background(), func() error {
			p := f.swap(t, round)
			olds = append(olds, swapped{p, fileRows(t, p)})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait()
	if bad.Load() != 0 {
		t.Fatalf("%d writes failed", bad.Load())
	}
	for _, o := range olds {
		if n := fileRows(t, o.path); n != o.n {
			t.Fatalf("%s had %d rows at the swap and %d later", o.path, o.n, n)
		}
	}
}

// Pause waits for its turn: a second pause runs after the first, not inside it.
func TestM54PausesDoNotOverlap(t *testing.T) {
	f := newRefreshFixture(t)
	var inside atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = f.api.Pause(context.Background(), func() error {
				if inside.Add(1) != 1 {
					t.Error("two pauses overlap")
				}
				time.Sleep(10 * time.Millisecond)
				inside.Add(-1)
				return nil
			})
		}()
	}
	wg.Wait()
}
