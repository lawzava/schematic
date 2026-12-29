//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// app is one environment of the model: the question it shows and its votes.
type app struct {
	question string
	yes, no  int
}

// model stands in for the browser and the editor. The faults are product
// bugs the journey must catch.
type model struct {
	draft, prod        app
	version            int
	apps, review, rows bool
	selected, typed    string
	at                 [2]int
	tab                string // the app in tab 1, "" when closed
	onApp              bool

	failOn                                 string // an action that fails
	copyVotes, dropVotes, leakDraft, stuck bool
}

func (m *model) env() *app {
	if m.tab == "prod" {
		return &m.prod
	}
	return &m.draft
}

func (m *model) do(_ context.Context, args ...string) error {
	action := strings.Join(args, " ")
	if m.failOn != "" && strings.HasPrefix(action, m.failOn) {
		return errors.New("browser " + args[0] + " failed")
	}
	switch {
	case args[0] == "fill":
		m.typed = args[2]
	case action == "click #sc-create-poll":
		m.draft = app{question: m.typed}
	case action == "click #sc-page-save":
		m.draft.question = m.typed
		if m.leakDraft {
			m.prod.question = m.typed
		}
	case action == "click #sc-apps-toggle":
		m.apps = !m.apps
	case action == "click #sc-apps-close":
		m.apps = false
	case action == "click #sc-inspector-close":
		m.selected = ""
	case strings.HasPrefix(action, "click #sc-apps a"):
		m.tab = "draft"
		if strings.Contains(action, "/prod/") {
			m.tab = "prod"
		}
	case action == "tab-select 1":
		if m.tab == "" {
			return errors.New("no tab")
		}
		m.onApp = true
	case action == "tab-select 0":
		m.onApp = false
	case action == "tab-close 1":
		m.tab = ""
	case action == `click form[action="yes"] button`:
		m.env().yes++
	case action == `click form[action="no"] button`:
		m.env().no++
	case action == "click #sc-promote":
		m.review = true
	case action == "click #sc-promote-confirm":
		m.review = false
		if m.stuck {
			break
		}
		m.version++
		m.prod.question = m.draft.question
		if m.copyVotes {
			m.prod.yes, m.prod.no = m.draft.yes, m.draft.no
		}
		if m.dropVotes {
			m.prod.yes, m.prod.no = 0, 0
		}
	case args[0] == "mousemove":
		m.at = [2]int{int(args[1][0] - '0'), int(args[2][0] - '0')}
	case action == "mouseup":
		m.selected = map[[2]int]string{{1, 1}: "Poll", {2, 2}: "Votes"}[m.at]
	case action == "select #sc-rows-env prod":
		m.rows = true
	}
	return nil
}

func (m *model) eval(_ context.Context, expr string) (string, error) {
	var v any
	switch expr {
	case exprPoll:
		if !m.onApp {
			return "", errors.New("not an app")
		}
		host := map[string]string{"draft": "preview.localhost", "prod": "live.localhost"}[m.tab]
		votes := string(rune('0'+m.env().yes)) + "/" + string(rune('0'+m.env().no))
		v = pollState{host, "/" + m.tab + "/poll/vote", m.env().question, votes}
	case exprPanel:
		v = panelState{m.apps, m.draft.question != "", m.version > 0, m.selected != "", m.selected}
	case exprBlocks:
		v = map[string][2]int{"Poll": {1, 1}, "Votes": {2, 2}}
	case exprSaved:
		v = m.draft.question == m.typed
	case exprReview:
		v = m.review
	case exprPublished:
		v = "Live · v" + string(rune('0'+m.version))
	case exprRows:
		choices := strings.TrimSuffix(strings.Repeat("yes/", m.prod.yes)+strings.Repeat("no/", m.prod.no), "/")
		n := string(rune('0' + m.prod.yes + m.prod.no))
		v = map[string]string{"status": "Page 1 · Rows: " + n, "choices": choices}
	default:
		return "", errors.New("unknown expression")
	}
	raw, err := json.Marshal(v)
	return string(raw), err
}

