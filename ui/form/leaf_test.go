package form

import (
	"strings"
	"testing"
)

func TestQueueSerializesEditsPerBlock(t *testing.T) {
	var q Queue
	// Every semantic edit of a block has the block as its scope.
	q.Push(Edit{Key: "A|config:/x", Scope: []string{"A"}, Tag: "a1"})
	q.Push(Edit{Key: "A|intent", Scope: []string{"A"}, Tag: "a2"})
	q.Push(Edit{Key: "B|config:/x", Scope: []string{"B"}, Tag: "b1"})
	a1 := next(t, &q)
	b1 := next(t, &q) // another block goes in parallel
	if a1.Tag != "a1" || b1.Tag != "b1" {
		t.Fatalf("got %s %s", a1.Tag, b1.Tag)
	}
	none(t, &q) // a2 waits for A
	q.Done(a1, 5)
	none(t, &q) // and for a snapshot that holds the first write
	q.Synced(5)
	if e := next(t, &q); e.Tag != "a2" {
		t.Fatalf("got %s", e.Tag)
	}
}

// Rule 3: the edit knows the value it started from; if the server value moved
// before the edit is sent, it is not sent.
func TestLeafIsNotSentWhenTheValueChangedMeanwhile(t *testing.T) {
	start := raw(`{"db":{"engine":"sqlite"}}`)
	leaf := Leaf{Path: "/db/engine", Start: StartOf(start, "/db/engine"), Val: raw(`"pg"`)}
	latest := raw(`{"db":{"engine":"mysql"}}`) // a remote write between start and send
	patch, changed, err := leaf.Patch(latest, false)
	if err != nil || !changed || patch != nil {
		t.Fatalf("patch=%s changed=%v err=%v", patch, changed, err)
	}
	if got := NowText(&Field{Kind: String}, latest, "/db/engine"); got != "mysql" {
		t.Fatalf("now = %q", got)
	}
	// The person chose to apply theirs anyway.
	patch, changed, err = leaf.Patch(latest, true)
	if err != nil || changed || string(patch) != `{"db":{"engine":"pg"}}` {
		t.Fatalf("apply: patch=%s changed=%v err=%v", patch, changed, err)
	}
	// Nothing moved: sent.
	patch, changed, err = leaf.Patch(start, false)
	if err != nil || changed || string(patch) != `{"db":{"engine":"pg"}}` {
		t.Fatalf("plain: patch=%s changed=%v err=%v", patch, changed, err)
	}
}

// Rule 3: a leaf in an array is rebuilt into the whole array from the latest
// config, so a sibling written earlier is kept.
func TestLeafInAnArrayIsRebuiltFromTheLatestSnapshot(t *testing.T) {
	startCfg := raw(`{"tables":[{"id":"t1","name":"a","seedHints":""}]}`)
	leaf := Leaf{Path: "/tables/0/name", Start: StartOf(startCfg, "/tables/0/name"), Val: raw(`"orders"`)}
	// seedHints was written by this person's earlier edit and is in the latest
	// snapshot: the array sent must hold it.
	latest := raw(`{"tables":[{"id":"t1","name":"a","seedHints":"keep me"}]}`)
	patch, changed, err := leaf.Patch(latest, false)
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if !strings.Contains(string(patch), `"seedHints":"keep me"`) || !strings.Contains(string(patch), `"name":"orders"`) {
		t.Fatalf("patch = %s", patch)
	}
	// The same path pointing at another item after the list shifted: not sent.
	shifted := raw(`{"tables":[{"id":"t0","name":"a"},{"id":"t1","name":"a","seedHints":"keep me"}]}`)
	if _, changed, _ := leaf.Patch(shifted, false); !changed {
		t.Fatal("a shifted list was edited at the old position")
	}
}

func TestLeafRemoveAndAbsentStart(t *testing.T) {
	cfg := raw(`{"a":1}`)
	rm := Leaf{Path: "/a", Start: StartOf(cfg, "/a"), Remove: true}
	patch, changed, err := rm.Patch(cfg, false)
	if err != nil || changed || string(patch) != `{"a":null}` {
		t.Fatalf("patch=%s changed=%v err=%v", patch, changed, err)
	}
	// A field that was absent when the person began, and is still absent.
	add := Leaf{Path: "/b", Start: StartOf(cfg, "/b"), Val: raw(`2`)}
	if _, changed, _ := add.Patch(cfg, false); changed {
		t.Fatal("absent start reported as changed")
	}
	if _, changed, _ := add.Patch(raw(`{"a":1,"b":9}`), false); !changed {
		t.Fatal("a value that appeared meanwhile was not noticed")
	}
}
