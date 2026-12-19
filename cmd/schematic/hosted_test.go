package main

import (
	"strings"
	"testing"
)

func hostedEnv(dir string) map[string]string {
	return map[string]string{
		"SCHEMATIC_EDITOR_ORIGIN": "https://editor.test",
		"SCHEMATIC_HOSTED":        "yes", "SCHEMATIC_PROJECT_NAME": "Studio",
		"SCHEMATIC_DATA": dir, "SCHEMATIC_ADDR": "127.0.0.1:8100",
		"SCHEMATIC_APPS_ADDR": "[::1]:8101", "SCHEMATIC_PROD_ADDR": "127.0.0.1:8102",
		"SCHEMATIC_APPS_URL": "https://preview.test/", "SCHEMATIC_PROD_URL": "https://live.test",
	}
}

func TestHostedGuard(t *testing.T) {
	vars := hostedEnv(t.TempDir())
	for key, val := range vars {
		if key == "SCHEMATIC_HOSTED" {
			continue
		}
		delete(vars, key)
		if _, err := parseConfig(nil, env(vars)); err == nil {
			t.Errorf("accepted missing %s", key)
		}
		vars[key] = val
	}
	for _, arg := range []string{
		"-data=./data", "-data=/", "-data=", "-fake-llm", "-project-name=",
		"-addr=:8100", "-apps-addr=example.test:8101", "-prod-addr=0.0.0.0:8102",
		"-addr=127.0.0.1:08101", "-prod-addr=127.0.0.1:0",
		"-apps-url=http://preview.test", "-prod-url=http://live.test",
		"-prod-url=https://PREVIEW.test:0443/", "-apps-url=https://preview.test:0",
		"-prod-url=https://live.test:65536", "-prod-url=https://live.test:12:34",
		"-prod-url=https://preview。test", "-apps-url=https://bad_host.test",
		"-apps-url=https://a..test", "-prod-url=https://::1",
	} {
		if _, err := parseConfig([]string{arg}, env(vars)); err == nil {
			t.Errorf("accepted %s", arg)
		}
	}
	for _, args := range [][]string{nil, {"-hosted", "-prod-url=https://preview.test:8443"}, {"-hosted=false", "-fake-llm"}} {
		if _, err := parseConfig(args, env(vars)); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestProjectName(t *testing.T) {
	for _, bad := range []string{"", "  ", "a\n", "a\x00b", "a\u200b", "\xff", strings.Repeat("界", 81)} {
		if _, err := parseConfig([]string{"-project-name", bad}, env(nil)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := parseConfig([]string{"-project-name", strings.Repeat("界", 80)}, env(nil)); err != nil {
		t.Fatal(err)
	}
}

func TestHostedProjectRestart(t *testing.T) {
	dir := t.TempDir()
	vars := hostedEnv(dir)
	var first string
	for _, tc := range []struct {
		args   []string
		reject bool
	}{
		{nil, false},
		{[]string{"-project-name=Other"}, true},
		{[]string{"-hosted=false", "-project-name=Other"}, false},
		{nil, false},
	} {
		cfg, err := parseConfig(tc.args, env(vars))
		if err != nil {
			t.Fatal(err)
		}
		// Exercise the real store and API without opening network listeners.
		cfg.AppsAddr, cfg.ProdAddr = "", ""
		a, err := newApp(t.Context(), cfg, "test", nil, defaultRunOptions())
		if err != nil {
			if tc.reject && strings.Contains(err.Error(), "-project-name") {
				continue
			}
			t.Fatal(err)
		}
		var p struct{ ID, Name string }
		code := getJSON(t, a.handler, "/api/project", &p)
		a.close()
		if tc.reject || code != 200 || p.Name != "Studio" || p.ID == "" || first != "" && first != p.ID {
			t.Fatalf("%v: got %d %+v, first ID %q", tc.args, code, p, first)
		}
		first = p.ID
	}
}
