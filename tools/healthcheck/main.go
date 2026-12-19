// Command healthcheck is the container health check: it asks a running
// schematic server for /api/health and exits 0 only when the answer is 200
// with "status":"ok". The image is distroless, with no shell, curl or wget, so
// the Dockerfile ships this static binary for HEALTHCHECK and the compose
// healthcheck.
//
//	healthcheck [URL]
//
// Without a URL it checks the server on this machine at the port of
// SCHEMATIC_ADDR (default :8080), the way the server reads it.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	url, err := healthURL(os.Args[1:], os.Getenv)
	if err == nil {
		err = check(url, 5*time.Second)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		os.Exit(1)
	}
}

// healthURL returns the URL to check: the one argument, or /api/health on the
// listen address in SCHEMATIC_ADDR. A wildcard or empty host means this
// machine, 127.0.0.1.
func healthURL(args []string, getenv func(string) string) (string, error) {
	switch len(args) {
	case 0:
	case 1:
		return args[0], nil
	default:
		return "", errors.New("usage: healthcheck [URL]")
	}
	addr := getenv("SCHEMATIC_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("SCHEMATIC_ADDR %q: %w", addr, err)
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/api/health", nil
}

// check fails unless url answers 200 with a JSON body whose status is "ok"
// within timeout.
func check(url string, timeout time.Duration) error {
	// No proxy: the check is about this server, not about an egress proxy the
	// container's environment may name.
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", url, resp.Status)
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&body); err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	if body.Status != "ok" {
		return fmt.Errorf("%s reports status %q", url, body.Status)
	}
	return nil
}
