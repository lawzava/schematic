package model

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestLatestTimeline(t *testing.T) {
	f := newFixture(t)
	other, err := f.CreateProject(bg, "other")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		f.apply(agentA, int64(i), NodeAdd{ID: tid(i + 1), Kind: "data", Slug: fmt.Sprintf("data-%d", i)})
		ch := f.change(agentB, int64(i), NodeAdd{ID: tid(i + 10), Kind: "data", Slug: fmt.Sprintf("other-%d", i)})
		ch.ProjectID = other.ID
		if _, err := f.Apply(bg, ch); err != nil {
			t.Fatal(err)
		}
	}
	all, err := f.Timeline(bg, f.project, 0, 10)
	if err != nil || len(all) != 4 {
		t.Fatalf("history=%v err=%v", all, err)
	}
	for _, limit := range []int{1, 2, 4, 10} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			got, err := f.LatestTimeline(bg, f.project, limit)
			if err != nil {
				t.Fatal(err)
			}
			if want := all[len(all)-min(limit, len(all)):]; !reflect.DeepEqual(got, want) {
				t.Fatalf("latest=%+v want=%+v", got, want)
			}
		})
	}
	if got, err := f.LatestTimeline(bg, "absent", 2); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("missing project=%v err=%v", got, err)
	}
	for _, limit := range []int{0, -1} {
		if _, err := f.LatestTimeline(bg, f.project, limit); !errors.Is(err, ErrInvalid) {
			t.Fatalf("unbounded limit %d: %v", limit, err)
		}
	}
}

func TestChangeByIdempotencyKey(t *testing.T) {
	f := newFixture(t)
	ch := f.change(agentA, 0, NodeAdd{ID: tid(1), Kind: "data", Slug: "data"}, NodeSetIntent{ID: tid(1), Text: "shared memory"})
	first, err := f.Apply(bg, ch)
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.CreateProject(bg, "other")
	if err != nil {
		t.Fatal(err)
	}
	ch.ProjectID = other.ID
	ch.Ops = []Op{NodeAdd{ID: tid(2), Kind: "data", Slug: "other"}}
	second, err := f.Apply(bg, ch)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ project, want string }{{f.project, first.ChangeID}, {other.ID, second.ChangeID}} {
		got, err := f.ChangeByIdempotencyKey(bg, tc.project, ch.IdempotencyKey)
		if err != nil || got != tc.want {
			t.Fatalf("lookup in %s=%s want=%s err=%v", tc.project, got, tc.want, err)
		}
	}
	for _, tc := range []struct{ project, key string }{{f.project, "absent"}, {f.project, ""}, {"absent", ch.IdempotencyKey}} {
		if _, err := f.ChangeByIdempotencyKey(bg, tc.project, tc.key); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing lookup %+v: %v", tc, err)
		}
	}
}

func TestBoundedReadQueryPlans(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		name, query, index string
		args               []any
	}{
		{"latest timeline", latestTimelineSQL, "op_timeline", []any{f.project, 2}},
		{"older timeline", timelineBeforeSQL, "op_timeline", []any{f.project, 100, 2}},
		{"idempotency key", changeByIdempotencyKeySQL, "op_idempotency", []any{f.project, "key-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := f.db.QueryContext(bg, "EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var plan string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plan += detail + "\n"
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(plan, "SEARCH op USING INDEX "+tc.index) || strings.Contains(plan, "SCAN ") || strings.Contains(plan, "TEMP B-TREE") {
				t.Fatalf("query must seek using %s without a full scan or sort:\n%s", tc.index, plan)
			}
		})
	}
}
