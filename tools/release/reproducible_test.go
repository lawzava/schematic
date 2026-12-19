package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Two writes of the same members give the same bytes, even when the source
// files changed their times and modes in between: entries take the given
// date and the member mode, in member order.
func TestWriteArchiveReproducible(t *testing.T) {
	src := t.TempDir()
	bin, readme := filepath.Join(src, "bin"), filepath.Join(src, "README.md")
	if err := os.WriteFile(bin, []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readme, []byte("readme"), 0o600); err != nil {
		t.Fatal(err)
	}
	date := time.Date(2026, 11, 5, 0, 10, 29, 0, time.UTC)
	members := []member{{"schematic", bin, 0o755}, {"README.md", readme, 0o644}}
	for _, name := range []string{"x.zip", "x.tar.gz"} {
		first := filepath.Join(t.TempDir(), name)
		if err := writeArchive(first, "base", members, date); err != nil {
			t.Fatal(err)
		}
		later := time.Now().Add(time.Hour)
		for _, p := range []string{bin, readme} {
			if err := os.Chtimes(p, later, later); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		second := filepath.Join(t.TempDir(), name)
		if err := writeArchive(second, "base", members, date); err != nil {
			t.Fatal(err)
		}
		a, err := os.ReadFile(first)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(second)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Errorf("%s: two writes of the same members differ (%d and %d bytes)", name, len(a), len(b))
		}
		dir := t.TempDir()
		unpack(t, second, dir)
		st, err := os.Stat(filepath.Join(dir, "base", "README.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !st.ModTime().Equal(date) {
			t.Errorf("%s: entry time %s, want %s", name, st.ModTime().UTC(), date)
		}
	}
}

func TestSourceDate(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "SOURCE_DATE_EPOCH" {
				return v
			}
			return ""
		}
	}
	ctx := context.Background()
	got, err := sourceDate(ctx, "../..", env("1762301429"))
	if err != nil || !got.Equal(time.Date(2025, 11, 5, 0, 10, 29, 0, time.UTC)) {
		t.Errorf("SOURCE_DATE_EPOCH=1762301429: %s, %v", got, err)
	}
	for _, bad := range []string{"x", "1.5", "0", "315532799"} {
		if _, err := sourceDate(ctx, "../..", env(bad)); err == nil {
			t.Errorf("SOURCE_DATE_EPOCH=%q accepted", bad)
		}
	}
	// Without SOURCE_DATE_EPOCH the date is the commit time of HEAD: the same
	// on every call, and not the time of the build.
	a, err := sourceDate(ctx, "../..", env(""))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	b, err := sourceDate(ctx, "../..", env(""))
	if err != nil {
		t.Fatal(err)
	}
	if !a.Equal(b) || a.Before(minDate) || a.After(time.Now()) {
		t.Errorf("commit dates %s and %s", a, b)
	}
	if _, err := sourceDate(ctx, t.TempDir(), env("")); err == nil {
		t.Error("a directory outside git gave a date")
	}
}
