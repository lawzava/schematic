//go:build unix

// Command quickstart follows the README quickstart with synthetic data: it
// clones the committed checkout into a private scratch folder, builds the
// editor and the server there, starts the server on loopback with fresh data
// and publishes a poll twice in headless Chrome.
//
//	go run ./tools/quickstart
//
// It needs Git, Go, Chrome and playwright-cli (npm package @playwright/cli,
// version playwrightVersion). It prints one PASS or FAIL line with a duration
// per step and exits nonzero on any failure. It uses the default Go caches,
// leaves the checkout alone and removes only what it started. Output of the
// tools it runs is not shown, because it can hold local paths and URLs.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// playwrightVersion is the driver the page expressions and commands are
// tested with. quickstart.yml installs the same version.
const playwrightVersion = "0.1.27"

const (
	buildTimeout   = 12 * time.Minute
	cleanupTimeout = 20 * time.Second
)

// The two README build commands. The UI is not compressed: the clone is fresh,
// so no older compressed copy can shadow it.
var (
	buildEditor = []string{"go", "run", "gioui.org/cmd/gogio@v0.10.3", "-target", "js", "-name", "schematic", "-ldflags=-s -w", "-o", "webui/dist", "./ui"}
	buildServer = []string{"go", "build", "-trimpath", "-o"} // then the output and ./cmd/schematic
)

func main() {
	if len(os.Args) > 1 {
		fmt.Fprintln(os.Stderr, "usage: go run ./tools/quickstart")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "quickstart failed:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, out io.Writer) error {
	r := reporter{out}
	began := time.Now()
	var root, commit string
	if err := r.step(ctx, "check the tools", stepTimeout, func(ctx context.Context) (err error) {
		root, commit, err = checkTools(ctx, out)
		return err
	}); err != nil {
		return err
	}
	return withScratch(r, func(dir string) (err error) {
		source, demo := filepath.Join(dir, "source"), filepath.Join(dir, "schematic-demo")
		binary := filepath.Join(demo, "schematic")
		if err := r.step(ctx, "clone the checkout", stepTimeout, func(ctx context.Context) error {
			return cloneCommit(ctx, root, source, commit)
		}); err != nil {
			return err
		}
		if err := r.step(ctx, "build the editor", buildTimeout, func(ctx context.Context) error {
			return tool(ctx, source, buildEditor...)
		}); err != nil {
			return err
		}
		if err := r.step(ctx, "build the server", buildTimeout, func(ctx context.Context) error {
			if err := os.Mkdir(demo, 0o700); err != nil {
				return errors.New("cannot create the demo folder")
			}
			return tool(ctx, source, append(append([]string{}, buildServer...), binary, "./cmd/schematic")...)
		}); err != nil {
			return err
		}

		home, err := createHome(r, dir)
		if err != nil {
			return err
		}
		var srv *server
		defer func() {
			if srv != nil {
				err = errors.Join(err, r.step(context.Background(), "stop the server", cleanupTimeout, srv.stop))
			}
		}()
		var editor string
		if err := r.step(ctx, "start the server", stepTimeout, func(ctx context.Context) (err error) {
			cmd, addr, err := serverCommand(binary, demo, home)
			if err != nil {
				return err
			}
			if srv, err = start(cmd); err != nil {
				return err
			}
			_, port, _ := net.SplitHostPort(addr)
			editor = "http://localhost:" + port + "/"
			return srv.ready(ctx, editor)
		}); err != nil {
			return err
		}

		b := &browser{session: filepath.Base(dir), dir: home, env: privateEnv(home)}
		defer func() {
			err = errors.Join(err, r.step(context.Background(), "close the browser", cleanupTimeout, func(ctx context.Context) error {
				return b.do(ctx, "close")
			}))
		}()
		if err := r.step(ctx, "open the connected editor", stepTimeout, func(ctx context.Context) error {
			if err := b.do(ctx, "open", editor, "--browser=chrome"); err != nil {
				return err
			}
			if err := b.do(ctx, "resize", "1440", "900"); err != nil {
				return err
			}
			return waitTrue(ctx, b, "the connected editor", exprConnected)
		}); err != nil {
			return err
		}
		fmt.Fprintf(out, "TIME start to connected editor, builds included: %.1fs\n", time.Since(began).Seconds())
		return journey(ctx, r, b)
	})
}

// withScratch runs fn in a new folder only this user can open and removes the
// folder whether or not fn fails.
func withScratch(r reporter, fn func(dir string) error) (err error) {
	var dir string
	if err := r.step(context.Background(), "create the scratch folder", stepTimeout, func(context.Context) (err error) {
		if dir, err = os.MkdirTemp("", "schematic-quickstart-"); err != nil { // mode 0700
			return errors.New("cannot create the folder")
		}
		return nil
	}); err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, r.step(context.Background(), "remove the scratch folder", cleanupTimeout, func(context.Context) error {
			if os.RemoveAll(dir) != nil {
				return errors.New("some scratch files remain")
			}
			return nil
		}))
	}()
	return fn(dir)
}

