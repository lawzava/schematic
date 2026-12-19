package sse_test

import (
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm/internal/sse"
)

func TestReader(t *testing.T) {
	in := ": keepalive\n\nevent: a\ndata: one\n\ndata: two\ndata: three\r\n\nevent: tail\ndata: x"
	r := sse.NewReader(strings.NewReader(in))
	var got []sse.Event
	for r.Next() {
		got = append(got, r.Event())
	}
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
	want := []sse.Event{{"a", "one"}, {"", "two\nthree"}, {"tail", "x"}}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d = %v, want %v", i, got[i], want[i])
		}
	}
}
