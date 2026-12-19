package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"

	"github.com/lawzava/schematic/reconcile/caddy"
)

// newUpstreamKey returns a fresh per-boot key for the internal listeners
// (issue #67): 32 random bytes, hex encoded. It is kept in memory only.
func newUpstreamKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// guardUpstream serves only requests that embedded Caddy forwarded. The
// internal listeners trust the X-Schematic-* headers Caddy stamps (consumer,
// environment, route, mount, client), and any local process can reach their
// loopback port, so a request must carry the per-boot key that only Caddy's
// in-memory config holds. The key is removed before next sees the request.
func guardUpstream(key string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Values(caddy.HeaderUpstreamKey)
		r.Header.Del(caddy.HeaderUpstreamKey)
		if key == "" || len(got) != 1 || subtle.ConstantTimeCompare([]byte(got[0]), []byte(key)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
