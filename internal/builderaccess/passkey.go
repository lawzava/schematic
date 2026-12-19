package builderaccess

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

const (
	challengeTTL = 2 * time.Minute
	sessionTTL   = 12 * time.Hour
	maxPending   = 128
	maxSessions  = 64
)

type ceremony struct {
	data         *webauthn.SessionData
	registration bool
	parent       string
	expires      time.Time
}

func (s *Service) access(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" && r.URL.Path == "/api/access/preview" {
		s.authorizePreview(w, r)
		return
	}
	if s.local {
		s.localSession(w, r)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		w.WriteHeader(400)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/api/access/session" {
		if s.guest != nil && s.validEnrollment(readCookie(r, s.editor, "enrollment")) {
			w.Header().Set("X-Schematic-Enrollment", "pending")
		}
		if s.signedIn(r) {
			w.WriteHeader(204)
		} else {
			// A signed-out visit is a normal boot state, not an API failure.
			w.Header().Set("X-Schematic-Access", "signed-out")
			w.WriteHeader(http.StatusOK)
		}
		return
	}
	if r.Method != "POST" || !fromEditor(r, s.editor.String()) {
		w.WriteHeader(403)
		return
	}
	if r.URL.Path == "/api/access/logout" {
		s.mu.Lock()
		delete(s.sessions, readCookie(r, s.editor, "builder"))
		s.mu.Unlock()
		writeCookie(w, s.editor, "builder", "", 0)
		w.WriteHeader(204)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		w.WriteHeader(415)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
	if err != nil || !json.Valid(body) {
		w.WriteHeader(400)
		return
	}
	if s.guest != nil {
		s.lifecycle.RLock()
		defer s.lifecycle.RUnlock()
		if !s.active() {
			w.WriteHeader(403)
			return
		}
	}
	switch r.URL.Path {
	case "/api/access/register/begin", "/api/access/login/begin":
		var in struct {
			Invite string `json:"invite"`
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
			w.WriteHeader(400)
			return
		}
		s.begin(w, r, in.Invite, r.URL.Path == "/api/access/register/begin")
	case "/api/access/register/finish", "/api/access/login/finish":
		s.finish(w, r, body, r.URL.Path == "/api/access/register/finish")
	default:
		w.WriteHeader(404)
	}
}

func (s *Service) begin(w http.ResponseWriter, r *http.Request, invite string, registration bool) {
	b, err := s.load()
	if err != nil {
		w.WriteHeader(401)
		return
	}
	c := ceremony{registration: registration, expires: s.now().Add(challengeTTL)}
	var options any
	if registration {
		if len(b.keys) == 0 {
			if s.guest != nil && invite == "" {
				invite = readCookie(r, s.editor, "enrollment")
			}
			if !b.invited(invite, s.now()) {
				w.WriteHeader(401)
				return
			}
		} else {
			if invite != "" || !s.signedIn(r) {
				w.WriteHeader(401)
				return
			}
			c.parent = readCookie(r, s.editor, "builder")
		}
		options, c.data, err = s.wa.BeginRegistration(b, webauthn.WithExclusions(b.keys.CredentialDescriptors()),
			webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired))
	} else {
		options, c.data, err = s.wa.BeginLogin(b)
	}
	if err != nil {
		w.WriteHeader(401)
		return
	}
	id := rand.Text()
	s.mu.Lock()
	s.prune()
	makeRoom(s.pending, maxPending, func(c ceremony) (bool, time.Time) { return false, c.expires })
	s.pending[id] = c
	s.mu.Unlock()
	writeCookie(w, s.editor, "ceremony", id, challengeTTL)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(options)
}

func (s *Service) finish(w http.ResponseWriter, r *http.Request, body []byte, registration bool) {
	id := readCookie(r, s.editor, "ceremony")
	s.mu.Lock()
	c, ok := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	writeCookie(w, s.editor, "ceremony", "", 0)
	if !ok || registration != c.registration || !s.now().Before(c.expires) {
		w.WriteHeader(401)
		return
	}
	b, err := s.load()
	if err != nil || !bytes.Equal(b.WebAuthnID(), c.data.UserID) || !s.verify(&b, c, body) {
		w.WriteHeader(401)
		return
	}
	token := rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	if c.parent != "" && (readCookie(r, s.editor, "builder") != c.parent || s.sessions[c.parent].handle != b.handle) {
		w.WriteHeader(401)
		return
	}
	if !s.now().Before(c.expires) || !s.save(b) {
		w.WriteHeader(401)
		return
	}
	for k, v := range s.sessions {
		if v.handle != b.handle {
			delete(s.sessions, k)
		}
	}
	delete(s.sessions, readCookie(r, s.editor, "builder"))
	makeRoom(s.sessions, maxSessions, func(v session) (bool, time.Time) { return false, v.expires })
	s.sessions[token] = session{b.handle, s.now().Add(sessionTTL)}
	if s.guest != nil && registration {
		writeCookie(w, s.editor, "enrollment", "", 0)
	}
	writeCookie(w, s.editor, "builder", token, sessionTTL)
	w.WriteHeader(204)
}

func (s *Service) verify(b *builder, c ceremony, body []byte) bool {
	if c.registration {
		if (len(b.keys) == 0) != (c.parent == "") {
			return false
		}
		p, err := protocol.ParseCredentialCreationResponseBytes(body)
		if err != nil || p.Response.CollectedClientData.Origin != s.editor.String() {
			return false
		}
		key, err := s.wa.CreateCredential(*b, *c.data, p)
		if err != nil {
			return false
		}
		for _, k := range b.keys {
			if bytes.Equal(k.ID, key.ID) {
				return false
			}
		}
		b.keys = append(b.keys, *key)
		return true
	}
	p, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil || p.Response.CollectedClientData.Origin != s.editor.String() {
		return false
	}
	key, err := s.wa.ValidateLogin(*b, *c.data, p)
	if err != nil || key.Authenticator.CloneWarning {
		return false
	}
	for i, k := range b.keys {
		if bytes.Equal(k.ID, key.ID) {
			b.keys[i] = *key
			return true
		}
	}
	return false
}
