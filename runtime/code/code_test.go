package code_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawzava/schematic/runtime/code"
)

// goCache is shared by every test so the first build warms the standard
// library for all of them. It sits in the user cache directory, which survives
// between test runs.
var goCache string

func TestMain(m *testing.M) {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	goCache = filepath.Join(base, "schematic-code-test", "gocache")
	os.Exit(m.Run())
}

const sumSource = `package main

import "github.com/lawzava/schematic/sdk/schematic"

type In struct {
	Numbers []float64 ` + "`json:\"numbers\"`" + `
}

type Out struct {
	Sum float64 ` + "`json:\"sum\"`" + `
}

func Run(ctx schematic.Ctx, in In) (Out, error) {
	var s float64
	for _, n := range in.Numbers {
		s += n
	}
	return Out{Sum: s}, nil
}
`

func newEngine(t *testing.T, mut func(*code.Config)) *code.Engine {
	t.Helper()
	cfg := code.Config{Dir: t.TempDir(), GoCache: goCache, Mode: code.ModeInterpreted, MemoryLimitBytes: 32 << 20}
	if mut != nil {
		mut(&cfg)
	}
	e, err := code.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func build(t *testing.T, e *code.Engine, src string) *code.Module {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	m, err := e.Build(ctx, src)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return m
}

func run(t *testing.T, e *code.Engine, m *code.Module, in string, h code.Host, timeout time.Duration) (code.Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return e.Run(ctx, m, []byte(in), h)
}

func wantClass(t *testing.T, err error, class string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want a %s error, got none", class)
	}
	if got := code.ClassOf(err); got != class {
		t.Fatalf("class = %q, want %q (%v)", got, class, err)
	}
}

func TestM44BuildsAndRunsASum(t *testing.T) {
	e := newEngine(t, nil)
	m := build(t, e, sumSource)
	res, err := run(t, e, m, `{"numbers":[1,2.5,3]}`, code.Host{}, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != `{"sum":6.5}` {
		t.Fatalf("output = %s", res.Output)
	}
	if res.Mode != "interpreter" {
		t.Fatalf("mode = %s", res.Mode)
	}
}

func TestM44RunReturnsAnError(t *testing.T) {
	e := newEngine(t, nil)
	m := build(t, e, `package main

import (
	"errors"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{ N int }) (int, error) {
	if in.N < 0 {
		return 0, errors.New("n must not be negative")
	}
	var a []int
	return a[in.N], nil
}
`)
	_, err := run(t, e, m, `{"n":-1}`, code.Host{}, 20*time.Second)
	wantClass(t, err, code.ClassCode)
	if !strings.Contains(err.Error(), "n must not be negative") {
		t.Fatalf("err = %v", err)
	}
	// An input that does not fit the type is the node's error as well.
	_, err = run(t, e, m, `{"n":"x"}`, code.Host{}, 20*time.Second)
	wantClass(t, err, code.ClassCode)
	// A panic is classified, and the stack trace never reaches the message.
	_, err = run(t, e, m, `{"n":3}`, code.Host{}, 20*time.Second)
	wantClass(t, err, code.ClassPanic)
	if !strings.Contains(err.Error(), "index out of range") || strings.Contains(err.Error(), "goroutine") || strings.Contains(err.Error(), "/") {
		t.Fatalf("panic text = %q", err)
	}
}

func TestM44BuildErrorNamesFileAndLine(t *testing.T) {
	e := newEngine(t, nil)
	src := `package main

import "github.com/lawzava/schematic/sdk/schematic"

func Run(ctx schematic.Ctx, in struct{}) (int, error) {
	return missing, nil
}
`
	_, err := e.Build(context.Background(), src)
	var be *code.BuildError
	if !errors.As(err, &be) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(be.Msg, "node.go:6:9: undefined: missing") {
		t.Fatalf("message = %q", be.Msg)
	}
	if len(be.Diagnostics) != 1 || be.Diagnostics[0].Line != 6 || be.Diagnostics[0].File != "node.go" {
		t.Fatalf("diagnostics = %+v", be.Diagnostics)
	}
	for _, leak := range []string{"/home", "/var", "/tmp", "work", "build-", os.TempDir()} {
		if strings.Contains(be.Msg, leak) {
			t.Fatalf("message leaks %q: %s", leak, be.Msg)
		}
	}
}

func TestM44BuildErrorsAreSanitized(t *testing.T) {
	e := newEngine(t, nil)
	cases := []struct{ name, src, want string }{
		{"no Run", "package main\n", "Run must be declared as func Run"},
		{"wrong Run", "package main\n\nfunc Run() {}\n", "Run must be declared as func Run"},
		{"not std", "package main\n\nimport _ \"example.com/x/y\"\n\nfunc Run(c struct{}, in int) (int, error) { return 0, nil }\n", "package example.com/x/y is not available"},
		{"syntax", "package main\n\nfunc Run(\n", "node.go:4"},
		{"empty", "  \n", "no source yet"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := e.Build(context.Background(), c.src)
			wantClass(t, err, code.ClassBuild)
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("message = %q, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), "/usr") || strings.Contains(err.Error(), "/home") || strings.Contains(err.Error(), "GOROOT/") {
				t.Fatalf("message leaks a path: %s", err)
			}
		})
	}
}

