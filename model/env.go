package model

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Environment values and secrets (docs/block-catalog-and-model.md sections 7
// and 8). A value belongs to a project and an environment and has a name. It
// is plain text or a secret, never both. A secret is stored only as
// ciphertext in env_value.secret_ciphertext; its value never enters an
// operation, a snapshot, a generation, the timeline or a prompt. The model
// refers to a secret by name only.
//
// These are not operations: an operation payload is kept forever in the op
// log and shown on the timeline, a secret must not be. They change no
// revision either, so the draft plan is unaffected.

// MaxEnvValueBytes bounds one value or secret.
const MaxEnvValueBytes = 8 << 10

// ErrNoSealer is returned when a secret is stored or read on a store that was
// opened without a Sealer.
var ErrNoSealer = errors.New("model: secrets are not available: no encryption key is configured")

var envName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

// Sealer encrypts and decrypts secrets. aad is authenticated but not stored:
// the store binds each ciphertext to its project, environment and name.
type Sealer interface {
	Seal(plaintext, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// WithSealer enables secrets. Without it SetEnvSecret fails with ErrNoSealer.
func WithSealer(sl Sealer) Option { return func(s *Store) { s.sealer = sl } }

const keyBytes = 32

type gcmSealer struct{ aead cipher.AEAD }

// OpenKeyFile returns an AES-256-GCM Sealer whose key lives in the file at
// path (hex text, mode 0600). A missing file is created with a fresh random
// key; an existing file of the wrong shape is an error, never replaced, so a
// damaged key cannot silently orphan the stored secrets. Key rotation is out
// of scope: replacing the file makes the stored secrets unreadable until they
// are set again.
func OpenKeyFile(path string) (Sealer, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key := make([]byte, keyBytes)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			return OpenKeyFile(path) // another start created it first
		}
		if err != nil {
			return nil, fmt.Errorf("model: create key file: %w", err)
		}
		_, werr := f.WriteString(hex.EncodeToString(key) + "\n")
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			_ = os.Remove(path)
			return nil, fmt.Errorf("model: write key file: %w", werr)
		}
		return newGCM(key)
	}
	if err != nil {
		return nil, fmt.Errorf("model: read key file: %w", err)
	}
	if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("model: key file %s must not be readable by others; run chmod 600 on it", filepath.Base(path))
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(key) != keyBytes {
		return nil, fmt.Errorf("model: key file %s is damaged (want %d hex-encoded bytes)", filepath.Base(path), keyBytes)
	}
	return newGCM(key)
}

func newGCM(key []byte) (Sealer, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcmSealer{aead: aead}, nil
}

// Seal returns nonce || ciphertext.
func (g gcmSealer) Seal(plaintext, aad []byte) ([]byte, error) {
	nonce := make([]byte, g.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.aead.Seal(nonce, nonce, plaintext, aad), nil
}

func (g gcmSealer) Open(sealed, aad []byte) ([]byte, error) {
	n := g.aead.NonceSize()
	if len(sealed) < n+g.aead.Overhead() {
		return nil, errors.New("model: sealed secret is too short")
	}
	out, err := g.aead.Open(nil, sealed[:n], sealed[n:], aad)
	if err != nil {
		// No detail: it could only describe the key or the value.
		return nil, errors.New("model: cannot decrypt the secret with this key")
	}
	return out, nil
}

func envAAD(project, env, name string) []byte {
	return []byte("schematic/env_value\x00" + project + "\x00" + env + "\x00" + name)
}

// EnvEntry is one environment value as the API and the UI may show it: a
// plain value in full, a secret by name, a hint and the fact that it is set.
type EnvEntry struct {
	Name   string `json:"name"`
	Secret bool   `json:"secret"`
	// Value is set for a plain value only.
	Value string `json:"value,omitempty"`
	// Hint is "…" and the last four characters of a secret that is long
	// enough to hide them. A shorter secret has no hint.
	Hint string `json:"hint,omitempty"`
}

func checkEnvRef(env, name string) error {
	if env != "draft" && env != "prod" {
		return fmt.Errorf("%w: environment must be draft or prod", ErrInvalid)
	}
	if !envName.MatchString(name) {
		return fmt.Errorf("%w: a name starts with a letter and holds letters, digits and underscores (64 at most)", ErrInvalid)
	}
	return nil
}

func checkEnvValue(v string) error {
	if len(v) > MaxEnvValueBytes {
		return fmt.Errorf("%w: a value may be %d bytes at most", ErrInvalid, MaxEnvValueBytes)
	}
	if strings.ContainsRune(v, 0) {
		return fmt.Errorf("%w: a value cannot hold a NUL character", ErrInvalid)
	}
	return nil
}

func (s *Store) requireProject(ctx context.Context, id string) error {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM project WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: project %s", ErrNotFound, id)
	}
	return err
}

