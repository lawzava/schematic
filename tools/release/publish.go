package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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

// releaseView is the part of `gh release view --json` that the tool reads.
// It finds the release of the tag; missing reads the rest over REST,
// which documents the asset digests.
type releaseView struct {
	APIURL          string `json:"apiUrl"`
	IsDraft         bool   `json:"isDraft"`
	TargetCommitish string `json:"targetCommitish"`
}

// restRelease is the part of a GitHub REST release that missing reads.
type restRelease struct {
	ID              int64  `json:"id"`
	TagName         string `json:"tag_name"`
	Draft           bool   `json:"draft"`
	TargetCommitish string `json:"target_commitish"`
	Assets          []struct {
		Name   string `json:"name"`
		State  string `json:"state"`
		Digest string `json:"digest"`
	} `json:"assets"`
}

// ghRelease is the GitHub release of tag version, to hold the local files
// sums names, built from commit.
type ghRelease struct {
	gh              ghFunc
	version, commit string
	sums            map[string]string // file name to local SHA-256, SHA256SUMS included
}

// newRelease checks the arguments and hashes the files of dir. It does not
// call gh.
func newRelease(gh ghFunc, version, commit, dir string) (*ghRelease, error) {
	if err := checkVersion(version); err != nil {
		return nil, err
	}
	if !commitSHA.MatchString(commit) {
		return nil, fmt.Errorf("built commit %q is not a full commit SHA", commit)
	}
	sums, err := localSums(dir)
	if err != nil {
		return nil, err
	}
	return &ghRelease{gh: gh, version: version, commit: commit, sums: sums}, nil
}

func (r *ghRelease) files() []string { return slices.Sorted(maps.Keys(r.sums)) }

func (r *ghRelease) view(ctx context.Context) (releaseView, error) {
	var v releaseView
	out, err := r.gh(ctx, "release", "view", r.version, "--json", "apiUrl,isDraft,targetCommitish")
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return v, fmt.Errorf("gh release view: %w", err)
	}
	return v, nil
}

// change runs a gh command that changes the release, after checking that the
// tag still names the built commit.
func (r *ghRelease) change(ctx context.Context, args ...string) error {
	if err := checkTag(ctx, r.gh, r.version, r.commit); err != nil {
		return err
	}
	_, err := r.gh(ctx, args...)
	return err
}

// draftOfCommit fails unless the release is a draft on the built commit.
func (r *ghRelease) draftOfCommit(draft bool, target string) error {
	if !draft {
		return fmt.Errorf("release %s is already published; its files are never changed; release another build under a new tag", r.version)
	}
	if target != r.commit {
		return fmt.Errorf("draft release %s targets %q, not the built commit %s; the draft is left as it is", r.version, target, r.commit)
	}
	return nil
}

var releaseID = regexp.MustCompile(`/repos/[^/]+/[^/]+/releases/([1-9][0-9]*)$`)

// missing returns the local files that the release does not hold yet. It
// fails unless the release is a draft of the tag on the built commit and
// everything it holds is a local file: each name is expected and listed once,
// its upload is complete, and the SHA-256 digest GitHub computed equals the
// local one. An absent digest fails too. It changes nothing.
func (r *ghRelease) missing(ctx context.Context) ([]string, error) {
	v, err := r.view(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.draftOfCommit(v.IsDraft, v.TargetCommitish); err != nil {
		return nil, err
	}
	m := releaseID.FindStringSubmatch(v.APIURL)
	if m == nil {
		return nil, fmt.Errorf("release %s has API URL %q, which names no release ID", r.version, v.APIURL)
	}
	out, err := r.gh(ctx, "api", "repos/{owner}/{repo}/releases/"+m[1])
	if err != nil {
		return nil, fmt.Errorf("read release %s: %w", r.version, err)
	}
	var rest restRelease
	if err := json.Unmarshal(out, &rest); err != nil {
		return nil, fmt.Errorf("read release %s: %w", r.version, err)
	}
	if id := strconv.FormatInt(rest.ID, 10); id != m[1] || rest.TagName != r.version {
		return nil, fmt.Errorf("release %s of tag %q answered for release %s of tag %s", id, rest.TagName, m[1], r.version)
	}
	if err := r.draftOfCommit(rest.Draft, rest.TargetCommitish); err != nil {
		return nil, err
	}
	if rest.Assets == nil { // an empty draft has an empty list
		return nil, fmt.Errorf("read release %s: the answer has no asset list", r.version)
	}
	held := map[string]bool{}
	for _, a := range rest.Assets {
		sum, ok := r.sums[a.Name]
		if !ok {
			return nil, fmt.Errorf("draft release %s holds %q, which is not a built file; the draft is left as it is", r.version, a.Name)
		}
		if held[a.Name] {
			return nil, fmt.Errorf("draft release %s lists %s twice; the draft is left as it is", r.version, a.Name)
		}
		held[a.Name] = true
		if want := "sha256:" + sum; a.State != "uploaded" || a.Digest != want {
			return nil, fmt.Errorf("draft release %s holds %s in state %q with digest %q, want uploaded with %s; the draft is left as it is", r.version, a.Name, a.State, a.Digest, want)
		}
	}
	return slices.DeleteFunc(r.files(), func(name string) bool { return held[name] }), nil
}

// checkDraft fails unless the release is a draft that holds exactly the
// local files (see missing).
func (r *ghRelease) checkDraft(ctx context.Context) error {
	missing, err := r.missing(ctx)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("draft release %s lacks %v; it stays a draft", r.version, missing)
	}
	return nil
}

