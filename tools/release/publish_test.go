package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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

const (
	linuxArchive   = "schematic_v1.0.0_linux_amd64.tar.gz"
	windowsArchive = "schematic_v1.0.0_windows_amd64.zip"
)

var wantAssets = []string{"SHA256SUMS", linuxArchive, windowsArchive}

// viewFields are the fields `gh release view --json` knows. It has no asset
// digest contract, so the fake answers digests only over REST.
var viewFields = []string{
	"apiUrl", "assets", "author", "body", "createdAt", "databaseId", "id", "isDraft", "isImmutable",
	"isPrerelease", "name", "publishedAt", "tagName", "tarballUrl", "targetCommitish", "uploadUrl", "url", "zipballUrl",
}

// fakeAsset is a release asset as the GitHub REST API reports it.
type fakeAsset struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Digest string `json:"digest,omitempty"`
}

func asset(name string, data []byte) fakeAsset {
	sum := sha256.Sum256(data)
	return fakeAsset{Name: name, State: "uploaded", Digest: "sha256:" + hex.EncodeToString(sum[:])}
}

// fakeGitHub is the release of one tag as gh sees it, answering the gh
// subcommands the tool runs. An upload stores the digest of the file's bytes.
type fakeGitHub struct {
	exists, draft bool
	target        string // the draft's target_commitish; empty means builtSHA
	assets        []fakeAsset
	dropUpload    string                 // an upload of this name is lost
	corruptUpload string                 // an upload of this name stores other bytes
	editREST      func(r map[string]any) // changes the REST answer for the release
	viewErr       error
	tagSHA        string // the commit the remote tag points to; empty means builtSHA
	annotated     bool   // the tag is an annotated tag object
	moveAfter     string // after this gh release subcommand, the "rest" read or the "uploaded rest" read (after an upload), the tag moves to otherSHA
	calls         []string
}

func (f *fakeGitHub) commitish() string {
	if f.target == "" {
		return builtSHA
	}
	return f.target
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
		case "repos/{owner}/{repo}/releases/4242":
			if f.moveAfter == "rest" || f.moveAfter == "uploaded rest" && f.ran("upload") {
				defer func() { f.tagSHA = otherSHA }()
			}
			r := map[string]any{
				"id": 4242, "tag_name": "v1.0.0", "draft": f.draft,
				"target_commitish": f.commitish(), "assets": append([]fakeAsset{}, f.assets...),
			}
			if f.editREST != nil {
				f.editREST(r)
			}
			return json.Marshal(r)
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
		return f.view(args)
	case "create":
		f.exists, f.draft = true, slices.Contains(args, "--draft")
		if i := slices.Index(args, "--target"); i >= 0 && i+1 < len(args) {
			f.target = args[i+1]
		} else {
			f.target = "main"
		}
	case "delete-asset":
		f.assets = slices.DeleteFunc(f.assets, func(a fakeAsset) bool { return a.Name == args[3] })
	case "upload":
		return nil, f.upload(args[3:])
	case "edit":
		if slices.Contains(args, "--draft=false") {
			f.draft = false
		}
	default:
		return nil, errors.New("unexpected gh release call")
	}
	return nil, nil
}

func (f *fakeGitHub) view(args []string) ([]byte, error) {
	i := slices.Index(args, "--json")
	if i < 0 || i+1 >= len(args) {
		return nil, errors.New("gh release view without --json fields")
	}
	var names []map[string]string
	for _, a := range f.assets {
		names = append(names, map[string]string{"name": a.Name})
	}
	all := map[string]any{
		"apiUrl":  "https://api.github.com/repos/o/r/releases/4242",
		"isDraft": f.draft, "tagName": "v1.0.0", "targetCommitish": f.commitish(), "assets": names,
	}
	out := map[string]any{}
	for _, k := range strings.Split(args[i+1], ",") {
		if !slices.Contains(viewFields, k) {
			return nil, fmt.Errorf("unknown JSON field: %q", k)
		}
		out[k] = all[k]
	}
	return json.Marshal(out)
}

