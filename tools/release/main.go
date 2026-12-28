// Command release builds the release archives for testers (issue #97). It
// builds the WASM UI once with gogio, precompresses it like the Dockerfile
// does, embeds it in the server through a build overlay (the tracked
// placeholder in webui/dist stays untouched), and cross-compiles the server
// for each target with CGO_ENABLED=0, -trimpath and the version stamped. It
// writes one archive per target (zip for windows, tar.gz otherwise) holding
// the binary, guides, license notices and optional extras, and a SHA256SUMS file.
// Entries carry the commit time (or SOURCE_DATE_EPOCH), so a rebuild of the
// same commit gives the same checksums. Run it from the repository root:
//
//	go run ./tools/release -version v0.1.0 -out dist [-targets linux/amd64,darwin/arm64]
//
// With -draft it uploads a built -out directory to a draft GitHub release of
// the tag with the gh CLI instead, and checks the draft against the files
// (see uploadDraft). The release workflow does this and never publishes:
//
//	go run ./tools/release -draft -version v0.1.0 -out dist
//
// With -publish it publishes that draft, and changes nothing else (see
// publish). A maintainer runs it by hand. -out must hold a trusted local
// rebuild, never files downloaded from the draft: the draft is published only
// when GitHub's digests equal the rebuild's, so a workflow run that uploaded
// other bytes is caught. usage lists the steps.
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lawzava/schematic/internal/compress"
)

// gogioVersion is pinned to match gioui.org in go.mod, like tools/dev.
const gogioVersion = "v0.10.3"

// Windows remains an explicit cross-build target, but lacks the data
// directory lock required by the server and restore.
const defaultTargets = "linux/amd64,linux/arm64,darwin/arm64,darwin/amd64"

// extras are copied into each archive when the repository has them.
var extras = []string{"LICENSE.md", "README.md"}

type target struct{ GOOS, GOARCH string }

func (t target) String() string { return t.GOOS + "/" + t.GOARCH }

type options struct {
	Root    string // repository root
	Version string // stamped as main.version, e.g. v0.1.0
	Out     string // output directory
	Targets []target
}

func main() {
	version := flag.String("version", "", "release version, e.g. v0.1.0 (required)")
	out := flag.String("out", "", "output directory for the archives and SHA256SUMS (required)")
	targets := flag.String("targets", defaultTargets, "comma-separated GOOS/GOARCH list")
	draft := flag.Bool("draft", false, "upload the files in -out to a draft GitHub release of -version with gh and check it, instead of building")
	pub := flag.Bool("publish", false, "publish the draft release of -version with gh if it holds exactly the files in -out, a trusted local rebuild, instead of building")
	flag.Usage = func() {
		fmt.Fprint(flag.CommandLine.Output(), usage)
		flag.PrintDefaults()
	}
	flag.Parse()

	if err := release(*version, *out, *targets, *draft, *pub); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

const usage = `Usage, from the repository root:
  go run ./tools/release -version TAG -out DIR            build the archives
  go run ./tools/release -draft -version TAG -out DIR     upload them to a draft release
  go run ./tools/release -publish -version TAG -out DIR   publish that draft

The release workflow builds and runs -draft. To publish, a maintainer rebuilds
the files locally and does not download them from the draft:
  1. Make a fresh clone, check out TAG and check that it is the reviewed commit.
  2. Use the exact Go version of the workflow run (its setup-go log), for
     example with GOTOOLCHAIN. Leave GITHUB_SHA, SOURCE_DATE_EPOCH, GOFLAGS and
     other Go build settings unset.
  3. Build into a new directory outside the clone.
  4. Run -publish with that directory from the same clone.
-publish stops if any file differs. Then find the cause; do not copy files from
the draft into DIR.

Flags:
`

func release(version, out, targets string, draft, pub bool) error {
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}
	if draft && pub {
		return errors.New("-draft and -publish cannot be combined: check the draft against a local rebuild before publishing it")
	}
	if out == "" {
		return errors.New("-out is required")
	}
	if draft || pub {
		ctx := context.Background()
		commit, err := builtCommit(ctx, ".", os.Getenv)
		if err != nil {
			return err
		}
		if draft {
			return uploadDraft(ctx, runGH, version, commit, out, os.Stdout)
		}
		return publish(ctx, runGH, version, commit, out, os.Stdout)
	}
	ts, err := parseTargets(targets)
	if err != nil {
		return err
	}
	if _, err := os.Stat("go.mod"); err != nil {
		return fmt.Errorf("run from the repository root: %w", err)
	}
	files, err := run(context.Background(), options{Root: ".", Version: version, Out: out, Targets: ts}, os.Stdout)
	if err != nil {
		return err
	}
	for _, f := range files {
		fmt.Println(filepath.Join(out, f))
	}
	return nil
}

var semver = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)