// TestJourney checks that a correct editor passes and that each fault stops
// the run at the step that names it, with a duration and a nonzero result.
func TestJourney(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    model
		want string // the failing step, "" for a pass
	}{
		{"correct editor", model{}, ""},
		{"create fails", model{failOn: "click #sc-create-poll"}, "create the poll"},
		{"vote fails", model{failOn: `click form[action="yes"]`}, "vote Yes in Preview"},
		{"save fails", model{failOn: "click #sc-page-save"}, "save the second question"},
		{"review fails", model{failOn: "click #sc-promote-confirm"}, "publish 1"},
		{"publish never ends", model{stuck: true}, "publish 1"},
		{"draft votes reach Live", model{copyVotes: true}, "Live starts empty, vote No"},
		{"rows cannot be chosen", model{failOn: "select #sc-rows-table"}, "Votes shows one Live No row"},
		{"a draft edit reaches Live", model{leakDraft: true}, "Live is unchanged before publishing"},
		{"publishing clears votes", model{dropVotes: true}, "Live has the third question and the No vote"},
		{"reload fails", model{failOn: "reload"}, "Live has the third question and the No vote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Fake time: a wait reaches its deadline at once.
			synctest.Test(t, func(t *testing.T) {
				var out bytes.Buffer
				err := journey(t.Context(), reporter{&out}, &tc.m)
				if tc.want == "" {
					if err != nil || strings.Contains(out.String(), "FAIL") {
						t.Fatalf("err = %v\n%s", err, out.String())
					}
					return
				}
				if err == nil || !strings.HasPrefix(err.Error(), tc.want+": ") {
					t.Fatalf("err = %v, want a failure of %q\n%s", err, tc.want, out.String())
				}
				lines := strings.Split(strings.TrimSpace(out.String()), "\n")
				last := regexp.MustCompile(`^FAIL ` + regexp.QuoteMeta(tc.want) + ` \(\d+\.\ds\): .+`)
				if !last.MatchString(lines[len(lines)-1]) {
					t.Errorf("last line = %q", lines[len(lines)-1])
				}
			})
		})
	}
}

func TestInterruptEndsAWait(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := until(ctx, "the poll", func() (bool, error) { return false, nil })
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("err = %v, want an interrupt", err)
	}
}

// TestScratch checks that the folder is private and is removed after a
// failure, which the caller still sees.
func TestScratch(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	broken := errors.New("broken")
	var dir string
	err := withScratch(reporter{io.Discard}, func(d string) error {
		dir = d
		info, err := os.Stat(d)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("scratch mode = %v, %v; want 0700", info, err)
		}
		if err := os.WriteFile(filepath.Join(d, "file"), nil, 0o600); err != nil {
			t.Error(err)
		}
		return broken
	})
	if !errors.Is(err, broken) {
		t.Errorf("err = %v, want the failure", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the scratch folder remains: %v", err)
	}
}

// TestFolderFailuresAreSteps checks that a folder that cannot be created
// fails a named step with a duration, like every other failure.
func TestFolderFailuresAreSteps(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for step, create := range map[string]func(reporter) error{
		"create the scratch folder": func(r reporter) error {
			t.Setenv("TMPDIR", missing)
			return withScratch(r, func(string) error {
				t.Error("the run continued without a scratch folder")
				return nil
			})
		},
		"create the private home": func(r reporter) error {
			_, err := createHome(r, missing)
			return err
		},
	} {
		var out bytes.Buffer
		err := create(reporter{&out})
		if err == nil || !strings.HasPrefix(err.Error(), step+": ") {
			t.Errorf("err = %v, want a failure of %q", err, step)
		}
		line := regexp.MustCompile("^FAIL " + step + ` \(\d+\.\ds\): .+\n$`)
		if !line.MatchString(out.String()) {
			t.Errorf("output = %q, want one timed FAIL line of %q", out.String(), step)
		}
		if strings.Contains(out.String(), missing) {
			t.Error("the output holds a local path")
		}
	}
}

func isLoopback(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	return err == nil && port != "0" && net.ParseIP(host).IsLoopback()
}

