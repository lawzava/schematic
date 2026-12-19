package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	loopback = net.IPv4(127, 0, 0, 1).String()
	tailIP   = net.IPv4(100, 64, 0, 1).String()
)

func privateFile(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if fi, err := os.Lstat(path); err != nil || fi.Mode() != 0600 {
		t.Fatalf("%s: expected private regular file", name)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGenerate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pilot")
	args := []string{"-host", loopback, "-base", "9000", "-image", "schematic:r1", "-out", dir, "-slot", "oak"}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0700 {
		t.Fatal("expected private directory")
	}
	first := privateFile(t, dir, "invite-oak.json")
	old := privateFile(t, dir, "compose-1-r1.yaml")
	args = append(args, "-slot", "ash")
	for range 2 {
		if err := run(args); err != nil {
			t.Fatal(err)
		}
	}
	if first != privateFile(t, dir, "invite-oak.json") || old != privateFile(t, dir, "compose-1-r1.yaml") {
		t.Fatal("changed prior files")
	}
	yaml := privateFile(t, dir, "compose-2-r1.yaml")
	if strings.Count(yaml, `SCHEMATIC_DATA: "/data"`) != 3 || !strings.Contains(yaml, `SCHEMATIC_ADDR: ":8080"`) {
		t.Fatal("missing explicit data or landing configuration")
	}
	if strings.Contains(yaml, "PASSWORD") || strings.Contains(yaml, "TOKEN") {
		t.Fatal("credentials in generated files")
	}
	for i, slug := range []string{"oak", "ash"} {
		raw := privateFile(t, dir, "invite-"+slug+".json")
		var r invite
		if err := json.Unmarshal([]byte(raw), &r); err != nil || strings.Contains(raw, "Password") || r.Editor != fmt.Sprintf("http://%s.localhost:%d", slug, 9001+i*3) || r.Enrollment != "schematic invite -data /data" {
			t.Fatal("invalid enrollment instructions")
		}
		for j, prefix := range []string{"", "preview-", "live-"} {
			origin := fmt.Sprintf("http://%s%s.localhost:%d", prefix, slug, 9001+i*3+j)
			if strings.Count(yaml, origin) != 1 {
				t.Error("missing or repeated origin", origin)
			}
		}
	}
	for _, s := range []string{loopback + ":9000:8080", loopback + ":9001:9080", loopback + ":9006:9082", "9001,9002,9003", "9004,9005,9006", "slot-oak:/data", "slot-ash:/data", "networks: [slot-oak]", "networks: [slot-ash]"} {
		if !strings.Contains(yaml, s) {
			t.Errorf("missing %s", s)
		}
	}
	for _, s := range []string{"pull_policy: never", "65532:65532", "healthcheck:", "restart: unless-stopped", "mem_limit:", "cpus:"} {
		if strings.Count(yaml, s) != 3 {
			t.Errorf("expected %s on each service", s)
		}
	}
	for _, s := range []string{"labels:", "build:", "docker.sock", "privileged:", ":8081", ":8082"} {
		if strings.Contains(yaml, s) {
			t.Errorf("unexpected %s", s)
		}
	}
	args[5] = "schematic:r2"
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	if privateFile(t, dir, "compose-2-r2.yaml") != strings.ReplaceAll(yaml, "schematic:r1", "schematic:r2") {
		t.Fatal("upgrade changed more than image")
	}
	for _, change := range []struct {
		index int
		value string
	}{{1, tailIP}, {3, "9100"}, {9, "elm"}} {
		bad := append([]string(nil), args...)
		bad[change.index] = change.value
		if run(bad) == nil {
			t.Error("accepted reassignment")
		}
	}
	args[9], args[11] = "ash", "oak"
	if run(args) == nil || run(args[:10]) == nil {
		t.Error("accepted reordered or truncated list")
	}
	if err := os.Remove(filepath.Join(dir, "invite-oak.json")); err != nil {
		t.Fatal(err)
	}
	if run(args) == nil {
		t.Error("accepted incomplete state")
	}
}

func TestRetire(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pilot")
	args := []string{"-host", loopback, "-base", "9000", "-image", "schematic:r1", "-out", dir, "-slot", "oak", "-slot", "ash"}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	first := privateFile(t, dir, "invite-oak.json")
	// A directory from the original generator has no explicit image defaults.
	const initial = "compose-2-r1.yaml"
	old := strings.ReplaceAll(privateFile(t, dir, initial), "      SCHEMATIC_DATA: \"/data\"\n      SCHEMATIC_ADDR: \":8080\"\n", "")
	old = strings.Replace(old, "    environment:\n    ports:", "    ports:", 1)
	if err := os.WriteFile(filepath.Join(dir, initial), []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if run(append(args, "-retire", "elm")) == nil {
		t.Fatal("retired unknown slot")
	}
	if err := run(append(args, "-retire", "oak")); err != nil {
		t.Fatal(err)
	}
	check := func(name string) {
		yaml := privateFile(t, dir, name)
		if strings.Contains(yaml, "slot-oak") || !strings.Contains(yaml, "9004,9005,9006") || first != privateFile(t, dir, "invite-oak.json") {
			t.Fatal("retired service returned or slot reassigned")
		}
	}
	check("compose-2+retired1-r1.yaml")
	args = append(args, "-slot", "elm")
	if run(append(args, "-retire", "oak")) == nil {
		t.Fatal("accepted a repeat retirement with an addition")
	}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	check("compose-3+retired1-r1.yaml")
	args[5] = "schematic:r2"
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	check("compose-3+retired1-r2.yaml")
	if err := run(append(args, "-retire", "ash")); err != nil {
		t.Fatal(err)
	}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	if yaml := privateFile(t, dir, "compose-3+retired2-r2.yaml"); strings.Contains(yaml, "slot-oak") || strings.Contains(yaml, "slot-ash") || !strings.Contains(yaml, "9007,9008,9009") {
		t.Fatal("second retirement changed the wrong services")
	}
	if err := os.Remove(filepath.Join(dir, "retired-1")); err != nil || run(args) == nil {
		t.Fatal("accepted missing retirement record")
	}
}

func TestFailedSnapshot(t *testing.T) {
	for _, change := range []string{"retire", "append"} {
		t.Run(change, func(t *testing.T) {
			p := project{host: loopback, base: 9000, dir: filepath.Join(t.TempDir(), "pilot"), slots: []string{"oak", "ash"}}
			const image = "schematic:r1"
			if err := p.generate(image); err != nil {
				t.Fatal(err)
			}
			p.retire = "oak"
			if err := p.generate(image); err != nil {
				t.Fatal(err)
			}
			before := map[string]string{}
			for _, name := range []string{"invite-oak.json", "invite-ash.json", "retired-1", "compose-2-r1.yaml", "compose-2+retired1-r1.yaml"} {
				before[name] = privateFile(t, p.dir, name)
			}
			p.retire = "ash"
			if change == "append" {
				p.retire = ""
				p.slots = append(p.slots, "elm", "fir")
			}
			// Bypass CLI tag validation to force a missing snapshot parent.
			if err := p.generate("schematic:missing/r2"); !os.IsNotExist(err) {
				t.Fatalf("expected snapshot open failure, got %v", err)
			}
			if entries, err := os.ReadDir(p.dir); err != nil || len(entries) != len(before) {
				t.Fatalf("failed generation left extra files or lost prior state: %v", err)
			}
			for name, data := range before {
				if privateFile(t, p.dir, name) != data {
					t.Fatalf("changed %s", name)
				}
			}
			if err := p.generate(image); err != nil {
				t.Fatalf("retry: %v", err)
			}
		})
	}
}

func TestRejectUnsafe(t *testing.T) {
	dir := t.TempDir()
	args := []string{"-host", tailIP, "-base", "9000", "-image", "schematic:r1", "-out", dir, "-slot", "oak"}
	for _, tc := range []struct {
		index int
		value string
	}{{1, ""}, {1, net.IPv4zero.String()}, {1, net.IPv4(100, 128, 0, 1).String()}, {3, "65533"}, {3, "-1"}, {5, "schematic"}, {5, "schematic:latest"}, {5, "s:x\nbad"}, {9, "../bad"}, {9, "a@b"}, {9, ""}} {
		bad := append([]string(nil), args...)
		bad[tc.index] = tc.value
		if run(bad) == nil {
			t.Errorf("accepted %q", tc.value)
		}
	}
	if run(append(args, "-slot", "oak")) == nil {
		t.Error("accepted duplicate")
	}
	if err := os.Chmod(dir, 0755); err != nil || run(args) == nil {
		t.Fatal("expected rejection of nonprivate directory")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(dir, "invite-oak.json")); err != nil || run(args) == nil {
		t.Fatal("expected rejection of symlink")
	}
}

func TestHTTPSPilot(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	args := []string{"-host", tailIP, "-base", "9000", "-image", "schematic:r1", "-out", dir, "-slot", "oak"}
	if run(args) == nil {
		t.Fatal("HTTP on an IP")
	}
	if err := run(append(args, "-domain", "pilot.example.test")); err != nil {
		t.Fatal(err)
	}
	yaml := privateFile(t, dir, "compose-1-r1.yaml")
	for _, host := range []string{"oak", "preview-oak", "live-oak"} {
		if !strings.Contains(yaml, "https://"+host+".pilot.example.test") {
			t.Error("missing HTTPS origin", host)
		}
	}
}