// checkVersion accepts a semantic version tag such as v0.1.0 or v0.1.0-rc.1.
// The version names the archives, so it must not hold a path separator.
func checkVersion(v string) error {
	if !semver.MatchString(v) {
		return fmt.Errorf("version %q is not a tag like v0.1.0", v)
	}
	return nil
}

func parseTargets(s string) ([]target, error) {
	var out []target
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		goos, goarch, ok := strings.Cut(part, "/")
		if !ok || goos == "" || goarch == "" || strings.Contains(goarch, "/") {
			return nil, fmt.Errorf("target %q is not GOOS/GOARCH", part)
		}
		t := target{goos, goarch}
		if slices.Contains(out, t) {
			return nil, fmt.Errorf("target %s is listed twice", t)
		}
		out = append(out, t)
	}
	return out, nil
}

// minDate is the earliest time a zip entry can hold.
var minDate = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// sourceDate is the time every archive entry gets, so a rebuild of the same
// commit gives the same checksums: SOURCE_DATE_EPOCH when set (the
// reproducible-builds convention), else the commit time of HEAD.
func sourceDate(ctx context.Context, root string, getenv func(string) string) (time.Time, error) {
	v := getenv("SOURCE_DATE_EPOCH")
	from := "SOURCE_DATE_EPOCH"
	if v == "" {
		out, err := exec.CommandContext(ctx, "git", "-C", root, "log", "-1", "--format=%ct").Output()
		if err != nil {
			return time.Time{}, fmt.Errorf("the commit time of HEAD (set SOURCE_DATE_EPOCH without git): %w", err)
		}
		v, from = strings.TrimSpace(string(out)), "git log"
	}
	sec, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s %q is not a Unix time: %w", from, v, err)
	}
	t := time.Unix(sec, 0).UTC()
	if t.Before(minDate) {
		return time.Time{}, fmt.Errorf("%s %q is before 1980, which a zip cannot hold", from, v)
	}
	return t, nil
}

// archiveName is schematic_<version>_<os>_<arch> with .zip for windows and
// .tar.gz otherwise. The archive holds one directory of the same base name.
func archiveName(version string, t target) string {
	base := fmt.Sprintf("schematic_%s_%s_%s", version, t.GOOS, t.GOARCH)
	if t.GOOS == "windows" {
		return base + ".zip"
	}
	return base + ".tar.gz"
}

// run builds the release into o.Out and returns the names of the files it
// wrote: the archives in target order, then SHA256SUMS.
func run(ctx context.Context, o options, log io.Writer) ([]string, error) {
	if err := checkVersion(o.Version); err != nil {
		return nil, err
	}
	if len(o.Targets) == 0 {
		return nil, errors.New("no targets")
	}
	root, err := filepath.Abs(o.Root)
	if err != nil {
		return nil, err
	}
	date, err := sourceDate(ctx, root, os.Getenv)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(o.Out, 0o755); err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "schematic-release-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)

	start := time.Now()
	ui := filepath.Join(work, "ui")
	if err := buildUI(ctx, root, ui, log); err != nil {
		return nil, err
	}
	fmt.Fprintf(log, "UI built in %s\n", time.Since(start).Round(time.Millisecond))
	overlay := filepath.Join(work, "overlay.json")
	if err := writeOverlay(overlay, filepath.Join(root, "webui", "dist"), ui); err != nil {
		return nil, err
	}

	var files []string
	sums := map[string]string{}
	for _, t := range o.Targets {
		start := time.Now()
		bin := filepath.Join(work, t.GOOS+"_"+t.GOARCH, binaryName(t))
		if err := buildServer(ctx, root, overlay, o.Version, t, bin, log); err != nil {
			return nil, err
		}
		name := archiveName(o.Version, t)
		members := releaseMembers(root, t, bin)
		dst := filepath.Join(o.Out, name)
		base := strings.TrimSuffix(strings.TrimSuffix(name, ".zip"), ".tar.gz")
		if err := writeArchive(dst, base, members, date); err != nil {
			return nil, err
		}
		sum, size, err := hashFile(dst)
		if err != nil {
			return nil, err
		}
		sums[name] = sum
		files = append(files, name)
		fmt.Fprintf(log, "%s %d bytes in %s\n", name, size, time.Since(start).Round(time.Millisecond))
	}
	if err := writeSums(filepath.Join(o.Out, "SHA256SUMS"), sums); err != nil {
		return nil, err
	}
	return append(files, "SHA256SUMS"), nil
}

func releaseMembers(root string, t target, bin string) []member {
	members := []member{
		{binaryName(t), bin, 0o755},
		{"OFL.txt", filepath.Join(root, "ui/fonts/OFL.txt"), 0o644},
	}
	for _, name := range []string{
		"LICENSE", "NOTICE", "THIRD_PARTY.md",
		"ui/fonts/OFL.txt", "go.mod", "go.sum", // linked from THIRD_PARTY.md
		"docs/install.md", "docs/tester-guide.md", "docs/agents.md",
		"docs/block-catalog-and-model.md",
		"deploy/coolify/pilot.md", "deploy/coolify/compose.yaml",
	} {
		members = append(members, member{name, filepath.Join(root, name), 0o644})
	}
	for _, e := range extras {
		if p := filepath.Join(root, e); isFile(p) {
			members = append(members, member{e, p, 0o644})
		}
	}
	return members
}

