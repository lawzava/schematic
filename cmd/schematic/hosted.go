package main

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

func validProjectName(name string) bool {
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > 80 || strings.TrimSpace(name) == "" {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// The operator owns volume persistence and TLS termination. These checks
// catch accidental use of the local defaults before opening any stores.
func (c config) validateHosted() error {
	if dir := filepath.Clean(c.DataDir); !filepath.IsAbs(dir) || dir == filepath.Dir(dir) {
		return fmt.Errorf("-hosted requires an absolute, dedicated -data directory below the volume root")
	}
	if c.FakeLLM {
		return fmt.Errorf("-hosted cannot use -fake-llm")
	}
	ports := make(map[string]bool)
	for _, addr := range []string{c.Addr, c.AppsAddr, c.ProdAddr} {
		host, _, _ := net.SplitHostPort(addr)
		port := listenerPort(addr)
		if !net.ParseIP(host).IsLoopback() || port == "" || ports[port] {
			return fmt.Errorf("-hosted requires -addr, -apps-addr and -prod-addr on loopback IPs with three distinct ports (1 to 65535)")
		}
		ports[port] = true
	}
	apps, prod := hostedOrigin(c.AppsURL), hostedOrigin(c.ProdURL)
	editor := hostedOrigin(c.EditorURL)
	if editor == "" || !validOrigin(c.EditorURL) || editor == apps || editor == prod || apps == "" || prod == "" || apps == prod {
		return fmt.Errorf("-hosted requires distinct HTTPS origins for editor, preview and live")
	}
	return nil
}

// After validOrigin, compare browser ports, not internal listener ports.
func hostedOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return ""
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Is6() != strings.HasPrefix(u.Host, "[") {
			return ""
		}
		host = ip.String()
	} else {
		host, err = idna.Lookup.ToASCII(host)
		if err != nil || strings.ContainsAny(u.Host, "[]") || host == "" || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
			return ""
		}
	}
	port := listenerPort(u.Host)
	if port == "" {
		port = ":443"
	}
	return net.JoinHostPort(strings.ToLower(host), strings.TrimPrefix(port, ":"))
}