// SetEnvValue stores a plain value, replacing a value or secret of that name.
func (s *Store) SetEnvValue(ctx context.Context, project, env, name, value string) error {
	if err := checkEnvRef(env, name); err != nil {
		return err
	}
	if err := checkEnvValue(value); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.requireProject(ctx, project); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO env_value (project_id, env, key, value, secret_ciphertext) VALUES (?, ?, ?, ?, NULL)
		ON CONFLICT (project_id, env, key) DO UPDATE SET value = excluded.value, secret_ciphertext = NULL`, project, env, name, value)
	return err
}

// SetEnvSecret stores a secret encrypted, replacing a value or secret of that
// name. The plaintext is not kept anywhere.
func (s *Store) SetEnvSecret(ctx context.Context, project, env, name, plaintext string) error {
	if err := checkEnvRef(env, name); err != nil {
		return err
	}
	if err := checkEnvValue(plaintext); err != nil {
		return err
	}
	if plaintext == "" {
		return fmt.Errorf("%w: a secret cannot be empty", ErrInvalid)
	}
	if s.sealer == nil {
		return ErrNoSealer
	}
	sealed, err := s.sealer.Seal([]byte(plaintext), envAAD(project, env, name))
	if err != nil {
		return fmt.Errorf("model: encrypt the secret: %w", err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.requireProject(ctx, project); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO env_value (project_id, env, key, value, secret_ciphertext) VALUES (?, ?, ?, NULL, ?)
		ON CONFLICT (project_id, env, key) DO UPDATE SET value = NULL, secret_ciphertext = excluded.secret_ciphertext`, project, env, name, sealed)
	return err
}

// DeleteEnv removes a value or secret. It returns ErrNotFound if there is none.
func (s *Store) DeleteEnv(ctx context.Context, project, env, name string) error {
	if err := checkEnvRef(env, name); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	r, err := s.db.ExecContext(ctx, `DELETE FROM env_value WHERE project_id = ? AND env = ? AND key = ?`, project, env, name)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return nil
}

// ListEnv lists the names of an environment in name order. A secret is listed
// by name with its hint; its value is not returned.
func (s *Store) ListEnv(ctx context.Context, project, env string) ([]EnvEntry, error) {
	if env != "draft" && env != "prod" {
		return nil, fmt.Errorf("%w: environment must be draft or prod", ErrInvalid)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT key, value, secret_ciphertext FROM env_value WHERE project_id = ? AND env = ? ORDER BY key`, project, env)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EnvEntry{}
	for rows.Next() {
		var name string
		var value sql.NullString
		var sealed []byte
		if err := rows.Scan(&name, &value, &sealed); err != nil {
			return nil, err
		}
		e := EnvEntry{Name: name, Secret: sealed != nil, Value: value.String}
		if e.Secret {
			e.Hint = s.hint(project, env, name, sealed)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// hint shows the end of a secret that is long enough to hide it. A secret that
// cannot be decrypted has no hint.
func (s *Store) hint(project, env, name string, sealed []byte) string {
	if s.sealer == nil {
		return ""
	}
	plain, err := s.sealer.Open(sealed, envAAD(project, env, name))
	if err != nil {
		return ""
	}
	r := []rune(string(plain))
	if len(r) < 12 {
		return ""
	}
	return "…" + string(r[len(r)-4:])
}

// EnvValue returns the value of a name in an environment, decrypting a secret.
// It is for the runtime, which must hand the value only to the code that
// uses it; callers never log it or return it from an API.
func (s *Store) EnvValue(ctx context.Context, project, env, name string) (value string, secret, found bool, err error) {
	var plain sql.NullString
	var sealed []byte
	err = s.db.QueryRowContext(ctx, `SELECT value, secret_ciphertext FROM env_value WHERE project_id = ? AND env = ? AND key = ?`, project, env, name).Scan(&plain, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, err
	}
	if sealed == nil {
		return plain.String, false, true, nil
	}
	if s.sealer == nil {
		return "", true, false, ErrNoSealer
	}
	b, err := s.sealer.Open(sealed, envAAD(project, env, name))
	if err != nil {
		return "", true, false, fmt.Errorf("secret %s: %w", name, err)
	}
	return string(b), true, true, nil
}

// EnvSecrets returns the decrypted secrets of a project in every environment,
// for the prompt guard (M12). A secret that cannot be decrypted is skipped.
func (s *Store) EnvSecrets(ctx context.Context, project string) ([]string, error) {
	if s.sealer == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT env, key, secret_ciphertext FROM env_value WHERE project_id = ? AND secret_ciphertext IS NOT NULL`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var env, name string
		var sealed []byte
		if err := rows.Scan(&env, &name, &sealed); err != nil {
			return nil, err
		}
		if b, err := s.sealer.Open(sealed, envAAD(project, env, name)); err == nil {
			out = append(out, string(b))
		}
	}
	return out, rows.Err()
}
