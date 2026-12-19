package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var tailnetRange = netip.MustParsePrefix("100.64.0.0/10")

type pilotConfig struct {
	hosts [3]string // browser authorities in editor, preview, live order
}

// Container ports are fixed. Outside loopback the operator terminates TLS.
func parsePilot(args []string, getenv func(string) string) (config, error) {
	if getenv("SCHEMATIC_AUTH") == "local" {
		return config{}, errors.New("pilot requires passkey access")
	}
	if len(args) != 0 {
		return config{}, errors.New("pilot accepts environment settings only")
	}
	for _, key := range []string{
		"SCHEMATIC_HOSTED", "SCHEMATIC_FAKE_LLM", "SCHEMATIC_APPS_URL", "SCHEMATIC_PROD_URL",
		"SCHEMATIC_UI_DIR", "SCHEMATIC_HISTORY", "SCHEMATIC_PILOT_PASSWORD",
	} {
		if getenv(key) != "" {
			return config{}, fmt.Errorf("unset %s for pilot", key)
		}
	}
	const editor, preview, live = "127.0.0.1:8080", "127.0.0.1:8081", "127.0.0.1:8082"
	for key, addr := range map[string]string{"SCHEMATIC_ADDR": editor, "SCHEMATIC_APPS_ADDR": preview, "SCHEMATIC_PROD_ADDR": live} {
		// The shipped image sets SCHEMATIC_ADDR=:8080 for its health check.
		if v := getenv(key); v != "" && v != addr && !(key == "SCHEMATIC_ADDR" && v == ":8080") {
			return config{}, fmt.Errorf("pilot requires %s=%s", key, addr)
		}
	}
	cfg, err := parseConfig([]string{
		"-addr", editor, "-apps-addr", preview, "-prod-addr", live,
		"-project-name", getenv("SCHEMATIC_PROJECT_NAME"),
	}, getenv)
	if err != nil {
		return config{}, err
	}
	if dir := filepath.Clean(cfg.DataDir); !filepath.IsAbs(dir) || dir == filepath.Dir(dir) {
		return config{}, errors.New("pilot requires an absolute, dedicated SCHEMATIC_DATA directory")
	}
	p := &pilotConfig{}
	cfg.Pilot = p
	if getenv("SCHEMATIC_PILOT_PASSWORD_SHA256") != "" {
		return config{}, errors.New("pilot passwords are no longer supported")
	}
	host := getenv("SCHEMATIC_PILOT_HOST")
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.Is4() || !ip.IsLoopback() && !tailnetRange.Contains(ip) {
		return config{}, errors.New("SCHEMATIC_PILOT_HOST must be a loopback or Tailscale IPv4 address")
	}
	ports := strings.Split(getenv("SCHEMATIC_PILOT_PORTS"), ",")
	if len(ports) != len(p.hosts) {
		return config{}, errors.New("set SCHEMATIC_PILOT_PORTS to editor,preview,live ports")
	}
	seen := map[string]bool{}
	for i, port := range ports {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || n == 80 || strconv.Itoa(n) != port || seen[port] {
			return config{}, errors.New("SCHEMATIC_PILOT_PORTS requires distinct explicit HTTP ports other than 80")
		}
		seen[port] = true
		p.hosts[i] = []string{"localhost", "preview.localhost", "live.localhost"}[i] + ":" + port
	}
	for i, v := range []*string{&cfg.EditorURL, &cfg.AppsURL, &cfg.ProdURL} {
		if *v == "" && ip.IsLoopback() {
			*v = "http://" + p.hosts[i]
		}
		if *v == "" || !ip.IsLoopback() && !strings.HasPrefix(*v, "https://") {
			return config{}, errors.New("pilot requires HTTPS DNS origins outside loopback")
		}
		u, err := url.Parse(*v)
		if err != nil {
			return config{}, errors.New("invalid pilot origin")
		}
		p.hosts[i] = u.Host
	}
	return cfg, nil
}

// Bind all listeners before accepting requests. A failure on any listener
// stops the workspace, including the loopback health check.
func serveWorkspace(ctx context.Context, servers []*http.Server, ready ...func()) (err error) {
	var listeners []net.Listener
	for _, srv := range servers {
		ln, e := net.Listen("tcp", srv.Addr)
		if e != nil {
			for _, bound := range listeners {
				err = errors.Join(err, bound.Close())
			}
			return errors.Join(e, err)
		}
		listeners = append(listeners, ln)
	}
	requests, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan error, len(servers))
	for i, srv := range servers {
		srv.BaseContext = func(net.Listener) context.Context { return requests }
		go func() { results <- srv.Serve(listeners[i]) }()
	}
	for _, fn := range ready {
		fn()
	}
	remaining := len(servers)
	select {
	case err = <-results:
		remaining--
	case <-ctx.Done():
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, srv := range servers {
		if e := srv.Shutdown(shutdown); e != nil {
			err = errors.Join(err, e, srv.Close())
		}
	}
	for range remaining {
		if e := <-results; !errors.Is(e, http.ErrServerClosed) {
			err = errors.Join(err, e)
		}
	}
	return err
}
