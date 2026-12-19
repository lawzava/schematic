package model

import (
	"context"
	"testing"
)

func TestListProjectsOldestFirst(t *testing.T) {
	f := newFixture(t) // creates "demo"
	ctx := context.Background()
	b, err := f.CreateProject(ctx, "second")
	if err != nil {
		t.Fatal(err)
	}
	c, err := f.CreateProject(ctx, "third")
	if err != nil {
		t.Fatal(err)
	}
	f.apply(user, 0, NodeAdd{Kind: "service", Slug: "web"})

	got, err := f.ListProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != f.project || got[1].ID != b.ID || got[2].ID != c.ID {
		t.Fatalf("projects = %+v, want %s, %s, %s in creation order", got, f.project, b.ID, c.ID)
	}
	if got[0].Name != "demo" || got[0].HeadRevision != 1 || got[1].HeadRevision != 0 || got[0].CreatedAt == "" {
		t.Fatalf("fields = %+v", got)
	}
}

func TestListProjectsEmpty(t *testing.T) {
	s, err := Open(t.TempDir() + "/empty.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.ListProjects(context.Background())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("ListProjects = %v, %v", got, err)
	}
}
