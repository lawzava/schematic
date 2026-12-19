package code

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

// Error classes. They go into run records next to the message, so a reader can
// tell a build problem from a bug in the node from a limit the platform set.
const (
	// ClassBuild: the source does not compile.
	ClassBuild = "build"
	// ClassUnavailable: no Go toolchain or no code engine.
	ClassUnavailable = "unavailable"
	// ClassTimeout: the build or the run took longer than its deadline.
	ClassTimeout = "timeout"
	// ClassMemory: the guest hit the memory limit.
	ClassMemory = "memory"
	// ClassOutput: the result is larger than the cap.
	ClassOutput = "output"
	// ClassInput: the input is larger than the cap.
	ClassInput = "input"
	// ClassPanic: the guest panicked or crashed.
	ClassPanic = "panic"
	// ClassCode: Run returned an error, or produced no result.
	ClassCode = "code"
	// ClassHost: the node uses a host function its logic block has no edge for,
	// or a host call limit was reached.
	ClassHost = "host"
)

// BuildError is a failed build. Msg names lines of the user's file (node.go)
// and never a path of this machine.
type BuildError struct {
	Class       string
	Msg         string
	Diagnostics []Diagnostic
}

func (e *BuildError) Error() string { return e.Msg }

// ErrClosed is the build error of an engine that was closed. It is final:
// retrying cannot help.
var ErrClosed error = &BuildError{Class: ClassUnavailable, Msg: "the code engine is closed"}

// Temporary reports whether a build or load failed for a reason of the server
// (a full build queue, a toolchain that did not answer, a file it could not
// write, a timeout) rather than of the source, so the same source may build
// later. A closed engine is final.
func Temporary(err error) bool {
	if err == nil || errors.Is(err, ErrClosed) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	switch ClassOf(err) {
	case ClassUnavailable, ClassTimeout:
		return true
	}
	return false
}

// internalError is the build error that stands for a failure of this server's
// own files or processes. The original error, which names host paths, goes to
// the log only.
func internalError(log *slog.Logger, msg string, err error) error {
	if errors.Is(err, ErrClosed) {
		return ErrClosed
	}
	var be *BuildError
	if errors.As(err, &be) {
		return be
	}
	if log != nil {
		log.Warn("code: "+msg, "err", err)
	}
	return &BuildError{Class: ClassUnavailable, Msg: msg}
}

// RunError is a failed run.
type RunError struct {
	Class string
	Msg   string
	// Err is the cause when there is one, for example the context error of a
	// timeout.
	Err error
}

func (e *RunError) Error() string { return e.Msg }
func (e *RunError) Unwrap() error { return e.Err }

func runErrorf(class string, cause error, format string, args ...any) *RunError {
	return &RunError{Class: class, Msg: fmt.Sprintf(format, args...), Err: cause}
}

// ClassOf returns the class of a build or run error, or "".
func ClassOf(err error) string {
	var be *BuildError
	var re *RunError
	switch {
	case errors.As(err, &be):
		return be.Class
	case errors.As(err, &re):
		return re.Class
	}
	return ""
}
