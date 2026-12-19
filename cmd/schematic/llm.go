package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/lawzava/schematic/api"
	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/fake"
)

// minSecretLen is the shortest environment value the prompt guard holds: a
// shorter value would refuse ordinary words.
const minSecretLen = 8

// secretName matches the names of environment variables that hold secrets.
var secretName = regexp.MustCompile(`(?i)(SECRET|TOKEN|PASSWORD|PASSWD|CREDENTIAL|API_?KEY|PRIVATE_?KEY|ACCESS_?KEY)`)

// envSecrets returns the values of the secret-looking variables of environ
// (KEY=value strings). Prompts that hold one are refused (M12, prompt side).
func envSecrets(environ []string) []string {
	var out []string
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || len(value) < minSecretLen || !secretName.MatchString(name) {
			continue
		}
		out = append(out, value)
	}
	return out
}

// llmConfig reads the operator's configuration once. A malformed explicit
// limit disables spending rather than reverting to the default allowance.
func llmConfig(cfg config, environ func() []string) *api.LLMConfig {
	if environ == nil {
		environ = os.Environ
	}
	c := &api.LLMConfig{
		BudgetPath:     filepath.Join(cfg.DataDir, "openai-usage.json"),
		WorkspaceLimit: cfg.workspaceLimit,
		Secrets: func() []string {
			values := envSecrets(environ())
			for _, slot := range cfg.pool {
				values = append(values, slot.Token)
			}
			return values
		},
	}
	for _, entry := range environ() {
		name, value, _ := strings.Cut(entry, "=")
		value = strings.TrimSpace(value)
		switch name {
		case "SCHEMATIC_OPENAI_API_KEY":
			c.APIKey = llm.Secret(value)
		case "SCHEMATIC_OPENAI_MODEL":
			c.Model = value
		case "SCHEMATIC_OPENAI_DAILY_CALLS":
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 {
				n = -1
			}
			c.DailyCalls = n
		}
	}
	if cfg.FakeLLM {
		c.Fake = fake.New(fake.Demo)
	}
	return c
}

func guestMaximum(cfg config, environ func() []string) int {
	c := llmConfig(cfg, environ)
	if c.APIKey == "" || c.DailyCalls < 0 {
		return 0
	}
	if c.DailyCalls == 0 {
		return 100
	}
	return c.DailyCalls
}
