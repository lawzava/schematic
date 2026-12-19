package builderaccess

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

var errNotLocal = errors.New("not a verified local workspace: use -auth passkey for protected data or choose a fresh local directory")

// Revision zero is reserved for a fresh local workspace. Invite and Recover
// replace this handle and increment the revision in the same statement.
const localBuilder = `id=1 AND revision=0 AND handle GLOB 'local:?*'
 AND credentials IS NULL AND invite IS NULL AND expires=0 AND NOT EXISTS(SELECT 1 FROM guest)`

func localHandle(db *sql.DB) string {
	var handle string
	if db.QueryRow("SELECT handle FROM builder WHERE "+localBuilder).Scan(&handle) != nil {
		return ""
	}
	return handle
}

func checkLocal(db *sql.DB, local bool) error {
	if local {
		if localHandle(db) == "" {
			return errNotLocal
		}
		return nil
	}
	// A stray flag or a second launch must not convert a working installation.
	var marked bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM builder WHERE " + localBuilder + ")").Scan(&marked); err != nil {
		return err
	}
	if marked {
		return errors.New("local workspace: use -auth local, or stop the server and run schematic invite to switch permanently to passkeys")
	}
	return nil
}

func directLocal(r *http.Request) bool {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !peer.Addr().IsLoopback() {
		return false
	}
	for k := range r.Header {
		name := strings.ToLower(k)
		if strings.Contains(name, "forwarded") || strings.Contains(name, "proxy") || strings.HasPrefix(name, "x-original-") {
			return false
		}
		switch name {
		case "via", "x-real-ip", "x-client-ip", "cf-connecting-ip", "true-client-ip", "x-rewrite-url":
			return false
		}
	}
	return true
}

func (s *Service) localFetch(r *http.Request) bool {
	if len(r.Header.Values("Sec-Fetch-Mode")) > 1 {
		return false
	}
	return len(r.Header.Values("Sec-Fetch-Site")) == 1 && r.Header.Get("Sec-Fetch-Site") == "same-origin" &&
		(len(r.Header.Values("Origin")) == 0 || fromEditor(r, s.editor.String()))
}

func (s *Service) localSession(w http.ResponseWriter, r *http.Request) {
	mode := r.Header.Get("Sec-Fetch-Mode")
	if r.Method != "GET" || r.URL.RequestURI() != "/api/access/session" || !s.localFetch(r) ||
		mode != "" && mode != "cors" && mode != "same-origin" {
		w.WriteHeader(403)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	handle := localHandle(s.db)
	if handle == "" {
		w.WriteHeader(401)
		return
	}
	if s.sessions[readCookie(r, s.editor, "builder")].handle != handle {
		token := rand.Text()
		makeRoom(s.sessions, maxSessions, func(v session) (bool, time.Time) { return false, v.expires })
		s.sessions[token] = session{handle, s.now().Add(sessionTTL)}
		writeCookie(w, s.editor, "builder", token, sessionTTL)
	}
	w.Header().Set("X-Schematic-Access", "local")
	w.WriteHeader(204)
}
