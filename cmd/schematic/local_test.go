package main

import "testing"

func TestLocalAuthConfig(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		vars       map[string]string
		local      bool
		addr, apps string
	}{
		{nil, nil, true, "127.0.0.1:8080", "127.0.0.1:8081"},
		{nil, map[string]string{"SCHEMATIC_ADDR": ":8080"}, false, ":8080", ":8081"},
		{nil, map[string]string{"SCHEMATIC_OPENAI_API_KEY": "configured"}, false, ":8080", ":8081"},
		{[]string{"-addr=127.0.0.1:9000"}, nil, false, "127.0.0.1:9000", ":8081"},
		{[]string{"-apps-addr=:8081"}, nil, false, ":8080", ":8081"},
		{[]string{"-data=./data"}, nil, false, ":8080", ":8081"},
		{[]string{"-auth=passkey"}, map[string]string{"SCHEMATIC_AUTH": "local"}, false, "127.0.0.1:8080", "127.0.0.1:8081"},
		{nil, map[string]string{"SCHEMATIC_AUTH": "passkey"}, false, "127.0.0.1:8080", "127.0.0.1:8081"},
		{nil, map[string]string{"SCHEMATIC_AUTH": "local"}, true, "127.0.0.1:8080", "127.0.0.1:8081"},
		{[]string{"-auth", "local", "-data", "custom", "-addr", "127.0.0.1:9000", "-apps-addr", "127.0.0.1:9001", "-prod-addr", "[::1]:9002"}, nil, true, "127.0.0.1:9000", "127.0.0.1:9001"},
	} {
		c, err := parseConfig(tc.args, env(tc.vars))
		if err != nil || c.local != tc.local || c.Addr != tc.addr || c.AppsAddr != tc.apps {
			t.Errorf("%v %v: local=%t editor=%s apps=%s err=%v", tc.args, tc.vars, c.local, c.Addr, c.AppsAddr, err)
		}
	}
}

func TestLocalAuthRejects(t *testing.T) {
	for _, flag := range []string{
		"-auth=off", "-auth=", "-auth=auto", "-addr=:8080", "-addr=0.0.0.0:8080", "-addr=localhost:8080",
		"-addr=server.test:8080", "-addr=127.0.0.2:8080", "-addr=127.0.0.1:0", "-addr=127.0.0.1:80",
		"-apps-addr=[::]:8081", "-apps-addr=:8081", "-apps-addr=[::1]:8080", "-prod-addr=192.0.2.1:8082",
		"-hosted", "-apps-url=https://apps.example", "-prod-url=https://live.example",
	} {
		if _, err := parseConfig([]string{"-auth=local", flag}, env(nil)); err == nil {
			t.Errorf("accepted %s", flag)
		}
	}
	for _, key := range []string{"SCHEMATIC_ADDR", "SCHEMATIC_EDITOR_ORIGIN", "SCHEMATIC_GUEST_TOKEN", "SCHEMATIC_OPERATOR_ORIGIN", "SCHEMATIC_INVITE_POOL", "SCHEMATIC_PILOT_HOST"} {
		if _, err := parseConfig(nil, env(map[string]string{"SCHEMATIC_AUTH": "local", key: "https://other.example"})); err == nil {
			t.Errorf("accepted %s", key)
		}
	}
	if _, err := parsePilot(nil, env(map[string]string{"SCHEMATIC_AUTH": "local"})); err == nil {
		t.Error("local pilot")
	}
}
