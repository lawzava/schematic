package feedback

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func nested(depth int) json.RawMessage {
	return json.RawMessage(strings.Repeat("[", depth) + strings.Repeat("]", depth))
}

func TestFileStoreKeepsBundleCompact(t *testing.T) {
	s, _ := newTestStore(t)
	sub := validSubmission()
	sub.State = nested(MaxStateDepth)
	b, err := s.Save(context.Background(), sub)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(s.root, b.ID, "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Indenting would add about depth^2 bytes; compact stays near the input.
	if limit := int64(len(sub.State)) + 1024; st.Size() > limit {
		t.Fatalf("bundle.json is %d bytes for a %d byte state (limit %d)", st.Size(), len(sub.State), limit)
	}
}

func newTestStore(t *testing.T) (*FileStore, *time.Time) {
	t.Helper()
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	s, err := NewFileStore(t.TempDir(), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	return s, &now
}

func TestFileStoreSaveGet(t *testing.T) {
	s, _ := newTestStore(t)
	sub := validSubmission()
	sub.Screenshot = dataURL(tinyPNG)
	sub.State = json.RawMessage(`{"camera":{"zoom":1.5}}`)
	b, err := s.Save(context.Background(), sub)
	if err != nil {
		t.Fatal(err)
	}
	if !validID(b.ID) || !b.HasScreenshot {
		t.Fatalf("bundle = %+v", b)
	}

	got, err := s.Get(context.Background(), b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Note != sub.Note || got.Device.Viewport.W != 390 || !got.CreatedAt.Equal(b.CreatedAt) {
		t.Fatalf("got %+v", got)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, got.State); err != nil || compact.String() != `{"camera":{"zoom":1.5}}` {
		t.Fatalf("state = %s (%v)", got.State, err)
	}
	png, err := s.Screenshot(context.Background(), b.ID)
	if err != nil || string(png) != string(tinyPNG) {
		t.Fatalf("screenshot: %v", err)
	}

	// On-disk layout: <data>/feedback/<id>/{bundle.json,screenshot.png}
	for _, name := range []string{"bundle.json", "screenshot.png"} {
		if _, err := os.Stat(filepath.Join(s.root, b.ID, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFileStoreWithoutScreenshot(t *testing.T) {
	s, _ := newTestStore(t)
	sub := validSubmission()
	sub.ScreenshotUnavailable = true
	b, err := s.Save(context.Background(), sub)
	if err != nil {
		t.Fatal(err)
	}
	if b.HasScreenshot || !b.ScreenshotUnavailable {
		t.Fatalf("bundle = %+v", b)
	}
	if _, err := s.Screenshot(context.Background(), b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("screenshot err = %v, want ErrNotFound", err)
	}
}

func TestFileStoreListNewestFirst(t *testing.T) {
	s, now := newTestStore(t)
	if got, err := s.List(context.Background()); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty list = %#v, %v (want non-nil empty)", got, err)
	}
	var ids []string
	for _, note := range []string{"first", "second", "third"} {
		sub := validSubmission()
		sub.Note = note
		b, err := s.Save(context.Background(), sub)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, b.ID)
		*now = now.Add(time.Second)
	}
	got, err := s.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Note != "third" || got[2].Note != "first" || got[0].ID != ids[2] {
		t.Fatalf("list = %+v", got)
	}
}

func TestFileStoreNotFoundAndBadID(t *testing.T) {
	s, _ := newTestStore(t)
	for _, id := range []string{"01ARZ3NDEKTSV4RRFFQ69G5FAV", "../..", ""} {
		if _, err := s.Get(context.Background(), id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) err = %v, want ErrNotFound", id, err)
		}
		if _, err := s.Screenshot(context.Background(), id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Screenshot(%q) err = %v, want ErrNotFound", id, err)
		}
	}
}

func TestFileStoreRejectsInvalid(t *testing.T) {
	s, _ := newTestStore(t)
	sub := validSubmission()
	sub.Note = ""
	if _, err := s.Save(context.Background(), sub); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	entries, _ := os.ReadDir(s.root)
	if len(entries) != 0 {
		t.Fatalf("invalid submission left %d entries", len(entries))
	}
}
