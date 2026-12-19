package model

import (
	"fmt"
	"reflect"
	"testing"
)

func TestM1_11TimelineBeforePagesLatestWithoutSkipping(t *testing.T) {
	f := newFixture(t)
	for i := range 7 {
		f.apply(agentA, int64(i), NodeAdd{ID: tid(i + 1), Kind: "data", Slug: fmt.Sprintf("data-%d", i)})
	}
	all, err := f.Timeline(bg, f.project, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	before := int64(0)
	for end := len(all); end > 0; {
		got, err := f.TimelineBefore(bg, f.project, before, 3)
		if err != nil {
			t.Fatal(err)
		}
		start := max(0, end-3)
		if !reflect.DeepEqual(got, all[start:end]) {
			t.Fatalf("page=%+v want=%+v", got, all[start:end])
		}
		before, end = got[0].ID, start
	}
	if got, err := f.TimelineBefore(bg, f.project, before, 3); err != nil || len(got) != 0 {
		t.Fatalf("end=%+v err=%v", got, err)
	}
}