func TestM44TooLargeSourceAndInput(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.MaxSourceBytes = 100; c.MaxInputBytes = 10 })
	_, err := e.Build(context.Background(), "package main\n"+strings.Repeat("//\n", 100))
	wantClass(t, err, code.ClassBuild)
	e2 := newEngine(t, func(c *code.Config) { c.MaxInputBytes = 10 })
	m := build(t, e2, sumSource)
	_, err = run(t, e2, m, `{"numbers":[1,2,3,4,5,6]}`, code.Host{}, 20*time.Second)
	wantClass(t, err, code.ClassInput)
}

const dataSource = `package main

import (
	"encoding/json"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{ Table string }) (json.RawMessage, error) {
	return ctx.Data("list", in.Table, map[string]any{"limit": 2})
}
`

func TestM6NoEdgeMeansNoHostFunction(t *testing.T) {
	e := newEngine(t, nil)
	m := build(t, e, dataSource)

	// No edge: the node does not even start, and the host module that would
	// hold the function does not exist in the runtime.
	_, err := run(t, e, m, `{"Table":"orders"}`, code.Host{}, 20*time.Second)
	wantClass(t, err, code.ClassHost)
	if !strings.Contains(err.Error(), "no edge") {
		t.Fatalf("message = %q", err)
	}
	if e.HasHostModule(code.Caps{}) {
		t.Fatal("a runtime without edges has a host module")
	}

	// An edge to a data block only: the logic function is still absent.
	logicNode := build(t, e, `package main

import (
	"encoding/json"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{}) (json.RawMessage, error) {
	return ctx.Call("helper", "go", nil)
}
`)
	var got []byte
	dataOnly := code.Host{Data: func(ctx context.Context, req []byte) ([]byte, error) { got = req; return []byte(`{}`), nil }}
	_, err = run(t, e, logicNode, `{}`, dataOnly, 20*time.Second)
	wantClass(t, err, code.ClassHost)
	if got != nil {
		t.Fatal("the data host function ran for a logic call")
	}
	if !e.HasHostFunction(code.Caps{Data: true}, "call_data") || e.HasHostFunction(code.Caps{Data: true}, "call_logic") {
		t.Fatal("host functions do not match the caps")
	}

	// With the edge, the scoped call works, and a denial of the host comes
	// back to the node as an ordinary error.
	var seen map[string]any
	h := code.Host{Data: func(ctx context.Context, req []byte) ([]byte, error) {
		if err := json.Unmarshal(req, &seen); err != nil {
			return nil, err
		}
		if seen["table"] == "secret" {
			return nil, errors.New("data call refused (403): no access")
		}
		return []byte(`{"rows":[{"id":"1"}]}`), nil
	}}
	res, err := run(t, e, m, `{"Table":"orders"}`, h, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != `{"rows":[{"id":"1"}]}` || res.HostCalls != 1 {
		t.Fatalf("result = %s, calls = %d", res.Output, res.HostCalls)
	}
	if seen["action"] != "list" || seen["table"] != "orders" || seen["input"].(map[string]any)["limit"] != float64(2) {
		t.Fatalf("host saw %v", seen)
	}
	_, err = run(t, e, m, `{"Table":"secret"}`, h, 20*time.Second)
	wantClass(t, err, code.ClassCode)
	if !strings.Contains(err.Error(), "refused (403)") {
		t.Fatalf("err = %v", err)
	}
}

func TestM44HostCallLimit(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.MaxHostCalls = 3 })
	m := build(t, e, `package main

import "github.com/lawzava/schematic/sdk/schematic"

func Run(ctx schematic.Ctx, in struct{}) (int, error) {
	n := 0
	for {
		if _, err := ctx.Data("list", "t", nil); err != nil {
			return n, err
		}
		n++
	}
}
`)
	h := code.Host{Data: func(context.Context, []byte) ([]byte, error) { return []byte(`1`), nil }}
	_, err := run(t, e, m, `{}`, h, 20*time.Second)
	wantClass(t, err, code.ClassCode)
	if !strings.Contains(err.Error(), "3 host calls") {
		t.Fatalf("err = %v", err)
	}
}

