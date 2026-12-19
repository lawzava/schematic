package code_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/runtime/code"
)

// M12 and prod runs: a run error goes into the run record, which the runs API
// serves for draft and prod. A built module that is gone from the disk when
// the run loads it (pruned, or the data directory changed underneath) fails
// the run as a fault of the server, and the error names no path of this
// machine; the path goes to the log only.
func TestM12LoadErrorNamesNoHostPath(t *testing.T) {
	var dir string
	e := newEngine(t, func(c *code.Config) { dir = c.Dir })
	m := build(t, e, sumSource)
	if err := os.Remove(m.Path); err != nil {
		t.Fatal(err)
	}
	_, err := run(t, e, m, `{"numbers":[1]}`, code.Host{}, 20*time.Second)
	if err == nil {
		t.Fatal("a run of a missing module succeeded")
	}
	if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), ".wasm") || strings.Contains(err.Error(), "/") {
		t.Fatalf("the error names a host path: %v", err)
	}
	wantClass(t, err, code.ClassUnavailable)
}
