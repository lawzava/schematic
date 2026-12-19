package proj

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestLayoutChangeJSON(t *testing.T) {
	b, err := LayoutChange("tab-abc", "tab-abc-3", 12, "n1", 10.5, 20, 176, 96)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		BaseRevision   int64  `json:"baseRevision"`
		IdempotencyKey string `json:"idempotencyKey"`
		Actor          struct {
			Type    string `json:"type"`
			Session string `json:"session"`
		} `json:"actor"`
		Ops []struct {
			Type string `json:"type"`
			Args struct {
				Node string  `json:"node"`
				X    float64 `json:"x"`
				Y    float64 `json:"y"`
				W    float64 `json:"w"`
				H    float64 `json:"h"`
			} `json:"args"`
		} `json:"ops"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Actor.Type != "user" || got.Actor.Session != "tab-abc" || got.IdempotencyKey != "tab-abc-3" || got.BaseRevision != 12 {
		t.Fatalf("envelope = %s", b)
	}
	if len(got.Ops) != 1 || got.Ops[0].Type != "layout.set" || got.Ops[0].Args.Node != "n1" || got.Ops[0].Args.X != 10.5 || got.Ops[0].Args.H != 96 {
		t.Fatalf("ops = %s", b)
	}
	if bytes.Contains(b, []byte(`"project"`)) {
		t.Fatalf("project comes from the URL: %s", b)
	}
}

func TestLayoutChangeRejectsNonFinite(t *testing.T) {
	if _, err := LayoutChange("s", "k", 0, "n", math.NaN(), 0, 1, 1); err == nil {
		t.Fatal("NaN must be rejected before it reaches JSON")
	}
	if _, err := LayoutChange("s", "k", 0, "n", 0, math.Inf(1), 1, 1); err == nil {
		t.Fatal("Inf must be rejected")
	}
}

func TestSessionAndKeys(t *testing.T) {
	s, err := NewSession(strings.NewReader("\x01\x02\x03\x04\x05\x06\x07\x08"))
	if err != nil || s != "tab-0102030405060708" {
		t.Fatalf("session = %q, %v", s, err)
	}
	if _, err := NewSession(strings.NewReader("short")); err == nil {
		t.Fatal("short entropy must fail")
	}
	var k Keys
	a, b := k.Next("tab-x"), k.Next("tab-x")
	if a == b || !strings.HasPrefix(a, "tab-x-") {
		t.Fatalf("keys = %q %q", a, b)
	}
}
