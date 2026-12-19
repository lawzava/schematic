package schematic_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// instructions returns the Dockerfile instructions with line continuations
// joined and comments dropped. It needs no Docker daemon.
func instructions(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	var cur strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if cur.Len() == 0 && (trimmed == "" || strings.HasPrefix(trimmed, "#")) {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			continue // a comment inside a continued instruction
		}
		if strings.HasSuffix(trimmed, "\\") {
			cur.WriteString(strings.TrimSuffix(trimmed, "\\") + " ")
			continue
		}
		cur.WriteString(trimmed)
		out = append(out, cur.String())
		cur.Reset()
	}
	if cur.Len() > 0 {
		t.Fatalf("the Dockerfile ends inside a continued line: %q", cur.String())
	}
	return out
}

var known = map[string]bool{
	"FROM": true, "RUN": true, "COPY": true, "ADD": true, "ENV": true, "ARG": true, "WORKDIR": true, "USER": true,
	"VOLUME": true, "EXPOSE": true, "ENTRYPOINT": true, "CMD": true, "LABEL": true, "HEALTHCHECK": true,
}

// TestM44DockerfileParses checks the Dockerfile without building it: every
// instruction is known, every stage name is unique, every COPY --from names an
// earlier stage, and the final stage carries the toolchain (decision #41) and
// runs as a non-root user.
func TestM44DockerfileParses(t *testing.T) {
	stages := map[string]bool{}
	asRE := regexp.MustCompile(`(?i)^FROM\s+\S+\s+AS\s+(\S+)$`)
	fromRE := regexp.MustCompile(`--from=(\S+)`)
	var final []string
	for _, ins := range instructions(t) {
		word, rest, _ := strings.Cut(ins, " ")
		kw := strings.ToUpper(word)
		if !known[kw] {
			t.Fatalf("unknown instruction %q", ins)
		}
		if strings.TrimSpace(rest) == "" {
			t.Fatalf("%s has no arguments", kw)
		}
		switch kw {
		case "FROM":
			if m := asRE.FindStringSubmatch(ins); m != nil {
				if stages[m[1]] {
					t.Fatalf("stage %q is defined twice", m[1])
				}
				stages[m[1]] = true
			}
			final = nil
		case "COPY":
			if m := fromRE.FindStringSubmatch(ins); m != nil && !stages[m[1]] && !strings.Contains(m[1], ":") && !strings.Contains(m[1], "/") {
				t.Fatalf("COPY --from=%s names no earlier stage: %s", m[1], ins)
			}
		}
		final = append(final, ins)
	}
	if len(stages) < 3 {
		t.Fatalf("expected the ui, server and toolchain stages, got %v", stages)
	}
	text := strings.Join(final, "\n")
	for _, want := range []string{"/usr/local/go", "SCHEMATIC_GO=/usr/local/go/bin/go", "SCHEMATIC_GOCACHE=/gocache", "USER 65532:65532", "ENTRYPOINT"} {
		if !strings.Contains(text, want) {
			t.Errorf("the final stage lacks %q", want)
		}
	}
	all := strings.Join(instructions(t), "\n")
	if !strings.Contains(all, "codewarm") {
		t.Error("no stage warms the code node build cache")
	}
}

// TestM58DockerfileMatchesTheBinary checks that the final stage gives the
// binary what it reads at run time (M5.8): the data directory as a volume (it
// holds the model, app SQLite, snapshots, the history git and secret.key), the
// editor and served-system ports, and a health check that needs no shell.
func TestM58DockerfileMatchesTheBinary(t *testing.T) {
	var final []string
	for _, ins := range instructions(t) {
		if strings.HasPrefix(strings.ToUpper(ins), "FROM ") {
			final = nil
		}
		final = append(final, ins)
	}
	text := strings.Join(final, "\n")
	for _, want := range []string{
		"SCHEMATIC_DATA=/data", "SCHEMATIC_ADDR=:8080", "VOLUME /data", "EXPOSE 8080 8081",
		"COPY --from=server /out/healthcheck /healthcheck", `HEALTHCHECK`, `CMD ["/healthcheck"]`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the final stage lacks %q", want)
		}
	}
	if strings.Contains(text, "SCHEMATIC_HISTORY") {
		t.Error("SCHEMATIC_HISTORY is set: the history must stay at its default, /data/history, inside the volume")
	}
	all := strings.Join(instructions(t), "\n")
	if !strings.Contains(all, "-o /out/healthcheck ./tools/healthcheck") {
		t.Error("no stage builds tools/healthcheck")
	}
}

// TestM58ComposePersistsDataAndChecksHealth checks the preview compose file:
// the data directory is a named volume, so a redeploy keeps the model, app
// data and history, and the service has a health check on /api/health.
func TestM58ComposePersistsDataAndChecksHealth(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("deploy", "coolify", "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Services map[string]struct {
			Volumes     []string `yaml:"volumes"`
			Healthcheck struct {
				Test        []string `yaml:"test"`
				Interval    string   `yaml:"interval"`
				Timeout     string   `yaml:"timeout"`
				StartPeriod string   `yaml:"start_period"`
				Retries     int      `yaml:"retries"`
			} `yaml:"healthcheck"`
		} `yaml:"services"`
		Volumes map[string]any `yaml:"volumes"`
	}
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	svc, ok := c.Services["schematic"]
	if !ok {
		t.Fatal("compose.yaml has no schematic service")
	}
	named := ""
	for _, v := range svc.Volumes {
		if src, dst, ok := strings.Cut(v, ":"); ok && strings.TrimSuffix(dst, ":rw") == "/data" {
			named = src
		}
	}
	if named == "" {
		t.Fatalf("the schematic service mounts nothing at /data: %v", svc.Volumes)
	}
	if _, ok := c.Volumes[named]; !ok || strings.ContainsAny(named, "/.") {
		t.Errorf("/data is mounted from %q, which is not a named volume of the file", named)
	}
	hc := svc.Healthcheck
	if len(hc.Test) < 2 || hc.Test[0] != "CMD" || hc.Test[1] != "/healthcheck" {
		t.Errorf("healthcheck test = %q, want [CMD /healthcheck ...] (the image has no shell)", hc.Test)
	}
	if !strings.Contains(strings.Join(hc.Test, " "), "/api/health") {
		t.Errorf("healthcheck test = %q does not name /api/health", hc.Test)
	}
	if hc.Interval == "" || hc.Timeout == "" || hc.StartPeriod == "" || hc.Retries == 0 {
		t.Errorf("healthcheck needs interval, timeout, start_period and retries: %+v", hc)
	}
}
