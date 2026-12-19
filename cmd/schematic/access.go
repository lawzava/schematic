package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lawzava/schematic/internal/builderaccess"
)

func enrollment(command string, args []string, getenv func(string) string, out io.Writer) error {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("data", getenv("SCHEMATIC_DATA"), "workspace directory")
	var confirmed bool
	if command == "recover" {
		fs.BoolVar(&confirmed, "confirm-identity", false, "manually verified the builder's identity")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *dir == "" {
		return fmt.Errorf("usage: schematic %s -data <workspace directory>", command)
	}
	issue := builderaccess.Invite
	if command == "recover" {
		if !confirmed {
			return errors.New("manually verify the builder's identity outside Schematic, then pass -confirm-identity to revoke all passkeys and sessions")
		}
		issue = builderaccess.Recover
	}
	code, err := issue(*dir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, code)
	return err
}

// Keep the public bindings separate from the two Caddy listeners. Even
// with one app port, live traffic goes only to the prod-only route table.
type bindings struct{ editor, preview, live string }

func (c *config) installation() (bindings, error) {
	b := bindings{c.Addr, c.AppsAddr, c.ProdAddr}
	if c.Pilot != nil {
		b = bindings{":9080", ":9081", ":9082"}
	}
	if c.EditorURL == "" {
		c.EditorURL = "http://localhost" + listenerPort(b.editor)
	}
	if c.AppsURL == "" {
		c.AppsURL = "http://preview.localhost" + listenerPort(b.preview)
	}
	if c.ProdURL == "" {
		port := listenerPort(b.live)
		if b.live == "" {
			port = listenerPort(b.preview)
		}
		c.ProdURL = "http://live.localhost" + port
	}
	live, err := url.Parse(c.ProdURL)
	if err != nil || !validOrigin(c.ProdURL) || live.Host != strings.ToLower(live.Host) || strings.HasSuffix(live.Hostname(), ".") || net.ParseIP(live.Hostname()) != nil ||
		!(live.Scheme == "https" && hostedOrigin(c.ProdURL) != "" || live.Scheme == "http" && strings.HasSuffix(live.Hostname(), ".localhost")) {
		return b, errors.New("live requires an HTTPS DNS origin or a local .localhost origin")
	}
	for _, raw := range []string{c.EditorURL, c.AppsURL} {
		u, err := url.Parse(raw)
		if err != nil || strings.EqualFold(u.Hostname(), live.Hostname()) {
			return b, errors.New("editor, preview and live require distinct hostnames")
		}
	}
	if b.preview == "" {
		return b, nil
	}
	c.ingressKey, err = newUpstreamKey()
	if err != nil {
		return b, err
	}
	// Reserve both together so the OS cannot select the same address twice.
	for _, addr := range []*string{&c.AppsAddr, &c.ProdAddr} {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return b, err
		}
		defer ln.Close()
		*addr = ln.Addr().String()
	}
	return b, nil
}

func (b bindings) servers(c config, access *builderaccess.Service, app http.Handler) []*http.Server {
	server := func(addr string, h http.Handler) *http.Server {
		return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute, DisableGeneralOptionsHandler: true}
	}
	var operator builderaccess.Invitations
	if c.invitations != nil {
		operator = c.invitations
	}
	editor := access.EditorWithInvitations(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The MCP SDK expects a local authority on loopback. Only translate
		// after Editor has verified the external Host and operator token.
		if r.URL.Path == "/mcp" {
			r.Host = "localhost"
		}
		app.ServeHTTP(w, r)
	}), operator)
	servers := []*http.Server{server(b.editor, editor)}
	if c.Pilot != nil {
		// Keep container health checks on the original loopback port, without a second editor.
		servers = append(servers, server(c.Addr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/health" || r.URL.Path == "/api/ready" {
				editor.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
		})))
	}
	if b.preview == "" {
		return servers
	}
	preview := access.Preview(appProxy(c.AppsURL, c.AppsAddr, c.ingressKey, c.Pilot != nil))
	live := access.Live(appProxy(c.ProdURL, c.ProdAddr, c.ingressKey, c.Pilot != nil))
	if b.live == "" {
		u, _ := url.Parse(c.ProdURL)
		return append(servers, server(b.preview, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host == u.Host {
				live.ServeHTTP(w, r)
				return
			}
			preview.ServeHTTP(w, r)
		})))
	}
	return append(servers, server(b.preview, preview), server(b.live, live))
}
