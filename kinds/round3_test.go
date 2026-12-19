package kinds_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
)

func TestM11TableScopeRevalidated(t *testing.T) {
	for _, tables := range []string{`[]`, `[{"id":"t","name":"accounts"}]`} {
		t.Run(tables, func(t *testing.T) {
			f := graph(t)
			f.ok(node(1, "frontend", 0, `{}`), node(2, "data", 0, `{"tables":[{"id":"t","name":"users"}]}`),
				edge(10, 1, "data-api", 2, "data-api", `{"tables":["users"]}`))
			before, err := f.s.Snapshot(context.Background(), f.project)
			if err != nil {
				t.Fatal(err)
			}
			f.invalid("edge "+gid(10)+" /tables/0", model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(`{"tables":` + tables + `}`)})
			after, err := f.s.Snapshot(context.Background(), f.project)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("rejected config changed snapshot: %+v -> %+v (%v)", before, after, err)
			}
		})
	}
	for _, edgeFirst := range []bool{true, false} {
		t.Run(fmt.Sprint("coordinated-edge-first=", edgeFirst), func(t *testing.T) {
			f := graph(t)
			f.ok(node(1, "frontend", 0, `{}`), node(2, "data", 0, `{"tables":[{"id":"t","name":"users"}]}`),
				edge(10, 1, "data-api", 2, "data-api", `{"tables":["users"]}`))
			ops := []model.Op{
				model.EdgeConfigure{ID: gid(10), Patch: json.RawMessage(`{"tables":["accounts"]}`)},
				model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(`{"tables":[{"id":"t","name":"accounts"}]}`)},
			}
			if !edgeFirst {
				ops[0], ops[1] = ops[1], ops[0]
			}
			f.ok(ops...)
			snap, err := f.s.Snapshot(context.Background(), f.project)
			if err != nil || string(snap.Edges[0].Config) != `{"tables":["accounts"]}` || !strings.Contains(string(snap.Nodes[1].Config), `"name":"accounts"`) {
				t.Fatalf("coordinated edit=%+v, %v", snap, err)
			}
		})
	}
}

func TestM11EventSourceRevalidated(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "logic", 0, `{}`), node(2, "data", 0, `{}`),
		edge(10, 1, "events", 2, "events", `{}`),
		node(3, "trigger.event", 1, fmt.Sprintf(`{"source":%q}`, gid(2))))
	// Sources are stable IDs, so renaming and configuring the block remain valid.
	f.ok(model.NodeRename{ID: gid(2), Slug: "renamed"}, model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(`{"tables":[]}`)})
	f.invalid("node "+gid(3)+" /source", model.NodeRemove{ID: gid(2)})
	f.invalid("node "+gid(3)+" /source", model.EdgeDisconnect{ID: gid(10)})
	// A source removal may be repaired by a later operation in the same change.
	f.ok(model.NodeRemove{ID: gid(2)}, model.NodeConfigure{ID: gid(3), Patch: json.RawMessage(`{"source":null}`)})
}

func TestM3WrittenArrayDefaultsAreAtomic(t *testing.T) {
	for _, actor := range []model.ActorType{model.ActorUser, model.ActorAgent, model.ActorLLM} {
		for _, configure := range []bool{false, true} {
			t.Run(fmt.Sprint(actor, "/configure=", configure), func(t *testing.T) {
				f := graph(t)
				const cfg = `{"tables":[{"id":"t","name":"users","columns":[{"id":"c","name":"name","type":"text"}]}]}`
				var op model.Op = node(1, "data", 0, cfg)
				if configure {
					f.ok(node(1, "data", 0, `{}`))
					op = model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(cfg)}
				}
				if err := f.apply(actor, op); err != nil {
					t.Fatal(err)
				}
				snap, err := f.s.Snapshot(context.Background(), f.project)
				if err != nil || !strings.Contains(string(snap.Nodes[0].Config), `"unique":false`) {
					t.Fatalf("normalized config=%+v, %v", snap, err)
				}
				rows, err := f.s.FieldSources(context.Background(), gid(1))
				if err != nil {
					t.Fatal(err)
				}
				// The write owns every leaf of the items it added, including
				// the defaults the registry filled in (unique, nullable, ...).
				want := []string{"/tables/~[t]/columns/~[c]/id", "/tables/~[t]/columns/~[c]/name", "/tables/~[t]/columns/~[c]/nullable",
					"/tables/~[t]/columns/~[c]/primary", "/tables/~[t]/columns/~[c]/type", "/tables/~[t]/columns/~[c]/unique",
					"/tables/~[t]/id", "/tables/~[t]/indexes", "/tables/~[t]/name"}
				var got []string
				for _, r := range rows {
					if r.Source != model.Source(actor) {
						t.Fatalf("%s source = %s, want %s", r.Path, r.Source, actor)
					}
					got = append(got, r.Path)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("rows of the written items = %v, want %v", got, want)
				}
			})
		}
	}
}