func (f *fakeGitHub) upload(args []string) error {
	for _, p := range args {
		name := filepath.Base(p)
		if strings.HasPrefix(p, "--") || name == f.dropUpload {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if name == f.corruptUpload {
			data = append(data, "corrupt"...)
		}
		if i := slices.IndexFunc(f.assets, func(a fakeAsset) bool { return a.Name == name }); i >= 0 {
			if !slices.Contains(args, "--clobber") {
				return fmt.Errorf("asset under the same name already exists: %s", name)
			}
			f.assets = slices.Delete(f.assets, i, i+1)
		}
		f.assets = append(f.assets, asset(name, data))
	}
	return nil
}

func (f *fakeGitHub) ran(sub string) bool {
	return slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "release "+sub+" ") })
}

func (f *fakeGitHub) names() []string {
	var out []string
	for _, a := range f.assets {
		out = append(out, a.Name)
	}
	slices.Sort(out)
	return out
}

// wantNoChange fails when the tool changed the release.
func (f *fakeGitHub) wantNoChange(t *testing.T) {
	t.Helper()
	for _, sub := range mutations {
		if f.ran(sub) {
			t.Errorf("the tool ran gh release %s: %q", sub, f.calls)
		}
	}
}

// releaseDir writes what the build step leaves: archives and SHA256SUMS.
func releaseDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sums := map[string]string{}
	for name, data := range map[string]string{linuxArchive: "tgz", windowsArchive: "zip"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		sums[name] = fileSHA256(t, p)
	}
	if err := writeSums(filepath.Join(dir, "SHA256SUMS"), sums); err != nil {
		t.Fatal(err)
	}
	return dir
}

// verifiedDraft is the release after -draft uploaded the files of dir.
func verifiedDraft(t *testing.T, dir string) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{exists: true, draft: true}
	for _, name := range wantAssets {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		f.assets = append(f.assets, asset(name, data))
	}
	return f
}

// releaseModes are the two modes that talk to GitHub.
var releaseModes = map[string]func(context.Context, ghFunc, string, string, string, io.Writer) error{
	"draft": uploadDraft, "publish": publish,
}

func TestDraftNewTag(t *testing.T) {
	f := &fakeGitHub{}
	if err := uploadDraft(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(f.calls, func(c string) bool {
		return strings.HasPrefix(c, "release create v1.0.0 ") && strings.Contains(c, "--draft")
	}) {
		t.Errorf("no draft was created: %q", f.calls)
	}
	if got := f.names(); !f.draft || f.ran("edit") || !slices.Equal(got, wantAssets) {
		t.Errorf("release draft=%v assets %v; want an unpublished draft with %v", f.draft, got, wantAssets)
	}
}

// uploaded returns the names of the files passed to gh release upload.
func (f *fakeGitHub) uploaded() []string {
	var out []string
	for _, c := range f.calls {
		if rest, ok := strings.CutPrefix(c, "release upload v1.0.0 "); ok {
			for _, p := range strings.Fields(rest) {
				out = append(out, filepath.Base(p))
			}
		}
	}
	slices.Sort(out)
	return out
}

func wantNoDeleteAdvice(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "delete") {
		t.Errorf("the error advises deletion: %v", err)
	}
}

// A rerun on a complete draft of the same files checks it and writes nothing.
func TestDraftKeepsCompleteDraft(t *testing.T) {
	dir := releaseDir(t)
	f := verifiedDraft(t, dir)
	before := slices.Clone(f.assets)
	if err := uploadDraft(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard); err != nil {
		t.Error(err)
	}
	f.wantNoChange(t)
	if !f.draft || !slices.Equal(f.assets, before) {
		t.Errorf("draft=%v assets %v; want the draft unchanged with %v", f.draft, f.assets, before)
	}
	if !slices.Contains(f.calls, "api repos/{owner}/{repo}/releases/4242") {
		t.Errorf("the draft was not checked over REST: %q", f.calls)
	}
}

