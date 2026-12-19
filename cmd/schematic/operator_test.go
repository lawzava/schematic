package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestOperatorNoLoginCommand(t *testing.T) {
	err := run(context.Background(), []string{"login", "--help"}, env(nil))
	if err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("login: %v", err)
	}
}

func TestOperatorEnv(t *testing.T) {
	for _, tc := range []struct {
		env        []string
		configured bool
		model      string
		limit      float64
	}{
		{[]string{"OPENAI_API_KEY=unused"}, false, "gpt-5.4-mini", 100},
		{[]string{"SCHEMATIC_OPENAI_API_KEY=fixture-operator", "SCHEMATIC_OPENAI_MODEL=gpt-test", "SCHEMATIC_OPENAI_DAILY_CALLS=7"}, true, "gpt-test", 7},
		{[]string{"SCHEMATIC_OPENAI_API_KEY=fixture-operator", "SCHEMATIC_OPENAI_DAILY_CALLS=0"}, true, "gpt-5.4-mini", 0},
		{[]string{"SCHEMATIC_OPENAI_API_KEY=fixture-operator", "SCHEMATIC_OPENAI_DAILY_CALLS=invalid"}, true, "gpt-5.4-mini", 0},
	} {
		cfg := config{DataDir: filepath.Join(t.TempDir(), "data")}
		opts := defaultRunOptions()
		opts.environ = func() []string { return tc.env }
		a, err := newApp(context.Background(), cfg, "test", nil, opts)
		if err != nil {
			t.Fatal(err)
		}
		var s map[string]any
		code := getJSON(t, a.handler, "/api/llm/settings", &s)
		a.close()
		if code != 200 || len(s) != 4 || s["configured"] != tc.configured || s["model"] != tc.model || s["limit"] != tc.limit || s["remaining"] != tc.limit {
			t.Fatalf("status: %d %v", code, s)
		}
	}
}
