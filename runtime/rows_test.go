package runtime_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/lawzava/schematic/runtime"
)

func TestEditorRowsPageAndPause(t *testing.T) {
	f := newFixture(t)
	db, err := f.files.Open("draft")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`WITH RECURSIVE seq(id) AS (SELECT 1 UNION ALL SELECT id+1 FROM seq WHERE id < ?)
		INSERT INTO vault(id,val) SELECT id,'private' FROM seq`, runtime.DefaultLimit+1); err != nil {
		t.Fatal(err)
	}
	read := func(ctx context.Context, after *string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		f.api.ServeEditorRows(w, httptest.NewRequestWithContext(ctx, "GET", "/", nil), "data1", "t-vault", after)
		return w
	}
	type row struct{ ID int }
	var page struct {
		Rows []row
		Next int
	}
	first := read(t.Context(), nil)
	if json.Unmarshal(first.Body.Bytes(), &page) != nil || len(page.Rows) != runtime.DefaultLimit || page.Next != runtime.DefaultLimit {
		t.Fatal(first.Body)
	}
	after := strconv.Itoa(page.Next)
	last := read(t.Context(), &after)
	page.Next = 0
	if json.Unmarshal(last.Body.Bytes(), &page) != nil || len(page.Rows) != 1 || page.Rows[0].ID != runtime.DefaultLimit+1 || page.Next != 0 {
		t.Fatal(last.Body)
	}
	if err := f.api.Pause(t.Context(), func() error {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if got := read(ctx, nil); got.Code != 503 || got.Header().Get("Retry-After") == "" {
			t.Errorf("read during pause: %d %s", got.Code, got.Body)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