// A rerun on an incomplete draft reads it over REST first, then uploads
// exactly the missing files and never replaces one.
func TestDraftUploadsOnlyMissing(t *testing.T) {
	for bits := range 1<<len(wantAssets) - 1 { // every proper subset, the empty one included
		dir := releaseDir(t)
		f := verifiedDraft(t, dir)
		var kept []fakeAsset
		var missing []string
		for i, a := range f.assets {
			if bits&(1<<i) != 0 {
				kept = append(kept, a)
			} else {
				missing = append(missing, a.Name)
			}
		}
		f.assets = slices.Clone(kept)
		if err := uploadDraft(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard); err != nil {
			t.Errorf("missing %v: %v", missing, err)
		}
		slices.Sort(missing)
		if got := f.uploaded(); !slices.Equal(got, missing) {
			t.Errorf("uploaded %v, want only the missing %v", got, missing)
		}
		if f.ran("create") || f.ran("delete-asset") || f.ran("edit") || !f.draft {
			t.Errorf("missing %v: the draft was changed by more than an upload: %q", missing, f.calls)
		}
		if got := f.names(); !slices.Equal(got, wantAssets) || !slices.Equal(f.assets[:len(kept)], kept) {
			t.Errorf("missing %v: assets %v, want %v kept and all of %v", missing, f.assets, kept, wantAssets)
		}
		read := slices.Index(f.calls, "api repos/{owner}/{repo}/releases/4242")
		upload := slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "release upload ") })
		if read < 0 || upload < read {
			t.Errorf("missing %v: uploaded before the draft was checked: %q", missing, f.calls)
		}
	}
}

// A draft that holds anything but the built files is left as it is, whether
// or not a built file is missing, and on every retry.
func TestDraftNeverChangesExistingAssets(t *testing.T) {
	linux := asset(linuxArchive, []byte("tgz"))
	with := func(change func(a *fakeAsset)) []fakeAsset {
		a := linux
		change(&a)
		return []fakeAsset{a}
	}
	cases := []struct {
		name   string
		assets []fakeAsset
		want   string // in the error
	}{
		{"other bytes", []fakeAsset{asset(linuxArchive, []byte("old"))}, linuxArchive},
		{"extra", []fakeAsset{linux, asset("stale.zip", nil)}, "stale.zip"},
		{"only extra", []fakeAsset{asset("stale.zip", nil)}, "stale.zip"},
		{"duplicate", []fakeAsset{linux, linux}, linuxArchive},
		{"other SHA256SUMS", []fakeAsset{linux, asset("SHA256SUMS", []byte("old"))}, "SHA256SUMS"},
		{"no digest", with(func(a *fakeAsset) { a.Digest = "" }), linuxArchive},
		{"malformed digest", with(func(a *fakeAsset) { a.Digest = "sha256:" }), linuxArchive},
		{"other algorithm", with(func(a *fakeAsset) { a.Digest = "sha512:" + strings.Repeat("a", 64) }), linuxArchive},
		{"unfinished", with(func(a *fakeAsset) { a.State = "starter" }), linuxArchive},
	}
	for _, c := range cases {
		for _, complete := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/complete=%v", c.name, complete), func(t *testing.T) {
				dir := releaseDir(t)
				f := &fakeGitHub{exists: true, draft: true, assets: slices.Clone(c.assets)}
				if complete {
					for _, a := range verifiedDraft(t, dir).assets {
						if !slices.Contains(f.names(), a.Name) {
							f.assets = append(f.assets, a)
						}
					}
				}
				before := slices.Clone(f.assets)
				for range 2 {
					err := uploadDraft(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard)
					if err == nil || !strings.Contains(err.Error(), c.want) {
						t.Errorf("err = %v, want %s named", err, c.want)
					}
					wantNoDeleteAdvice(t, err)
				}
				f.wantNoChange(t)
				if !slices.Equal(f.assets, before) {
					t.Errorf("assets changed from %v to %v", before, f.assets)
				}
			})
		}
	}
}

// -publish does not complete a draft.
func TestPublishRefusesIncompleteDraft(t *testing.T) {
	for i, name := range wantAssets {
		dir := releaseDir(t)
		f := verifiedDraft(t, dir)
		f.assets = slices.Delete(f.assets, i, i+1)
		err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("err = %v, want the missing %s named", err, name)
		}
		f.wantNoChange(t)
	}
}

