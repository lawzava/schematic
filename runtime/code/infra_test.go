package code_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/runtime/code"
)

// noHostPath fails when a message names a path of this machine or a build
// directory.
func noHostPath(t *testing.T, msg string, paths ...string) {
	t.Helper()
	for _, p := range append(paths, os.TempDir(), "/home", "/tmp", "/var", "build-", "probe-") {
		if p != "" && strings.Contains(msg, p) {
			t.Fatalf("message %q names %q", msg, p)
		}
	}
}

// Review of #126 (F3): a toolchain that never answers its probe bounds the
// build: the probe has its own timeout, the caller's context ends the wait,
// and Close kills the probe and returns. The timeout is a temporary failure
// with a safe message.
func TestM44StalledToolchainIsBounded(t *testing.T) {
	bin, dir := fakeGo(t, "stallprobe")
	newStalled := func(probe time.Duration) *code.Engine {
		e, err := code.New(code.Config{Dir: t.TempDir(), GoCache: goCache, GoBin: bin, ProbeTimeout: probe})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = e.Close() })
		return e
	}

	e := newStalled(300 * time.Millisecond)
	start := time.Now()
	_, err := e.Build(context.Background(), sumSource)
	if time.Since(start) > 10*time.Second {
		t.Fatalf("the build waited %v for a stalled toolchain", time.Since(start))
	}
	wantClass(t, err, code.ClassTimeout)
	if !code.Temporary(err) {
		t.Fatalf("a probe timeout is not temporary: %v", err)
	}
	noHostPath(t, err.Error(), bin, dir)

	e = newStalled(time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := e.Build(ctx, sumSource); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("with a cancelled context: %v after %v", err, time.Since(start))
	}

	e = newStalled(time.Hour)
	built := make(chan error, 1)
	go func() { _, err := e.Build(context.Background(), sumSource); built <- err }()
	time.Sleep(200 * time.Millisecond)
	closed := make(chan struct{})
	go func() { _ = e.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return while the probe stalled")
	}
	select {
	case err := <-built:
		if err == nil || code.Temporary(err) {
			t.Fatalf("a build ended by Close = %v, want a final error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the build did not return after Close")
	}
}

// Review of #126 (F1, second round): when the go command cannot be started
// after a probe succeeded (removed, or no longer executable), the build is a
// temporary failure of the server with a safe message, never an error in the
// source; once the command is back the same source builds.
func TestM44CompilerThatCannotStartIsTemporary(t *testing.T) {
	bin, dir := fakeGo(t, "ok")
	e := newEngine(t, func(c *code.Config) { c.GoBin = bin })
	if _, err := e.Build(context.Background(), distinct(1)); err != nil {
		t.Fatalf("the first build (and probe): %v", err)
	}
	if err := os.Chmod(bin, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := e.Build(context.Background(), distinct(2))
	wantClass(t, err, code.ClassUnavailable)
	if !code.Temporary(err) || err.Error() != "the Go toolchain does not run" {
		t.Fatalf("a compiler that cannot start = %v", err)
	}
	noHostPath(t, err.Error(), bin, dir)
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Build(context.Background(), distinct(2)); err != nil {
		t.Fatalf("after the go command came back: %v", err)
	}
}

// Review of #126 (F2): a failure of the server's own files (the work
// directory, the module cache, a module that went missing) is a temporary
// failure whose message names no path of this machine.
func TestM44InfrastructureErrorsNameNoHostPath(t *testing.T) {
	cases := []struct{ name, block string }{{"work directory", "work"}, {"module cache", "modules"}}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			e := newEngine(t, func(cfg *code.Config) {
				cfg.Dir = dir
				if c.block == "work" {
					// This failure follows the probe but precedes compilation.
					// A real go env can leave telemetry writing to the temporary
					// home while the test removes it.
					cfg.GoBin, _ = fakeGo(t, "ok")
				}
			})
			p := filepath.Join(dir, c.block)
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("not a directory"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := e.Build(context.Background(), sumSource+"\n// "+c.name+distinct(i))
			wantClass(t, err, code.ClassUnavailable)
			if !code.Temporary(err) {
				t.Fatalf("not temporary: %v", err)
			}
			noHostPath(t, err.Error(), dir)
		})
	}
	t.Run("missing module", func(t *testing.T) {
		dir := t.TempDir()
		e := newEngine(t, func(cfg *code.Config) { cfg.Dir = dir })
		m := build(t, e, sumSource)
		if err := os.Remove(m.Path); err != nil {
			t.Fatal(err)
		}
		err := e.Prepare(context.Background(), m, code.Caps{})
		wantClass(t, err, code.ClassUnavailable)
		noHostPath(t, err.Error(), dir)
	})
	t.Run("closed engine", func(t *testing.T) {
		e := newEngine(t, nil)
		_ = e.Close()
		_, err := e.Build(context.Background(), sumSource)
		if !errors.Is(err, code.ErrClosed) || code.Temporary(err) {
			t.Fatalf("after Close: %v", err)
		}
	})
}

// Review of #126 (F5): a compiler that is killed, by a signal or by the
// kernel for memory, did not judge the source. It is the server's failure,
// temporary, even when it wrote output first; the same source builds once the
// toolchain behaves again, without a model edit.
func TestM44KilledCompilerIsTemporary(t *testing.T) {
	for i, mode := range []string{"killed", "oom"} {
		t.Run(mode, func(t *testing.T) {
			bin, dir := fakeGo(t, mode)
			e := newEngine(t, func(c *code.Config) { c.GoBin = bin })
			src := distinct(40 + i)
			_, err := e.Build(context.Background(), src)
			wantClass(t, err, code.ClassUnavailable)
			if !code.Temporary(err) || err.Error() != "the build was stopped before it finished" {
				t.Fatalf("a killed compiler = %v", err)
			}
			noHostPath(t, err.Error(), bin, dir)
			if err := os.WriteFile(filepath.Join(dir, "mode"), []byte("ok"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Build(context.Background(), src); err != nil {
				t.Fatalf("after the toolchain behaves again: %v", err)
			}
		})
	}
}
