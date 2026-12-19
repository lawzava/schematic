package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAgentSetupReportsOnlyWorkspaceMode(t *testing.T) {
	vars, invite := pilotEnv(t)
	hosted, err := parseConfig(nil, env(hostedEnv(t.TempDir())))
	if err != nil {
		t.Fatal(err)
	}
	pilot, err := parsePilot(nil, env(vars))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cfg  config
		want string
	}{
		{config{DataDir: t.TempDir()}, `{"mode":"local"}`},
		{hosted, `{"mode":"hosted"}`},
		{pilot, `{"mode":"hosted"}`},
	} {
		a, err := newApp(t.Context(), tc.cfg, "test", nil, defaultRunOptions())
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/api/agents", nil)
		r.SetBasicAuth("builder", invite)
		r.Header.Set("X-Forwarded-Host", "ignored.invalid")
		w := httptest.NewRecorder()
		a.handler.ServeHTTP(w, r)
		a.close()
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || strings.TrimSpace(w.Body.String()) != tc.want {
			t.Errorf("unexpected setup response for %s (status %d)", tc.want, w.Code)
		}
	}
}
