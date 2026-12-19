// Command dev is the local iteration loop: it builds the WASM UI with gogio,
// precompresses it, builds the server and runs it with -ui-dir pointing at the
// build output. Run it from the repository root; stop it with Ctrl-C.
//
//	go run ./tools/dev [-addr localhost:8080] [-out .dev/ui] [-data .dev/data] [-build-only]
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lawzava/schematic/internal/compress"
)

// gogioVersion is pinned to match gioui.org in go.mod.
const gogioVersion = "v0.10.3"

func devVersion(rev string, dirty bool) string {
	if rev == "" {
		return "dev"
	}
	v := "dev-" + rev
	if dirty {
		v += "-dirty"
	}
	return v
}

// serverBinaryPath puts the server binary next to the UI output directory, as
// an absolute path: exec searches PATH for a name that has no slash.
func serverBinaryPath(out string) (string, error) {
	abs, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(abs), "schematic"), nil
}

func gogioArgs(out string) []string {
	return []string{"run", "gioui.org/cmd/gogio@" + gogioVersion, "-target", "js", "-name", "schematic", "-ldflags=-s -w", "-o", out, "./ui"}
}

func serverArgs(addr, data, out string) ([]string, string) {
	apps := os.Getenv("SCHEMATIC_APPS_ADDR")
	if apps == "" {
		apps = "127.0.0.1:8081"
	}
	origin := os.Getenv("SCHEMATIC_EDITOR_ORIGIN")
	if origin == "" {
		_, port, _ := net.SplitHostPort(addr)
		origin = "http://localhost:" + port
	}
	return []string{"-addr", addr, "-data", data, "-ui-dir", out, "-apps-addr", apps}, origin
}

func main() {
	addr := flag.String("addr", "localhost:8080", "server listen address")
	out := flag.String("out", filepath.Join(".dev", "ui"), "UI build output directory")
	data := flag.String("data", filepath.Join(".dev", "data"), "server data directory")
	buildOnly := flag.Bool("build-only", false, "build and compress the UI, do not start the server")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *addr, *out, *data, *buildOnly); err != nil {
		fmt.Fprintln(os.Stderr, "dev:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, addr, out, data string, buildOnly bool) error {
	if _, err := os.Stat("go.mod"); err != nil {
		return fmt.Errorf("run from the repository root: %w", err)
	}

	start := time.Now()
	if err := os.RemoveAll(out); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if err := command(ctx, []string{"GOOS=", "GOARCH="}, "go", gogioArgs(out)...).Run(); err != nil {
		return fmt.Errorf("gogio build: %w", err)
	}
	results, err := compress.Dir(out)
	if err != nil {
		return err
	}
	for _, r := range results {
		fmt.Println(r)
	}
	fmt.Printf("UI built in %s\n", time.Since(start).Round(time.Millisecond))
	if buildOnly {
		return nil
	}

	bin, err := serverBinaryPath(out)
	if err != nil {
		return err
	}
	ver := devVersion(gitRevision(ctx))
	build := command(ctx, nil, "go", "build", "-ldflags", "-X main.version="+ver, "-o", bin, "./cmd/schematic")
	if err := build.Run(); err != nil {
		return fmt.Errorf("server build: %w", err)
	}

	args, origin := serverArgs(addr, data, out)
	srv := command(ctx, nil, bin, args...)
	srv.Cancel = func() error { return srv.Process.Signal(os.Interrupt) }
	srv.WaitDelay = 5 * time.Second
	fmt.Printf("serving %s on %s\n", ver, origin)
	if err := srv.Run(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// command prepares a command that shares this process's output. Entries of
// the form KEY= remove KEY from the environment.
func command(ctx context.Context, envEdits []string, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	env := os.Environ()
	for _, e := range envEdits {
		key := strings.TrimSuffix(e, "=")
		kept := env[:0:0]
		for _, kv := range env {
			if !strings.HasPrefix(kv, key+"=") {
				kept = append(kept, kv)
			}
		}
		env = kept
	}
	cmd.Env = env
	return cmd
}

// gitRevision returns the short HEAD revision and whether the tree is dirty.
// Without git it returns "", false.
func gitRevision(ctx context.Context) (string, bool) {
	rev, err := exec.CommandContext(ctx, "git", "rev-parse", "--short=12", "HEAD").Output()
	if err != nil {
		return "", false
	}
	st, err := exec.CommandContext(ctx, "git", "status", "--porcelain", "--untracked-files=no").Output()
	return strings.TrimSpace(string(rev)), err == nil && len(strings.TrimSpace(string(st))) > 0
}