// createHome makes the private home of the server and the browser.
func createHome(r reporter, dir string) (string, error) {
	home := filepath.Join(dir, "home")
	return home, r.step(context.Background(), "create the private home", stepTimeout, func(context.Context) error {
		if os.Mkdir(home, 0o700) != nil {
			return errors.New("cannot create the folder")
		}
		return nil
	})
}

// checkTools returns the checkout's folder and the commit it reports.
func checkTools(ctx context.Context, out io.Writer) (root, commit string, err error) {
	for _, name := range []string{"git", "go", "playwright-cli"} {
		if _, err := exec.LookPath(name); err != nil {
			return "", "", errors.New(name + " is not installed")
		}
	}
	version, err := output(ctx, "playwright-cli", "--version")
	if err != nil {
		return "", "", err
	}
	if version != playwrightVersion {
		return "", "", errors.New("install @playwright/cli@" + playwrightVersion)
	}
	if root, err = output(ctx, "git", "rev-parse", "--show-toplevel"); err != nil {
		return "", "", err
	}
	if commit, err = output(ctx, "git", "rev-parse", "HEAD"); err != nil {
		return "", "", err
	}
	fmt.Fprintln(out, "commit", commit)
	changes, err := output(ctx, "git", "status", "--porcelain")
	if err != nil {
		return "", "", err
	}
	if changes != "" {
		fmt.Fprintln(out, "NOTE only the commit is tested, not the uncommitted changes")
	}
	return root, commit, nil
}

// cloneArgs is an ordinary local clone that shares no files with the checkout.
func cloneArgs(root, source string) []string {
	return []string{"git", "clone", "--quiet", "--no-hardlinks", root, source}
}

// cloneCommit clones the checkout and fails unless the clone's HEAD is the
// reported commit, so that no other commit is built.
func cloneCommit(ctx context.Context, root, source, commit string) error {
	if err := tool(ctx, "", cloneArgs(root, source)...); err != nil {
		return err
	}
	head, err := output(ctx, "git", "-C", source, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if head != commit {
		return errors.New("the clone does not hold the reported commit")
	}
	return nil
}

// toolEnv keeps what Git and Go need. It drops API keys and tokens, and GOOS
// and GOARCH, which would change the build.
func toolEnv(getenv func(string) string) []string {
	var env []string
	for _, k := range []string{
		"PATH", "HOME", "TMPDIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME",
		"GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "GOTOOLCHAIN", "GOPROXY", "GOSUMDB", "GONOSUMDB", "GONOPROXY", "GOPRIVATE",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR",
	} {
		if v := getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// privateEnv is the whole environment of the server and the browser: no
// SCHEMATIC_ settings, keys, proxies, display or user profile.
func privateEnv(home string) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home}
}

// command starts its own process group, so that a cancel also ends the
// compilers and helpers a tool started, and nothing else.
func command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = toolEnv(os.Getenv)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

func tool(ctx context.Context, dir string, args ...string) error {
	return failure(ctx, args[0], command(ctx, dir, args...).Run())
}

func output(ctx context.Context, args ...string) (string, error) {
	out, err := command(ctx, "", args...).Output()
	return strings.TrimSpace(string(out)), failure(ctx, args[0], err)
}

// failure describes a failed command without its output or arguments.
func failure(ctx context.Context, name string, err error) error {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return errors.New(name + " was stopped: " + ctx.Err().Error())
	case errors.As(err, &exit):
		return fmt.Errorf("%s failed with exit code %d", name, exit.ExitCode())
	}
	return errors.New(name + " could not run")
}

