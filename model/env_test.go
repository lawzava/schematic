package model

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fake secret, built from pieces so no scanner mistakes it for a real key.
const fakeSecret = "sk_te" + "st_envsecret_0123456789"

func newEnvFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	keyPath := filepath.Join(t.TempDir(), "secret.key")
	sealer, err := OpenKeyFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	return newFixture(t, WithSealer(sealer)), keyPath
}

func TestEnvValuesAndSecretsRoundTrip(t *testing.T) {
	f, _ := newEnvFixture(t)
	ctx := context.Background()
	if err := f.SetEnvValue(ctx, f.project, "draft", "SENDER", "app@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := f.SetEnvSecret(ctx, f.project, "draft", "MAIL_KEY", fakeSecret); err != nil {
		t.Fatal(err)
	}
	list, err := f.ListEnv(ctx, f.project, "draft")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "MAIL_KEY" || !list[0].Secret || list[0].Value != "" || list[1].Name != "SENDER" || list[1].Value != "app@example.test" {
		t.Fatalf("list = %+v", list)
	}
	if strings.Contains(list[0].Hint, fakeSecret) || len([]rune(list[0].Hint)) > len([]rune("…"))+4 {
		t.Fatalf("hint = %q", list[0].Hint)
	}
	v, secret, ok, err := f.EnvValue(ctx, f.project, "draft", "MAIL_KEY")
	if err != nil || !ok || !secret || v != fakeSecret {
		t.Fatalf("EnvValue = %q %v %v %v", v, secret, ok, err)
	}
	// Scoped per environment.
	if _, _, ok, _ := f.EnvValue(ctx, f.project, "prod", "MAIL_KEY"); ok {
		t.Fatal("a draft secret answered for prod")
	}
	// A name is either a value or a secret: setting one replaces the other.
	if err := f.SetEnvValue(ctx, f.project, "draft", "MAIL_KEY", "plain"); err != nil {
		t.Fatal(err)
	}
	if v, secret, _, _ := f.EnvValue(ctx, f.project, "draft", "MAIL_KEY"); secret || v != "plain" {
		t.Fatalf("EnvValue = %q %v", v, secret)
	}
	if err := f.DeleteEnv(ctx, f.project, "draft", "MAIL_KEY"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := f.EnvValue(ctx, f.project, "draft", "MAIL_KEY"); ok {
		t.Fatal("deleted value still found")
	}
	if err := f.DeleteEnv(ctx, f.project, "draft", "MAIL_KEY"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
}

func TestEnvSecretIsEncryptedAtRest(t *testing.T) {
	f, keyPath := newEnvFixture(t)
	ctx := context.Background()
	if err := f.SetEnvSecret(ctx, f.project, "draft", "MAIL_KEY", fakeSecret); err != nil {
		t.Fatal(err)
	}
	// The row holds ciphertext only.
	var plain *string
	var blob []byte
	if err := f.db.QueryRow(`SELECT value, secret_ciphertext FROM env_value WHERE key = 'MAIL_KEY'`).Scan(&plain, &blob); err != nil {
		t.Fatal(err)
	}
	if plain != nil || len(blob) == 0 || bytes.Contains(blob, []byte(fakeSecret)) {
		t.Fatalf("value = %v, blob = %x", plain, blob)
	}
	// Look at the raw files of the store, WAL included.
	var dbPath string
	if err := f.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&dbPath); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if bytes.Contains(raw, []byte(fakeSecret)) {
			t.Fatalf("%s holds the secret in the clear", filepath.Base(p))
		}
	}
	// The key file is private.
	st, err := os.Stat(keyPath)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file = %v, %v", st, err)
	}
}

func TestEnvSecretNeedsTheKeyItWasSealedWith(t *testing.T) {
	f, _ := newEnvFixture(t)
	ctx := context.Background()
	if err := f.SetEnvSecret(ctx, f.project, "draft", "MAIL_KEY", fakeSecret); err != nil {
		t.Fatal(err)
	}
	other, err := OpenKeyFile(filepath.Join(t.TempDir(), "other.key"))
	if err != nil {
		t.Fatal(err)
	}
	f.sealer = other
	if _, _, _, err := f.EnvValue(ctx, f.project, "draft", "MAIL_KEY"); err == nil || strings.Contains(err.Error(), fakeSecret) {
		t.Fatalf("EnvValue with another key = %v", err)
	}
}

func TestEnvCiphertextIsBoundToItsName(t *testing.T) {
	f, _ := newEnvFixture(t)
	ctx := context.Background()
	if err := f.SetEnvSecret(ctx, f.project, "draft", "A_KEY", fakeSecret); err != nil {
		t.Fatal(err)
	}
	// Copying the ciphertext under another name does not open it.
	if _, err := f.db.Exec(`INSERT INTO env_value (project_id, env, key, secret_ciphertext) SELECT project_id, env, 'B_KEY', secret_ciphertext FROM env_value WHERE key = 'A_KEY'`); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.EnvValue(ctx, f.project, "draft", "B_KEY"); err == nil {
		t.Fatal("moved ciphertext opened")
	}
}

func TestEnvKeyFileIsCreatedOnceAndReused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	a, err := OpenKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := a.Seal([]byte("x"), []byte("aad"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := b.Open(sealed, []byte("aad")); err != nil || string(got) != "x" {
		t.Fatalf("reopen = %q, %v", got, err)
	}
	// A damaged key file fails closed instead of being replaced.
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenKeyFile(path); err == nil {
		t.Fatal("a damaged key file was accepted")
	}
}

func TestEnvValidation(t *testing.T) {
	f, _ := newEnvFixture(t)
	ctx := context.Background()
	for _, name := range []string{"", "1ABC", "a b", "A-B", strings.Repeat("A", 65)} {
		if err := f.SetEnvValue(ctx, f.project, "draft", name, "x"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("name %q = %v", name, err)
		}
	}
	if err := f.SetEnvValue(ctx, f.project, "staging", "OK", "x"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("env = %v", err)
	}
	if err := f.SetEnvValue(ctx, f.project, "draft", "OK", strings.Repeat("x", MaxEnvValueBytes+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("size = %v", err)
	}
	if err := f.SetEnvValue(ctx, "01NOSUCHPROJECT", "draft", "OK", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("project = %v", err)
	}
	// Without a sealer a secret cannot be stored.
	plain := newFixture(t)
	if err := plain.SetEnvSecret(ctx, plain.project, "draft", "OK", "x"); !errors.Is(err, ErrNoSealer) {
		t.Fatalf("no sealer = %v", err)
	}
}

func TestEnvSecretsListsEveryStoredSecretForTheGuard(t *testing.T) {
	f, _ := newEnvFixture(t)
	ctx := context.Background()
	_ = f.SetEnvSecret(ctx, f.project, "draft", "A_KEY", fakeSecret)
	_ = f.SetEnvSecret(ctx, f.project, "prod", "B_KEY", fakeSecret+"2")
	_ = f.SetEnvValue(ctx, f.project, "draft", "PLAIN", "not-secret")
	got, err := f.EnvSecrets(ctx, f.project)
	if err != nil || len(got) != 2 {
		t.Fatalf("EnvSecrets = %v, %v", got, err)
	}
}
