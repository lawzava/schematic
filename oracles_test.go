package schematic_test

import (
	"bufio"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// oracleIDs reads the oracle IDs (M1, M2, ...) from the table in section 13
// of docs/block-catalog-and-model.md, in table order.
func oracleIDs(t *testing.T) []int {
	t.Helper()
	f, err := os.Open(filepath.Join("docs", "block-catalog-and-model.md"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	row := regexp.MustCompile(`^\|\s*M([0-9]+)\s*\|`)
	var ids []int
	in := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "## ") {
			in = strings.HasPrefix(line, "## 13.")
			continue
		}
		if m := row.FindStringSubmatch(line); in && m != nil {
			n, _ := strconv.Atoi(m[1])
			ids = append(ids, n)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(ids) == 0 {
		t.Fatal("section 13 of docs/block-catalog-and-model.md lists no oracles")
	}
	return ids
}

// moduleTests returns the names of the top-level Test functions in the
// module's test files that `go test ./...` builds on this platform. It skips
// what the go tool skips (testdata, directories starting with . or _) and
// nested modules.
func moduleTests(t *testing.T) []string {
	t.Helper()
	var names []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == "." {
				return nil
			}
			base := d.Name()
			if base == "testdata" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if ok, err := build.Default.MatchFile(filepath.Dir(path), d.Name()); err != nil || !ok {
			return err
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				names = append(names, fn.Name.Name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	return names
}

// TestOracleSuiteCoversEveryOracle checks that every oracle in section 13 of
// docs/block-catalog-and-model.md has at least one test named
// TestM<N><Upper...> somewhere in the module (M5.8), so a new oracle row
// without a test fails CI. Task-named tests such as TestM44... (task M4.4) do
// not count for M4: the character after the number must be an upper-case
// letter.
func TestOracleSuiteCoversEveryOracle(t *testing.T) {
	tests := moduleTests(t)
	for _, id := range oracleIDs(t) {
		re := regexp.MustCompile(`^TestM` + strconv.Itoa(id) + `[A-Z]`)
		n := 0
		for _, name := range tests {
			if re.MatchString(name) {
				n++
			}
		}
		if n == 0 {
			t.Errorf("oracle M%d has no test named TestM%d<Upper...>", id, id)
		}
	}
}

// TestOracleSuiteRunsInCI checks that CI runs the oracle tests by name, and
// that its -run pattern selects every oracle's tests and no task-named tests.
func TestOracleSuiteRunsInCI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`go test -run '([^']+)' \./\.\.\.`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("ci.yml has no step `go test -run '<oracle pattern>' ./...`")
	}
	re, err := regexp.Compile(string(m[1]))
	if err != nil {
		t.Fatalf("the CI oracle pattern %q does not compile: %v", m[1], err)
	}
	ids := oracleIDs(t)
	for _, id := range ids {
		if name := "TestM" + strconv.Itoa(id) + "Oracle"; !re.MatchString(name) {
			t.Errorf("the CI oracle pattern %q does not select %s", m[1], name)
		}
	}
	for _, name := range []string{"TestM44DockerfileParses", "TestM1_6Reconnect", "TestM58Docs", "TestMCPTools", "TestM0Oracle", "TestM" + strconv.Itoa(ids[len(ids)-1]+1) + "Oracle"} {
		if re.MatchString(name) {
			t.Errorf("the CI oracle pattern %q selects %s, which is not an oracle test", m[1], name)
		}
	}
}
