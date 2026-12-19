package form

import "testing"

func next(t *testing.T, q *Queue) Edit {
	t.Helper()
	e, ok := q.Next()
	if !ok {
		t.Fatal("no edit ready")
	}
	return e
}

func none(t *testing.T, q *Queue) {
	t.Helper()
	if e, ok := q.Next(); ok {
		t.Fatalf("edit %q should still wait", e.Tag)
	}
}

// Rule 2: different scopes go out together.
func TestQueueSendsDifferentScopesTogether(t *testing.T) {
	var q Queue
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Tag: "x"})
	q.Push(Edit{Key: "A|y", Scope: []string{"A/config/y"}, Tag: "y"})
	q.Push(Edit{Key: "B|x", Scope: []string{"B/config/x"}, Tag: "bx"})
	if a, b, c := next(t, &q), next(t, &q), next(t, &q); a.Tag != "x" || b.Tag != "y" || c.Tag != "bx" {
		t.Fatalf("order = %s %s %s", a.Tag, b.Tag, c.Tag)
	}
}

// Rule 2: one write per scope. A later edit waits for the ack and then for a
// snapshot at or past the ack revision.
func TestQueueSameScopeWaitsForAckAndSnapshot(t *testing.T) {
	var q Queue
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Tag: "x1"})
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Tag: "x2"}) // not coalescing
	x1 := next(t, &q)
	none(t, &q) // x1 is in flight
	q.Done(x1, 7)
	none(t, &q) // acked, but no snapshot has shown revision 7 yet
	q.Synced(6)
	none(t, &q)
	q.Synced(7)
	if e := next(t, &q); e.Tag != "x2" {
		t.Fatalf("got %s", e.Tag)
	}
}

func TestQueueDoesNotWaitForASnapshotThatAlreadyCameBeforeTheAck(t *testing.T) {
	var q Queue
	q.Synced(7)
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Tag: "x1"})
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Tag: "x2"})
	x1 := next(t, &q)
	q.Done(x1, 7)
	if e := next(t, &q); e.Tag != "x2" {
		t.Fatalf("got %s", e.Tag)
	}
}

func TestQueueFailureReleasesTheScopeAtOnce(t *testing.T) {
	var q Queue
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Tag: "x1"})
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Tag: "x2"})
	q.Failed(next(t, &q))
	if e := next(t, &q); e.Tag != "x2" {
		t.Fatalf("got %s", e.Tag)
	}
}

// Rule 2 scenario: own x at 7, a remote write to x at 8, own y at 9. A later
// combined x+y edit waits for both own writes to be shown, so the revision it
// sends from is the minimum of what its controls show, which a stale x keeps
// below 8 (see TestBaseForIsTheOldestRevisionAControlShows).
func TestQueueCombinedEditWaitsForEveryScope(t *testing.T) {
	var q Queue
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Tag: "x"})
	q.Push(Edit{Key: "A|y", Scope: []string{"A/config/y"}, Tag: "y"})
	q.Push(Edit{Key: "A|xy", Scope: []string{"A/config/x", "A/config/y"}, Tag: "xy"})
	x, y := next(t, &q), next(t, &q)
	none(t, &q)
	q.Done(x, 7)
	none(t, &q) // y is still in flight
	q.Done(y, 9)
	q.Synced(7)
	none(t, &q) // y waits for a snapshot at 9
	q.Synced(9)
	if e := next(t, &q); e.Tag != "xy" {
		t.Fatalf("got %s", e.Tag)
	}
}

// Overlapping scopes (a field and the array holding it) also wait for each
// other, and an edit never overtakes an earlier one it overlaps.
func TestQueueOverlappingScopesKeepTheirOrder(t *testing.T) {
	var q Queue
	q.Push(Edit{Key: "A|a", Scope: []string{"A/config/tables"}, Tag: "tables"})
	q.Push(Edit{Key: "A|b", Scope: []string{"A/config/tables/0/name"}, Tag: "name"})
	q.Push(Edit{Key: "A|c", Scope: []string{"A/config/tablesX"}, Tag: "other"}) // only a name prefix
	first := next(t, &q)
	if first.Tag != "tables" {
		t.Fatalf("first = %s", first.Tag)
	}
	if e := next(t, &q); e.Tag != "other" {
		t.Fatalf("second = %s, want the unrelated edit", e.Tag)
	}
	none(t, &q)
	q.Done(first, 3)
	q.Synced(3)
	if e := next(t, &q); e.Tag != "name" {
		t.Fatalf("third = %s", e.Tag)
	}
}

func TestQueueEditWithoutScopeIsScopedByItsKey(t *testing.T) {
	var q Queue
	q.Push(Edit{Key: "A|note:new", Tag: "n1"})
	q.Push(Edit{Key: "A|note:new", Tag: "n2"})
	q.Push(Edit{Key: "B|note:new", Tag: "n3"})
	if a, b := next(t, &q), next(t, &q); a.Tag != "n1" || b.Tag != "n3" {
		t.Fatalf("got %s %s", a.Tag, b.Tag)
	}
	none(t, &q)
}

func TestQueueCoalescesOnlyIdenticalPendingKeys(t *testing.T) {
	var q Queue
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Coalesce: true, Tag: "x1"})
	q.Push(Edit{Key: "B|x", Scope: []string{"B/config/x"}, Coalesce: true, Tag: "bx"})
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Coalesce: true, Tag: "x2"}) // replaces x1, goes last
	if q.Len() != 2 {
		t.Fatalf("len = %d", q.Len())
	}
	if a, b := next(t, &q), next(t, &q); a.Tag != "bx" || b.Tag != "x2" {
		t.Fatalf("got %s %s", a.Tag, b.Tag)
	}
	// A write already on its way is never replaced.
	q.Push(Edit{Key: "A|x", Scope: []string{"A/config/x"}, Coalesce: true, Tag: "x3"})
	if q.Len() != 1 {
		t.Fatalf("len = %d", q.Len())
	}
}
