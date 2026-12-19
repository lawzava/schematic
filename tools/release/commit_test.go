package main

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"testing"
)

// mutations are the gh release subcommands that change the release.
var mutations = []string{"create", "delete-asset", "upload", "edit"}

// The new draft is created on the built commit, not on whatever the tag
// names when gh runs; an annotated tag is peeled to its commit.
func TestPublishCreatesDraftOnBuiltCommit(t *testing.T) {
	f := &fakeGitHub{annotated: true}
	if err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard); err != nil {
		t.Fatal(err)
	}
	if f.target != builtSHA || f.draft {
		t.Errorf("release target = %q, draft=%v; want published on --target %s", f.target, f.draft, builtSHA)
	}
}

// A tag that names another commit than the one built is not published under.
func TestPublishRefusesMovedTag(t *testing.T) {
	for _, annotated := range []bool{false, true} {
		f := &fakeGitHub{tagSHA: otherSHA, annotated: annotated}
		err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard)
		if err == nil || !strings.Contains(err.Error(), otherSHA) {
			t.Fatalf("annotated=%v: err = %v, want the tag's commit named", annotated, err)
		}
		for _, sub := range mutations {
			if f.ran(sub) {
				t.Errorf("annotated=%v: publish ran gh release %s for a moved tag", annotated, sub)
			}
		}
	}
}

// The tag is checked again before each change: when it moves during the
// run, the draft is never published.
func TestPublishStopsWhenTagMoves(t *testing.T) {
	for _, after := range []string{"create", "upload"} {
		f := &fakeGitHub{moveAfter: after}
		err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard)
		if err == nil || !strings.Contains(err.Error(), otherSHA) {
			t.Fatalf("tag moved after %s: err = %v, want the tag's commit named", after, err)
		}
		if !f.draft || f.ran("edit") {
			t.Errorf("tag moved after %s: the release was published (draft=%v)", after, f.draft)
		}
	}
}

// A draft made for another commit is not reused.
func TestPublishRefusesMismatchedDraft(t *testing.T) {
	for _, target := range []string{otherSHA, "main"} {
		f := &fakeGitHub{exists: true, draft: true, target: target, assets: []string{"SHA256SUMS"}}
		err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard)
		if err == nil || !strings.Contains(err.Error(), target) {
			t.Fatalf("draft target %q: err = %v, want the draft's target named", target, err)
		}
		for _, sub := range mutations {
			if f.ran(sub) {
				t.Errorf("draft target %q: publish ran gh release %s", target, sub)
			}
		}
	}
}

// The built commit is GITHUB_SHA in a workflow, else HEAD of the checkout.
func TestBuiltCommit(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "GITHUB_SHA" {
				return v
			}
			return ""
		}
	}
	ctx := context.Background()
	if got, err := builtCommit(ctx, "../..", env(builtSHA)); err != nil || got != builtSHA {
		t.Errorf("GITHUB_SHA set: %q, %v; want %s", got, err, builtSHA)
	}
	if _, err := builtCommit(ctx, "../..", env("main")); err == nil {
		t.Error("GITHUB_SHA=main accepted")
	}
	head, err := exec.Command("git", "-C", "../..", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := builtCommit(ctx, "../..", env("")); err != nil || got != strings.TrimSpace(string(head)) {
		t.Errorf("without GITHUB_SHA: %q, %v; want HEAD %s", got, err, head)
	}
}
