//go:build js

package main

import (
	"testing"

	"github.com/lawzava/schematic/ui/form"
)

// Lose the reply to B. Block the queue so we can inspect the
// actual next write without a network or a clock.
func lostName(t *testing.T) *inspector {
	t.Helper()
	in := &inspector{root: "one", sel: "one", states: map[string]*blockState{}, nextRec: 1}
	in.st = in.state("one")
	in.model = form.Model{Revision: 4, Nodes: map[string]form.Block{"one": {ID: "one", DisplayName: "A"}}}
	in.st.shown[keyName], in.st.edits[keyName] = "A", 1
	in.recs = []*editRec{{node: "one", root: "one", id: 1, key: keyName, state: recSending,
		typed: true, start: "A", text: "B", after: "B", ackRev: 5,
		cur: func(b form.Block) string { return b.DisplayName }}}
	in.live = &live{}
	in.live.ref.Event(1, true) // refresh already in flight
	in.finish(form.Edit{Key: queueKey("one", keyName), Tag: "1"}, in.recs[0], 0, "", nil)
	if r := in.recOf("one", keyName); r == nil || !r.unconfirmed || r.state != recHeld {
		t.Fatalf("expected Save not confirmed: %+v", r)
	}
	in.q.Push(form.Edit{Key: "one", Tag: "block"})
	if _, ok := in.q.Next(); !ok {
		t.Fatal("queue not blocked")
	}
	t.Cleanup(func() { in.state("one").clearDirty(keyName) })
	return in
}

func TestLostReplyUnrelatedRevisionBeforeTyping(t *testing.T) {
	in := lostName(t)
	in.model.Revision = 5 // A unchanged: another field took B's expected revision.
	in.confirmLostReply(in.recs[0])
	in.onInput(keyName, "C")
	in.model.Revision = 6
	in.model.Nodes["one"] = form.Block{ID: "one", DisplayName: "B"}
	in.noteShown(keyName, true)
	in.commitText(keyName)
	if r := in.recOf("one", keyName); r == nil || r.start != "A" || r.apply || r.text != "C" {
		t.Fatalf("later B must conflict: %+v", r)
	}
}

func TestLostReplyNewInput(t *testing.T) {
	for _, tc := range []struct {
		name, typed, current, base string
		rev                        int64
	}{
		{"own snapshot", "C", "B", "B", 5},
		{"foreign snapshot", "C", "D", "A", 5},
		{"skipped revision", "C", "B", "A", 6},
		{"revert", "A", "B", "B", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := lostName(t)
			in.onInput(keyName, tc.typed)
			in.model.Revision = tc.rev
			in.model.Nodes["one"] = form.Block{ID: "one", DisplayName: tc.current}
			in.noteShown(keyName, true)
			in.commitText(keyName)
			in.q.Failed(form.Edit{Tag: "block"})
			e, ok := in.q.Next()
			r := in.recFor(e)
			if !ok || r == nil || r.text != tc.typed || r.start != tc.base {
				t.Fatalf("want %q based on %q, got %+v", tc.typed, tc.base, r)
			}
			if tc.base != tc.current {
				in.launch(e, r)
				if r.state != recHeld || r.apply || r.unconfirmed || r.nowText != tc.current {
					t.Fatalf("missing conflict: %+v", r)
				}
			} else if _, after, err := r.mk(in.model.Nodes["one"]); err != nil || after != tc.typed {
				t.Fatalf("write %q: %v", after, err)
			}
		})
	}
}

func TestLostReplyRevertBeforeRefresh(t *testing.T) {
	in := lostName(t)
	in.onInput(keyName, "A")
	in.flushDirty()
	in.selectEditor("two")
	in.model.Revision = 5
	in.model.Nodes["one"] = form.Block{ID: "one", DisplayName: "B"}
	in.selectEditor("one")
	if got := in.typedOr(keyName, "B"); got != "A" {
		t.Fatalf("revert lost on focus switch: %q", got)
	}
	in.applyHeld(keyName)
	if r := in.recOf("one", keyName); r == nil || r.start != "B" || r.text != "A" || r.apply || in.q.Len() != 1 {
		t.Fatalf("retry must restore A against B: %+v", r)
	}
}

func TestLostReplyDebounceThenExplicitCommit(t *testing.T) {
	in := lostName(t)
	in.onInput(keyName, "C")
	in.commitText(keyName) // debounce before the refresh
	if in.q.Len() != 0 || in.typedOr(keyName, "A") != "C" {
		t.Fatal("sent against stale A or lost C")
	}
	in.model.Revision = 5
	in.model.Nodes["one"] = form.Block{ID: "one", DisplayName: "B"}
	in.noteShown(keyName, true)
	in.commitText(keyName) // change event
	if r := in.recOf("one", keyName); r == nil || r.start != "B" || r.text != "C" || r.apply || in.q.Len() != 1 {
		t.Fatalf("explicit C must follow B: %+v", r)
	}
}

func TestLostReplyInvalidInput(t *testing.T) {
	in := lostName(t)
	in.onInput(keyName, "")
	in.flushDirty()
	in.applyHeld(keyName)
	if in.st.problems[keyName] == "" || in.typedOr(keyName, "A") != "" || in.q.Len() != 0 {
		t.Fatal("invalid draft replaced or retried")
	}
	in.model.Revision = 5
	in.model.Nodes["one"] = form.Block{ID: "one", DisplayName: "B"}
	in.noteShown(keyName, false)
	in.onInput(keyName, "C")
	in.commitText(keyName)
	if r := in.recOf("one", keyName); r == nil || r.start != "B" || r.text != "C" {
		t.Fatalf("correction lost its base: %+v", r)
	}
}
