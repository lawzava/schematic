package capture_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/runtime/capture"
)

func open(t *testing.T, l capture.Limits) *capture.Store {
	t.Helper()
	s, err := capture.Open(filepath.Join(t.TempDir(), "cap"), "draft", l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func email(subject string, pad int) capture.Item {
	return capture.Item{
		Kind: capture.KindEmail, At: time.Unix(1_700_000_000, 0).UTC(), Source: "logic:welcome", Title: subject,
		Email: &capture.Email{From: "app@example.test", To: []string{"ann@example.test"}, Subject: subject, Text: strings.Repeat("x", pad)},
	}
}

func TestAddListGet(t *testing.T) {
	s := open(t, capture.Limits{})
	ctx := context.Background()
	id1, err := s.Add(ctx, email("one", 10))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, capture.Item{Kind: capture.KindRequest, At: time.Unix(1_700_000_001, 0).UTC(), Title: "POST https://api.example.test/x",
		Request: &capture.Request{Method: "POST", URL: "https://api.example.test/x", Outcome: capture.OutcomeCaptured}}); err != nil {
		t.Fatal(err)
	}
	page, err := s.List(ctx, capture.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.Items[0].Kind != capture.KindRequest || page.Items[1].ID != id1 {
		t.Fatalf("newest first expected, got %+v", page.Items)
	}
	if page.Items[1].Email != nil || page.Items[1].Size <= 0 {
		t.Fatalf("list must carry summaries only: %+v", page.Items[1])
	}
	only, _ := s.List(ctx, capture.Query{Kind: capture.KindEmail})
	if len(only.Items) != 1 || only.Items[0].Title != "one" {
		t.Fatalf("kind filter: %+v", only.Items)
	}
	got, err := s.Get(ctx, id1)
	if err != nil || got.Email == nil || got.Email.Subject != "one" || got.Email.To[0] != "ann@example.test" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if _, err := s.Get(ctx, 999); !errors.Is(err, capture.ErrNotFound) {
		t.Fatalf("missing item: %v", err)
	}
}

func TestPaging(t *testing.T) {
	s := open(t, capture.Limits{})
	ctx := context.Background()
	for i := range 5 {
		if _, err := s.Add(ctx, email(string(rune('a'+i)), 1)); err != nil {
			t.Fatal(err)
		}
	}
	p1, _ := s.List(ctx, capture.Query{Limit: 2})
	if len(p1.Items) != 2 || p1.Next == 0 {
		t.Fatalf("page 1: %+v", p1)
	}
	p2, _ := s.List(ctx, capture.Query{Limit: 2, Before: p1.Next})
	p3, _ := s.List(ctx, capture.Query{Limit: 2, Before: p2.Next})
	if len(p2.Items) != 2 || len(p3.Items) != 1 || p3.Next != 0 {
		t.Fatalf("pages: %d %d %d next=%d", len(p1.Items), len(p2.Items), len(p3.Items), p3.Next)
	}
	if p1.Items[0].Title != "e" || p3.Items[0].Title != "a" {
		t.Fatalf("order: %q ... %q", p1.Items[0].Title, p3.Items[0].Title)
	}
}

func TestBoundedByCount(t *testing.T) {
	s := open(t, capture.Limits{MaxItems: 3})
	ctx := context.Background()
	for i := range 6 {
		if _, err := s.Add(ctx, email(string(rune('a'+i)), 1)); err != nil {
			t.Fatal(err)
		}
	}
	n, _, _ := s.Stats(ctx)
	page, _ := s.List(ctx, capture.Query{})
	if n != 3 || len(page.Items) != 3 || page.Items[0].Title != "f" || page.Items[2].Title != "d" {
		t.Fatalf("oldest must go first: n=%d %+v", n, page.Items)
	}
}

func TestBoundedByBytes(t *testing.T) {
	s := open(t, capture.Limits{MaxBytes: 10_000, MaxItemBytes: 4_000})
	ctx := context.Background()
	for i := range 10 {
		if _, err := s.Add(ctx, email(string(rune('a'+i)), 1500)); err != nil {
			t.Fatal(err)
		}
	}
	_, total, _ := s.Stats(ctx)
	page, _ := s.List(ctx, capture.Query{})
	if total > 10_000 || len(page.Items) == 0 || len(page.Items) >= 10 || page.Items[0].Title != "j" {
		t.Fatalf("bytes=%d items=%d", total, len(page.Items))
	}
}

func TestItemTooLarge(t *testing.T) {
	s := open(t, capture.Limits{MaxItemBytes: 1000})
	if _, err := s.Add(context.Background(), email("big", 5000)); !errors.Is(err, capture.ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func TestPersistsAcrossOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cap")
	s, err := capture.Open(dir, "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(context.Background(), email("kept", 1)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = capture.Open(dir, "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	page, _ := s.List(context.Background(), capture.Query{})
	if len(page.Items) != 1 || page.Items[0].Title != "kept" {
		t.Fatalf("items after reopen: %+v", page.Items)
	}
	if s.Env() != "draft" {
		t.Fatalf("Env = %q", s.Env())
	}
}

func TestEnvironmentsAreSeparateFiles(t *testing.T) {
	dir := t.TempDir()
	a, err := capture.Open(dir, "draft", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := capture.Open(dir, "staging", capture.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := a.Add(context.Background(), email("only-draft", 1)); err != nil {
		t.Fatal(err)
	}
	page, _ := b.List(context.Background(), capture.Query{})
	if len(page.Items) != 0 {
		t.Fatalf("environments share captures: %+v", page.Items)
	}
	if _, err := capture.Open(dir, "../escape", capture.Limits{}); err == nil {
		t.Fatal("an environment name must not escape the directory")
	}
}
