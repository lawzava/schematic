package main

import (
	"net"
	"os"
	"slices"
	"testing"
)

func TestLocalLauncher(t *testing.T) {
	t.Setenv("SCHEMATIC_EDITOR_ORIGIN", "https://example.test")
	t.Setenv("SCHEMATIC_DATA", "existing")
	t.Setenv("OPENAI_API_KEY", "unused")
	dir := t.TempDir()
	server, url, err := localServer(t.Context(), "./schematic", dir, "ui")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, addr := range []string{server.Args[2], server.Args[4], server.Args[6]} {
		a, err := net.ResolveTCPAddr("tcp", addr)
		if err != nil || !a.IP.IsLoopback() || a.Port == 0 || seen[addr] {
			t.Fatalf("invalid or duplicate local listener: %q", addr)
		}
		seen[addr] = true
	}
	_, port, _ := net.SplitHostPort(server.Args[2])
	if url != "http://localhost:"+port+"/" {
		t.Fatalf("unexpected editor URL %s", url)
	}
	want := []string{"-addr", server.Args[2], "-apps-addr", server.Args[4], "-prod-addr", server.Args[6], "-data", dir, "-ui-dir", "ui"}
	if !slices.Equal(server.Args[1:], want) {
		t.Fatalf("unexpected server arguments %q", server.Args)
	}
	invite := localCommand(t.Context(), "./schematic", dir, "invite", "-data", dir)
	for _, env := range [][]string{server.Env, invite.Env} {
		if !slices.Equal(env, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}) {
			t.Fatal("local command must receive only PATH and a private HOME for Caddy")
		}
	}
}
