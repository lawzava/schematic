// Package builderaccess protects one workspace's editor and private preview.
// Published applications must not be wrapped in either handler.
package builderaccess

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"golang.org/x/net/publicsuffix"
	_ "modernc.org/sqlite"
)

type Config struct {
	DataDir                     string
	EditorOrigin, PreviewOrigin string
	// SHA-256 of the operator's random bearer token. Zero disables MCP.
	MCPDigest [32]byte
	Guest     *GuestConfig
	Local     bool
}

type Service struct {
	db              *sql.DB
	wa              *webauthn.WebAuthn
	editor, preview *url.URL
	mcp             [32]byte
	now             func() time.Time
	guest           *GuestConfig
	local           bool
	// Serialize control transitions with passkey ceremonies, not app traffic.
	lifecycle     sync.RWMutex
	traffic       context.Context
	cancelTraffic context.CancelFunc

	// One serving process. Restart closes every session. Every protected
	// request also checks the durable user handle, rotated by Recover.
	mu               sync.Mutex
	pending          map[string]ceremony
	sessions         map[string]session
	grants, previews map[string]permit
}

type session struct {
	handle  string
	expires time.Time
}

type permit struct {
	parent, target, request string
	expires                 time.Time
}

func origin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	invalid := errors.New("expected a canonical HTTPS DNS origin (HTTP only for localhost)")
	if err != nil || u.User != nil || raw != u.Scheme+"://"+u.Host || u.Host != strings.ToLower(u.Host) || strings.HasSuffix(u.Host, ":") {
		return nil, invalid
	}
	host := u.Hostname()
	for _, c := range host {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return nil, invalid
		}
	}
	if protocol.ValidateRPID(host) != nil || strings.HasSuffix(host, ".") || strings.ContainsAny(u.Host, "[]") || len(host) > 253 {
		return nil, invalid
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return nil, invalid
		}
	}
	// Browsers interpret numeric final labels as IPv4, including abbreviated forms.
	last := host[strings.LastIndexByte(host, '.')+1:]
	if strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x") && strings.Trim(last[2:], "0123456789abcdef") == "" {
		return nil, invalid
	}
	if host != "localhost" && !strings.HasSuffix(host, ".localhost") {
		if u.Scheme != "https" {
			return nil, invalid
		}
		if _, err := publicsuffix.EffectiveTLDPlusOne(host); err != nil {
			return nil, invalid
		}
	} else if u.Scheme != "https" && u.Scheme != "http" {
		return nil, invalid
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != port || u.Scheme == "https" && n == 443 || u.Scheme == "http" && n == 80 {
			return nil, invalid
		}
	}
	return u, nil
}

func Open(cfg Config) (*Service, error) {
	editor, err := origin(cfg.EditorOrigin)
	if err != nil {
		return nil, err
	}
	preview, err := origin(cfg.PreviewOrigin)
	if err != nil {
		return nil, err
	}
	if editor.Hostname() == preview.Hostname() {
		return nil, errors.New("editor and preview require distinct hostnames")
	}
	timeout := webauthn.TimeoutConfig{Timeout: challengeTTL, Enforce: true}
	wa, err := webauthn.New(&webauthn.Config{
		RPDisplayName:          "Schematic",
		RPID:                   editor.Hostname(),
		RPOrigins:              []string{cfg.EditorOrigin},
		Timeouts:               webauthn.TimeoutsConfig{Registration: timeout, Login: timeout},
		AuthenticatorSelection: protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired},
	})
	if err != nil {
		return nil, err
	}
	if cfg.Guest != nil {
		if err := cfg.Guest.validate(); err != nil {
			return nil, err
		}
	}
	if cfg.Local && (cfg.Guest != nil || editor.Scheme != "http" || editor.Hostname() != "localhost" ||
		preview.Scheme != "http" || preview.Hostname() != "preview.localhost") {
		return nil, errors.New("local access requires a standalone localhost installation")
	}
	db, err := database(cfg.DataDir, cfg.Guest != nil, cfg.Local)
	if err != nil {
		return nil, err
	}
	if err := checkRole(db, cfg.Guest != nil); err != nil {
		db.Close()
		if cfg.Local {
			return nil, errors.Join(errNotLocal, err)
		}
		return nil, err
	}
	if err := checkLocal(db, cfg.Local); err != nil {
		db.Close()
		return nil, err
	}
	var traffic context.Context
	var cancel context.CancelFunc
	if cfg.Guest != nil {
		cfg.MCPDigest = [32]byte{}
		traffic, cancel = context.WithCancel(context.Background())
	}
	return &Service{
		guest:   cfg.Guest,
		local:   cfg.Local,
		traffic: traffic, cancelTraffic: cancel,
		db: db, wa: wa, editor: editor, preview: preview, mcp: cfg.MCPDigest, now: time.Now,
		pending:  make(map[string]ceremony),
		sessions: make(map[string]session),
		grants:   make(map[string]permit),
		previews: make(map[string]permit),
	}, nil
}

func (s *Service) Close() error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if s.cancelTraffic != nil {
		s.cancelTraffic()
	}
	return s.db.Close()
}

