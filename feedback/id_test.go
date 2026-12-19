package feedback

import (
	"sort"
	"testing"
	"time"
)

func TestIDGeneratorSortsByTime(t *testing.T) {
	var now time.Time
	g := newIDGenerator(func() time.Time { return now })
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	var ids []string
	for i := 0; i < 50; i++ {
		now = base.Add(time.Duration(i) * time.Millisecond)
		ids = append(ids, g.New())
	}
	// Several IDs inside one millisecond must still increase.
	for i := 0; i < 20; i++ {
		ids = append(ids, g.New())
	}
	if !sort.StringsAreSorted(ids) {
		t.Fatalf("ids are not increasing: %v", ids)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if len(id) != 26 {
			t.Fatalf("id %q has length %d, want 26", id, len(id))
		}
		if !validID(id) {
			t.Fatalf("id %q rejected by validID", id)
		}
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
}

func TestIDTimestampDecodes(t *testing.T) {
	at := time.Date(2026, 11, 1, 12, 34, 56, 789_000_000, time.UTC)
	g := newIDGenerator(func() time.Time { return at })
	got, ok := idTime(g.New())
	if !ok || !got.Equal(at) {
		t.Fatalf("idTime = %v, %v; want %v", got, ok, at)
	}
}

func TestValidIDRejectsTraversal(t *testing.T) {
	for _, s := range []string{"", "..", "../etc", "01ARZ3NDEKTSV4RRFFQ69G5FA", "01ARZ3NDEKTSV4RRFFQ69G5FAVX", "01ARZ3NDEKTSV4RRFFQ69G5FA!", "01arz3ndektsv4rrffq69g5fav"} {
		if validID(s) {
			t.Errorf("validID(%q) = true", s)
		}
	}
	if !validID("01ARZ3NDEKTSV4RRFFQ69G5FAV") {
		t.Error("canonical ULID rejected")
	}
}
