package logic

import (
	"context"
	"testing"
	"time"
)

// Map keys are scalars only: a pointer key (which could form a cycle) is
// refused instead of being followed, and the walk ends promptly.
func TestEncodeJSONRefusesPointerKeys(t *testing.T) {
	var k any
	k = &k
	done := make(chan error, 1)
	go func() {
		_, err := encodeJSON(context.Background(), map[any]any{&k: 1}, 1<<20)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a pointer map key was encoded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("encoding a pointer-cycle key did not end")
	}
}

// Distinct keys that print the same (1 and "1") would make the JSON ambiguous
// and its last value depend on map order; they are refused.
func TestEncodeJSONRefusesCollidingKeys(t *testing.T) {
	if _, err := encodeJSON(context.Background(), map[any]any{1: "integer", "1": "string"}, 1<<20); err == nil {
		t.Fatal("colliding keys were encoded")
	}
	out, err := encodeJSON(context.Background(), map[any]any{"a": 1, 2: "b"}, 1<<20)
	if err != nil || string(out) != `{"2":"b","a":1}` {
		t.Fatalf("mixed distinct keys = %s, %v", out, err)
	}
}

// Invalid UTF-8 keys would both become U+FFFD in JSON and collide there.
func TestEncodeJSONRefusesInvalidUTF8Keys(t *testing.T) {
	if _, err := encodeJSON(context.Background(), map[string]any{"\xfe": 1, "\xff": 2}, 1<<20); err == nil {
		t.Fatal("invalid UTF-8 keys were encoded")
	}
}
