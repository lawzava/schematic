package capturemodel

import (
	"strings"
	"testing"
	"time"
)

const listBody = `{"items":[
 {"id":9,"kind":"request","at":"2026-11-02T10:00:00Z","source":"logic:api/hooks","title":"POST https://api.example.test/x","size":300},
 {"id":8,"kind":"email","at":"2026-11-02T09:59:00Z","title":"Welcome","size":1500}],"next":8}`

func TestParseListAndItem(t *testing.T) {
	p, err := ParseList([]byte(listBody))
	if err != nil || len(p.Items) != 2 || p.Next != 8 || p.Items[1].Title != "Welcome" {
		t.Fatalf("ParseList = %+v, %v", p, err)
	}
	if _, err := ParseList([]byte(`{"items":[{"id":0,"kind":"email"}]}`)); err == nil {
		t.Fatal("an item without an ID must be rejected")
	}
	if _, err := ParseList([]byte(`{"items":[{"id":1,"kind":"sms"}]}`)); err == nil {
		t.Fatal("an unknown kind must be rejected")
	}
	if _, err := ParseList([]byte(`nope`)); err == nil {
		t.Fatal("junk accepted")
	}
	it, err := ParseItem([]byte(`{"id":8,"kind":"email","at":"2026-11-02T09:59:00Z","title":"Welcome","size":10,"email":{"from":"a@example.test","to":["b@example.test"],"subject":"Welcome","text":"Hi"}}`))
	if err != nil || it.Email == nil || it.Email.Text != "Hi" {
		t.Fatalf("ParseItem = %+v, %v", it, err)
	}
	if _, err := ParseItem([]byte(`{"id":8,"kind":"email","title":"x"}`)); err == nil {
		t.Fatal("an email item without its body must be rejected")
	}
}

func TestPaths(t *testing.T) {
	if got := ListPath("p 1", "email", 0, 50); got != "/api/projects/p%201/environments/draft/captures?kind=email&limit=50" {
		t.Fatalf("ListPath = %s", got)
	}
	if got := ListPath("p", "", 7, 20); got != "/api/projects/p/environments/draft/captures?before=7&limit=20" {
		t.Fatalf("ListPath = %s", got)
	}
	if got := ItemPath("p", 12); got != "/api/projects/p/environments/draft/captures/12" {
		t.Fatalf("ItemPath = %s", got)
	}
}