// freeAddrs returns distinct loopback addresses that no program listens on.
// They are free, not reserved: the server binds them a moment later.
func freeAddrs(n int) ([]string, error) {
	var addrs []string
	for range n {
		ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return nil, errors.New("no free loopback port")
		}
		defer ln.Close()
		addrs = append(addrs, ln.Addr().String())
	}
	return addrs, nil
}

type server struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error // set before done closes
}

// serverCommand returns the README server command for busy ports, on two free
// loopback ports, and the editor's address. Preview and Live share the apps
// listener, which routes them by host name.
func serverCommand(binary, dir, home string) (*exec.Cmd, string, error) {
	addrs, err := freeAddrs(2)
	if err != nil {
		return nil, "", err
	}
	cmd := exec.Command(binary, "-auth", "local", "-data", "./data", "-addr", addrs[0], "-apps-addr", addrs[1])
	cmd.Dir = dir
	cmd.Env = privateEnv(home)
	return cmd, addrs[0], nil
}

func start(cmd *exec.Cmd) (*server, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if cmd.Start() != nil {
		return nil, errors.New("the server could not start")
	}
	s := &server{cmd: cmd, done: make(chan struct{})}
	go func() { s.err = cmd.Wait(); close(s.done) }()
	return s, nil
}

func (s *server) ready(ctx context.Context, editor string) error {
	client := http.Client{Timeout: time.Second, Transport: &http.Transport{}} // no proxy
	defer client.CloseIdleConnections()
	exited := false
	err := until(ctx, "the server", func() (bool, error) {
		select {
		case <-s.done:
			exited = true
			return true, nil
		default:
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, editor+"api/ready", nil)
		if err != nil {
			return false, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return false, err
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK, nil
	})
	if exited {
		return errors.New("the server exited early")
	}
	return err
}

// stop sends the Ctrl+C the README names. It kills the server's own process
// group if the server is still running at the deadline.
func (s *server) stop(ctx context.Context) error {
	select {
	case <-s.done:
		return errors.New("the server had already exited")
	default:
	}
	_ = s.cmd.Process.Signal(os.Interrupt)
	select {
	case <-s.done:
	case <-ctx.Done():
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
		<-s.done
		return errors.New("the server ignored the interrupt and was killed")
	}
	if s.err != nil {
		return errors.New("the server did not stop cleanly")
	}
	return nil
}

// browser drives one playwright-cli session. Its registry, profile and files
// live in the scratch folder, apart from the user's sessions.
type browser struct {
	session, dir string
	env          []string
}

func (b *browser) do(ctx context.Context, args ...string) error {
	_, err := b.run(ctx, args...)
	return err
}

func (b *browser) eval(ctx context.Context, expr string) (string, error) {
	return b.run(ctx, "--raw", "eval", expr)
}

func (b *browser) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "playwright-cli", append([]string{"-s=" + b.session}, args...)...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = b.dir, b.env, 2*time.Second
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	name := args[0]
	if name == "--raw" {
		name = args[1]
	}
	if err := failure(ctx, "browser "+name, cmd.Run()); err != nil {
		return "", err
	}
	if strings.Contains(buf.String(), "### Error") {
		return "", errors.New("browser " + name + " failed")
	}
	return buf.String(), nil
}