// -publish publishes a verified draft and changes nothing else.
func TestPublishFinalizesVerifiedDraft(t *testing.T) {
	dir := releaseDir(t)
	f := verifiedDraft(t, dir)
	if err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	if f.draft || !f.ran("edit") {
		t.Errorf("the draft was not published: %q", f.calls)
	}
	for _, sub := range []string{"create", "upload", "delete-asset"} {
		if f.ran(sub) {
			t.Errorf("publish ran gh release %s; it may only publish the draft", sub)
		}
	}
}

// Without a draft, -publish stops; it never creates one.
func TestPublishNeedsDraft(t *testing.T) {
	f := &fakeGitHub{}
	err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "release not found") {
		t.Errorf("err = %v, want release not found", err)
	}
	f.wantNoChange(t)
}

// A published release is never changed: its files stay as testers got them.
func TestRefusesPublishedRelease(t *testing.T) {
	for mode, run := range releaseModes {
		dir := releaseDir(t)
		f := verifiedDraft(t, dir)
		f.draft = false
		err := run(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "already published") {
			t.Errorf("%s: err = %v, want already published", mode, err)
		}
		wantNoDeleteAdvice(t, err)
		f.wantNoChange(t)
	}
}

// When an upload is lost or stores other bytes under the right name, -draft
// fails and names the file, and the release stays a draft.
func TestDraftChecksUploads(t *testing.T) {
	for _, name := range wantAssets {
		for what, f := range map[string]*fakeGitHub{
			"lost": {dropUpload: name}, "corrupt": {corruptUpload: name},
		} {
			err := uploadDraft(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard)
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("%s upload of %s: err = %v, want the file named", what, name, err)
			}
			if !f.draft || f.ran("edit") {
				t.Errorf("%s upload of %s: the release was published: %q", what, name, f.calls)
			}
		}
	}
}

// Both modes fail closed when the REST release is not the draft of this tag
// and commit holding exactly the local files, SHA256SUMS included.
func TestVerifiesRESTRelease(t *testing.T) {
	setAsset := func(name string, change func(a *fakeAsset)) func(map[string]any) {
		return func(r map[string]any) {
			assets := r["assets"].([]fakeAsset)
			i := slices.IndexFunc(assets, func(a fakeAsset) bool { return a.Name == name })
			change(&assets[i])
		}
	}
	type restCase struct {
		name string
		edit func(map[string]any)
		want string // in the error
	}
	cases := []restCase{
		{"other release", func(r map[string]any) { r["id"] = 7 }, "7"},
		{"no id", func(r map[string]any) { delete(r, "id") }, "4242"},
		{"other tag", func(r map[string]any) { r["tag_name"] = "v2.0.0" }, "v2.0.0"},
		{"other target", func(r map[string]any) { r["target_commitish"] = otherSHA }, otherSHA},
		{"not a draft", func(r map[string]any) { r["draft"] = false }, "already published"},
		{"no draft field", func(r map[string]any) { delete(r, "draft") }, "already published"},
		{"no assets", func(r map[string]any) { delete(r, "assets") }, "no asset list"},
		{"extra asset", func(r map[string]any) {
			r["assets"] = append(r["assets"].([]fakeAsset), asset("extra.zip", nil))
		}, "extra.zip"},
		{"asset listed twice", func(r map[string]any) {
			a := r["assets"].([]fakeAsset)
			r["assets"] = append(a, a[0])
		}, "SHA256SUMS"},
	}
	for _, name := range wantAssets {
		for what, digest := range map[string]string{
			"no digest": "", "other digest": "sha256:" + strings.Repeat("a", 64),
			"other algorithm": "sha512:" + strings.Repeat("a", 64), "malformed digest": "sha256:",
		} {
			cases = append(cases, restCase{what + " of " + name, setAsset(name, func(a *fakeAsset) { a.Digest = digest }), name})
		}
		cases = append(cases, restCase{"unfinished " + name, setAsset(name, func(a *fakeAsset) { a.State = "starter" }), name})
	}
	for mode, run := range releaseModes {
		for _, c := range cases {
			t.Run(mode+"/"+c.name, func(t *testing.T) {
				dir := releaseDir(t)
				f := verifiedDraft(t, dir)
				f.editREST = c.edit
				err := run(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("err = %v, want it to name %q", err, c.want)
				}
				f.wantNoChange(t)
			})
		}
	}
	// The same answers after the upload to a new draft fail -draft too.
	for _, c := range cases {
		t.Run("uploaded/"+c.name, func(t *testing.T) {
			f := &fakeGitHub{}
			f.editREST = func(r map[string]any) {
				if f.ran("upload") {
					c.edit(r)
				}
			}
			err := uploadDraft(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want it to name %q", err, c.want)
			}
			if !f.ran("upload") || !f.draft || f.ran("edit") || f.ran("delete-asset") {
				t.Errorf("want an upload and no other change: %q", f.calls)
			}
		})
	}
}

