package chromemodel

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestM1_11TimelineCapPagingAndClosedEvents(t *testing.T) {
	var timeline Timeline
	if _, ok := timeline.Request(false); ok {
		t.Fatal("closed drawer fetched")
	}
	event := []byte(`{"actor":{"type":"agent","id":"helper","session":"run"},"createdAt":"2026-01-01T00:00:00Z","ops":[{"id":701,"type":"node.add","target":"new"}]}`)
	if _, err := timeline.Event(event); err != nil {
		t.Fatal(err)
	}
	if len(timeline.Items) != 0 {
		t.Fatal("closed drawer retained live history")
	}
	timeline.Open(true)
	for high := 700; high >= 100; high -= 100 {
		req, ok := timeline.Request(high != 700)
		if high < 300 {
			if ok {
				t.Fatal("older fetch exceeds newest-500 retention")
			}
			break
		}
		if !ok {
			t.Fatal("page not requested")
		}
		want := int64(0)
		if high != 700 {
			want = int64(high + 1)
		}
		if req.Before != want {
			t.Fatalf("before=%d want=%d", req.Before, want)
		}
		if _, ok := timeline.Request(true); ok {
			t.Fatal("parallel page fetch")
		}
		page := Page{Next: int64(high - 99), More: true}
		for id := high - 99; id <= high; id++ {
			page.Items = append(page.Items, Entry{ID: int64(id)})
		}
		if err := timeline.Loaded(req, page); err != nil {
			t.Fatal(err)
		}
	}
	if len(timeline.Items) != 500 || timeline.Latest(1)[0].ID != 700 {
		t.Fatalf("cache=%d", len(timeline.Items))
	}
	for id := 701; id <= 1300; id++ {
		data := []byte(fmt.Sprintf(`{"actor":{"type":"user","session":"other"},"ops":[{"id":%d,"type":"note.add"}]}`, id))
		if _, err := timeline.Event(data); err != nil {
			t.Fatal(err)
		}
	}
	if len(timeline.Items) != 500 || timeline.Latest(500)[499].ID != 801 {
		t.Fatal("cache did not retain newest 500")
	}
	if _, err := timeline.Event(event); err != nil {
		t.Fatal(err)
	}
	if len(timeline.Items) != 500 || timeline.Latest(1)[0].ID != 1300 {
		t.Fatal("old replay changed newest window")
	}
}

func TestM1_11TimelinePageAndSSEMergeAndClose(t *testing.T) {
	var timeline Timeline
	timeline.Open(true)
	req, _ := timeline.Request(false)
	data := []byte(`{"actor":{"type":"agent","id":"helper","session":"run"},"createdAt":"2026-01-01T00:00:00Z","ops":[{"id":9,"type":"node.add","target":"b"}]}`)
	entries, err := timeline.Event(data)
	if err != nil || len(entries) != 1 || entries[0].Actor.Session != "run" || entries[0].CreatedAt == "" {
		t.Fatalf("entries=%+v err=%v", entries, err)
	}
	if err := timeline.Loaded(req, Page{Items: []Entry{{ID: 8}, {ID: 9}}, Next: 8, More: true}); err != nil {
		t.Fatal(err)
	}
	if len(timeline.Items) != 2 || timeline.Items[9].Actor.ID != "helper" {
		t.Fatal("page overwrote or duplicated SSE")
	}
	older, ok := timeline.Request(true)
	if !ok || older.Before != 8 {
		t.Fatal("missing older request")
	}
	timeline.Open(false)
	timeline.Open(true)
	current, _ := timeline.Request(false)
	if err := timeline.Loaded(older, Page{Items: []Entry{{ID: 1}}, Next: 1}); err != nil {
		t.Fatal(err)
	}
	if !timeline.Loading || len(timeline.Items) != 0 {
		t.Fatal("stale response affected reopened drawer")
	}
	if err := timeline.Loaded(current, Page{Items: []Entry{{ID: 10}}, Next: 10}); err != nil {
		t.Fatal(err)
	}
	if _, ok := timeline.Request(true); ok {
		t.Fatal("fetched past history end")
	}
}

