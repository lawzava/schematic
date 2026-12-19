package main

import (
	"crypto/rand"
	"strings"
	"testing"
)

func TestGuestActivation(t *testing.T) {
	v := hostedEnv(t.TempDir())
	token := rand.Text() + rand.Text()
	v["SCHEMATIC_GUEST_TOKEN"] = token
	v["SCHEMATIC_OPERATOR_ORIGIN"] = "https://operator.test"
	v["SCHEMATIC_MCP_TOKEN"] = rand.Text()
	for k, bad := range map[string][]string{
		"SCHEMATIC_GUEST_TOKEN":     {"", "short", strings.Repeat("x", 40), token + " "},
		"SCHEMATIC_OPERATOR_ORIGIN": {"", "http://operator.test", "https://operator.test/", "https://operator.test:443", "https://editor.test", "https://preview.test", "https://live.test", "https://EDITOR.test", "https://bad_host.test", "https://operator.test:99999"},
		"SCHEMATIC_INVITE_POOL":     {"[]"}, "SCHEMATIC_HOSTED": {"no"},
	} {
		old := v[k]
		for _, x := range bad {
			v[k] = x
			if _, err := parseConfig(nil, env(v)); err == nil || strings.Contains(err.Error(), token) {
				t.Errorf("accepted or exposed invalid %s", k)
			}
		}
		v[k] = old
	}
	c, err := parseConfig(nil, env(v))
	if err != nil || c.mcpDigest != [32]byte{} {
		t.Fatal("guest setup", err)
	}
}

func TestGuestRecoveryRequiresVerification(t *testing.T) {
	v := env(map[string]string{"SCHEMATIC_GUEST_TOKEN": rand.Text() + rand.Text(), "SCHEMATIC_DATA": t.TempDir()})
	if err := run(t.Context(), []string{"recover"}, v); err == nil || !strings.Contains(err.Error(), "verify") {
		t.Fatalf("guest recovery did not require identity verification: %v", err)
	}
	if err := run(t.Context(), []string{"invite"}, v); err == nil {
		t.Fatal("guest environment enabled CLI invite")
	}
	if err := run(t.Context(), []string{"recover", "-confirm-identity"}, v); err == nil {
		t.Fatal("issued guest recovery on a fresh directory")
	}
}

func TestGuestMaximum(t *testing.T) {
	for _, tc := range []struct {
		env  []string
		want int
	}{
		{nil, 0},
		{[]string{"SCHEMATIC_OPENAI_DAILY_CALLS=2"}, 0},
		{[]string{"SCHEMATIC_OPENAI_API_KEY=fixture"}, 100},
		{[]string{"SCHEMATIC_OPENAI_API_KEY=fixture", "SCHEMATIC_OPENAI_DAILY_CALLS=0"}, 0},
		{[]string{"SCHEMATIC_OPENAI_API_KEY=fixture", "SCHEMATIC_OPENAI_DAILY_CALLS=8"}, 8},
	} {
		if got := guestMaximum(config{}, func() []string { return tc.env }); got != tc.want {
			t.Fatalf("got %d want %d", got, tc.want)
		}
	}
}
