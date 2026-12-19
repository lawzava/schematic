package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// builtSHA is the commit the release files were built from; otherSHA is
// another commit.
var (
	builtSHA = strings.Repeat("1", 40)
	otherSHA = strings.Repeat("2", 40)
)

// fakeGitHub is the release of one tag as gh sees it, answering the gh
// subcommands publish runs.
type fakeGitHub struct {
	exists, draft bool
	target        string // the draft's target_commitish; empty means builtSHA
	assets        []string
	dropUpload    string // an upload of this name is lost
	viewErr       error
	tagSHA        string // the commit the remote tag points to; empty means builtSHA
	annotated     bool   // the tag is an annotated tag object
	moveAfter     string // after this gh release subcommand, the tag moves to otherSHA
	calls         []string
}

func (f *fakeGitHub) gh(_ context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	if f.tagSHA == "" {
		f.tagSHA = builtSHA
	}
	if len(args) == 2 && args[0] == "api" {
		switch args[1] {
		case "repos/{owner}/{repo}/git/ref/tags/v1.0.0":
			if f.annotated {
				return []byte(`{"ref":"refs/tags/v1.0.0","object":{"type":"tag","sha":"` + strings.Repeat("9", 40) + `"}}`), nil
			}
			return []byte(`{"ref":"refs/tags/v1.0.0","object":{"type":"commit","sha":"` + f.tagSHA + `"}}`), nil
		case "repos/{owner}/{repo}/git/tags/" + strings.Repeat("9", 40):
			return []byte(`{"tag":"v1.0.0","object":{"type":"commit","sha":"` + f.tagSHA + `"}}`), nil
		}
		return nil, errors.New("gh api: HTTP 404: Not Found")
	}
	if len(args) < 3 || args[0] != "release" {
		return nil, errors.New("unexpected gh call")
	}
	if args[1] == f.moveAfter {
		defer func() { f.tagSHA = otherSHA }()
	}
	switch args[1] {
	case "view":
		if f.viewErr != nil {
			return nil, f.viewErr
		}
		if !f.exists {
			return nil, errors.New("exit status 1: release not found")
		}
		var v releaseView
		v.IsDraft, v.TargetCommitish = f.draft, f.target
		if v.TargetCommitish == "" {
			v.TargetCommitish = builtSHA
		}
		for _, a := range f.assets {
			v.Assets = append(v.Assets, struct {
				Name string `json:"name"`
			}{a})
		}
		return json.Marshal(v)
	case "create":
		f.exists, f.draft = true, slices.Contains(args, "--draft")
		if i := slices.Index(args, "--target"); i >= 0 && i+1 < len(args) {
			f.target = args[i+1]
		} else {
			f.target = "main"
		}
	case "delete-asset":
		f.assets = slices.DeleteFunc(f.assets, func(a string) bool { return a == args[3] })
	case "upload":
		for _, p := range args[3:] {
			name := filepath.Base(p)
			if strings.HasPrefix(p, "--") || name == f.dropUpload || slices.Contains(f.assets, name) {
				continue
			}
			f.assets = append(f.assets, name)
		}
	case "edit":
		if slices.Contains(args, "--draft=false") {
			f.draft = false
		}
	}
	return nil, nil
}

func (f *fakeGitHub) ran(sub string) bool {
	return slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "release "+sub+" ") })
}

// releaseDir writes what the build step leaves: archives and SHA256SUMS.
func releaseDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sums := strings.Repeat("a", 64) + "  schematic_v1.0.0_linux_amd64.tar.gz\n" + strings.Repeat("b", 64) + "  schematic_v1.0.0_windows_amd64.zip\n"
	for name, data := range map[string]string{
		"schematic_v1.0.0_linux_amd64.tar.gz": "tgz", "schematic_v1.0.0_windows_amd64.zip": "zip", "SHA256SUMS": sums,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var wantAssets = []string{"SHA256SUMS", "schematic_v1.0.0_linux_amd64.tar.gz", "schematic_v1.0.0_windows_amd64.zip"}

func TestPublishNewTag(t *testing.T) {
	f := &fakeGitHub{}
	if err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(f.calls, func(c string) bool {
		return strings.HasPrefix(c, "release create v1.0.0 ") && strings.Contains(c, "--draft")
	}) {
		t.Errorf("no draft was created: %q", f.calls)
	}
	got := slices.Sorted(slices.Values(f.assets))
	if f.draft || !slices.Equal(got, wantAssets) {
		t.Errorf("release draft=%v assets %v; want published with %v", f.draft, got, wantAssets)
	}
}

// A rerun after a failed run finds its draft, drops assets the build no
// longer writes, uploads every file, and publishes.
func TestPublishResumesDraft(t *testing.T) {
	f := &fakeGitHub{exists: true, draft: true, assets: []string{"schematic_v1.0.0_linux_amd64.tar.gz", "stale.zip"}}
	if err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard); err != nil {
		t.Fatal(err)
	}
	if f.ran("create") {
		t.Error("a second release was created")
	}
	got := slices.Sorted(slices.Values(f.assets))
	if f.draft || !slices.Equal(got, wantAssets) {
		t.Errorf("release draft=%v assets %v; want published with %v", f.draft, got, wantAssets)
	}
	if !slices.ContainsFunc(f.calls, func(c string) bool {
		return strings.HasPrefix(c, "release upload v1.0.0 ") && strings.Contains(c, "--clobber")
	}) {
		t.Errorf("the draft's files were not replaced: %q", f.calls)
	}
}

// A published release is never changed: its files stay as testers got them.
func TestPublishRefusesPublishedRelease(t *testing.T) {
	f := &fakeGitHub{exists: true, assets: []string{"old.tar.gz"}}
	err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "already published") {
		t.Fatalf("err = %v, want already published", err)
	}
	for _, sub := range []string{"create", "upload", "delete-asset", "edit"} {
		if f.ran(sub) {
			t.Errorf("publish ran gh release %s on a published release", sub)
		}
	}
}

// When the draft does not hold exactly the built files, it stays a draft.
func TestPublishChecksAssets(t *testing.T) {
	f := &fakeGitHub{dropUpload: "SHA256SUMS"}
	err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "SHA256SUMS") {
		t.Fatalf("err = %v, want the missing SHA256SUMS named", err)
	}
	if !f.draft || f.ran("edit") {
		t.Errorf("an incomplete release was published: draft=%v calls %q", f.draft, f.calls)
	}
}

// Only "release not found" means there is no release; any other failure of
// gh release view stops publish.
func TestPublishStopsOnViewError(t *testing.T) {
	f := &fakeGitHub{viewErr: errors.New("HTTP 401: Bad credentials")}
	if err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard); err == nil {
		t.Fatal("publish went on after gh failed")
	}
	if f.ran("create") {
		t.Error("publish created a release after gh failed")
	}
}

// The files to publish are the ones SHA256SUMS lists, plus SHA256SUMS.
func TestPublishNeedsSums(t *testing.T) {
	dir := releaseDir(t)
	if err := os.Remove(filepath.Join(dir, "schematic_v1.0.0_windows_amd64.zip")); err != nil {
		t.Fatal(err)
	}
	f := &fakeGitHub{}
	if err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard); err == nil {
		t.Fatal("publish accepted a directory without a listed archive")
	}
	if len(f.calls) > 0 {
		t.Errorf("publish called gh: %q", f.calls)
	}
}
