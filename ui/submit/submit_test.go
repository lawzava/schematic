package submit

import "testing"

func TestNoOverlappingSends(t *testing.T) {
	var tr Tracker
	e := tr.Show()
	if !tr.Begin(e) {
		t.Fatal("first send refused")
	}
	if tr.Begin(e) {
		t.Fatal("second send accepted while the first is in flight")
	}
	if !tr.Sending() {
		t.Fatal("Sending() = false during a send")
	}
	if !tr.Done(e) {
		t.Fatal("Done for the current dialog should apply")
	}
	if tr.Sending() || !tr.Begin(e) {
		t.Fatal("cannot send again after the first finished")
	}
}

func TestReopenDoesNotResetBusy(t *testing.T) {
	var tr Tracker
	e1 := tr.Show()
	tr.Begin(e1)
	// Close and reopen while the request is still in flight.
	e2 := tr.Show()
	if !tr.Sending() {
		t.Fatal("reopening cleared the in-flight send")
	}
	if tr.Begin(e2) {
		t.Fatal("overlapping send accepted after reopen")
	}
}

func TestStaleResultIsIgnoredButFreesTheSlot(t *testing.T) {
	var tr Tracker
	e1 := tr.Show()
	tr.Begin(e1)
	e2 := tr.Show() // the user opened a new dialog and started a new note
	if tr.Done(e1) {
		t.Fatal("a stale completion must not touch the new dialog")
	}
	if tr.Sending() {
		t.Fatal("stale completion left the send slot taken")
	}
	if !tr.Begin(e2) {
		t.Fatal("new dialog cannot send after the old one finished")
	}
}

func TestCurrentAndStaleBegin(t *testing.T) {
	var tr Tracker
	e1 := tr.Show()
	if !tr.Current(e1) {
		t.Fatal("fresh epoch is not current")
	}
	e2 := tr.Show()
	if tr.Current(e1) || !tr.Current(e2) {
		t.Fatal("epoch bookkeeping wrong")
	}
	if tr.Begin(e1) {
		t.Fatal("a send from a closed dialog session was accepted")
	}
}