func TestM44GuestCannotReachFilesEnvOrNetwork(t *testing.T) {
	e := newEngine(t, nil)
	m := build(t, e, `package main

import (
	"net"
	"os"
	"time"

	"github.com/lawzava/schematic/sdk/schematic"
)

type Out struct {
	ReadPasswd string
	OpenDot    string
	Env        []string
	Args       int
	Dial       string
	Create     string
	Year       int
}

func errText(err error) string {
	if err == nil {
		return "ok"
	}
	return "denied"
}

func Run(ctx schematic.Ctx, in struct{}) (Out, error) {
	var o Out
	_, err := os.ReadFile("/etc/passwd")
	o.ReadPasswd = errText(err)
	_, err = os.ReadDir(".")
	o.OpenDot = errText(err)
	o.Env = os.Environ()
	o.Args = len(os.Args)
	c, err := net.DialTimeout("tcp", "192.0.2.1:80", time.Second)
	if c != nil {
		c.Close()
	}
	o.Dial = errText(err)
	f, err := os.Create("/tmp/x")
	if f != nil {
		f.Close()
	}
	o.Create = errText(err)
	o.Year = time.Now().Year()
	return o, nil
}
`)
	res, err := run(t, e, m, `{}`, code.Host{}, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		ReadPasswd, OpenDot, Dial, Create string
		Env                               []string
		Args, Year                        int
	}
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if out.ReadPasswd != "denied" || out.OpenDot != "denied" || out.Dial != "denied" || out.Create != "denied" {
		t.Fatalf("guest reached the host: %+v", out)
	}
	if len(out.Env) != 0 {
		t.Fatalf("guest sees an environment: %v", out.Env)
	}
	if out.Args > 1 {
		t.Fatalf("guest sees %d arguments", out.Args)
	}
	if out.Year < 2026 {
		t.Fatalf("year = %d", out.Year)
	}
}

const loopSource = `package main

import "github.com/lawzava/schematic/sdk/schematic"

func Run(ctx schematic.Ctx, in struct{}) (int, error) {
	n := 0
	for {
		n++
	}
}
`

