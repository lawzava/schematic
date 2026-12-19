package invitations

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	cookieName  = "__Host-schematic-claim"
	unavailable = "unavailable"
	invalid     = "invalid"
)

func randomText(text string) bool {
	return len(text) == 26 && strings.Trim(text, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == ""
}

func browserID(r *http.Request) string {
	cookies := r.CookiesNamed(cookieName)
	if len(cookies) != 1 || !randomText(cookies[0].Value) {
		return ""
	}
	return cookies[0].Value
}

func (s *Service) Session(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Schematic-Invitations", "enabled")
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return
	}
	if browserID(r) == "" {
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: rand.Text(), Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 31 * 86400})
	}
}

func decode(w http.ResponseWriter, r *http.Request, in any) bool {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || kind != "application/json" {
		return false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	var fields map[string]any
	if err != nil || json.Unmarshal(data, &fields) != nil || json.Unmarshal(data, in, json.RejectUnknownMembers(true)) != nil {
		return false
	}
	for _, v := range fields {
		if v == nil {
			return false
		}
	}
	return true
}

func validName(v string) bool {
	if v == "" || utf8.RuneCountInString(v) > 80 {
		return false
	}
	for _, r := range v {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// One counter per active, operator-created link seen this minute. Malformed
// requests and unknown or inactive digests share the empty key.
func (s *Service) joinBudget(linkID, code string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now := s.now(); !now.Before(s.window) {
		s.window = now.Add(time.Minute)
		s.attempts = make(map[string]int)
	}
	if s.attempts[linkID] >= 120 {
		return "busy"
	}
	s.attempts[linkID]++
	return code
}

// ServeHTTP is mounted only behind the editor's exact Host, Origin and
// passkey gates. The editor exempts only /join from the passkey check.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	out, code := s.handle(ctx, w, r)
	if code != "" {
		status := 409
		switch code {
		case invalid:
			status = 400
		case "cookie":
			status = 403
		case "missing":
			status = 404
		case "inactive":
			status = 410
		case "busy":
			status = 429
		case unavailable:
			status = 503
		}
		w.WriteHeader(status)
		out = map[string]string{"code": code}
	}
	json.MarshalWrite(w, out)
}

func (s *Service) handle(ctx context.Context, w http.ResponseWriter, r *http.Request) (any, string) {
	if r.URL.RequestURI() != r.URL.Path {
		return nil, invalid
	}
	if r.Method == "GET" && r.URL.Path == "/api/invitations" {
		return s.dashboard(ctx)
	}
	if r.Method != "POST" {
		return nil, invalid
	}
	switch r.URL.Path {
	case "/api/invitations/join":
		id := browserID(r)
		if id == "" {
			return nil, "cookie"
		}
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(5 * time.Second))
		var in struct {
			Token string `json:"token"`
			Name  string `json:"name"`
		}
		if !decode(w, r, &in) || !randomText(in.Token) || !validName(strings.TrimSpace(in.Name)) {
			return nil, s.joinBudget("", invalid)
		}
		return s.join(ctx, in.Token, id, strings.TrimSpace(in.Name))
	case "/api/invitations/create":
		var in struct {
			Label   string `json:"label"`
			MaxUses int    `json:"maxUses"`
			TTLDays int    `json:"ttlDays"`
		}
		in.TTLDays = 7
		if !decode(w, r, &in) || !validName(strings.TrimSpace(in.Label)) || in.MaxUses < 0 || in.TTLDays < 1 || in.TTLDays > 30 {
			return nil, invalid
		}
		token := rand.Text()
		hash := sha256.Sum256([]byte(token))
		expires := s.now().Add(time.Duration(in.TTLDays) * 24 * time.Hour)
		_, err := s.db.ExecContext(ctx, `INSERT INTO links(id,digest,label,max_uses,expires) VALUES(?,?,?,?,?)`, rand.Text(), hash[:], strings.TrimSpace(in.Label), in.MaxUses, expires.Unix())
		if err != nil {
			return nil, unavailable
		}
		return map[string]string{"token": token}, ""
	case "/api/invitations/revoke":
		var in struct {
			ID string `json:"id"`
		}
		if !decode(w, r, &in) || !randomText(in.ID) {
			return nil, invalid
		}
		res, err := s.db.ExecContext(ctx, "UPDATE links SET revoked=1 WHERE id=?", in.ID)
		if err != nil {
			return nil, unavailable
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, unavailable
		}
		if n == 0 {
			return nil, "missing"
		}
	case "/api/invitations/member":
		var in struct {
			ID         string `json:"id"`
			Action     string `json:"action"`
			DailyCalls *int   `json:"dailyCalls"`
		}
		if !decode(w, r, &in) || !randomText(in.ID) {
			return nil, invalid
		}
		cmd := command{Action: in.Action}
		switch in.Action {
		case "limit":
			if in.DailyCalls == nil || *in.DailyCalls < 0 {
				return nil, invalid
			}
			cmd.DailyCalls = *in.DailyCalls
		case "suspend", "resume", "retire":
		default:
			return nil, invalid
		}
		var origin string
		err := s.db.QueryRowContext(ctx, "SELECT origin,assignment FROM members WHERE id=?", in.ID).Scan(&origin, &cmd.Assignment)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "missing"
		}
		if err != nil {
			return nil, unavailable
		}
		if _, code := s.control(ctx, origin, cmd); code != "" {
			return nil, code
		}
	default:
		return nil, "missing"
	}
	return map[string]bool{"ok": true}, ""
}
