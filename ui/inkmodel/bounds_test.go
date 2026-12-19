package inkmodel

import (
	"math"
	"testing"
)

func TestStrokeSplitsAtRawPointLimitWithoutGaps(t *testing.T) {
	var active Stroke
	var chunks []Stroke
	for i := 0; i < 6005; i++ {
		p := Point{X: float64(i), Y: float64(i % 2), Pressure: .5, TiltX: 20}
		if completed, split := active.Append(p); split {
			chunks = append(chunks, completed)
		}
		if len(active.Points) > 2000 {
			t.Fatal("active stroke grew past 2000 raw points")
		}
	}
	chunks = append(chunks, active)
	if len(chunks) != 4 {
		t.Fatalf("got %d chunks, want 4", len(chunks))
	}
	nextX := 0.0
	for i, s := range chunks {
		if len(s.Points) > 2000 || (i < len(chunks)-1 && len(s.Points) != 2000) {
			t.Fatalf("chunk %d has %d raw points", i, len(s.Points))
		}
		start := 0
		if i > 0 {
			prev := chunks[i-1].Points
			if s.Points[0] != prev[len(prev)-1] {
				t.Fatal("split lost its shared endpoint/pressure/tilt")
			}
			start = 1
		}
		for _, p := range s.Points[start:] {
			if p.X != nextX {
				t.Fatalf("lost sample %v: %+v", nextX, p)
			}
			nextX++
		}
		if _, err := AddArgs(NewID(), s); err != nil {
			t.Fatal(err)
		}
	}
	if nextX != 6005 {
		t.Fatalf("kept %v samples, want 6005", nextX)
	}
}

func TestLargestStrokeEncodingIsBounded(t *testing.T) {
	points := make([]Point, 2000)
	for i := range points {
		points[i] = Point{X: math.MaxFloat64, Y: -math.SmallestNonzeroFloat64, Pressure: .12345678912345678, TiltX: 89.12345678912345, TiltY: -89.12345678912345}
	}
	b, err := AddArgs(NewID(), Stroke{Points: points})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > 1<<20 {
		t.Fatalf("bounded stroke produced %d bytes", len(b))
	}
}
