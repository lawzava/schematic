package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/fake"
)

// F7: the done event on the project stream carries the refused calls, so a
// tab that only watches the run can list them.
func TestDoneEventCarriesRefusedCallsToOtherTabs(t *testing.T) {
	e := newPEnv(t, withFake(fake.Demo))
	req, _ := http.NewRequest("GET", e.purl("/events"), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	done := make(chan string, 1)
	go func() {
		var buf []byte
		tmp := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(tmp)
			buf = append(buf, tmp[:n]...)
			for {
				i := bytes.Index(buf, []byte("\n\n"))
				if i < 0 {
					break
				}
				frame := string(buf[:i])
				buf = buf[i+2:]
				for _, line := range strings.Split(frame, "\n") {
					if d, ok := strings.CutPrefix(line, "data: "); ok && strings.Contains(frame, "event: prompt") && strings.Contains(d, `"type":"done"`) {
						done <- d
						return
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	if code, _, raw := e.prompt("demo: refused calls"); code != 200 {
		t.Fatalf("prompt: %d %s", code, raw)
	}
	select {
	case d := <-done:
		var ev struct {
			Errors []string `json:"errors"`
		}
		if err := json.Unmarshal([]byte(d), &ev); err != nil || len(ev.Errors) != 2 {
			t.Errorf("done event = %s", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no done event")
	}
}

func prev(prompt string, applied ...string) edit.Previous {
	return edit.Previous{Prompt: prompt, Stop: edit.StopMaxTurns, Applied: applied}
}

// F5: a continuation lives an hour.
func TestContinuationsExpire(t *testing.T) {
	clock := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	c := newContinuations(func() time.Time { return clock })
	c.put("p1", "s1", prev("build it"))
	clock = clock.Add(59 * time.Minute)
	if got := c.get("p1", "s1"); got == nil || got.Prompt != "build it" {
		t.Fatalf("before expiry: %+v", got)
	}
	clock = clock.Add(2 * time.Minute)
	if got := c.get("p1", "s1"); got != nil {
		t.Errorf("after expiry: %+v", got)
	}
	if c.len() != 0 {
		t.Errorf("expired entry kept: %d", c.len())
	}
}

// F5: entries are kept per project and session, and replaced, not stacked.
func TestContinuationsAreIsolatedByProjectAndSession(t *testing.T) {
	c := newContinuations(time.Now)
	c.put("p1", "s1", prev("a"))
	c.put("p1", "s2", prev("b"))
	c.put("p2", "s1", prev("c"))
	c.put("p1", "s1", prev("d"))
	for _, tc := range []struct{ p, s, want string }{{"p1", "s1", "d"}, {"p1", "s2", "b"}, {"p2", "s1", "c"}} {
		if got := c.get(tc.p, tc.s); got == nil || got.Prompt != tc.want {
			t.Errorf("%s/%s = %+v, want %q", tc.p, tc.s, got, tc.want)
		}
	}
	if c.get("p2", "s2") != nil || c.len() != 3 {
		t.Errorf("len = %d", c.len())
	}
	c.drop("p1", "s1")
	if c.get("p1", "s1") != nil || c.get("p1", "s2") == nil {
		t.Error("drop removed the wrong entry")
	}
}

// F5: over the per-project, global or byte limits the oldest go first.
func TestContinuationsEvictOldestFirst(t *testing.T) {
	clock := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	tick := func() time.Time { clock = clock.Add(time.Second); return clock }

	c := newContinuations(tick)
	for i := range maxContinuationsPerProject + 2 {
		c.put("p1", fmt.Sprint("s", i), prev("x"))
	}
	c.put("p2", "s0", prev("other project"))
	if c.get("p1", "s0") != nil || c.get("p1", "s1") != nil || c.get("p1", "s2") == nil || c.get("p2", "s0") == nil {
		t.Errorf("per-project eviction: %d entries", c.len())
	}

	c = newContinuations(tick)
	for i := range maxContinuations + 1 {
		c.put(fmt.Sprint("p", i), "s", prev("x"))
	}
	if c.len() != maxContinuations || c.get("p0", "s") != nil || c.get(fmt.Sprint("p", maxContinuations), "s") == nil {
		t.Errorf("global eviction: %d entries", c.len())
	}

	c = newContinuations(tick)
	big := strings.Repeat("y", maxContinuationBytes/3)
	for i := range 4 {
		c.put(fmt.Sprint("p", i), "s", prev("x", big))
	}
	if c.get("p0", "s") != nil || c.get("p3", "s") == nil || c.bytes > maxContinuationBytes {
		t.Errorf("byte eviction: %d entries, %d bytes", c.len(), c.bytes)
	}
}
