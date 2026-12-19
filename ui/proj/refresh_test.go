package proj

import (
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	want := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second}
	for i, w := range want {
		if got := Backoff(i); got != w {
			t.Errorf("Backoff(%d) = %v, want %v", i, got, w)
		}
	}
	if Backoff(-1) != 500*time.Millisecond || Backoff(1000) != 10*time.Second {
		t.Error("Backoff must clamp")
	}
}

func TestParseEvent(t *testing.T) {
	ev, err := ParseEvent("change", `{"seq":12,"revision":7,"semantic":false,"actor":{"type":"user","session":"s1"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Seq != 12 || ev.Revision != 7 || ev.Resync || ev.Semantic || ev.Session != "s1" || !ev.Known {
		t.Fatalf("event = %+v", ev)
	}
	ev, err = ParseEvent("resync", `{"seq":40}`)
	if err != nil || !ev.Resync || ev.Seq != 40 || !ev.Known {
		t.Fatalf("resync = %+v, %v", ev, err)
	}
	if _, err := ParseEvent("change", `nope`); err == nil {
		t.Fatal("bad data should fail")
	}
	// Unknown event types are not an error; the caller ignores them.
	if ev, err := ParseEvent("other", `{}`); err != nil || ev.Known {
		t.Fatalf("other = %+v, %v", ev, err)
	}
}
