package model

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func (f *fixture) generation(env string, rev int64, plan string) Generation {
	f.t.Helper()
	snap, err := f.Snapshot(context.Background(), f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	raw, err := snap.CanonicalJSON()
	if err != nil {
		f.t.Fatal(err)
	}
	g, err := f.CreateGeneration(context.Background(), NewGeneration{
		ProjectID: f.project, Env: env, Revision: rev, SemanticHash: snap.Hash(), Model: raw, StackVersion: "mvp2-v1", Plan: plan,
	})
	if err != nil {
		f.t.Fatalf("CreateGeneration: %v", err)
	}
	return g
}

// M5.1: generations are immutable records with a sequence per environment, and
// the prod pointer moves only when a generation is finished as applied.
func TestGenerationsHaveASequencePerEnvironmentAndAPointerThatMovesOnApplied(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.apply(user, 0, NodeAdd{Kind: "data", Slug: "shop", Config: json.RawMessage(`{}`)})

	if _, ok, err := f.CurrentGeneration(ctx, f.project, "prod"); err != nil || ok {
		t.Fatalf("a fresh project has a prod generation: %v %v", ok, err)
	}
	g1 := f.generation("prod", 1, "Add table orders")
	d1 := f.generation("draft", 1, "")
	if g1.Seq != 1 || d1.Seq != 1 || g1.Status != GenerationPlanned {
		t.Fatalf("g1 = %+v d1 = %+v", g1, d1)
	}
	if g1.SemanticHash == "" || g1.StackVersion != "mvp2-v1" || g1.Plan != "Add table orders" || g1.Revision != 1 {
		t.Fatalf("g1 = %+v", g1)
	}

	// A planned or failed generation does not move the pointer.
	if err := f.FinishGeneration(ctx, g1.ID, GenerationApplying, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.FinishGeneration(ctx, g1.ID, GenerationFailed, "static web applied; data shop failed"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := f.CurrentGeneration(ctx, f.project, "prod"); ok {
		t.Fatal("a failed generation became the prod pointer")
	}
	g2 := f.generation("prod", 1, "retry")
	if g2.Seq != 2 {
		t.Fatalf("seq = %d, want 2", g2.Seq)
	}
	if err := f.FinishGeneration(ctx, g2.ID, GenerationApplied, "ok"); err != nil {
		t.Fatal(err)
	}
	cur, ok, err := f.CurrentGeneration(ctx, f.project, "prod")
	if err != nil || !ok || cur.ID != g2.ID || cur.Status != GenerationApplied || cur.AppliedAt == "" {
		t.Fatalf("current = %+v %v %v", cur, ok, err)
	}
	if string(cur.Model) != string(g2.Model) || !strings.Contains(string(cur.Model), `"shop"`) {
		t.Fatalf("model = %s", cur.Model)
	}

	// A failed later generation leaves the pointer on the previous one.
	g3 := f.generation("prod", 1, "third")
	if err := f.FinishGeneration(ctx, g3.ID, GenerationFailed, "boom"); err != nil {
		t.Fatal(err)
	}
	cur, _, _ = f.CurrentGeneration(ctx, f.project, "prod")
	if cur.ID != g2.ID {
		t.Fatalf("pointer = generation %d, want %d", cur.Seq, g2.Seq)
	}

	list, err := f.ListGenerations(ctx, f.project, "prod", 10)
	if err != nil || len(list) != 3 || list[0].Seq != 3 || list[2].Seq != 1 {
		t.Fatalf("list = %+v %v", list, err)
	}
	if list[0].Status != GenerationFailed || list[0].Result != "boom" || list[2].Result != "static web applied; data shop failed" {
		t.Fatalf("results = %q %q", list[0].Result, list[2].Result)
	}
	if len(list[0].Model) != 0 {
		t.Fatal("the list carries the whole model")
	}
	if dl, _ := f.ListGenerations(ctx, f.project, "draft", 10); len(dl) != 1 {
		t.Fatalf("draft list = %+v", dl)
	}
	// The immutable fields cannot be rewritten, and an applied one is final.
	if err := f.FinishGeneration(ctx, g2.ID, GenerationFailed, "x"); err == nil {
		t.Fatal("an applied generation was finished again")
	}
	if err := f.FinishGeneration(ctx, g2.ID, GenerationPlanned, ""); err == nil {
		t.Fatal("a generation went back to planned")
	}
	if _, err := f.CreateGeneration(ctx, NewGeneration{ProjectID: f.project, Env: "qa", Model: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("an unknown environment was accepted")
	}
}

// M12: a secret never reaches a generation. The model refers to it by name.
func TestGenerationModelHoldsNoSecretValue(t *testing.T) {
	f, _ := newEnvFixture(t)
	ctx := context.Background()
	secret := "sk-" + "live-0123456789abcdef"
	if err := f.SetEnvSecret(ctx, f.project, "prod", "MAIL_KEY", secret); err != nil {
		t.Fatal(err)
	}
	f.apply(user, 0, NodeAdd{Kind: "integration", Slug: "mail", Config: json.RawMessage(`{"preset":"email","credentials":{"apiKey":"MAIL_KEY"}}`)})
	g := f.generation("prod", 1, "Add integration mail")
	got, err := f.GetGeneration(ctx, f.project, "prod", g.Seq)
	if err != nil {
		t.Fatal(err)
	}
	all := string(got.Model) + got.Plan + got.Result + got.SemanticHash
	if strings.Contains(all, secret) {
		t.Fatalf("the secret value is in the generation: %s", all)
	}
	if !strings.Contains(string(got.Model), "MAIL_KEY") {
		t.Fatalf("the secret name is not in the model: %s", got.Model)
	}
}

// The canonical model JSON is stable: key order and layout cannot change it.
func TestCanonicalJSONIsStable(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, NodeAdd{Kind: "data", Slug: "b", Config: json.RawMessage(`{"z":1,"a":2}`)})
	snap, _ := f.Snapshot(context.Background(), f.project)
	a, err := snap.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := snap.CanonicalJSON()
	if string(a) != string(b) || !strings.Contains(string(a), `{"a":2,"z":1}`) {
		t.Fatalf("canonical json = %s", a)
	}
}

// A draft generation of a pass that already applied is written whole: the row
// is applied, with its result and applied time, and the pointer names it in
// the same transaction, so no crash leaves an applying row behind. Invalid
// input writes nothing.
func TestCreateAppliedGenerationWritesTheRowAndThePointerTogether(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.apply(user, 0, NodeAdd{Kind: "data", Slug: "shop", Config: json.RawMessage(`{}`)})
	snap, err := f.Snapshot(ctx, f.project)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := snap.CanonicalJSON()
	n := NewGeneration{ProjectID: f.project, Env: "draft", Revision: 1, SemanticHash: snap.Hash(), Model: raw, StackVersion: "mvp2-v1", Plan: "Draft applies revision 1."}
	g, err := f.CreateAppliedGeneration(ctx, n, "Applied 1 step(s).")
	if err != nil {
		t.Fatal(err)
	}
	if g.Seq != 1 || g.Status != GenerationApplied || g.Result != "Applied 1 step(s)." || g.AppliedAt == "" {
		t.Fatalf("generation = %+v", g)
	}
	cur, ok, err := f.CurrentGeneration(ctx, f.project, "draft")
	if err != nil || !ok || cur.ID != g.ID || cur.Status != GenerationApplied || cur.AppliedAt != g.AppliedAt || cur.Plan != n.Plan {
		t.Fatalf("current draft generation = %+v %v %v", cur, ok, err)
	}
	if q, err := f.GenerationsAwaitingCommit(ctx, f.project); err != nil || len(q) != 1 || q[0].ID != g.ID {
		t.Fatalf("history queue = %+v %v", q, err)
	}

	bad := n
	bad.Model = nil
	if _, err := f.CreateAppliedGeneration(ctx, bad, ""); err == nil {
		t.Fatal("a generation without a model was written")
	}
	if list, _ := f.ListGenerations(ctx, f.project, "draft", 10); len(list) != 1 {
		t.Fatalf("draft generations = %+v", list)
	}
}
