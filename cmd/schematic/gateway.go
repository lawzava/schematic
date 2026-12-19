package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

const (
	pilotEditor = iota
	pilotPreview
	pilotLive
)

const ingressHeader = "X-Schematic-Ingress"

// Loopback is reachable by other processes, including local browsers.
// Guard static files as well as API routes, and remove the private header
// before any app handler runs. Caddy starts empty (404 only).
func privateRoutes(key string, load func([]byte) error) func([]byte) error {
	return func(data []byte) error {
		var cfg map[string]any
		if err := json.Unmarshal(data, &cfg); err != nil {
			return err
		}
		apps, _ := cfg["apps"].(map[string]any)
		httpApp, _ := apps["http"].(map[string]any)
		servers, _ := httpApp["servers"].(map[string]any)
		if len(servers) != 2 {
			return errors.New("expected private preview and live listeners")
		}
		for _, name := range []string{"apps", "prod"} {
			server, _ := servers[name].(map[string]any)
			routes, ok := server["routes"].([]any)
			if !ok {
				return errors.New("missing private routes")
			}
			match := map[string]any{"header": map[string][]string{ingressHeader: {key}}}
			deny := map[string]any{"match": []any{map[string]any{"not": []any{match}}}, "handle": []any{map[string]any{"handler": "static_response", "status_code": 403}}}
			strip := map[string]any{"handle": []any{map[string]any{"handler": "headers", "request": map[string]any{"delete": []string{ingressHeader}}}}}
			server["routes"] = append([]any{deny, strip}, routes...)
		}
		data, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		return load(data)
	}
}

func appProxy(origin, target, key string, pilot bool) http.Handler {
	u, _ := url.Parse(origin)
	host := u.Host
	// Browsers share cookies across ports. Namespace app sessions by the
	// validated external port, not the internal listener shared by all pilots.
	// This prevents accidental mixing, not access by a hostile same-host site.
	_, port, _ := net.SplitHostPort(host)
	cookiePrefix := "pilot_" + port + "_"
	upstream := &url.URL{Scheme: "http", Host: target}
	proxy := &httputil.ReverseProxy{
		ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(upstream)
			pr.Out.Host = host
			pr.Out.Header.Set(ingressHeader, key)
			pr.Out.Header.Del("X-Real-IP")
			pr.Out.Header.Del("Proxy-Authorization")
			pr.Out.Trailer = nil
			if !pilot {
				return
			}
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("Cookie")
			for _, c := range pr.In.Cookies() {
				if name, ok := strings.CutPrefix(c.Name, cookiePrefix); ok && name != "" {
					c.Name = name
					pr.Out.AddCookie(c)
				}
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if !pilot {
				return nil
			}
			for _, location := range resp.Header.Values("Location") {
				u, err := url.Parse(location)
				if err != nil || u.IsAbs() || u.Host != "" || location == "" || strings.TrimSpace(location) != location ||
					strings.HasPrefix(location, "//") || strings.Contains(location, `\`) {
					return errors.New("expected local redirect")
				}
			}
			// Prefix only the name so paths, expiry and auth flags stay intact.
			for i, value := range resp.Header.Values("Set-Cookie") {
				resp.Header["Set-Cookie"][i] = cookiePrefix + value
			}
			return nil
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host || r.URL.IsAbs() || r.Method == http.MethodConnect || r.Header.Get("Upgrade") != "" {
			http.Error(w, "unexpected request", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}
