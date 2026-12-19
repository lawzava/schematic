package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ghFunc runs the gh CLI and returns its standard output; an error carries
// its standard error.
type ghFunc func(ctx context.Context, args ...string) ([]byte, error)

func runGH(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// releaseView is the part of `gh release view --json isDraft,assets` that
// publish reads.
type releaseView struct {
	IsDraft         bool   `json:"isDraft"`
	TargetCommitish string `json:"targetCommitish"`
	Assets          []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

func (v releaseView) names() []string {
	var out []string
	for _, a := range v.Assets {
		out = append(out, a.Name)
	}
	slices.Sort(out)
	return out
}

// publish puts the files of dir (SHA256SUMS and the archives it lists) on
// the GitHub release of tag version, bound to commit, the commit they were
// built from. The release is created as a draft on that commit, or a draft
// of that commit left by a failed run is reused; it is published only when
// its assets are exactly those files. Before each change, and so right
// before it publishes, it checks that the remote tag still names commit: a
// tag moved during the run never gets the binaries of the old commit. A
// published release is never changed, so testers never see a mix of two
// builds.
func publish(ctx context.Context, gh ghFunc, version, commit, dir string, log io.Writer) error {
	if err := checkVersion(version); err != nil {
		return err
	}
	if !commitSHA.MatchString(commit) {
		return fmt.Errorf("built commit %q is not a full commit SHA", commit)
	}
	files, err := releaseFiles(dir)
	if err != nil {
		return err
	}
	view := func() (releaseView, error) {
		var v releaseView
		out, err := gh(ctx, "release", "view", version, "--json", "isDraft,targetCommitish,assets")
		if err != nil {
			return v, err
		}
		if err := json.Unmarshal(out, &v); err != nil {
			return v, fmt.Errorf("gh release view: %w", err)
		}
		return v, nil
	}
	// change runs a gh command that changes the release, after checking
	// that the tag still names the built commit.
	change := func(args ...string) error {
		if err := checkTag(ctx, gh, version, commit); err != nil {
			return err
		}
		_, err := gh(ctx, args...)
		return err
	}
	draftOf := func(v releaseView) error {
		if v.TargetCommitish != commit {
			return fmt.Errorf("draft release %s targets %q, not the built commit %s; delete the draft and rerun", version, v.TargetCommitish, commit)
		}
		return nil
	}

	v, err := view()
	switch {
	case err != nil && strings.Contains(err.Error(), "release not found"):
		fmt.Fprintf(log, "creating draft release %s on %s\n", version, commit)
		if err := change("release", "create", version, "--verify-tag", "--draft", "--target", commit, "--title", version, "--generate-notes"); err != nil {
			return err
		}
	case err != nil:
		return err
	case !v.IsDraft:
		return fmt.Errorf("release %s is already published; its files are not replaced. Delete the release to rebuild it, or push a new tag", version)
	default:
		if err := draftOf(v); err != nil {
			return err
		}
		fmt.Fprintf(log, "reusing draft release %s on %s\n", version, commit)
		for _, name := range v.names() {
			if !slices.Contains(files, name) {
				if err := change("release", "delete-asset", version, name, "--yes"); err != nil {
					return err
				}
			}
		}
	}

	args := []string{"release", "upload", version}
	for _, f := range files {
		args = append(args, filepath.Join(dir, f))
	}
	if err := change(append(args, "--clobber")...); err != nil {
		return err
	}
	if v, err = view(); err != nil {
		return err
	}
	if err := draftOf(v); err != nil {
		return err
	}
	if got := v.names(); !slices.Equal(got, files) {
		return fmt.Errorf("draft release %s holds %v, want %v; it stays a draft", version, got, files)
	}
	if err := change("release", "edit", version, "--draft=false"); err != nil {
		return err
	}
	fmt.Fprintf(log, "published release %s on %s with %d files\n", version, commit, len(files))
	return nil
}

// gitObject is the object a ref or an annotated tag points to, as the
// GitHub git database API returns it.
type gitObject struct {
	Object struct {
		Type string `json:"type"`
		SHA  string `json:"sha"`
	} `json:"object"`
}

// checkTag fails unless the remote tag, peeled through annotated tag
// objects, names commit.
func checkTag(ctx context.Context, gh ghFunc, tag, commit string) error {
	path := "repos/{owner}/{repo}/git/ref/tags/" + tag
	for range 5 { // a tag of a tag of ... ; GitHub tags are rarely nested
		out, err := gh(ctx, "api", path)
		if err != nil {
			return fmt.Errorf("look up tag %s: %w", tag, err)
		}
		var o gitObject
		if err := json.Unmarshal(out, &o); err != nil {
			return fmt.Errorf("look up tag %s: %w", tag, err)
		}
		switch o.Object.Type {
		case "commit":
			if o.Object.SHA != commit {
				return fmt.Errorf("tag %s now names commit %s, not the built commit %s; the release is left as it is", tag, o.Object.SHA, commit)
			}
			return nil
		case "tag":
			path = "repos/{owner}/{repo}/git/tags/" + o.Object.SHA
		default:
			return fmt.Errorf("tag %s points to a %q object, not a commit", tag, o.Object.Type)
		}
	}
	return fmt.Errorf("tag %s is nested more than 5 deep", tag)
}

var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// builtCommit is the commit the release files are built from: GITHUB_SHA in
// a workflow (the commit the tag pointed to when the run started), else HEAD
// of the checkout at root.
func builtCommit(ctx context.Context, root string, getenv func(string) string) (string, error) {
	sha, from := getenv("GITHUB_SHA"), "GITHUB_SHA"
	if sha == "" {
		out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "HEAD").Output()
		if err != nil {
			return "", fmt.Errorf("the HEAD commit (set GITHUB_SHA without git): %w", err)
		}
		sha, from = strings.TrimSpace(string(out)), "git rev-parse HEAD"
	}
	if !commitSHA.MatchString(sha) {
		return "", fmt.Errorf("%s %q is not a full commit SHA", from, sha)
	}
	return sha, nil
}

// releaseFiles returns SHA256SUMS and the files it lists, sorted, after
// checking that each is in dir.
func releaseFiles(dir string) ([]string, error) {
	f, err := os.Open(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	files := []string{"SHA256SUMS"}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		_, name, ok := strings.Cut(sc.Text(), "  ")
		if !ok || name == "" || name != filepath.Base(name) {
			return nil, fmt.Errorf("SHA256SUMS line %q is not `<sha256>  <name>`", sc.Text())
		}
		if !isFile(filepath.Join(dir, name)) {
			return nil, fmt.Errorf("SHA256SUMS lists %s, which is not in %s", name, dir)
		}
		files = append(files, name)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(files) == 1 {
		return nil, errors.New("SHA256SUMS lists no archive")
	}
	slices.Sort(files)
	return files, nil
}
