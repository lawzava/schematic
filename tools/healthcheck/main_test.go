package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestM58HealthURL(t *testing.T) {
	env := func(addr string) func(string) string {
		return func(k string) string {
			if k == "SCHEMATIC_ADDR" {
				return addr
			}
			return ""
		}
	}
	for _, tc := range []struct {
		args []string
		addr string
		want string
	}{
		{nil, "", "http://127.0.0.1:8080/api/health"},
		{nil, ":9090", "http://127.0.0.1:9090/api/health"},
		{nil, "0.0.0.0:7000", "http://127.0.0.1:7000/api/health"},
		{nil, "[::]:7000", "http://127.0.0.1:7000/api/health"},
		{nil, "localhost:7000", "http://localhost:7000/api/health"},
		{nil, "[::1]:7000", "http://[::1]:7000/api/health"},
		{[]string{"http://example.test:1/api/health"}, ":9090", "http://example.test:1/api/health"},
	} {
		got, err := healthURL(tc.args, env(tc.addr))
		if err != nil || got != tc.want {
			t.Errorf("healthURL(%q, addr %q) = %q, %v; want %q", tc.args, tc.addr, got, err, tc.want)
		}
	}
	if _, err := healthURL(nil, env("no-port")); err == nil {
		t.Error("an address without a port was accepted")
	}
	if _, err := healthURL([]string{"a", "b"}, env("")); err == nil {
		t.Error("two arguments were accepted")
	}
}

func TestM58HealthCheck(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","version":"dev"}`))
	}))
	defer ok.Close()
	if err := check(ok.URL+"/api/health", time.Second); err != nil {
		t.Fatalf("a healthy server failed the check: %v", err)
	}
	if err := check(ok.URL+"/missing", time.Second); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("a 404 passed the check or did not name the status: %v", err)
	}
	notOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"starting"}`))
	}))
	defer notOK.Close()
	if err := check(notOK.URL, time.Second); err == nil {
		t.Fatal(`a 200 without "status":"ok" passed the check`)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
	}))
	defer slow.Close()
	if err := check(slow.URL, 50*time.Millisecond); err == nil {
		t.Fatal("a server slower than the timeout passed the check")
	}
	addr := ok.Listener.Addr().String()
	ok.Close()
	if err := check("http://"+addr+"/api/health", time.Second); err == nil {
		t.Fatal("a closed server passed the check")
	}
}