// -publish compares with the local files, not with the draft's own
// SHA256SUMS: a consistent draft of another build is not published.
func TestPublishRefusesOtherBuild(t *testing.T) {
	remote := releaseDir(t)
	other := filepath.Join(remote, linuxArchive)
	if err := os.WriteFile(other, []byte("other build"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeSums(filepath.Join(remote, "SHA256SUMS"), map[string]string{
		linuxArchive: fileSHA256(t, other), windowsArchive: fileSHA256(t, filepath.Join(remote, windowsArchive)),
	}); err != nil {
		t.Fatal(err)
	}
	f := verifiedDraft(t, remote)
	if err := publish(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard); err == nil {
		t.Error("publish accepted a draft of another build")
	}
	f.wantNoChange(t)
}

// Only "release not found" means there is no release; any other failure of
// gh release view stops the tool.
func TestStopsOnViewError(t *testing.T) {
	for mode, run := range releaseModes {
		f := &fakeGitHub{viewErr: errors.New("HTTP 401: Bad credentials")}
		if err := run(context.Background(), f.gh, "v1.0.0", builtSHA, releaseDir(t), io.Discard); err == nil {
			t.Errorf("%s went on after gh failed", mode)
		}
		f.wantNoChange(t)
	}
}

// The local files must match SHA256SUMS before the tool calls gh at all.
func TestChecksLocalSums(t *testing.T) {
	line := func(data, name string) string {
		sum := sha256.Sum256([]byte(data))
		return hex.EncodeToString(sum[:]) + "  " + name + "\n"
	}
	good := line("tgz", linuxArchive) + line("zip", windowsArchive)
	cases := map[string]string{
		"empty":          "",
		"no digest":      linuxArchive + "\n",
		"short digest":   "abc  " + linuxArchive + "\n",
		"not hex":        strings.Repeat("z", 64) + "  " + linuxArchive + "\n",
		"upper case":     strings.ToUpper(good[:64]) + good[64:],
		"one space":      strings.Replace(good, "  ", " ", 1),
		"blank line":     good + "\n",
		"carriage":       strings.ReplaceAll(good, "\n", "\r\n"),
		"truncated":      strings.TrimSuffix(good, "\n"),
		"path":           good + line("tgz", "../"+linuxArchive),
		"parent":         good + line("tgz", ".."),
		"duplicate":      good + line("tgz", linuxArchive),
		"itself":         good + line("tgz", "SHA256SUMS"),
		"missing file":   good + line("tgz", "missing.tar.gz"),
		"other contents": line("other", linuxArchive) + line("zip", windowsArchive),
	}
	for mode, run := range releaseModes {
		for name, sums := range cases {
			t.Run(mode+"/"+name, func(t *testing.T) {
				dir := releaseDir(t)
				f := verifiedDraft(t, dir)
				if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := run(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard); err == nil {
					t.Errorf("accepted SHA256SUMS %q", sums)
				}
				if len(f.calls) > 0 {
					t.Errorf("called gh: %q", f.calls)
				}
			})
		}
		t.Run(mode+"/listed archive removed", func(t *testing.T) {
			dir := releaseDir(t)
			if err := os.Remove(filepath.Join(dir, windowsArchive)); err != nil {
				t.Fatal(err)
			}
			f := &fakeGitHub{}
			if err := run(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard); err == nil {
				t.Error("accepted a directory without a listed archive")
			}
			if len(f.calls) > 0 {
				t.Errorf("called gh: %q", f.calls)
			}
		})
	}
}

// An archive in the directory that SHA256SUMS does not list stops the tool
// before gh, even when the rest is consistent: SHA256SUMS lost a whole line,
// and the draft holds exactly what is left.
func TestRefusesUnlistedArchive(t *testing.T) {
	for mode, run := range releaseModes {
		for _, name := range []string{linuxArchive, windowsArchive} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				dir := releaseDir(t)
				manifest := filepath.Join(dir, "SHA256SUMS")
				data, err := os.ReadFile(manifest)
				if err != nil {
					t.Fatal(err)
				}
				var kept string
				for line := range strings.Lines(string(data)) {
					if !strings.HasSuffix(line, "  "+name+"\n") {
						kept += line
					}
				}
				if strings.Count(kept, "\n") != 1 || !strings.HasSuffix(kept, "\n") {
					t.Fatalf("SHA256SUMS without %s = %q, want one full line", name, kept)
				}
				if err := os.WriteFile(manifest, []byte(kept), 0o644); err != nil {
					t.Fatal(err)
				}
				f := verifiedDraft(t, dir)
				f.assets = slices.DeleteFunc(f.assets, func(a fakeAsset) bool { return a.Name == name })
				err = run(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard)
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Errorf("err = %v, want the unlisted %s named", err, name)
				}
				if len(f.calls) > 0 {
					t.Errorf("called gh: %q", f.calls)
				}
			})
		}
	}
}

