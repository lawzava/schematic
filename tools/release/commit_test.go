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
func TestDraftIsOnBuiltCommit(t *testing.T) {
	f := &fakeGitHub{annotated: true}
	if err := uploadDraft(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard); err != nil {
		t.Fatal(err)
	}
	if f.target != builtSHA || !f.draft {
		t.Errorf("release target = %q, draft=%v; want a draft on --target %s", f.target, f.draft, builtSHA)
	}
}

// A tag that names another commit than the one built gets no draft, and its
// draft is not published.
func TestRefusesMovedTag(t *testing.T) {
	for mode, run := range releaseModes {
		for _, annotated := range []bool{false, true} {
			dir := releaseDir(t)
			f := &fakeGitHub{}
			if mode == "publish" {
				f = verifiedDraft(t, dir)
			}
			f.tagSHA, f.annotated = otherSHA, annotated
			err := run(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard)
			if err == nil || !strings.Contains(err.Error(), otherSHA) {
				t.Errorf("%s annotated=%v: err = %v, want the tag's commit named", mode, annotated, err)
			}
			f.wantNoChange(t)
		}
	}
}

// The tag is checked again before each change and after the last check of
// the files: when it moves during the run, -draft fails.
func TestDraftStopsWhenTagMoves(t *testing.T) {
	for _, annotated := range []bool{false, true} {
		for _, after := range []string{"create", "upload", "rest", "uploaded rest"} {
			f := &fakeGitHub{moveAfter: after, annotated: annotated}
			err := uploadDraft(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard)
			if err == nil || !strings.Contains(err.Error(), otherSHA) {
				t.Errorf("tag moved after %s: err = %v, want the tag's commit named", after, err)
			}
			if !f.draft || f.ran("edit") {
				t.Errorf("tag moved after %s: the release was published (draft=%v)", after, f.draft)
			}
			if (after == "create" || after == "rest") && f.ran("upload") {
				t.Error("files were uploaded after the tag moved")
			}
		}
	}
}

// A retry on an existing draft, complete or not, changes nothing when the
// tag moved before the run or moves while the draft is checked.
func TestDraftRetryStopsWhenTagMoves(t *testing.T) {
	for _, annotated := range []bool{false, true} {
		for _, complete := range []bool{false, true} {
			for _, after := range []string{"", "view", "rest"} {
				dir := releaseDir(t)
				f := verifiedDraft(t, dir)
				if !complete {
					f.assets = f.assets[:1]
				}
				f.moveAfter, f.annotated = after, annotated
				if after == "" {
					f.tagSHA = otherSHA
				}
				err := uploadDraft(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard)
				if err == nil || !strings.Contains(err.Error(), otherSHA) {
					t.Errorf("complete=%v, tag moved after %q: err = %v, want the tag's commit named", complete, after, err)
				}
				f.wantNoChange(t)
			}
		}
	}
}

// A tag that moves while -publish checks the draft stops it from publishing.
func TestPublishStopsWhenTagMoves(t *testing.T) {
	for _, annotated := range []bool{false, true} {
		for _, after := range []string{"view", "rest"} {
			dir := releaseDir(t)
			f := verifiedDraft(t, dir)
			f.moveAfter, f.annotated = after, annotated
			err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard)
			if err == nil || !strings.Contains(err.Error(), otherSHA) {
				t.Errorf("tag moved after %s: err = %v, want the tag's commit named", after, err)
			}
			f.wantNoChange(t)
		}
	}
}

// A draft made for another commit is neither reused nor published.
func TestRefusesMismatchedDraft(t *testing.T) {
	for mode, run := range releaseModes {
		for _, target := range []string{otherSHA, "main"} {
			dir := releaseDir(t)
			f := verifiedDraft(t, dir)
			f.target = target
			err := run(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard)
			if err == nil || !strings.Contains(err.Error(), target) {
				t.Errorf("%s, draft target %q: err = %v, want the draft's target named", mode, target, err)
			}
			wantNoDeleteAdvice(t, err)
			f.wantNoChange(t)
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
