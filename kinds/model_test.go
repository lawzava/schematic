package kinds_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

func TestModelValidatorAdapter(t *testing.T) {
	ctx := context.Background()
	s, err := model.Open(filepath.Join(t.TempDir(), "model.db"), model.WithValidator(kinds.NewValidator(kinds.New())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	p, err := s.CreateProject(ctx, "registry-test")
	if err != nil {
		t.Fatal(err)
	}
	frontend, data := "00000000000000000000000001", "00000000000000000000000002"
	apply := func(key string, base int64, ops ...model.Op) error {
		_, err := s.Apply(ctx, model.Change{ProjectID: p.ID, BaseRevision: base, IdempotencyKey: key, Actor: model.Actor{Type: model.ActorUser}, Ops: ops})
		return err
	}
	if err := apply("nodes", 0, model.NodeAdd{ID: frontend, Kind: "frontend", Slug: "frontend"}, model.NodeAdd{ID: data, Kind: "data", Slug: "data"}); err != nil {
		t.Fatal(err)
	}
	if err := apply("edge", 1, model.EdgeConnect{From: frontend, FromPort: "data-api", To: data, ToPort: "data-api"}); err != nil {
		t.Fatal(err)
	}
	err = apply("wrong-edge", 2, model.EdgeConnect{From: data, FromPort: "data-api", To: frontend, ToPort: "data-api"})
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "drag from Frontend's data-api port to Data's data-api port") {
		t.Fatalf("invalid edge = %v", err)
	}
	err = apply("wrong-config", 2, model.NodeConfigure{ID: frontend, Patch: json.RawMessage(`{"mode":"managed"}`)})
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("invalid config = %v", err)
	}
	snap, err := s.Snapshot(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Revision != 2 || len(snap.Edges) != 1 || len(snap.Nodes) != 2 {
		t.Fatalf("rejected operations changed snapshot: %+v", snap)
	}
}