// Files that are not archives need no line in SHA256SUMS and are not uploaded.
func TestIgnoresUnrelatedFiles(t *testing.T) {
	for mode, run := range releaseModes {
		dir := releaseDir(t)
		for _, name := range []string{"notes.txt", "schematic.tar", "zip"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		f := &fakeGitHub{}
		if mode == "publish" {
			f = verifiedDraft(t, dir)
		}
		if err := run(context.Background(), f.gh, "v1.0.0", builtSHA, dir, io.Discard); err != nil {
			t.Errorf("%s: %v", mode, err)
		}
		if got := f.names(); !slices.Equal(got, wantAssets) {
			t.Errorf("%s: assets %v, want %v", mode, got, wantAssets)
		}
	}
}

// TestMain runs the command itself when TestModeFlags starts this binary, and
// acts as a gh that leaves a marker and fails when it is started as gh. The
// gh check is first: a gh started by the command inherits RELEASE_TEST_MAIN.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "gh" {
		if err := os.WriteFile(os.Getenv("GH_CALLED"), nil, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		fmt.Fprintln(os.Stderr, "fake gh")
		os.Exit(1)
	}
	if os.Getenv("RELEASE_TEST_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// -draft and -publish exclude each other, and the tool stops before gh. The
// child's PATH holds only a fake gh, so it can never reach the real one.
func TestModeFlags(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(self, filepath.Join(bin, "gh")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		flags  []string
		want   string // in the output
		callGH bool
	}{
		{[]string{"-draft", "-publish"}, "cannot be combined", false},
		// Each mode alone reaches the fake, so the marker works.
		{[]string{"-draft"}, "fake gh", true},
		{[]string{"-publish"}, "fake gh", true},
	} {
		called := filepath.Join(t.TempDir(), "called")
		cmd := exec.Command(self, append(c.flags, "-version", "v1.0.0", "-out", releaseDir(t))...)
		cmd.Env = []string{"RELEASE_TEST_MAIN=1", "PATH=" + bin, "GH_CALLED=" + called, "GITHUB_SHA=" + builtSHA}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), c.want) {
			t.Errorf("%v: err %v, output %q; want a failure with %q", c.flags, err, out, c.want)
		}
		if _, err := os.Stat(called); (err == nil) != c.callGH {
			t.Errorf("%v: marker of the fake gh: %v, want gh called = %v", c.flags, err, c.callGH)
		}
	}
}