func TestMetaAndSize(t *testing.T) {
	now := time.Date(2026, 11, 2, 10, 5, 0, 0, time.UTC)
	p, _ := ParseList([]byte(listBody))
	if got := Meta(p.Items[0], now); got != "logic:api/hooks · 5m ago · 300 B" {
		t.Fatalf("Meta = %q", got)
	}
	if got := Meta(p.Items[1], now); got != "6m ago · 1.5 KB" {
		t.Fatalf("Meta = %q", got)
	}
	for in, want := range map[int]string{0: "0 B", 999: "999 B", 1000: "1.0 KB", 1536: "1.5 KB", 2_500_000: "2.5 MB"} {
		if got := Size(in); got != want {
			t.Errorf("Size(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestDetailEmail(t *testing.T) {
	it := Item{ID: 1, Kind: KindEmail, Title: "Welcome", Source: "logic:api/mail", Email: &Email{
		From: "App <app@example.test>", To: []string{"a@example.test", "b@example.test"}, Cc: []string{"c@example.test"}, Subject: "Welcome",
		Text: "Hi", HTML: "<p>Hi</p>", Headers: map[string][]string{"X-B": {"2"}, "X-A": {"1", "x"}}, Truncated: true,
	}}
	d := Detail(it)
	if d.Heading != "Welcome" || d.Status != "Captured, not delivered" {
		t.Fatalf("detail = %+v", d)
	}
	want := []Field{{"From", "App <app@example.test>"}, {"To", "a@example.test, b@example.test"}, {"Cc", "c@example.test"}, {"Source", "logic:api/mail"}, {"X-A", "1, x"}, {"X-B", "2"}}
	if len(d.Fields) != len(want) {
		t.Fatalf("fields = %+v", d.Fields)
	}
	for i := range want {
		if d.Fields[i] != want[i] {
			t.Errorf("field %d = %+v, want %+v", i, d.Fields[i], want[i])
		}
	}
	if len(d.Sections) != 2 || d.Sections[0].Title != "Text" || d.Sections[0].Body != "Hi" || d.Sections[1].Title != "HTML source (shown as text, not rendered)" {
		t.Fatalf("sections = %+v", d.Sections)
	}
	if !strings.Contains(d.Note, "cut") {
		t.Fatalf("note = %q", d.Note)
	}
}

func TestDetailRequest(t *testing.T) {
	it := Item{ID: 2, Kind: KindRequest, Title: "POST https://api.example.test/x", Request: &Request{
		Method: "POST", URL: "https://api.example.test/x", Headers: map[string][]string{"Authorization": {"[redacted]"}},
		Body: `{"a":1}`, BodySize: 7, Outcome: "captured",
	}}
	d := Detail(it)
	if d.Status != "Recorded, not sent" || d.Heading != "POST https://api.example.test/x" {
		t.Fatalf("detail = %+v", d)
	}
	if d.Fields[0] != (Field{"Method", "POST"}) || d.Fields[1] != (Field{"URL", "https://api.example.test/x"}) || d.Fields[len(d.Fields)-1] != (Field{"Authorization", "[redacted]"}) {
		t.Fatalf("fields = %+v", d.Fields)
	}
	if len(d.Sections) != 1 || d.Sections[0].Title != "Body (7 B)" {
		t.Fatalf("sections = %+v", d.Sections)
	}
	it.Request.Body, it.Request.Note = "", "not stored: could not redact a body of type text/plain"
	if d := Detail(it); len(d.Sections) != 0 || d.Note != "not stored: could not redact a body of type text/plain (7 B)." {
		t.Fatalf("not-stored detail = %+v", d)
	}
	it.Request.Outcome, it.Request.Status = "passed", 201
	if d := Detail(it); d.Status != "Sent to an allowlisted host, answer 201" {
		t.Fatalf("status = %q", d.Status)
	}
	it.Request.Outcome, it.Request.Error = "failed", "dial refused"
	if d := Detail(it); d.Status != "Failed: dial refused" {
		t.Fatalf("status = %q", d.Status)
	}
}

func TestInboxPaging(t *testing.T) {
	var b Inbox
	if _, ok := b.Request(false); ok {
		t.Fatal("a closed inbox must not request")
	}
	b.Open(true)
	req, ok := b.Request(false)
	if !ok {
		t.Fatal("no request")
	}
	if _, ok := b.Request(false); ok {
		t.Fatal("two requests at once")
	}
	p, _ := ParseList([]byte(listBody))
	b.Loaded(req, p)
	if len(b.Items) != 2 || !b.More() || b.Loading {
		t.Fatalf("after load: %+v", b)
	}
	older, ok := b.Request(true)
	if !ok || older.Before != 8 {
		t.Fatalf("older = %+v, %v", older, ok)
	}
	b.Loaded(older, Page{Items: []Item{{ID: 7, Kind: KindEmail, Title: "old"}}})
	if len(b.Items) != 3 || b.More() || b.Items[2].ID != 7 {
		t.Fatalf("after older: %+v", b.Items)
	}
	// A reload replaces the window; a stale answer is ignored.
	req, _ = b.Request(false)
	b.SetKind(KindEmail)
	if b.Current(req) {
		t.Fatal("a request survived a kind change")
	}
	b.Loaded(req, p)
	if len(b.Items) != 0 {
		t.Fatal("a stale page was applied")
	}
	req, _ = b.Request(false)
	b.Loaded(req, p)
	if b.Kind != KindEmail || len(b.Items) != 2 {
		t.Fatalf("kind=%q items=%d", b.Kind, len(b.Items))
	}
	req, _ = b.Request(false)
	b.Failed(req)
	if b.Loading {
		t.Fatal("still loading after a failure")
	}
}

func TestInboxItemLimit(t *testing.T) {
	var b Inbox
	b.Open(true)
	for len(b.Items) < Limit {
		req, ok := b.Request(len(b.Items) > 0)
		if !ok {
			t.Fatalf("no request at %d items", len(b.Items))
		}
		page := Page{Next: int64(1000 - len(b.Items))}
		for i := 0; i < 100; i++ {
			page.Items = append(page.Items, Item{ID: int64(10_000 - len(b.Items) - i), Kind: KindEmail})
		}
		b.Loaded(req, page)
	}
	if b.More() {
		t.Fatal("the inbox view must stop at its limit")
	}
}