func database(root string, guest, local bool) (*sql.DB, error) {
	if root == "" {
		return nil, errors.New("workspace data directory required")
	}
	dir, err := filepath.Abs(filepath.Join(root, "builder-access"))
	if err != nil {
		return nil, err
	}
	if local {
		// Desktop home and temp paths may contain links. Resolve only the
		// parent, never the workspace, access directory or database itself.
		data := filepath.Dir(dir)
		parent := filepath.Dir(data)
		if err := os.MkdirAll(parent, 0700); err != nil {
			return nil, err
		}
		parent, err = filepath.EvalSymlinks(parent)
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(parent, filepath.Base(data), "builder-access")
	}
	if guest || local {
		fresh, err := freshGuestDir(filepath.Dir(dir))
		if err != nil {
			if local {
				return nil, errors.Join(errors.New("local workspace must be a real, accessible directory"), err)
			}
			return nil, err
		}
		if !fresh {
			db, err := existingGuestDB(dir)
			if local && err != nil {
				return nil, errNotLocal
			}
			return db, err
		}
		// Claim the access directory exclusively before creating the database.
		if err := os.Mkdir(dir, 0700); err != nil {
			return nil, err
		}
	} else if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := openAccessDB(dir, "rwc")
	if err != nil {
		return nil, err
	}
	// A protected startup can race the initial directory claim. Never add
	// a local handle to a schema initialized by another process.
	create := "CREATE TABLE IF NOT EXISTS"
	if local {
		create = "CREATE TABLE"
	}
	tx, err := db.Begin()
	if err != nil {
		db.Close()
		return nil, err
	}
	_, err = tx.Exec(create + ` builder (
 id INTEGER PRIMARY KEY CHECK(id=1), handle TEXT NOT NULL, revision INTEGER NOT NULL,
 credentials BLOB, invite BLOB, expires INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS guest (
 id INTEGER PRIMARY KEY CHECK(id=1), assignment TEXT NOT NULL, state TEXT NOT NULL, daily INTEGER NOT NULL)`)
	if err == nil && guest {
		_, err = tx.Exec(`INSERT INTO guest SELECT 1,'','available',0 WHERE NOT EXISTS(SELECT 1 FROM builder)`)
	}
	if err == nil && local {
		_, err = tx.Exec(`INSERT INTO builder SELECT 1,?,0,NULL,NULL,0 WHERE NOT EXISTS(SELECT 1 FROM guest)`, "local:"+rand.Text())
	}
	if err == nil {
		err = tx.Commit()
	} else {
		tx.Rollback()
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func openAccessDB(dir, mode string) (*sql.DB, error) {
	dsn := url.URL{Scheme: "file", Path: filepath.Join(dir, "access.sqlite"), RawQuery: "_pragma=busy_timeout(5000)&mode=" + mode}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// Invite creates or replaces an outstanding invitation, never an enrolled
// builder. Deliver the returned code privately; do not log it or put it in a URL query.
func Invite(dataDir string) (string, error) { return issue(dataDir, false) }

// Recover is for operators only, after manual identity verification. Rotate
// the user handle and revoke all builder credentials and access atomically.
func Recover(dataDir string) (string, error) { return issue(dataDir, true) }

func issue(dir string, recovering bool) (string, error) {
	db, err := database(dir, false, false)
	if err != nil {
		return "", err
	}
	defer db.Close()
	return issueCode(db, recovering)
}

func issueCode(db *sql.DB, recovering bool) (string, error) {
	token := rand.Text()
	hash := sha256.Sum256([]byte(token))
	// NULL means a guest has never joined. An empty credential list revokes
	// all keys without clearing the joined latch, even after expiry or suspend.
	res, err := db.Exec(`INSERT INTO builder SELECT 1,?,1,NULL,?,?
 WHERE NOT EXISTS(SELECT 1 FROM guest)
 OR (? AND EXISTS(SELECT 1 FROM guest WHERE state='active' AND assignment<>'')
       AND EXISTS(SELECT 1 FROM builder WHERE credentials IS NOT NULL))
 ON CONFLICT(id) DO UPDATE SET handle=excluded.handle,revision=revision+1,
 credentials=CASE WHEN EXISTS(SELECT 1 FROM guest) THEN CAST('[]' AS BLOB) END,
 invite=excluded.invite,expires=excluded.expires
 WHERE credentials IS NULL OR ?`, rand.Text(), hash[:], time.Now().Add(15*time.Minute).Unix(), recovering, recovering)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return "", errors.New("builder already enrolled; manual recovery required")
	}
	return token, nil
}

type builder struct {
	handle            string
	revision, expires int64
	invite            []byte
	keys              webauthn.Credentials
}

func (b builder) WebAuthnID() []byte                         { return []byte(b.handle) }
func (b builder) WebAuthnName() string                       { return "builder" }
func (b builder) WebAuthnDisplayName() string                { return "Workspace builder" }
func (b builder) WebAuthnCredentials() []webauthn.Credential { return b.keys }

func (b builder) invited(code string, now time.Time) bool {
	h := sha256.Sum256([]byte(code))
	return now.Unix() < b.expires && subtle.ConstantTimeCompare(h[:], b.invite) == 1
}

func (s *Service) load() (builder, error) {
	var b builder
	var data []byte
	err := s.db.QueryRow(`SELECT handle,revision,credentials,invite,expires FROM builder WHERE id=1`).Scan(&b.handle, &b.revision, &data, &b.invite, &b.expires)
	if err == nil && data != nil {
		err = json.Unmarshal(data, &b.keys)
	}
	return b, err
}

// Compare-and-swap prevents a finish racing another finish or the live
// operator command from resurrecting an earlier set of credentials.
func (s *Service) save(b builder) bool {
	data, err := json.Marshal(b.keys)
	if err != nil {
		return false
	}
	res, err := s.db.Exec(`UPDATE builder SET credentials=?,revision=revision+1,invite=NULL,expires=0
 WHERE id=1 AND handle=? AND revision=? AND (invite IS NULL OR expires>?)`, data, b.handle, b.revision, s.now().Unix())
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}
