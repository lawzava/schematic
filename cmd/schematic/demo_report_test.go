package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lawzava/schematic/runtime/capture"
)

func TestDemoReportCountsPreviousUTCDayBeyondPageLimit(t *testing.T) {
	e := newDraftEnvWith(t, func(c *config) { c.FakeLLM = true })
	body := `{"actor":{"type":"user","session":"tab-1"},"text":"every night at 02:00 UTC, build a report of yesterday's orders in Go and email it"}`
	rec := httptest.NewRecorder()
	e.app.handler.ServeHTTP(rec, httptest.NewRequest("POST", "/api/projects/"+e.app.project+"/prompt", strings.NewReader(body)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"applied"`) {
		t.Fatalf("prompt = %d %s", rec.Code, rec.Body)
	}
	e.waitBuilt("applied")
	ctx := context.Background()
	snap, err := e.app.store.Snapshot(ctx, e.app.project)
	if err != nil {
		t.Fatal(err)
	}
	var block, trigger string
	for _, n := range snap.Nodes {
		if n.Slug == "every-night" {
			block, trigger = n.ParentID, n.ID
		}
	}
	_, err = e.draftDB().Exec(`
		INSERT INTO customers (id,email) VALUES ('customer','test');
		WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<500)
		INSERT INTO orders (id,customer_id,amount_cents,created_at)
		SELECT n,'customer',1,'2024-02-29T00:00:00Z' FROM seq;
		INSERT INTO orders (id,customer_id,amount_cents,created_at) VALUES
			('late','customer',1,'2024-02-29T23:59:59Z'),
			('early','customer',1,'2024-02-28T23:59:59Z'),
			('today','customer',1,'2024-03-01T00:00:00Z');`)
	if err != nil {
		t.Fatal(err)
	}
	d := e.app.draft
	if _, err := d.logic.Execute(ctx, block, trigger, map[string]any{"time": "0001-01-01T00:00:00Z"}); err == nil {
		t.Fatal("report accepted a zero scheduled time")
	}
	if _, err := d.logic.Execute(ctx, block, trigger, map[string]any{"time": "2024-03-01T02:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	page, err := d.captures.List(ctx, capture.Query{})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("captures = %+v, %v", page, err)
	}
	item, err := d.captures.Get(ctx, page.Items[0].ID)
	if err != nil || item.Email == nil || item.Email.Text != "501 orders yesterday." {
		t.Fatalf("report email = %+v, %v", item.Email, err)
	}
}
