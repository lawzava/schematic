package code_test

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/runtime/code"
)

// fakeGo builds testdata/fakego into a temp directory and returns the path of
// the binary and the directory it controls. mode is "sleep" or "ok".
func fakeGo(t *testing.T, mode string) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "go")
	out, err := exec.Command("go", "build", "-o", bin, "./testdata/fakego").CombinedOutput()
	if err != nil {
		t.Fatalf("build the fake go: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte(mode), 0o644); err != nil {
		t.Fatal(err)
	}
	return bin, dir
}

func lines(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return strings.Count(string(b), "\n")
}

// eventually polls cond until it holds or the time is up.
func eventually(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func distinct(i int) string { return fmt.Sprintf("package main\n\n// source %d\n", i) }

// Finding: nested code runs must not wait for a slot that their parent holds.
func TestM44NestedRunsDoNotDeadlock(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.MaxRuns = 1 })
	child := build(t, e, sumSource)
	parent := build(t, e, `package main

import (
	"encoding/json"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{}) (json.RawMessage, error) {
	return ctx.Call("child", "go", map[string]any{"numbers": []float64{1, 2, 3}})
}
`)
	host := code.Host{Logic: func(ctx context.Context, req []byte) ([]byte, error) {
		res, err := e.Run(ctx, child, []byte(`{"numbers":[1,2,3]}`), code.Host{})
		return res.Output, err
	}}
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			res, err := e.Run(ctx, parent, []byte(`{}`), host)
			if err == nil && string(res.Output) != `{"sum":6}` {
				err = fmt.Errorf("output = %s", res.Output)
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("parent %d: %v", i, err)
		}
	}
}

func TestM44NestingIsBounded(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.MaxRuns = 1; c.MaxNesting = 3 })
	self := build(t, e, `package main

import (
	"encoding/json"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{}) (json.RawMessage, error) {
	return ctx.Call("self", "go", nil)
}
`)
	var depth atomic.Int32
	var host code.Host
	host.Logic = func(ctx context.Context, req []byte) ([]byte, error) {
		depth.Add(1)
		res, err := e.Run(ctx, self, []byte(`{}`), host)
		return res.Output, err
	}
	_, err := run(t, e, self, `{}`, host, 20*time.Second)
	if err == nil || !strings.Contains(err.Error(), "nested more than 3") {
		t.Fatalf("err = %v", err)
	}
	if got := depth.Load(); got != 3 {
		t.Fatalf("the node ran %d levels deep, want 3", got)
	}
}

// Finding: distinct sources that are cancelled must not pile up goroutines or
// retained entries, and obsolete builds must not start.
func TestM44BuildQueueIsBoundedAndCancellable(t *testing.T) {
	bin, dir := fakeGo(t, "sleep")
	e := newEngine(t, func(c *code.Config) { c.GoBin = bin; c.BuildConcurrency = 1; c.BuildQueue = 4 })
	time.Sleep(50 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	var wg sync.WaitGroup
	var refused atomic.Int32
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			_, err := e.Build(ctx, distinct(i))
			if code.ClassOf(err) == code.ClassUnavailable {
				refused.Add(1)
			}
		}()
	}
	wg.Wait()
	if refused.Load() == 0 {
		t.Error("no build was refused although the queue holds 4")
	}
	eventually(t, "the build entries to drain", 5*time.Second, func() bool { return e.BuildsInFlight() == 0 })
	eventually(t, "the goroutines to drain", 5*time.Second, func() bool { return runtime.NumGoroutine() <= baseline+3 })
	if n := lines(filepath.Join(dir, "starts.log")); n > 12 {
		t.Errorf("%d builds started although nobody waited for them", n)
	}
}

func TestM44CloseCancelsAndJoinsBuilds(t *testing.T) {
	bin, dir := fakeGo(t, "sleep")
	cfg := code.Config{Dir: t.TempDir(), GoCache: goCache, GoBin: bin, BuildConcurrency: 1, BuildQueue: 8}
	e, err := code.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	baseline := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = e.Build(context.Background(), distinct(i))
		}()
	}
	eventually(t, "a build to start", 10*time.Second, func() bool { return lines(filepath.Join(dir, "starts.log")) >= 1 })
	done := make(chan struct{})
	go func() { _ = e.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return")
	}
	wg.Wait() // the callers were released by Close
	eventually(t, "the goroutines to drain", 5*time.Second, func() bool { return runtime.NumGoroutine() <= baseline+3 })
	if e.BuildsInFlight() != 0 {
		t.Fatalf("%d builds are still registered after Close", e.BuildsInFlight())
	}
	if _, err := e.Build(context.Background(), distinct(99)); err == nil {
		t.Fatal("a closed engine accepted a build")
	}
}

// Finding: a build that times out must not leave the compiler or linker behind.
func TestM44TimeoutKillsTheWholeProcessGroup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	bin, dir := fakeGo(t, "sleep")
	e := newEngine(t, func(c *code.Config) { c.GoBin = bin; c.BuildTimeout = 500 * time.Millisecond })
	_, err := e.Build(context.Background(), distinct(1))
	wantClass(t, err, code.ClassTimeout)
	raw, rerr := os.ReadFile(filepath.Join(dir, "child.pid"))
	if rerr != nil {
		t.Fatalf("the fake build never started its child: %v", rerr)
	}
	var pid int
	if _, err := fmt.Sscan(string(raw), &pid); err != nil || pid <= 1 {
		t.Fatalf("child.pid = %q", raw)
	}
	eventually(t, "the child process to die", 5*time.Second, func() bool { return processGone(pid) })
}

