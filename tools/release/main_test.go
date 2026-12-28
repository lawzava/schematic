package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseTargets(t *testing.T) {
	got, err := parseTargets("linux/amd64, windows/amd64")
	if err != nil {
		t.Fatal(err)
	}
	want := []target{{"linux", "amd64"}, {"windows", "amd64"}}
	if !slices.Equal(got, want) {
		t.Errorf("parseTargets = %v, want %v", got, want)
	}
	def, err := parseTargets(defaultTargets)
	if err != nil {
		t.Fatal(err)
	}
	supported := []target{{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "arm64"}, {"darwin", "amd64"}}
	if !slices.Equal(def, supported) {
		t.Errorf("default targets = %v, want %v", def, supported)
	}
	for _, bad := range []string{"", "linux", "linux/", "/amd64", "linux/amd64/x", "linux/amd64,linux/amd64"} {
		if _, err := parseTargets(bad); err == nil {
			t.Errorf("parseTargets(%q) accepted", bad)
		}
	}
}

func TestCheckVersion(t *testing.T) {
	for _, ok := range []string{"v0.1.0", "v1.2.3", "v0.1.0-rc.1"} {
		if err := checkVersion(ok); err != nil {
			t.Errorf("checkVersion(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "1.2.3", "v1.2", "v1.2.3/x", "v1.2.3 x", "main"} {
		if err := checkVersion(bad); err == nil {
			t.Errorf("checkVersion(%q) accepted", bad)
		}
	}
}

func TestArchiveName(t *testing.T) {
	if got := archiveName("v1.2.3", target{"linux", "arm64"}); got != "schematic_v1.2.3_linux_arm64.tar.gz" {
		t.Errorf("linux archive = %q", got)
	}
	if got := archiveName("v1.2.3", target{"windows", "amd64"}); got != "schematic_v1.2.3_windows_amd64.zip" {
		t.Errorf("windows archive = %q", got)
	}
}

// A windows archive is a zip; both kinds keep the binary executable and put
// every member under one directory named like the archive.
func TestWriteArchive(t *testing.T) {
	src := t.TempDir()
	bin, readme := filepath.Join(src, "bin"), filepath.Join(src, "README.md")
	if err := os.WriteFile(bin, []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readme, []byte("readme"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"x.zip", "x.tar.gz"} {
		dst := filepath.Join(t.TempDir(), name)
		members := []member{{"schematic.exe", bin, 0o755}, {"README.md", readme, 0o644}}
		if err := writeArchive(dst, "base", members, time.Now()); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if got := unpack(t, dst, dir); !slices.Equal(got, []string{"base/schematic.exe", "base/README.md"}) {
			t.Errorf("%s entries = %v", name, got)
		}
		st, err := os.Stat(filepath.Join(dir, "base", "schematic.exe"))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o755 {
			t.Errorf("%s: binary mode %v, want 0755", name, st.Mode().Perm())
		}
		data, _ := os.ReadFile(filepath.Join(dir, "base", "README.md"))
		if string(data) != "readme" {
			t.Errorf("%s: README.md = %q", name, data)
		}
	}
}

func TestReleaseGuideLinks(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "release.tar.gz")
	members := releaseMembers("../..", target{"linux", "amd64"}, "main.go")
	if err := writeArchive(dst, "base", members, time.Now()); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	entries := unpack(t, dst, dir)
	for _, guide := range []string{"README.md", "docs/install.md", "docs/tester-guide.md", "deploy/coolify/pilot.md"} {
		if !slices.Contains(entries, "base/"+guide) {
			t.Errorf("missing guide %s", guide)
		}
	}
	// Match inline links and images as in TestM58DocLinksResolve, but
	// resolve them only against the archive, never the source checkout.
	link := regexp.MustCompile(`\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	for _, entry := range entries {
		if !strings.HasSuffix(entry, ".md") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry))
		if err != nil {
			t.Fatal(err)
		}
		for i, text := range strings.Split(string(data), "```") {
			if i%2 != 0 {
				continue
			}
			for _, m := range link.FindAllStringSubmatch(text, -1) {
				dest, _, _ := strings.Cut(m[1], "#")
				if dest == "" || strings.Contains(dest, "://") || strings.HasPrefix(dest, "mailto:") {
					continue
				}
				name := filepath.ToSlash(filepath.Join(filepath.Dir(entry), dest))
				if !slices.Contains(entries, name) {
					t.Errorf("%s links to missing archive member %s", entry, name)
				}
			}
		}
	}
}

func TestReleaseNotices(t *testing.T) {
	targets, err := parseTargets(defaultTargets)
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range targets {
		name := archiveName("v1.0.0", platform)
		dst := filepath.Join(t.TempDir(), name)
		members := releaseMembers("../..", platform, "main.go")
		if err := writeArchive(dst, "base", members, time.Now()); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		unpack(t, dst, dir)
		root := filepath.Join(dir, "base")
		for _, notice := range []string{"LICENSE", "NOTICE", "THIRD_PARTY.md", "OFL.txt", "ui/fonts/OFL.txt"} {
			src := notice
			if notice == "OFL.txt" {
				src = "ui/fonts/OFL.txt"
			}
			got := filepath.Join(root, notice)
			st, err := os.Stat(got)
			if err != nil || st.Mode().Perm() != 0o644 || st.Size() == 0 ||
				fileSHA256(t, got) != fileSHA256(t, filepath.Join("../..", src)) {
				t.Errorf("%s: missing or incorrect %s: %v", name, notice, err)
			}
		}
		// Use the extracted tree as a source with one required file missing.
		for _, notice := range []string{"LICENSE", "NOTICE", "THIRD_PARTY.md", "ui/fonts/OFL.txt"} {
			file := filepath.Join(root, notice)
			if err := os.Rename(file, file+".bak"); err != nil {
				t.Fatal(err)
			}
			missing := releaseMembers(root, platform, "main.go")
			if err := writeArchive(dst, "base", missing, time.Now()); !os.IsNotExist(err) || !strings.Contains(err.Error(), file) {
				t.Errorf("%s: missing %s should fail the release, got %v", name, notice, err)
			}
			if err := os.Rename(file+".bak", file); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestReleaseHostTarget is the oracle of issue #97: it runs the tool for the
// host target into a temp dir, checks SHA256SUMS against the files, unpacks
// the archive, starts the binary and checks that it serves the real canvas UI
// (not the placeholder) and reports the stamped version on /api/health. It
// builds the WASM UI and the server: about 40 s warm, a few minutes cold.
func TestReleaseHostTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the UI and the server; skipped with -short")
	}
	const version = "v0.0.0-test"
	host := target{runtime.GOOS, runtime.GOARCH}
	out := t.TempDir()
	buildCtx, cancelBuild := context.WithTimeout(t.Context(), 9*time.Minute)
	files, err := run(buildCtx, options{Root: "../..", Version: version, Out: out, Targets: []target{host}}, io.Discard)
	cancelBuild()
	if err != nil {
		t.Fatal(err)
	}
	name := archiveName(version, host)
	if !slices.Equal(files, []string{name, "SHA256SUMS"}) {
		t.Fatalf("files = %v, want [%s SHA256SUMS]", files, name)
	}

	sums := readSums(t, filepath.Join(out, "SHA256SUMS"))
	if len(sums) != 1 {
		t.Fatalf("SHA256SUMS has %d lines, want 1: %v", len(sums), sums)
	}
	if got := fileSHA256(t, filepath.Join(out, name)); sums[name] != got {
		t.Fatalf("SHA256SUMS says %s for %s, the file hashes to %s", sums[name], name, got)
	}

	dir := t.TempDir()
	entries := unpack(t, filepath.Join(out, name), dir)
	base := strings.TrimSuffix(strings.TrimSuffix(name, ".tar.gz"), ".zip")
	bin := base + "/schematic"
	if host.GOOS == "windows" {
		bin += ".exe"
	}
	for _, want := range []string{bin, base + "/README.md", base + "/OFL.txt", base + "/docs/tester-guide.md", base + "/docs/install.md"} {
		if !slices.Contains(entries, want) {
			t.Errorf("archive entries %v lack %s", entries, want)
		}
	}

	// A rebuild of the same commit gives the same checksums: every entry
	// carries the commit time, not the time of the build.
	commit, err := exec.Command("git", "-C", "../..", "log", "-1", "--format=%ct").Output()
	if err != nil {
		t.Fatal(err)
	}
	var sec int64
	if _, err := fmt.Sscan(string(commit), &sec); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(e)))
		if err != nil {
			t.Fatal(err)
		}
		if !st.ModTime().Equal(time.Unix(sec, 0)) {
			t.Errorf("%s has time %s, want the commit time %s", e, st.ModTime().UTC(), time.Unix(sec, 0).UTC())
		}
	}

	// Neither the binary nor the UI it serves holds a path of the checkout.
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	binData, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(bin)))
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(binData, []byte(root)); n > 0 {
		t.Errorf("the binary holds the checkout path %s %d times", root, n)
	}

	port := freePort(t)
	// Archive compression under -race can consume the whole build deadline.
	serveCtx, cancelServe := context.WithTimeout(t.Context(), time.Minute)
	defer cancelServe()
	srv := exec.CommandContext(serveCtx, filepath.Join(dir, filepath.FromSlash(bin)),
		"-addr", "127.0.0.1:"+port, "-apps-addr", "", "-data", filepath.Join(dir, "data"))
	srv.Stdout, srv.Stderr = io.Discard, io.Discard
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Process.Kill(); _ = srv.Wait() }()

	addr := "http://localhost:" + port
	var health struct{ Status, Version string }
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := getJSON(addr+"/api/health", &health)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server did not answer /api/health: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if health.Status != "ok" || health.Version != version {
		t.Errorf("/api/health = %+v, want status ok and version %s", health, version)
	}

	if resp := get(t, addr+"/api/links"); resp.status != http.StatusUnauthorized {
		t.Fatalf("unprotected editor: %d", resp.status)
	}
	index := get(t, addr+"/")
	if strings.Contains(index.body, "The UI is not built") || !strings.Contains(index.body, "wasm.js") {
		t.Errorf("/ serves the placeholder or no loader:\n%s", index.body)
	}
	wasm := get(t, addr+"/main.wasm")
	if wasm.status != http.StatusOK || wasm.contentType != "application/wasm" || len(wasm.body) < 1<<20 {
		t.Errorf("/main.wasm = %d %q, %d bytes; want 200 application/wasm over 1 MiB", wasm.status, wasm.contentType, len(wasm.body))
	}
	if n := strings.Count(wasm.body, root); n > 0 {
		t.Errorf("/main.wasm holds the checkout path %s %d times", root, n)
	}
}