// uploadDraft puts the files of dir (SHA256SUMS and the archives it lists)
// on a draft GitHub release of tag version, bound to commit, the commit they
// were built from. The release is created as a draft on that commit, or a
// draft of that commit left by an earlier run is completed: once everything
// it holds is checked against the local files (see missing), only the files
// it lacks are uploaded. A file on the release is never replaced or removed;
// if one differs, uploadDraft fails and changes nothing. After an upload it
// checks the whole draft again. It never publishes. Before each change, and
// at the end, it checks that the remote tag still names commit.
func uploadDraft(ctx context.Context, gh ghFunc, version, commit, dir string, log io.Writer) error {
	r, err := newRelease(gh, version, commit, dir)
	if err != nil {
		return err
	}
	_, err = r.view(ctx)
	switch {
	case err != nil && strings.Contains(err.Error(), "release not found"):
		fmt.Fprintf(log, "creating draft release %s on %s\n", version, commit)
		if err := r.change(ctx, "release", "create", version, "--verify-tag", "--draft", "--target", commit, "--title", version, "--generate-notes"); err != nil {
			return err
		}
	case err != nil:
		return err
	}

	missing, err := r.missing(ctx)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		fmt.Fprintf(log, "uploading %v to draft release %s\n", missing, version)
		args := []string{"release", "upload", version}
		for _, f := range missing {
			args = append(args, filepath.Join(dir, f))
		}
		// Without --clobber, gh refuses a name that appeared since the check.
		if err := r.change(ctx, args...); err != nil {
			return err
		}
		if err := r.checkDraft(ctx); err != nil {
			return err
		}
	}
	if err := checkTag(ctx, gh, version, commit); err != nil {
		return err
	}
	fmt.Fprintf(log, "draft release %s on %s holds the %d built files; it is not published\n", version, commit, len(r.sums))
	return nil
}

// publish publishes the draft release that uploadDraft left, and changes
// nothing else: it never creates a release and never uploads, replaces or
// deletes a file. dir holds a trusted local rebuild of commit, so the check
// (see checkDraft) compares the draft with that rebuild and not with the
// draft's own SHA256SUMS. Right before it publishes, it checks that the
// remote tag still names commit.
func publish(ctx context.Context, gh ghFunc, version, commit, dir string, log io.Writer) error {
	r, err := newRelease(gh, version, commit, dir)
	if err != nil {
		return err
	}
	if err := r.checkDraft(ctx); err != nil {
		return err
	}
	if err := r.change(ctx, "release", "edit", version, "--draft=false"); err != nil {
		return err
	}
	fmt.Fprintf(log, "published release %s on %s with %d files\n", version, commit, len(r.sums))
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

// sumsLine is a line of SHA256SUMS as writeSums writes it. The name starts
// with a letter or digit and holds no separator, so it is never a path or a
// flag.
var sumsLine = regexp.MustCompile(`^([0-9a-f]{64})  ([0-9A-Za-z][0-9A-Za-z._-]*)$`)

// localSums returns the SHA-256 of SHA256SUMS and of each file it lists,
// after checking that every line is well formed and matches the bytes of its
// file in dir, and that every archive (.tar.gz or .zip) in dir is listed.
func localSums(dir string) (map[string]string, error) {
	const manifest = "SHA256SUMS"
	data, err := os.ReadFile(filepath.Join(dir, manifest))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("SHA256SUMS lists no archive")
	}
	text, ok := strings.CutSuffix(string(data), "\n")
	if !ok {
		return nil, errors.New("SHA256SUMS does not end with a newline; it may be truncated")
	}
	own := sha256.Sum256(data)
	sums := map[string]string{manifest: hex.EncodeToString(own[:])}
	for line := range strings.SplitSeq(text, "\n") {
		m := sumsLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("SHA256SUMS line %q is not `<sha256>  <name>`", line)
		}
		want, name := m[1], m[2]
		if name == manifest {
			return nil, errors.New("SHA256SUMS lists itself")
		}
		if _, ok := sums[name]; ok {
			return nil, fmt.Errorf("SHA256SUMS lists %s twice", name)
		}
		p := filepath.Join(dir, name)
		if !isFile(p) {
			return nil, fmt.Errorf("SHA256SUMS lists %s, which is not in %s", name, dir)
		}
		got, _, err := hashFile(p)
		if err != nil {
			return nil, err
		}
		if got != want {
			return nil, fmt.Errorf("SHA256SUMS says %s for %s, the file hashes to %s", want, name, got)
		}
		sums[name] = got
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".tar.gz") && !strings.HasSuffix(name, ".zip") {
			continue
		}
		if _, ok := sums[name]; !ok {
			return nil, fmt.Errorf("%s holds the archive %s, which SHA256SUMS does not list", dir, name)
		}
	}
	return sums, nil
}