func binaryName(t target) string {
	if t.GOOS == "windows" {
		return "schematic.exe"
	}
	return "schematic"
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// buildUI builds the canvas UI for the host's gogio into dir and writes the
// .br and .gz siblings the server sends as they are.
func buildUI(ctx context.Context, root, dir string, log io.Writer) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// gogio has no -trimpath flag; its inner go build reads GOFLAGS, so the
	// WASM holds no path of the checkout or the module cache.
	goflags := strings.TrimSpace(os.Getenv("GOFLAGS") + " -trimpath")
	cmd := goCommand(ctx, root, log, map[string]string{"GOOS": "", "GOARCH": "", "GOFLAGS": goflags},
		"run", "gioui.org/cmd/gogio@"+gogioVersion, "-target", "js", "-name", "schematic", "-ldflags=-s -w", "-o", dir, "./ui")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gogio build: %w", err)
	}
	results, err := compress.Dir(dir)
	if err != nil {
		return err
	}
	for _, r := range results {
		fmt.Fprintln(log, r)
	}
	return nil
}

// writeOverlay writes a go build -overlay file that puts the files of ui in
// place of the embed directory dist and hides any other file there, so the
// server embeds exactly the built UI.
func writeOverlay(file, dist, ui string) error {
	replace := map[string]string{}
	if entries, err := os.ReadDir(dist); err == nil {
		for _, e := range entries {
			replace[filepath.Join(dist, e.Name())] = ""
		}
	}
	built := 0
	err := filepath.WalkDir(ui, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(ui, p)
		if err != nil {
			return err
		}
		replace[filepath.Join(dist, rel)] = p
		built++
		return nil
	})
	if err != nil {
		return err
	}
	for _, want := range []string{"index.html", "main.wasm", "wasm.js"} {
		if replace[filepath.Join(dist, want)] == "" {
			return fmt.Errorf("the UI build has no %s", want)
		}
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o644)
}

func buildServer(ctx context.Context, root, overlay, version string, t target, bin string, log io.Writer) error {
	cmd := goCommand(ctx, root, log, map[string]string{"CGO_ENABLED": "0", "GOOS": t.GOOS, "GOARCH": t.GOARCH},
		"build", "-trimpath", "-overlay", overlay, "-ldflags", "-s -w -X main.version="+version, "-o", bin, "./cmd/schematic")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build %s: %w", t, err)
	}
	return nil
}

// goCommand runs go in root with the given environment changes; an empty
// value removes the variable.
func goCommand(ctx context.Context, root string, log io.Writer, env map[string]string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = root
	cmd.Stdout, cmd.Stderr = log, log
	var kept []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := env[k]; !ok {
			kept = append(kept, kv)
		}
	}
	for k, v := range env {
		if v != "" {
			kept = append(kept, k+"="+v)
		}
	}
	cmd.Env = kept
	return cmd
}

// member is one file of an archive: its name inside the archive directory,
// its source path and its mode.
type member struct {
	Name string
	Src  string
	Mode fs.FileMode
}

// writeArchive writes the members under the directory base, as a zip when
// dst ends in .zip and as a tar.gz otherwise.
func writeArchive(dst, base string, members []member, mod time.Time) (err error) {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	mod = mod.UTC().Truncate(time.Second)
	if strings.HasSuffix(dst, ".zip") {
		zw := zip.NewWriter(f)
		for _, m := range members {
			h := &zip.FileHeader{Name: path.Join(base, m.Name), Method: zip.Deflate, Modified: mod}
			h.SetMode(m.Mode)
			w, err := zw.CreateHeader(h)
			if err != nil {
				return err
			}
			if err := copyFile(w, m.Src); err != nil {
				return err
			}
		}
		return zw.Close()
	}
	gz, err := gzip.NewWriterLevel(f, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	for _, m := range members {
		st, err := os.Stat(m.Src)
		if err != nil {
			return err
		}
		h := &tar.Header{Typeflag: tar.TypeReg, Name: path.Join(base, m.Name), Mode: int64(m.Mode), Size: st.Size(), ModTime: mod, Format: tar.FormatPAX}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if err := copyFile(tw, m.Src); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func copyFile(w io.Writer, src string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// writeSums writes sums in the format of sha256sum, sorted by name, so
// `sha256sum -c SHA256SUMS` checks the archives.
func writeSums(p string, sums map[string]string) error {
	names := make([]string, 0, len(sums))
	for n := range sums {
		names = append(names, n)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "%s  %s\n", sums[n], n)
	}
	return os.WriteFile(p, []byte(b.String()), 0o644)
}
