package caddy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	caddyv2 "github.com/caddyserver/caddy/v2"

	// Only the modules Build can emit, not caddy/modules/standard.
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/encode"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/encode/gzip"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/encode/zstd"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/fileserver"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/headers"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/reverseproxy"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/rewrite"
	_ "github.com/caddyserver/caddy/v2/modules/caddytls"
	_ "github.com/caddyserver/caddy/v2/modules/filestorage"
)

var (
	// ErrRunning is returned by Start when an embedded instance already runs.
	ErrRunning = errors.New("caddy: server already running")
	// ErrNotOwner is returned by Load and Stop on a Server that did not start
	// the running instance.
	ErrNotOwner = errors.New("caddy: another Server owns the running instance")
)

// Caddy keeps its running config in process-global state, so ownership and the
// last loaded config are global too, all guarded by one mutex.
var (
	global   sync.Mutex
	owner    *Server
	lastLoad []byte
)

// Server is a handle on the embedded Caddy instance. The zero value is ready
// to use. Config changes are whole-config replacements through caddy.Load.
// Only the Server that started the instance can reload or stop it; the first
// Start or Load on an idle process takes ownership until Stop.
type Server struct {
	loads int // caddy.Load calls made by this Server, for tests; guarded by global
}

// Start begins serving an empty system (every request is 404) on opts.Listen,
// so a later Load only swaps routes. It fails with ErrRunning if any Server
// already runs the embedded instance.
func (s *Server) Start(opts Options) error {
	cfg, err := BuildAll(opts)
	if err != nil {
		return err
	}
	global.Lock()
	defer global.Unlock()
	if owner != nil {
		return ErrRunning
	}
	return s.loadLocked(cfg)
}

// Load replaces the whole running config with cfg, starting Caddy if it is
// idle. Loading bytes equal to the last successfully loaded config does
// nothing. It returns ErrNotOwner if another Server runs the instance.
func (s *Server) Load(cfg []byte) error {
	global.Lock()
	defer global.Unlock()
	if owner != nil && owner != s {
		return ErrNotOwner
	}
	if owner == s && bytes.Equal(cfg, lastLoad) {
		return nil
	}
	return s.loadLocked(cfg)
}

func (s *Server) loadLocked(cfg []byte) error {
	s.loads++
	if err := caddyv2.Load(cfg, true); err != nil {
		return err
	}
	owner = s
	lastLoad = bytes.Clone(cfg)
	return nil
}

// Stop shuts Caddy down and releases its listeners. It is a no-op when idle
// and returns ErrNotOwner if another Server runs the instance.
func (s *Server) Stop() error {
	global.Lock()
	defer global.Unlock()
	if owner == nil {
		return nil
	}
	if owner != s {
		return ErrNotOwner
	}
	last := lastLoad
	owner, lastLoad = nil, nil
	if err := caddyv2.Stop(); err != nil {
		return err
	}
	return waitClosed(last)
}

// waitClosed blocks until the TCP listeners in cfg refuse connections. Caddy
// closes them from shutdown goroutines that may still be running when Stop
// returns, and callers expect the port to be free after Server.Stop.
func waitClosed(cfg []byte) error {
	var c struct {
		Apps struct {
			HTTP struct {
				Servers map[string]struct {
					Listen []string `json:"listen"`
				} `json:"servers"`
			} `json:"http"`
		} `json:"apps"`
	}
	if json.Unmarshal(cfg, &c) != nil {
		return nil
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, srv := range c.Apps.HTTP.Servers {
		for _, addr := range srv.Listen {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				continue // not host:port (for example a unix socket)
			}
			if host == "" {
				host = "127.0.0.1"
			}
			target := net.JoinHostPort(host, port)
			for {
				conn, err := net.DialTimeout("tcp", target, 100*time.Millisecond)
				if err != nil {
					break
				}
				_ = conn.Close()
				if time.Now().After(deadline) {
					return fmt.Errorf("caddy: %s still accepting connections after Stop", addr)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
	return nil
}
