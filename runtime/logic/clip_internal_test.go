package logic

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Issue #114: a clipped error stays valid UTF-8 and says it was clipped.
func TestM42ClipCutsOnARuneBoundary(t *testing.T) {
	if got := clip("short", 10); got != "short" {
		t.Fatalf("clip(short) = %q", got)
	}
	s := strings.Repeat("a", 9) + "€€" // € is three bytes: byte 10 is inside it
	got := clip(s, 10)
	if !utf8.ValidString(got) || got != strings.Repeat("a", 9)+"…" {
		t.Fatalf("clip = %q, want nine a and an ellipsis", got)
	}
	if got := clip(strings.Repeat("é", 200), maxErrorText); !utf8.ValidString(got) || !strings.HasSuffix(got, "…") || len(got) > maxErrorText+len("…") {
		t.Fatalf("clip of a long error = %q", got)
	}
}
