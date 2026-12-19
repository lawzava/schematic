package main

import (
	"bytes"
	"net"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lawzava/schematic/internal/landing"
)

func TestLandingCommands(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{"SCHEMATIC_DATA": dir, "SCHEMATIC_ADDR": ":9876"}
	get := func(k string) string { return env[k] }
	for _, cmd := range []string{"landing", "waitlist"} {
		if err := run(t.Context(), []string{cmd, "-ui-dir", dir}, get); err == nil || !strings.Contains(err.Error(), "ui-dir") {
			t.Fatalf("%s did not reject editor flag: %v", cmd, err)
		}
	}
	var out bytes.Buffer
	if err := runWaitlist(t.Context(), nil, get, &out); err == nil {
		t.Fatal("export created a new database")
	}
	s, err := landing.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	email := "a+b" + "@" + "example.invalid"
	req := httptest.NewRequest("POST", "/waitlist", strings.NewReader("email="+url.QueryEscape(email)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.ServeHTTP(httptest.NewRecorder(), req)
	for _, args := range [][]string{nil, {"-data", dir}} {
		out.Reset()
		if err := runWaitlist(t.Context(), args, get, &out); err != nil || !strings.Contains(out.String(), email) {
			t.Fatalf("export: %v %s", err, out.String())
		}
		env["SCHEMATIC_DATA"] = t.TempDir()
	}
}

func TestLandingDefaults(t *testing.T) {
	empty := func(string) string { return "" }
	addr, dir, err := landingConfig(nil, empty)
	host, port, splitErr := net.SplitHostPort(addr)
	if err != nil || splitErr != nil || !net.ParseIP(host).IsLoopback() || port != "8080" || dir != "./data" {
		t.Fatalf("defaults: %q %q %v", addr, dir, err)
	}
	env := func(key string) string {
		return map[string]string{"SCHEMATIC_ADDR": ":9876", "SCHEMATIC_DATA": "pilot"}[key]
	}
	if addr, dir, err := landingConfig(nil, env); err != nil || addr != ":9876" || dir != "pilot" {
		t.Fatalf("env: %q %q %v", addr, dir, err)
	}
	if addr, dir, err := landingConfig([]string{"-addr", ":9999", "-data", "other"}, env); err != nil || addr != ":9999" || dir != "other" {
		t.Fatalf("flags: %q %q %v", addr, dir, err)
	}
}
