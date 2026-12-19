package main

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseConfigEditorOrigin(t *testing.T) {
	const origin = "https://editor.test"
	for _, suffix := range []string{"", "/", "//", "/path/", "/%2f"} {
		c, err := parseConfig(nil, env(map[string]string{"SCHEMATIC_EDITOR_ORIGIN": origin + suffix}))
		if suffix == "" || suffix == "/" {
			if err != nil || c.EditorURL != origin {
				t.Errorf("suffix %q: editor = %q, err = %v", suffix, c.EditorURL, err)
			}
		} else if err == nil {
			t.Errorf("accepted suffix %q", suffix)
		}
	}
}

func TestParseConfigDefaults(t *testing.T) {
	c, err := parseConfig(nil, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != "127.0.0.1:8080" || c.DataDir != "./data" || c.UIDir != "" || c.AppsAddr != "127.0.0.1:8081" || c.ProdAddr != "" {
		t.Fatalf("config = %+v", c)
	}
}

func TestParseConfigEnv(t *testing.T) {
	c, err := parseConfig(nil, env(map[string]string{"SCHEMATIC_ADDR": ":9000", "SCHEMATIC_DATA": "/data", "SCHEMATIC_UI_DIR": "/ui", "SCHEMATIC_APPS_ADDR": ":9001"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":9000" || c.DataDir != "/data" || c.UIDir != "/ui" || c.AppsAddr != ":9001" {
		t.Fatalf("config = %+v", c)
	}
}

func TestParseConfigFlagBeatsEnv(t *testing.T) {
	c, err := parseConfig([]string{"-addr", "localhost:1", "-data=/x", "-ui-dir", "/y"}, env(map[string]string{"SCHEMATIC_ADDR": ":9000", "SCHEMATIC_DATA": "/data"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != "localhost:1" || c.DataDir != "/x" || c.UIDir != "/y" {
		t.Fatalf("config = %+v", c)
	}
}

func TestParseConfigRejectsJunk(t *testing.T) {
	if _, err := parseConfig([]string{"-nope"}, env(nil)); err == nil {
		t.Fatal("unknown flag accepted")
	}
	if _, err := parseConfig([]string{"extra"}, env(nil)); err == nil || !strings.Contains(err.Error(), "unexpected") {
		t.Fatalf("positional argument: err = %v", err)
	}
}

func TestProdAddrConfig(t *testing.T) {
	for _, args := range [][]string{
		{"-apps-addr=", "-prod-addr=:8082"},
		{"-prod-addr=:8081"},
		{"-prod-addr=:8080"},
		{"-prod-addr=localhost:08080"},
		{"-prod-addr=localhost:8081"},
		{"-addr=localhost:8080", "-prod-addr=[::]:8080"},
		{"-apps-addr=localhost:8081", "-prod-addr=0.0.0.0:8081"},
		{"-apps-addr=localhost:08081", "-prod-addr=LOCALHOST:8081"},
		{"-addr=[::1]:8080", "-prod-addr=[0:0:0:0:0:0:0:1]:8080"},
		{"-prod-addr=localhost"},
		{"-prod-addr=:65536"},
	} {
		if _, err := parseConfig(args, env(nil)); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	if _, err := parseConfig([]string{"-addr=editor.test:8080", "-prod-addr=shop.test:8080"}, env(nil)); err != nil {
		t.Errorf("distinct hosts: %v", err)
	}
	for _, bad := range []string{
		"//apps.test", "ftp://apps.test", "https://", "http://:80", "https://apps.test:",
		"https://apps.test:65536", "https://user@apps.test", "https://apps.test/sub",
		"https://apps.test?", "https://apps.test#fragment", "https://apps.test/%2f",
		"http://a:b:80", "http://a:b:", "http://[bogus]", "http://[1.2.3.4]",
	} {
		for _, flag := range []string{"-apps-url", "-prod-url"} {
			if _, err := parseConfig([]string{flag, bad}, env(nil)); err == nil {
				t.Errorf("%s accepted %q", flag, bad)
			}
		}
	}
}

func TestAppOrigins(t *testing.T) {
	proxy := map[string]string{
		"SCHEMATIC_PROD_ADDR": ":8082",
		"SCHEMATIC_APPS_URL":  "https://apps.test/",
		"SCHEMATIC_PROD_URL":  "https://shop.test",
	}
	for _, tc := range []struct {
		args       []string
		env        map[string]string
		apps, prod string
	}{
		{nil, nil, ":8081", ":8081"},
		{[]string{"-apps-addr="}, nil, "", ""},
		{[]string{"-apps-addr=", "-apps-url=https://apps.test"}, nil, "", ""},
		{[]string{"-apps-url=http://[::1]:9001/"}, nil, "http://[::1]:9001", "http://[::1]:9001"},
		{[]string{"-apps-addr=localhost:9001", "-prod-addr=[::1]:9002"}, nil, ":9001", ":9002"},
		{[]string{"-apps-url=https://apps.test"}, nil, "https://apps.test", "https://apps.test"},
		{nil, proxy, "https://apps.test", "https://shop.test"},
		{[]string{"-apps-url=http://local.test:9010", "-prod-url=", "-prod-addr=:9011"}, proxy, "http://local.test:9010", ":9011"},
		{[]string{"-prod-url="}, proxy, "https://apps.test", ":8082"},
		{[]string{"-prod-url=https://shop.test"}, nil, ":8081", "https://shop.test"},
	} {
		c, err := parseConfig(tc.args, env(tc.env))
		if err != nil {
			t.Fatal(err)
		}
		if apps, prod := c.appOrigins(); apps != tc.apps || prod != tc.prod {
			t.Errorf("%v: origins = %q, %q, want %q, %q", tc.args, apps, prod, tc.apps, tc.prod)
		}
	}
}

// Issue #64: the zip upload limit is 64 MB by default, set by env or flag in
// whole MB, and stays within what the deploy can cache (512 MB).
func TestParseConfigMaxUpload(t *testing.T) {
	c, err := parseConfig(nil, env(nil))
	if err != nil || c.MaxUploadBytes != 64<<20 {
		t.Fatalf("default = %d, %v", c.MaxUploadBytes, err)
	}
	c, err = parseConfig(nil, env(map[string]string{"SCHEMATIC_MAX_UPLOAD_MB": "8"}))
	if err != nil || c.MaxUploadBytes != 8<<20 {
		t.Fatalf("env = %d, %v", c.MaxUploadBytes, err)
	}
	c, err = parseConfig([]string{"-max-upload-mb", "128"}, env(map[string]string{"SCHEMATIC_MAX_UPLOAD_MB": "8"}))
	if err != nil || c.MaxUploadBytes != 128<<20 {
		t.Fatalf("flag = %d, %v", c.MaxUploadBytes, err)
	}
	for _, bad := range []string{"0", "-1", "513", "lots"} {
		if _, err := parseConfig([]string{"-max-upload-mb", bad}, env(nil)); err == nil {
			t.Errorf("-max-upload-mb %s accepted", bad)
		}
	}
}

func TestVersionPrefersLinkerValue(t *testing.T) {
	old := version
	defer func() { version = old }()
	version = "v1.2.3"
	if got := buildVersion(); got != "v1.2.3" {
		t.Fatalf("buildVersion = %q", got)
	}
	version = ""
	if got := buildVersion(); got == "" {
		t.Fatal("buildVersion is empty without a linker value")
	}
}