func processGone(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	// "pid (name) S ..." with S = Z for a zombie that only waits to be reaped.
	i := strings.LastIndex(string(b), ") ")
	return i >= 0 && strings.HasPrefix(string(b[i+2:]), "Z")
}

func dirSize(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// Finding: MaxCacheBytes alone did not bound the disk. The modules, wazero's
// compilation cache and the Go build cache each have a cap.
func TestM44DiskCachesStayUnderTheirCaps(t *testing.T) {
	const modCap, wazeroCap, goCap = 6 << 20, 24 << 20, 8 << 20
	dir := t.TempDir()
	gc := filepath.Join(t.TempDir(), "gocache")
	e := newEngine(t, func(c *code.Config) {
		c.Dir, c.GoCache, c.Mode = dir, gc, code.ModeCompiled
		c.MaxCacheBytes, c.MaxWazeroCacheBytes, c.MaxGoCacheBytes, c.PruneEvery = modCap, wazeroCap, goCap, 1
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for i := 0; i < 3; i++ {
		m, err := e.Build(ctx, fmt.Sprintf("%s\n// distinct %d\n", sumSource, i))
		if err != nil {
			t.Fatal(err)
		}
		if got := dirSize(t, gc); got > goCap {
			t.Errorf("build %d: the Go cache holds %d bytes, cap %d", i, got, goCap)
		}
		if got := dirSize(t, filepath.Join(dir, "modules")); got > modCap {
			t.Errorf("build %d: modules hold %d bytes, cap %d", i, got, modCap)
		}
		if err := e.WaitCompiled(ctx, m, code.Caps{}); err != nil {
			t.Fatal(err)
		}
		if got := dirSize(t, filepath.Join(dir, "wazero")); got > wazeroCap {
			t.Errorf("build %d: the wazero cache holds %d bytes, cap %d", i, got, wazeroCap)
		}
	}
	mods, _ := filepath.Glob(filepath.Join(dir, "modules", "*.wasm"))
	if len(mods) != 1 {
		t.Errorf("%d modules kept under a %d byte cap", len(mods), modCap)
	}
}

// Finding: concurrent loads left more than MaxLoaded modules loaded for good.
func TestM44LoadedModulesStayUnderTheCap(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.MaxLoaded = 3 })
	var mods []*code.Module
	for i := 0; i < 10; i++ {
		mods = append(mods, build(t, e, fmt.Sprintf("%s\n// load %d\n", sumSource, i)))
	}
	var wg sync.WaitGroup
	for _, m := range mods {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.Prepare(context.Background(), m, code.Caps{}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := e.LoadedCount(); got > 3 {
		t.Fatalf("%d modules loaded, cap 3", got)
	}
	// The newest are still usable: an evicted module loads again.
	for _, m := range mods {
		if _, err := run(t, e, m, `{"numbers":[1]}`, code.Host{}, 20*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.LoadedCount(); got > 3 {
		t.Fatalf("%d modules loaded after runs, cap 3", got)
	}
}

// Finding: a nested run skips admission, so one parent could start any number
// of live children. The instances under one root run are capped.
func TestM44ChildrenUnderOneRootAreCapped(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.MaxRuns = 1; c.MaxNesting = 3 })
	slow := build(t, e, `package main

import (
	"time"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{}) (int, error) {
	time.Sleep(700 * time.Millisecond)
	return 1, nil
}
`)
	parent := build(t, e, `package main

import (
	"encoding/json"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{}) (json.RawMessage, error) {
	return ctx.Call("child", "go", nil)
}
`)
	var ok, refused atomic.Int32
	host := code.Host{Logic: func(ctx context.Context, req []byte) ([]byte, error) {
		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := e.Run(ctx, slow, []byte(`{}`), code.Host{})
				switch {
				case err == nil:
					ok.Add(1)
				case code.ClassOf(err) == code.ClassHost:
					refused.Add(1)
				default:
					t.Errorf("child: %v", err)
				}
			}()
		}
		wg.Wait()
		return []byte(`1`), nil
	}}
	if _, err := run(t, e, parent, `{}`, host, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	// The root is one live instance, so two of the six children fit under 3.
	if ok.Load() != 2 || refused.Load() != 4 {
		t.Fatalf("%d children ran and %d were refused, want 2 and 4", ok.Load(), refused.Load())
	}
}

// Finding: the Go cache was trimmed only after a successful build, so failing
// builds grew it without bound.
func TestM44FailingBuildsStillTrimTheGoCache(t *testing.T) {
	const goCap = 8 << 20
	gc := filepath.Join(t.TempDir(), "gocache")
	e := newEngine(t, func(c *code.Config) { c.GoCache, c.MaxGoCacheBytes, c.PruneEvery = gc, goCap, 1 })
	for i := 0; i < 3; i++ {
		_, err := e.Build(context.Background(), fmt.Sprintf("package main\n\n// no Run %d\n", i))
		wantClass(t, err, code.ClassBuild)
		if got := dirSize(t, gc); got > goCap {
			t.Fatalf("failed build %d: the Go cache holds %d bytes, cap %d", i, got, goCap)
		}
	}
}
