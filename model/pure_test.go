package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestM7ConcurrentWritersOnOneFieldExactlyOneWins(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.addBlock(user, n, "orders", `{"size":1}`)
	const writers = 8
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			actor := Actor{Type: ActorAgent, ID: "a", Session: fmt.Sprintf("s%d", i)}
			_, errs[i] = f.Apply(bg, f.change(actor, 1, NodeConfigure{ID: n, Patch: json.RawMessage(fmt.Sprintf(`{"size":%d}`, i+10))}))
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrConflict):
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 || f.head() != 2 {
		t.Fatalf("%d writers won, head %d", ok, f.head())
	}
}

func TestULIDs(t *testing.T) {
	g := newULIDGen()
	g.rand = func(b []byte) error {
		for i := range b {
			b[i] = 0x01
		}
		return nil
	}
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	a, _ := g.next(at)
	b, _ := g.next(at)                 // same millisecond: incremented
	c, _ := g.next(at.Add(-time.Hour)) // clock went back: still increasing
	d, _ := g.next(at.Add(time.Second))
	all := []string{a, b, c, d}
	for _, id := range all {
		if !ValidID(id) {
			t.Errorf("%q is not valid", id)
		}
	}
	if !slices.IsSorted(all) || a == b || b == c || c == d {
		t.Fatalf("not strictly increasing: %v", all)
	}
	// A known vector: millisecond 0 and zero entropy.
	if got := encodeULID(0, [10]byte{}); got != "00000000000000000000000000" {
		t.Fatalf("zero ULID = %s", got)
	}
	for _, bad := range []string{"", "short", "0000000000000000000000000U", "80000000000000000000000000", "0000000000000000000000000/"} {
		if ValidID(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestMergePatchAndLeaves(t *testing.T) {
	cases := []struct{ target, patch, want string }{
		{`{"a":1}`, `{"b":2}`, `{"a":1,"b":2}`},
		{`{"a":{"b":1,"c":2}}`, `{"a":{"b":null}}`, `{"a":{"c":2}}`},
		{`{"a":[1,2]}`, `{"a":[3]}`, `{"a":[3]}`},
		{`{"a":1}`, `{"a":{"b":2}}`, `{"a":{"b":2}}`},
		{`{"a":{"b":2}}`, `{"a":3}`, `{"a":3}`},
		{`{}`, `{"a":{}}`, `{"a":{}}`},
	}
	for _, c := range cases {
		tv, _ := decodeJSON([]byte(c.target))
		pv, _ := decodeJSON([]byte(c.patch))
		if got := string(canonicalJSON(mergePatch(tv, pv))); got != c.want {
			t.Errorf("merge(%s, %s) = %s, want %s", c.target, c.patch, got, c.want)
		}
	}
	pv, _ := decodeJSON([]byte(`{"z":{"y":1,"x":null},"a":[1],"e":{},"k/l":2}`))
	var got []string
	for _, l := range patchLeaves(pv) {
		got = append(got, fmt.Sprintf("%s:%v", l.Path, l.Delete))
	}
	want := []string{"/a:false", "/e:false", "/k~1l:false", "/z/x:true", "/z/y:false"}
	if !slices.Equal(got, want) {
		t.Fatalf("leaves = %v, want %v", got, want)
	}
	// Big numbers survive.
	v, _ := decodeJSON([]byte(`{"n":12345678901234567890}`))
	if s := string(canonicalJSON(v)); s != `{"n":12345678901234567890}` {
		t.Fatalf("number mangled: %s", s)
	}
}

func TestOverlaps(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"/a", "/a", true}, {"/a", "/a/b", true}, {"/a/b", "/a", true},
		{"/a", "/ab", false}, {"/a/b", "/a/c", false}, {"n/1", "n/1/intent", true}, {"n/1/intent", "n/1/name", false},
	} {
		if overlaps(c.a, c.b) != c.want {
			t.Errorf("overlaps(%q, %q) != %v", c.a, c.b, c.want)
		}
	}
}

func TestPointerHelpers(t *testing.T) {
	root := map[string]any{}
	if err := setAt(root, "/a~1b/c", "v"); err != nil {
		t.Fatal(err)
	}
	if v, ok := getAt(root, "/a~1b/c"); !ok || v != "v" {
		t.Fatalf("getAt = %v %v", v, ok)
	}
	if err := deleteAt(root, "/a~1b/c"); err != nil {
		t.Fatal(err)
	}
	if _, ok := getAt(root, "/a~1b/c"); ok {
		t.Fatal("still there")
	}
	if _, err := splitPointer("no-slash"); err == nil {
		t.Fatal("bad pointer accepted")
	}
}