type response struct {
	status      int
	contentType string
	body        string
}

func get(t *testing.T, url string) response {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{resp.StatusCode, resp.Header.Get("Content-Type"), string(body)}
}

func getJSON(url string, v any) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

// readSums parses `sha256sum` output: "<hex>  <name>" per line.
func readSums(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sums := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		sum, name, ok := strings.Cut(sc.Text(), "  ")
		if !ok || len(sum) != 64 {
			t.Fatalf("bad SHA256SUMS line %q", sc.Text())
		}
		sums[name] = sum
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return sums
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// unpack extracts a .tar.gz or .zip into dir, with the entry times as file
// times, and returns its entry names.
func unpack(t *testing.T, archive, dir string) []string {
	t.Helper()
	var names []string
	write := func(name string, mode os.FileMode, mod time.Time, r io.Reader) {
		if !filepath.IsLocal(name) {
			t.Fatalf("archive entry %q leaves its directory", name)
		}
		names = append(names, name)
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(f, r); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	if strings.HasSuffix(archive, ".zip") {
		zr, err := zip.OpenReader(archive)
		if err != nil {
			t.Fatal(err)
		}
		defer zr.Close()
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			write(f.Name, f.Mode(), f.Modified, rc)
			rc.Close()
		}
		return names
	}
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg {
			t.Fatalf("archive entry %q is not a regular file", h.Name)
		}
		write(h.Name, os.FileMode(h.Mode).Perm(), h.ModTime, tr)
	}
}