func TestM44InfiniteLoopEndsAtTheTimeout(t *testing.T) {
	for _, mode := range []code.Mode{code.ModeInterpreted, code.ModeCompiled} {
		e := newEngine(t, func(c *code.Config) { c.Mode = mode })
		m := build(t, e, loopSource)
		if mode == code.ModeCompiled {
			// Load the compiled code first so the timeout measures the loop.
			if err := e.WaitCompiled(context.Background(), m, code.Caps{}); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		_, err := run(t, e, m, `{}`, code.Host{}, 400*time.Millisecond)
		wantClass(t, err, code.ClassTimeout)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a timeout must wrap the deadline error: %v", err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("mode %d: the loop ran %v", mode, d)
		}
	}
}

func TestM44MemoryBombHitsTheLimit(t *testing.T) {
	e := newEngine(t, nil) // 32 MiB limit
	m := build(t, e, `package main

import "github.com/lawzava/schematic/sdk/schematic"

func Run(ctx schematic.Ctx, in struct{}) (int, error) {
	var keep [][]byte
	for i := 0; i < 1024; i++ {
		b := make([]byte, 1<<20)
		b[0] = byte(i)
		keep = append(keep, b)
	}
	return len(keep), nil
}
`)
	_, err := run(t, e, m, `{}`, code.Host{}, 30*time.Second)
	wantClass(t, err, code.ClassMemory)
	// The engine is fine afterwards.
	ok := build(t, e, sumSource)
	if _, err := run(t, e, ok, `{"numbers":[1]}`, code.Host{}, 20*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestM44OutputOverTheCapIsRefused(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.MaxOutputBytes = 1000 })
	m := build(t, e, `package main

import (
	"strings"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{ N int }) (string, error) {
	return strings.Repeat("x", in.N), nil
}
`)
	if _, err := run(t, e, m, `{"N":900}`, code.Host{}, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	_, err := run(t, e, m, `{"N":5000}`, code.Host{}, 20*time.Second)
	wantClass(t, err, code.ClassOutput)
	// Just over the cap, inside the envelope slack, is refused too.
	_, err = run(t, e, m, `{"N":1001}`, code.Host{}, 20*time.Second)
	wantClass(t, err, code.ClassOutput)
}

func TestM44CacheHitSkipsTheBuild(t *testing.T) {
	dir := t.TempDir()
	e1 := newEngine(t, func(c *code.Config) { c.Dir = dir })
	m1 := build(t, e1, sumSource)
	if m1.Cached || m1.BuildTime == 0 {
		t.Fatalf("first build: %+v", m1)
	}
	m2 := build(t, e1, sumSource)
	if !m2.Cached || m2.Key != m1.Key {
		t.Fatalf("second build: %+v", m2)
	}
	// A new engine on the same directory (a restart) finds the module too, and
	// a changed source does not.
	e2 := newEngine(t, func(c *code.Config) { c.Dir = dir })
	m3 := build(t, e2, sumSource)
	if !m3.Cached {
		t.Fatalf("after restart: %+v", m3)
	}
	m4 := build(t, e2, sumSource+"\n// edit\n")
	if m4.Cached || m4.Key == m1.Key {
		t.Fatalf("edited source: %+v", m4)
	}
}

func TestM44ConcurrentBuildsShareOne(t *testing.T) {
	e := newEngine(t, nil)
	src := sumSource + "\n// concurrent\n"
	var wg sync.WaitGroup
	mods := make([]*code.Module, 6)
	for i := range mods {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mods[i] = build(t, e, src)
		}()
	}
	wg.Wait()
	for _, m := range mods {
		if m != mods[0] {
			t.Fatal("concurrent builds did not share one result")
		}
	}
}