// TestServerListeners checks that the server gets the flags of the README
// command for busy ports, with only the two port numbers changed. Preview and
// Live then share the apps listener and differ by host name, as for a reader.
func TestServerListeners(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for line := range strings.Lines(string(raw)) {
		if strings.HasPrefix(line, "./schematic ") && strings.Contains(line, " -apps-addr ") {
			want = strings.Fields(line)
		}
	}
	if want == nil {
		t.Fatal("the README has no server command with -apps-addr")
	}
	cmd, editor, err := serverCommand("./schematic", "demo", "home")
	if err != nil {
		t.Fatal(err)
	}
	addrs := map[string]string{}
	got := slices.Clone(cmd.Args)
	for _, args := range [][]string{want, got} {
		for i := 1; i < len(args); i++ {
			if flag := args[i-1]; strings.HasSuffix(flag, "addr") {
				if !isLoopback(args[i]) {
					t.Errorf("%s = %q, want a loopback port", flag, args[i])
				}
				addrs[flag] = args[i] // the server's value wins: got is last
				args[i] = "loopback"
			}
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("server command = %q, want the README's %q", got, want)
	}
	if addrs["-addr"] == addrs["-apps-addr"] {
		t.Error("the editor and the apps share a port")
	}
	if editor != addrs["-addr"] {
		t.Errorf("editor address = %q, want the -addr value", editor)
	}
}

// TestCloneCommit checks that the clone is an ordinary one, without Git
// configuration, template or hook overrides, and that it must hold the
// reported commit. A shallow checkout, as on the hosted runner, works too.
func TestCloneCommit(t *testing.T) {
	if got, want := cloneArgs("from", "to"), []string{"git", "clone", "--quiet", "--no-hardlinks", "from", "to"}; !slices.Equal(got, want) {
		t.Errorf("clone command = %q, want %q", got, want)
	}
	ctx, dir := t.Context(), t.TempDir()
	root, err := output(ctx, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	commit, err := output(ctx, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	shallow := filepath.Join(dir, "shallow")
	if err := tool(ctx, dir, "git", "clone", "--quiet", "--depth=1", "file://"+root, shallow); err != nil {
		t.Fatal(err)
	}
	if got, err := output(ctx, "git", "-C", shallow, "rev-parse", "--is-shallow-repository"); err != nil || got != "true" {
		t.Fatalf("shallow = %q, %v; want true", got, err)
	}
	for name, from := range map[string]string{"checkout": root, "shallow": shallow} {
		source := filepath.Join(dir, "from-"+name)
		if err := cloneCommit(ctx, from, source, commit); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got, err := output(ctx, "git", "-C", source, "rev-parse", "HEAD"); err != nil || got != commit {
			t.Errorf("%s: HEAD = %q, %v; want %s", name, got, err, commit)
		}
	}
	err = cloneCommit(ctx, root, filepath.Join(dir, "other"), strings.Repeat("0", len(commit)))
	if err == nil || err.Error() != "the clone does not hold the reported commit" {
		t.Errorf("err = %v, want a commit mismatch", err)
	}
}

// TestNoAddressLiterals keeps dotted IP addresses out of the public files.
func TestNoAddressLiterals(t *testing.T) {
	dotted := regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b`)
	for _, name := range []string{
		"main.go", "journey.go", "quickstart_test.go", "workflow_test.go",
		filepath.Join("..", "..", ".github", "workflows", "quickstart.yml"),
	} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(dotted.FindAll(raw, -1)); n > 0 {
			t.Errorf("%s holds %d dotted IP addresses", name, n)
		}
	}
}

// TestEnvironments checks that keys and settings of the user reach neither
// the builds nor the server and browser.
func TestEnvironments(t *testing.T) {
	for _, k := range []string{"SCHEMATIC_OPENAI_API_KEY", "GOOGLE_API_KEY", "GITHUB_TOKEN", "GOOS", "GIT_DIR", "DISPLAY"} {
		t.Setenv(k, "synthetic")
	}
	build := toolEnv(os.Getenv)
	if strings.Contains(strings.Join(build, "\n"), "synthetic") {
		t.Error("the build environment holds a dropped variable")
	}
	var names []string
	for _, kv := range privateEnv("/private") {
		k, _, _ := strings.Cut(kv, "=")
		names = append(names, k)
	}
	if !slices.Equal(names, []string{"PATH", "HOME", "TMPDIR"}) {
		t.Errorf("private environment = %v", names)
	}
}

func TestFreeAddrs(t *testing.T) {
	addrs, err := freeAddrs(2)
	if err != nil || len(addrs) != 2 || addrs[0] == addrs[1] {
		t.Fatalf("addrs = %v, %v; want two", addrs, err)
	}
	for _, a := range addrs {
		if !isLoopback(a) {
			t.Errorf("%s is not loopback", a)
		}
	}
}

// TestHelperProcess is the stand-in server of TestStop. It starts a child,
// writes the child's PID and then ignores the interrupt or exits on it.
func TestHelperProcess(t *testing.T) {
	mode, file := os.Getenv("QUICKSTART_HELPER"), os.Getenv("QUICKSTART_PID")
	if mode == "" {
		t.Skip("TestStop runs this")
	}
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	if os.WriteFile(file+".tmp", []byte(strconv.Itoa(child.Process.Pid)), 0o600) != nil || os.Rename(file+".tmp", file) != nil {
		t.Fatal("cannot write the PID")
	}
	if mode == "clean" {
		<-interrupt
		_ = child.Process.Kill()
	}
	_ = child.Wait()
}

// sleepEnded reports whether the sleep child with this PID no longer runs. A
// killed orphan stays a zombie until PID 1 reaps it, and a signal still finds
// it, so on Linux a zombie that is named sleep also counts as ended.
func sleepEnded(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	return err == nil && strings.HasPrefix(string(raw), strconv.Itoa(pid)+" (sleep) Z ")
}

// TestSleepEnded checks a running child, then the same child killed but not
// reaped, then reaped.
func TestSleepEnded(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has the zombie check")
	}
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	if sleepEnded(pid) {
		t.Error("a running child counts as ended")
	}
	if err := child.Process.Kill(); err != nil {
		t.Error(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := until(ctx, "the unreaped child", func() (bool, error) { return sleepEnded(pid), nil }); err != nil {
		t.Error(err)
	}
	// Only Wait reaps the child, so its PID must still exist here.
	if err := syscall.Kill(pid, 0); err != nil {
		t.Errorf("the child was reaped too early: %v", err)
	}
	_ = child.Wait()
	if !sleepEnded(pid) {
		t.Error("a reaped child counts as running")
	}
}

// TestStop checks that an interrupt ends the server, and that a server that
// ignores it is killed with its children and reported.
func TestStop(t *testing.T) {
	for mode, want := range map[string]string{"clean": "", "ignore": "the server ignored the interrupt and was killed"} {
		t.Run(mode, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "pid")
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
			cmd.Env = append(os.Environ(), "QUICKSTART_HELPER="+mode, "QUICKSTART_PID="+file)
			s, err := start(cmd)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var child int
			if err := until(ctx, "the child", func() (bool, error) {
				raw, err := os.ReadFile(file)
				if err != nil {
					return false, err
				}
				child, err = strconv.Atoi(string(raw))
				return err == nil, err
			}); err != nil {
				_ = s.stop(ctx)
				t.Fatal(err)
			}
			limit := 10 * time.Second
			if mode == "ignore" {
				limit = 200 * time.Millisecond
			}
			stopCtx, stop := context.WithTimeout(t.Context(), limit)
			defer stop()
			got := ""
			if err := s.stop(stopCtx); err != nil {
				got = err.Error()
			}
			if got != want {
				t.Errorf("stop = %q, want %q", got, want)
			}
			if err := until(ctx, "the child to end", func() (bool, error) {
				return sleepEnded(child), nil
			}); err != nil {
				t.Error(err)
			}
			if err := s.stop(ctx); err == nil {
				t.Error("a server that exited early is not reported")
			}
		})
	}
}

func TestToolFailureHidesOutput(t *testing.T) {
	err := tool(t.Context(), t.TempDir(), "go", "build", "./private-name")
	if err == nil || err.Error() != "go failed with exit code 1" {
		t.Errorf("err = %v, want only the exit code", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := tool(ctx, "", "sleep", "60"); err == nil || !strings.Contains(err.Error(), "was stopped") {
		t.Errorf("err = %v, want a stopped command", err)
	}
}

// TestBuildMatchesREADME fails when the README build changes and the command
// does not follow.
func TestBuildMatchesREADME(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	editor := strings.Replace(strings.Join(buildEditor, " "), "-ldflags=-s -w", `-ldflags="-s -w"`, 1)
	server := strings.Join(buildServer, " ") + ` "$HOME/schematic-demo/schematic" ./cmd/schematic`
	for _, want := range []string{editor, server, firstQuestion, thirdQuestion} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the README does not contain %q", want)
		}
	}
	if !strings.Contains(strings.Join(strings.Fields(string(raw)), " "), secondQuestion) {
		t.Errorf("the README does not contain %q", secondQuestion)
	}
}
