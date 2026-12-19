package inkmodel

import (
	"encoding/json"
	"testing"
)

func TestAddArgsCarriesClientID(t *testing.T) {
	id := NewID()
	args, err := AddArgs(id, Stroke{Points: []Point{{X: 2}}})
	var wire struct {
		ID      string
		Strokes Stroke
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(args, &wire); err != nil || wire.ID != id || wire.Strokes.Points[0].X != 2 {
		t.Fatalf("ink add lost identity or geometry: %s %v", args, err)
	}
	if NewID() == id {
		t.Fatal("stroke IDs repeated")
	}
}

func TestLocalStrokeSurvivesUntilMatchingSnapshot(t *testing.T) {
	var local Local
	s := Stroke{Points: []Point{{X: 1, Y: 2, Pressure: .5}}}
	local.Keep("client-a", s)
	local.Keep("client-b", s)
	local.Settle(map[string]bool{"remote": true})
	if len(local) != 2 || local["client-a"].Failed || len(local["client-a"].Stroke.Points) != 1 {
		t.Fatalf("completed stroke disappeared before echo: %+v", local)
	}
	local.Fail("client-b")
	local.Settle(map[string]bool{"client-a": true})
	if len(local) != 1 || !local["client-b"].Failed {
		t.Fatalf("failure must remain visibly distinct: %+v", local)
	}
	// A refresh can confirm a write whose response was lost, clearing failure.
	local.Settle(map[string]bool{"client-b": true})
	if len(local) != 0 {
		t.Fatal("snapshot echo must retire the local copy")
	}
	local.Fail("unknown")
	if len(local) != 0 {
		t.Fatal("late failure recreated an already-confirmed stroke")
	}
}
