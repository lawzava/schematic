package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// workflow lists every key quickstart.yml may use. KnownFields rejects any
// other trigger, permission scope or job setting, such as env or services.
type workflow struct {
	Name string `yaml:"name"`
	On   struct {
		Dispatch *struct{} `yaml:"workflow_dispatch"`
	} `yaml:"on"`
	Permissions struct {
		Contents string `yaml:"contents"`
	} `yaml:"permissions"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Jobs map[string]struct {
		If             string `yaml:"if"`
		RunsOn         string `yaml:"runs-on"`
		TimeoutMinutes int    `yaml:"timeout-minutes"`
		Steps          []struct {
			Name string         `yaml:"name"`
			Uses string         `yaml:"uses"`
			With map[string]any `yaml:"with"`
			Run  string         `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// branchCheck repeats the ref part of the job condition, because == in a
// GitHub expression ignores case and Git accepts a branch named Main.
const branchCheck = `test "$GITHUB_REF" = refs/heads/main`

// TestBranchCheck runs the command as the hosted runner does.
func TestBranchCheck(t *testing.T) {
	for ref, want := range map[string]bool{
		"refs/heads/main":  true,
		"refs/heads/Main":  false,
		"refs/heads/MAIN":  false,
		"refs/heads/main2": false,
		"refs/tags/main":   false,
		"":                 false,
	} {
		cmd := exec.Command("bash", "-e", "-c", branchCheck)
		cmd.Env = append(os.Environ(), "GITHUB_REF="+ref)
		err := cmd.Run()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		if (err == nil) != want {
			t.Errorf("ref %q: err = %v, want pass %v", ref, err, want)
		}
	}
}

// TestQuickstartWorkflow checks quickstart.yml without running it: a manual
// run on public main only, a hosted runner, read-only contents, no stored
// credentials, no cache, no artifacts and a pinned browser driver.
func TestQuickstartWorkflow(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "quickstart.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\n  workflow_dispatch:") {
		t.Error("the workflow has no manual trigger")
	}
	var wf workflow
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&wf); err != nil {
		t.Fatal(err)
	}
	if wf.Permissions.Contents != "read" {
		t.Errorf("contents permission = %q, want read", wf.Permissions.Contents)
	}
	job, ok := wf.Jobs["quickstart"]
	if !ok || len(wf.Jobs) != 1 {
		t.Fatalf("want only the quickstart job, got %d jobs", len(wf.Jobs))
	}
	// A missing visibility is not 'public', so the condition fails closed.
	if job.If != "github.repository == 'lawzava/schematic' && github.event.repository.visibility == 'public' && github.ref == 'refs/heads/main'" {
		t.Errorf("job condition = %q, want public main only", job.If)
	}
	if job.RunsOn != "ubuntu-latest" {
		t.Errorf("runs-on = %q, want the standard hosted Ubuntu runner", job.RunsOn)
	}
	if job.TimeoutMinutes < 1 || job.TimeoutMinutes > 30 {
		t.Errorf("timeout = %d minutes, want 1 to 30", job.TimeoutMinutes)
	}
	var steps []string
	for _, s := range job.Steps {
		steps = append(steps, s.Uses+s.Run)
		switch s.Uses {
		case "actions/checkout@v4":
			if s.With["persist-credentials"] != false {
				t.Error("checkout keeps the token in the Git config")
			}
		case "actions/setup-go@v5":
			if s.With["cache"] != false || s.With["go-version-file"] != "go.mod" {
				t.Errorf("setup-go = %v, want cache false and the go.mod version", s.With)
			}
		}
	}
	// The branch check comes first, so another ref fails before checkout.
	want := []string{
		branchCheck,
		"actions/checkout@v4",
		"actions/setup-go@v5",
		"npm install --global --ignore-scripts --no-audit --no-fund @playwright/cli@0.1.27",
		"go run ./tools/quickstart",
	}
	if !slices.Equal(steps, want) {
		t.Errorf("steps = %q, want exactly %q", steps, want)
	}
	for _, banned := range []string{"${{", "secrets.", "GITHUB_TOKEN"} {
		if strings.Contains(string(raw), banned) {
			t.Errorf("the workflow contains %q", banned)
		}
	}
}
