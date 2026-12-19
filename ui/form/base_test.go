package form

import "testing"

func TestFingerprintNoticesAShiftedList(t *testing.T) {
	before := raw(`{"tables":[{"id":"t1","name":"a"},{"id":"t2","name":"b"}]}`)
	after := raw(`{"tables":[{"id":"t0","name":"a"},{"id":"t1","name":"a"},{"id":"t2","name":"b"}]}`)
	if Fingerprint(before, "/tables/0/name", true) == Fingerprint(after, "/tables/0/name", true) {
		t.Fatal("the same path now points at another item")
	}
	if Fingerprint(before, "/tables/1/name", true) == Fingerprint(after, "/tables/1/name", true) {
		t.Fatal("the same path now points at another item")
	}
	same := raw(`{"tables":[{"id":"t1","name":"a"},{"id":"t2","name":"b"}],"retries":3}`)
	if Fingerprint(before, "/tables/1/name", true) != Fingerprint(same, "/tables/1/name", true) {
		t.Fatal("an unrelated change moved the fingerprint")
	}
	// Without the value only the identity of the items on the path counts.
	changed := raw(`{"tables":[{"id":"t1","name":"A"},{"id":"t2","name":"B"}]}`)
	if Fingerprint(before, "/tables/1", false) != Fingerprint(changed, "/tables/1", false) {
		t.Fatal("identity changed with a value")
	}
	if Fingerprint(before, "/tables/1", true) == Fingerprint(changed, "/tables/1", true) {
		t.Fatal("value change not seen")
	}
	// An absent value is not the empty string.
	if Fingerprint(raw(`{}`), "/a", true) == Fingerprint(raw(`{"a":""}`), "/a", true) {
		t.Fatal("absent equals empty")
	}
}

// Rule 4: bounded state.
func TestRecentsExcessIsRetriedUntilTheStateCanGo(t *testing.T) {
	r := Recents{Max: 2}
	for _, id := range []string{"a", "b", "c", "d"} {
		r.Touch(id)
	}
	// Order of use: a b c d. Two too many, oldest first.
	if got := r.Excess(); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("excess = %v", got)
	}
	// "a" has a write in flight and cannot go; "b" can.
	r.Drop("b")
	if got := r.Excess(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("excess after dropping b = %v", got)
	}
	// Later, once the write is done, the skipped block is considered again.
	r.Drop("a")
	if got := r.Excess(); len(got) != 0 {
		t.Fatalf("excess = %v", got)
	}
}

func TestRecentsTouchMovesToTheFront(t *testing.T) {
	r := Recents{Max: 2}
	r.Touch("a")
	r.Touch("b")
	r.Touch("a")
	r.Touch("c")
	if got := r.Excess(); len(got) != 1 || got[0] != "b" {
		t.Fatalf("excess = %v", got)
	}
}

func TestRetain(t *testing.T) {
	m := map[string]int{"a": 1, "b": 2, "c": 3}
	Retain(m, func(k string) bool { return k != "b" })
	if len(m) != 2 || m["b"] != 0 {
		t.Fatalf("m = %v", m)
	}
}