func TestM44InterpreterToCompiledSwapKeepsResults(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.Mode = code.ModeAuto })
	m := build(t, e, sumSource)
	in := `{"numbers":[0.5,1.5,2,4]}`
	first, err := run(t, e, m, in, code.Host{}, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if first.Mode != "interpreter" {
		t.Fatalf("a fresh build must start in the interpreter, got %s", first.Mode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := e.WaitCompiled(ctx, m, code.Caps{}); err != nil {
		t.Fatal(err)
	}
	second, err := run(t, e, m, in, code.Host{}, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if second.Mode != "compiled" {
		t.Fatalf("after the compile the run must use it, got %s", second.Mode)
	}
	if string(first.Output) != string(second.Output) || string(second.Output) != `{"sum":8}` {
		t.Fatalf("results differ: %s vs %s", first.Output, second.Output)
	}
}

func TestM44CompiledModeWaitsForTheCompile(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.Mode = code.ModeCompiled })
	m := build(t, e, sumSource)
	res, err := run(t, e, m, `{"numbers":[1,1]}`, code.Host{}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != "compiled" || string(res.Output) != `{"sum":2}` {
		t.Fatalf("result = %+v", res)
	}
}

func TestM44CancelledContextStopsTheRun(t *testing.T) {
	e := newEngine(t, nil)
	m := build(t, e, loopSource)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	_, err := e.Run(ctx, m, []byte(`{}`), code.Host{})
	wantClass(t, err, code.ClassTimeout)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestM44MissingToolchainIsUnavailable(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.GoBin = "/nonexistent/go" })
	_, err := e.Build(context.Background(), sumSource)
	wantClass(t, err, code.ClassUnavailable)
}

// TestM44Timings prints the numbers that docs/block-catalog-and-model.md
// section 9.1 quotes. It asserts the warm edit-to-first-run target.
func TestM44Timings(t *testing.T) {
	e := newEngine(t, func(c *code.Config) { c.Mode = code.ModeAuto })
	ctx := context.Background()
	// Warm the standard library once (not measured).
	build(t, e, sumSource)

	edit := sumSource + "\n// timing edit\n"
	t0 := time.Now()
	m, err := e.Build(ctx, edit)
	if err != nil {
		t.Fatal(err)
	}
	buildWarm := time.Since(t0)

	t1 := time.Now()
	if err := e.Prepare(ctx, m, code.Caps{}); err != nil {
		t.Fatal(err)
	}
	load := time.Since(t1)

	t2 := time.Now()
	res, err := e.Run(ctx, m, []byte(`{"numbers":[1,2,3]}`), code.Host{})
	if err != nil {
		t.Fatal(err)
	}
	firstRun := time.Since(t2)
	editToRun := buildWarm + load + firstRun

	t3 := time.Now()
	if err := e.WaitCompiled(ctx, m, code.Caps{}); err != nil {
		t.Fatal(err)
	}
	compileWait := time.Since(t3)
	var compiled time.Duration
	for i := 0; i < 5; i++ {
		t4 := time.Now()
		r, err := e.Run(ctx, m, []byte(`{"numbers":[1,2,3]}`), code.Host{})
		if err != nil || r.Mode != "compiled" {
			t.Fatalf("compiled run: %v %+v", err, r)
		}
		compiled = time.Since(t4)
	}
	t.Logf("module %d bytes; warm build %v; interpreter load %v; first run (%s) %v; edit to first run %v; time to compiled code after prepare %v; compiled run %v",
		m.Size, buildWarm.Round(time.Millisecond), load.Round(time.Millisecond), res.Mode, firstRun.Round(time.Millisecond), editToRun.Round(time.Millisecond), compileWait.Round(time.Millisecond), compiled.Round(time.Microsecond))
	// The 1 s target (block-catalog section 9.1) is a wall-clock benchmark:
	// on a loaded machine or CI runner it fails without any code change, so
	// the default suite only logs it. Set SCHEMATIC_TIMING=1 on an idle
	// machine to enforce it.
	if editToRun > time.Second && !raceEnabled && os.Getenv("SCHEMATIC_TIMING") != "" {
		t.Errorf("warm edit to first run took %v, want under 1 s", editToRun)
	}
}
