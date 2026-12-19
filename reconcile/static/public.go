package static

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/lawzava/schematic/reconcile"
)

// hostPath replaces a host path that an error names in the text users see.
const hostPath = "(server path)"

// publicError is an adapter error as users see it: the same error, with every
// host path it names removed. Unwrap still reaches the cause.
type publicError struct {
	msg string
	err error
}

func (e *publicError) Error() string { return e.msg }
func (e *publicError) Unwrap() error { return e.err }

// public logs err with its host paths to the server log and returns it without
// them, for the plan status and promote results. key names the site, when the
// error is one site's. A ResourceErrors value is already public.
func (a *Adapter) public(op, env, key string, err error) error {
	if err == nil {
		return nil
	}
	var re reconcile.ResourceErrors
	if errors.As(err, &re) {
		return err
	}
	var pe *publicError
	if errors.As(err, &pe) {
		return err
	}
	a.opts.Logger.Warn("static: "+op+" failed", "env", env, "key", key, "err", err)
	return &publicError{msg: a.scrub(err), err: err}
}

// scrub is err's text without host paths: the paths of file and link errors in
// its chain, and the adapter's own directories.
func (a *Adapter) scrub(err error) string {
	msg := err.Error()
	var paths []string
	var walk func(error)
	walk = func(err error) {
		switch e := err.(type) {
		case nil:
			return
		case *fs.PathError:
			msg = strings.ReplaceAll(msg, e.Op+" "+e.Path+": ", e.Op+": ")
			paths = append(paths, e.Path)
		case *os.LinkError:
			msg = strings.ReplaceAll(msg, e.Op+" "+e.Old+" "+e.New+": ", e.Op+": ")
			paths = append(paths, e.Old, e.New)
		}
		switch u := err.(type) {
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		case interface{ Unwrap() []error }:
			for _, e := range u.Unwrap() {
				walk(e)
			}
		}
	}
	walk(err)
	paths = append(paths, a.opts.RootDir, a.opts.ArtifactsDir)
	// Longer paths first, so a directory never leaves a file name behind.
	slices.SortFunc(paths, func(x, y string) int { return cmp.Compare(len(y), len(x)) })
	for _, p := range paths {
		if p != "" && p != "." && p != string(os.PathSeparator) {
			msg = strings.ReplaceAll(msg, p, hostPath)
		}
	}
	return msg
}
