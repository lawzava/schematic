package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestBrowserOpener(t *testing.T) {
	for _, tc := range []struct {
		platform string
		vars     map[string]string
		want     string
	}{
		{"linux", nil, ""},
		{"linux", map[string]string{"DISPLAY": ":0"}, "xdg-open"},
		{"linux", map[string]string{"WAYLAND_DISPLAY": "display"}, "xdg-open"},
		{"linux", map[string]string{"DISPLAY": ":0", "SSH_CONNECTION": "remote"}, ""},
		{"linux", map[string]string{"DISPLAY": ":0", "CI": "true"}, ""},
		{"darwin", map[string]string{"TERM_PROGRAM": "terminal"}, "/usr/bin/open"},
		{"windows", map[string]string{"SESSIONNAME": "Console"}, "explorer.exe"},
		{"windows", nil, ""},
		{"unsupported", map[string]string{"DISPLAY": ":0"}, ""},
	} {
		if got := browserOpener(tc.platform, env(tc.vars)); got != tc.want {
			t.Errorf("%v: %s", tc, got)
		}
	}
}

func TestLocalBrowserAfterBind(t *testing.T) {
	addr, apps := freePort(t), freePort(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	launches := 0
	launch := func(url string) error {
		defer cancel()
		launches++
		if url != "http://localhost"+listenerPort(addr)+"/" {
			t.Error(url)
		}
		for _, a := range []string{addr, apps} {
			conn, err := net.DialTimeout("tcp", a, time.Second)
			if err != nil {
				t.Error(err)
				continue
			}
			conn.Close()
		}
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/api/access/session", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "localhost" + listenerPort(addr)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 204 || resp.Header.Get("X-Schematic-Access") != "local" || len(resp.Cookies()) != 1 {
			t.Errorf("session: %d", resp.StatusCode)
		}
		return errors.New("no browser")
	}
	if err := runWithBrowser(ctx, []string{"-auth=local", "-addr", addr, "-apps-addr", apps, "-data", t.TempDir()}, env(nil), launch); err != nil || launches != 1 {
		t.Fatalf("launches=%d err=%v", launches, err)
	}
}

func TestBrowserSkippedOnBindFailure(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err = runWithBrowser(ctx, []string{"-auth=local", "-addr", freePort(t), "-apps-addr", busy.Addr().String(), "-data", t.TempDir()}, env(nil), func(string) error {
		t.Error("launched before all listeners bound")
		cancel()
		return nil
	})
	if err == nil || ctx.Err() != nil {
		t.Fatalf("expected listener error: %v", err)
	}
}

func TestBrowserSkippedOnServer(t *testing.T) {
	cfg, err := parseConfig(nil, env(map[string]string{"SCHEMATIC_ADDR": ":8080"}))
	if err != nil {
		t.Fatal(err)
	}
	cfg.browserReady(slog.Default(), func(string) error {
		t.Error("launched for server")
		return nil
	})
}
