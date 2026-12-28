package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// workflow is the part of the GitHub Actions schema that ci.yml and
// release.yml use; decoding with KnownFields rejects a misspelled key.
type workflow struct {
	Name string `yaml:"name"`
	On   struct {
		Push struct {
			Tags     []string `yaml:"tags"`
			Branches []string `yaml:"branches"`
		} `yaml:"push"`
		PullRequest any `yaml:"pull_request"`
	} `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Jobs map[string]struct {
		RunsOn         string `yaml:"runs-on"`
		TimeoutMinutes int    `yaml:"timeout-minutes"`
		Permissions    any    `yaml:"permissions"`
		Steps          []struct {
			Name string            `yaml:"name"`
			Uses string            `yaml:"uses"`
			With map[string]any    `yaml:"with"`
			Run  string            `yaml:"run"`
			Env  map[string]string `yaml:"env"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func readWorkflow(t *testing.T, name string) workflow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var wf workflow
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&wf); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return wf
}

// TestReleaseWorkflow checks release.yml without running it: it runs only on
// a v* tag push, may write contents and nothing else, runs go vet and go test
// before the release tool, builds with the tool for the pushed tag, then
// uploads with the tool's -draft mode (draft, upload, digest check; see
// publish.go) instead of raw gh commands, never publishes, and pins its actions
// to the versions ci.yml uses.
func TestReleaseWorkflow(t *testing.T) {
	wf := readWorkflow(t, "release.yml")
	if !slices.Equal(wf.On.Push.Tags, []string{"v*"}) || len(wf.On.Push.Branches) > 0 || wf.On.PullRequest != nil {
		t.Errorf("trigger = tags %v, branches %v, pull_request %v; want only a push of tags v*", wf.On.Push.Tags, wf.On.Push.Branches, wf.On.PullRequest)
	}
	if len(wf.Permissions) != 1 || wf.Permissions["contents"] != "write" {
		t.Errorf("permissions = %v, want only contents: write", wf.Permissions)
	}
	if wf.Concurrency.CancelInProgress {
		t.Error("a new run cancels a release in progress")
	}
	ciUses := map[string]string{}
	for _, job := range readWorkflow(t, "ci.yml").Jobs {
		for _, s := range job.Steps {
			if action, ref, ok := strings.Cut(s.Uses, "@"); ok {
				ciUses[action] = ref
			}
		}
	}
	if len(wf.Jobs) != 1 {
		t.Fatalf("release.yml has %d jobs, want 1", len(wf.Jobs))
	}
	const (
		vet   = "go vet ./..."
		test  = "go test ./..."
		build = `go run ./tools/release -version "$GITHUB_REF_NAME" -out "$RUNNER_TEMP/release"`
		draft = `go run ./tools/release -draft -version "$GITHUB_REF_NAME" -out "$RUNNER_TEMP/release"`
	)
	for name, job := range wf.Jobs {
		if job.Permissions != nil {
			t.Errorf("job %s overrides the workflow permissions", name)
		}
		step := map[string]int{}
		for i, s := range job.Steps {
			if s.Uses != "" {
				action, ref, ok := strings.Cut(s.Uses, "@")
				if !ok || ciUses[action] != ref {
					t.Errorf("step %d uses %q; want an action ci.yml uses, at the same version (%s@%s)", i, s.Uses, action, ciUses[action])
				}
			}
			if strings.Contains(s.Run, "${{") {
				t.Errorf("step %q interpolates an expression into its script; pass it through env", s.Name)
			}
			if strings.Contains(s.Run, "gh ") {
				t.Errorf("step %q runs gh itself; the upload belongs to the tool's -draft mode", s.Name)
			}
			if strings.Contains(s.Run, "-publish") || strings.Contains(s.Run, "--draft") {
				t.Errorf("step %q publishes the release; a person does that after a local rebuild", s.Name)
			}
			run := strings.TrimSpace(s.Run)
			for _, key := range []string{vet, test, build, draft} {
				if run == key {
					step[key] = i
				}
			}
			if run == draft && (s.Env["GH_TOKEN"] != "${{ github.token }}" || s.Env["GH_REPO"] != "${{ github.repository }}") {
				t.Errorf("the draft step lacks GH_TOKEN from github.token or GH_REPO from github.repository: %v", s.Env)
			}
		}
		for _, key := range []string{vet, test, build, draft} {
			if _, ok := step[key]; !ok {
				t.Errorf("job %s has no step that runs %q", name, key)
			}
		}
		if !(step[vet] < step[build] && step[test] < step[build] && step[build] < step[draft]) {
			t.Errorf("step order %v; want the checks, then the build, then the draft", step)
		}
	}
}
