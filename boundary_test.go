// Package schematic_test holds the import-boundary test of
// docs/prototype-plan.md section 4: `compile` and `reconcile` never import
// `llm`, and `reconcile` never imports `model`, directly or through another
// package.
package schematic_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/lawzava/schematic"

// rule says that packages under From (the package and its subpackages) must
// not depend on anything under Forbidden.
type rule struct {
	From      string
	Forbidden string
}

var rules = []rule{
	{"compile", "llm"},
	{"compile", "reconcile"},
	// model includes the SQLite store, so even a type-only import brings I/O.
	{"compile", "model"},
	{"reconcile", "llm"},
	{"reconcile", "model"},
	// runtime serves compiled resources only (M2.3).
	{"runtime", "llm"},
	{"runtime", "model"},
}

// goList runs `go list` and returns its stdout.
func goList(args ...string) (string, error) {
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("go list %s: %w\n%s", strings.Join(args, " "), err, errb.String())
	}
	return out.String(), nil
}

// packagesUnder returns the import paths of rel and its subpackages, or none
// when that directory does not exist yet.
func packagesUnder(rel string) ([]string, error) {
	// -e keeps `go list` from failing when the pattern matches nothing.
	out, err := goList("-e", "-f", "{{.ImportPath}}", module+"/"+rel+"/...")
	if err != nil {
		return nil, err
	}
	var pkgs []string
	for _, p := range strings.Fields(out) {
		if p == module+"/"+rel || strings.HasPrefix(p, module+"/"+rel+"/") {
			pkgs = append(pkgs, p)
		}
	}
	return pkgs, nil
}

// deps returns the transitive imports of a package.
func deps(pkg string) ([]string, error) {
	out, err := goList("-deps", "-json=ImportPath", pkg)
	if err != nil {
		return nil, err
	}
	var all []string
	dec := json.NewDecoder(strings.NewReader(out))
	for {
		var p struct{ ImportPath string }
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		all = append(all, p.ImportPath)
	}
	return all, nil
}

func under(path, rel string) bool {
	root := module + "/" + rel
	return path == root || strings.HasPrefix(path, root+"/")
}

// violations returns one message per broken rule. Rules whose From packages
// do not exist yet are skipped.
func violations(rs []rule) ([]string, error) {
	var out []string
	for _, r := range rs {
		pkgs, err := packagesUnder(r.From)
		if err != nil {
			return nil, err
		}
		for _, pkg := range pkgs {
			ds, err := deps(pkg)
			if err != nil {
				return nil, err
			}
			for _, d := range ds {
				if under(d, r.Forbidden) {
					out = append(out, fmt.Sprintf("%s must not import %s (reaches %s)", pkg, r.Forbidden, d))
				}
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func TestImportBoundaries(t *testing.T) {
	got, err := violations(rules)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range got {
		t.Error(v)
	}
}

// The real rules cover packages that do not exist yet, so prove the checker
// itself on packages that do exist.
func TestBoundaryCheckerWorks(t *testing.T) {
	t.Run("detects a direct import", func(t *testing.T) {
		// api imports feedback.
		got, err := violations([]rule{{"api", "feedback"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 0 || !strings.Contains(got[0], "api must not import feedback") {
			t.Fatalf("violations = %v", got)
		}
	})
	t.Run("detects a transitive import", func(t *testing.T) {
		// ui/hook imports ui/scene, which imports ui/camera.
		got, err := violations([]rule{{"ui/hook", "ui/camera"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 0 || !strings.Contains(got[0], "reaches "+module+"/ui/camera") {
			t.Fatalf("violations = %v", got)
		}
	})
	t.Run("allows clean packages", func(t *testing.T) {
		got, err := violations([]rule{{"feedback", "api"}})
		if err != nil || len(got) != 0 {
			t.Fatalf("violations = %v, err = %v", got, err)
		}
	})
	t.Run("skips packages that do not exist", func(t *testing.T) {
		got, err := violations([]rule{{"no/such/package", "api"}})
		if err != nil || len(got) != 0 {
			t.Fatalf("violations = %v, err = %v", got, err)
		}
	})
	t.Run("matches subpackages", func(t *testing.T) {
		pkgs, err := packagesUnder("ui")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(pkgs, module+"/ui/camera") || !slices.Contains(pkgs, module+"/ui") {
			t.Fatalf("packagesUnder(ui) = %v", pkgs)
		}
	})
}