func TestM1_11ActorLabelsDistinguishUserSessions(t *testing.T) {
	for _, tc := range []struct {
		actor Actor
		want  string
	}{
		{Actor{Type: "user", Session: "tab-local"}, "you"},
		{Actor{Type: "user", Session: "tab-remote-123456789"}, "person · tab-remo"},
		{Actor{Type: "user"}, "person"},
		{Actor{Type: "agent", ID: "helper", Session: "run-2"}, "helper · run-2"},
	} {
		if got := ActorLabel(tc.actor, "tab-local"); got != tc.want {
			t.Fatalf("actor=%+v label=%q want=%q", tc.actor, got, tc.want)
		}
	}
	if got := ActorLabel(Actor{Type: "user"}, ""); got != "person" {
		t.Fatal("empty session claimed as you")
	}
}

func TestM1_11TimelineRefreshReplacesOlderWindowWithoutDroppingLiveEntries(t *testing.T) {
	var timeline Timeline
	timeline.Open(true)
	load := func(low, high int, older bool) {
		t.Helper()
		req, ok := timeline.Request(older)
		if !ok {
			t.Fatal("page refused")
		}
		page := Page{Next: int64(low), More: true}
		for id := low; id <= high; id++ {
			page.Items = append(page.Items, Entry{ID: int64(id)})
		}
		if err := timeline.Loaded(req, page); err != nil {
			t.Fatal(err)
		}
	}
	load(1, 100, false)
	load(1001, 1100, false) // reconnect after a large gap
	if len(timeline.Items) != 100 {
		t.Fatal("refresh retained stale older window")
	}
	for high := 1000; high >= 700; high -= 100 {
		load(high-99, high, true)
	}
	got := timeline.Latest(0)
	if len(got) != 500 || got[499].ID != 601 {
		t.Fatalf("window=%d oldest=%d", len(got), got[len(got)-1].ID)
	}
	if _, ok := timeline.Request(true); ok {
		t.Fatal("cap did not stop older paging")
	}
	req, _ := timeline.Request(false)
	timeline.Event([]byte(`{"actor":{"type":"user","session":"tab"},"ops":[{"id":1101,"type":"node.add"}]}`))
	if err := timeline.Loaded(req, Page{Items: []Entry{{ID: 1100}}, Next: 1100, More: true}); err != nil {
		t.Fatal(err)
	}
	if len(timeline.Items) != 2 || timeline.Latest(1)[0].ID != 1101 {
		t.Fatal("refresh dropped live entry or kept old window")
	}
}

func TestM1_11DisconnectedEntryResolvesWithoutConnectPage(t *testing.T) {
	var targets Targets
	if err := targets.Snapshot([]byte(`{"nodes":[{"id":"root"},{"id":"child","parent":"root"}],"edges":[]}`)); err != nil {
		t.Fatal(err)
	}
	var entry Entry
	if err := json.Unmarshal([]byte(`{"id":101,"type":"edge.disconnect","target":"deleted-edge","owner":"child","args":{"id":"deleted-edge"}}`), &entry); err != nil {
		t.Fatal(err)
	}
	if got := targets.Block(entry); got != "root" {
		t.Fatalf("block=%q", got)
	}
}

// Issue #117: a removed block keeps its last display name, so the
// destructive dialog heads its steps with a name, not an ID.
func TestTargetsKeepTheNameOfARemovedBlock(t *testing.T) {
	var targets Targets
	if err := targets.Snapshot([]byte(`{"nodes":[{"id":"n1","slug":"store","displayName":"Store"},{"id":"n2","slug":"web"}],"edges":[]}`)); err != nil {
		t.Fatal(err)
	}
	if err := targets.Snapshot([]byte(`{"nodes":[],"edges":[]}`)); err != nil {
		t.Fatal(err)
	}
	if got := targets.Name("n1"); got != "Store" {
		t.Fatalf("name = %q", got)
	}
	if got := targets.Name("n2"); got != "web" {
		t.Fatalf("slug fallback = %q", got)
	}
	if got := targets.Name("zz"); got != "" {
		t.Fatalf("unknown = %q", got)
	}
}
