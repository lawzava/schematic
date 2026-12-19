package main

import (
	"path/filepath"
	"slices"
	"testing"
)

// exec.Command searches PATH for a name without a slash, so a relative -out
// such as "ui" would make the server binary "schematic" unfindable.
func TestServerBinaryPathIsAbsolute(t *testing.T) {
	for _, out := range []string{"ui", ".dev/ui", "./build/ui", "/abs/ui"} {
		got, err := serverBinaryPath(out)
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsAbs(got) || filepath.Base(got) != "schematic" {
			t.Errorf("serverBinaryPath(%q) = %q; want an absolute path ending in schematic", out, got)
		}
	}
	if got, _ := serverBinaryPath("/abs/ui"); got != "/abs/schematic" {
		t.Errorf("got %q, want /abs/schematic", got)
	}
}

func TestDevListeners(t *testing.T) {
	t.Setenv("SCHEMATIC_APPS_ADDR", "")
	t.Setenv("SCHEMATIC_EDITOR_ORIGIN", "")
	args, origin := serverArgs("127.0.0.1:8123", "data", "ui")
	if origin != "http://localhost:8123" || !slices.Equal(args, []string{
		"-addr", "127.0.0.1:8123", "-data", "data", "-ui-dir", "ui", "-apps-addr", "127.0.0.1:8081",
	}) {
		t.Fatal(args, origin)
	}
	t.Setenv("SCHEMATIC_APPS_ADDR", "localhost:8124")
	t.Setenv("SCHEMATIC_EDITOR_ORIGIN", "https://editor.example.test")
	args, origin = serverArgs("localhost:8123", "data", "ui")
	if origin != "https://editor.example.test" || !slices.Contains(args, "localhost:8124") {
		t.Fatal(args, origin)
	}
}

func TestDevVersion(t *testing.T) {
	cases := []struct {
		rev   string
		dirty bool
		want  string
	}{
		{"", false, "dev"},
		{"abc123def456", false, "dev-abc123def456"},
		{"abc123def456", true, "dev-abc123def456-dirty"},
	}
	for _, c := range cases {
		if got := devVersion(c.rev, c.dirty); got != c.want {
			t.Errorf("devVersion(%q, %v) = %q, want %q", c.rev, c.dirty, got, c.want)
		}
	}
}

func TestGogioArgs(t *testing.T) {
	got := gogioArgs("out/ui")
	// Pinned tool, js target, stripped binary, output dir, then the package.
	for _, want := range []string{"gioui.org/cmd/gogio@" + gogioVersion, "-target", "js", "-o", "out/ui", "./ui"} {
		if !slices.Contains(got, want) {
			t.Errorf("args %v lack %q", got, want)
		}
	}
	if got[0] != "run" || got[len(got)-1] != "./ui" {
		t.Errorf("args = %v; want `run ... ./ui`", got)
	}
}
