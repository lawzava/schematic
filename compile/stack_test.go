package compile_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	compiler "github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/compile/stacktest"
)

// M5 (docs/block-catalog-and-model.md section 6.4): the compiler output is a
// function of the model and the pinned stack.

func TestM5StackRegistry(t *testing.T) {
	if !compiler.IsSupported(compiler.StackVersion) {
		t.Fatalf("current stack %q is not supported", compiler.StackVersion)
	}
	if got := compiler.Current(); got.Version != compiler.StackVersion {
		t.Fatalf("Current = %+v", got)
	}
	if compiler.IsSupported(stacktest.Old) {
		t.Fatal("the test-only older stack is supported without registration")
	}
	m := story()
	_, problems := compiler.Compile(m, compiler.Stack{Version: stacktest.Old}, environment("draft"))
	if len(problems) != 1 || !strings.Contains(problems[0].Message, `"`+stacktest.Old+`"`) || !strings.Contains(problems[0].Message, compiler.StackVersion) {
		t.Fatalf("an unknown stack must fail with a clear error that names it and the supported ones: %+v", problems)
	}
	old := stacktest.Register(t)
	if !compiler.IsSupported(old.Version) || !compiler.IsSupported(compiler.StackVersion) {
		t.Fatal("registered stack is not supported, or the current one vanished")
	}
	if got := compiler.Supported(); len(got) != 2 {
		t.Fatalf("Supported = %v", got)
	}
}

// RegisterForTest works under go test (testing.Testing is true there) and
// refuses a version that would replace or duplicate a definition. Outside a
// test binary it panics; that branch cannot run here.
func TestM5RegisterForTestRules(t *testing.T) {
	if !testing.Testing() {
		t.Fatal("not a test binary")
	}
	def := compiler.StackDef{Version: "mvp2-vx", DraftPathPrefix: "/x", ProdPathPrefix: "/y"}
	compiler.RegisterForTest(t, def)
	if !compiler.IsSupported("mvp2-vx") {
		t.Fatal("registration did not take effect")
	}
	for name, d := range map[string]compiler.StackDef{
		"current":   {Version: compiler.StackVersion},
		"empty":     {},
		"duplicate": def,
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			compiler.RegisterForTest(t, d)
		}()
	}
}

func TestM5StackRegistrationEndsWithTheTest(t *testing.T) {
	t.Run("register", func(t *testing.T) { stacktest.Register(t) })
	if compiler.IsSupported(stacktest.Old) {
		t.Fatal("the test-only stack outlived its test")
	}
}

// The older stack differs from the current one in one resource detail: the
// route prefix its default settings give, so every route resource differs.
// Everything else is the same.
func TestM5StacksDifferInOneDetail(t *testing.T) {
	old := stacktest.Register(t)
	m := story()
	cur := mustCompile(t, m, compiler.Current(), "draft")
	prev := mustCompile(t, m, old, "draft")
	if cur.StackVersion != compiler.StackVersion || prev.StackVersion != old.Version {
		t.Fatalf("stack versions: %q %q", cur.StackVersion, prev.StackVersion)
	}
	if len(cur.Resources) != len(prev.Resources) {
		t.Fatal("resource sets differ")
	}
	diff := 0
	for i := range cur.Resources {
		if cur.Resources[i].Key != prev.Resources[i].Key {
			t.Fatalf("key %s vs %s", cur.Resources[i].Key, prev.Resources[i].Key)
		}
		if !bytes.Equal(cur.Resources[i].Spec, prev.Resources[i].Spec) {
			diff++
			if cur.Resources[i].Kind != "route" {
				t.Errorf("unexpected difference in %s", cur.Resources[i].Key)
			}
		}
	}
	if diff != 2 {
		t.Fatalf("%d resources differ, want the two routes", diff)
	}
	if got := string(resource(t, m, old, environment("draft"), "frontend/route").Spec); !strings.Contains(got, `"pathPrefix":"/preview/shop/"`) {
		t.Fatalf("older stack route = %s", got)
	}
	// Explicit settings still win over a stack's defaults.
	s := old
	s.Settings = compiler.Settings{DraftPathPrefix: "/d", ProdPathPrefix: "/p"}
	if got := string(resource(t, m, s, environment("draft"), "frontend/route").Spec); !strings.Contains(got, `"pathPrefix":"/d/shop/"`) {
		t.Fatalf("explicit settings lost: %s", got)
	}
}

func mustCompile(t *testing.T, m compiler.Snapshot, s compiler.Stack, env string) compiler.ResourceGraph {
	t.Helper()
	g, problems := compiler.Compile(m, s, environment(env))
	if len(problems) != 0 {
		t.Fatalf("compile: %+v", problems)
	}
	return g
}

func TestM5OlderStackGolden(t *testing.T) {
	old := stacktest.Register(t)
	for _, env := range []string{"draft", "prod"} {
		t.Run(env, func(t *testing.T) {
			b, err := json.MarshalIndent(mustCompile(t, story(), old, env), "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got := append(b, '\n')
			path := "testdata/week-one-" + env + "-" + old.Version + ".golden.json"
			if *update {
				if err := os.WriteFile(path, got, 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("golden mismatch %s; regenerate with go test ./compile -update", path)
			}
		})
	}
}
