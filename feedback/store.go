package feedback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Store keeps feedback bundles.
type Store interface {
	// Save validates and stores a submission.
	Save(ctx context.Context, s Submission) (Bundle, error)
	// List returns all bundles, newest first. It never returns nil.
	List(ctx context.Context) ([]Summary, error)
	// Get returns ErrNotFound for an unknown or malformed id.
	Get(ctx context.Context, id string) (Bundle, error)
	// Screenshot returns the PNG, or ErrNotFound when there is none.
	Screenshot(ctx context.Context, id string) ([]byte, error)
}

// FileStore keeps one directory per bundle: <root>/<id>/bundle.json and
// <root>/<id>/screenshot.png.
type FileStore struct {
	root string
	now  func() time.Time
	ids  *idGenerator
}

var _ Store = (*FileStore)(nil)

// Option configures a FileStore.
type Option func(*FileStore)

// WithClock replaces the clock, for tests.
func WithClock(now func() time.Time) Option {
	return func(s *FileStore) { s.now = now }
}

// NewFileStore stores bundles under <dataDir>/feedback.
func NewFileStore(dataDir string, opts ...Option) (*FileStore, error) {
	s := &FileStore{root: filepath.Join(dataDir, "feedback"), now: time.Now}
	for _, o := range opts {
		o(s)
	}
	s.ids = newIDGenerator(s.now)
	if err := os.MkdirAll(s.root, 0o750); err != nil {
		return nil, fmt.Errorf("feedback: %w", err)
	}
	return s, nil
}

const (
	bundleFile     = "bundle.json"
	screenshotFile = "screenshot.png"
)

func (s *FileStore) Save(_ context.Context, sub Submission) (Bundle, error) {
	if err := sub.Validate(); err != nil {
		return Bundle{}, err
	}
	png, err := sub.ScreenshotPNG()
	if err != nil {
		return Bundle{}, err
	}
	id := s.ids.New()
	at, _ := idTime(id)
	b := Bundle{
		ID:                    id,
		CreatedAt:             at,
		Note:                  sub.Note,
		HasScreenshot:         png != nil,
		ScreenshotUnavailable: sub.ScreenshotUnavailable,
		State:                 sub.State,
		Device:                sub.Device,
	}
	data, err := json.Marshal(b) // compact: RawMessage state is not re-indented
	if err != nil {
		return Bundle{}, fmt.Errorf("feedback: %w", err)
	}

	// Write into a temp dir and rename it, so readers never see a half bundle.
	tmp, err := os.MkdirTemp(s.root, ".tmp-")
	if err != nil {
		return Bundle{}, fmt.Errorf("feedback: %w", err)
	}
	defer os.RemoveAll(tmp)
	if png != nil {
		if err := os.WriteFile(filepath.Join(tmp, screenshotFile), png, 0o640); err != nil {
			return Bundle{}, fmt.Errorf("feedback: %w", err)
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, bundleFile), data, 0o640); err != nil {
		return Bundle{}, fmt.Errorf("feedback: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(s.root, id)); err != nil {
		return Bundle{}, fmt.Errorf("feedback: %w", err)
	}
	return b, nil
}

func (s *FileStore) List(_ context.Context) ([]Summary, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, fmt.Errorf("feedback: %w", err)
	}
	out := []Summary{}
	for _, e := range entries {
		if !e.IsDir() || !validID(e.Name()) {
			continue
		}
		b, err := s.read(e.Name())
		if err != nil {
			continue // skip unreadable bundles instead of failing the list
		}
		out = append(out, Summary{ID: b.ID, CreatedAt: b.CreatedAt, Note: b.Note})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (s *FileStore) Get(_ context.Context, id string) (Bundle, error) {
	return s.read(id)
}

func (s *FileStore) read(id string) (Bundle, error) {
	if !validID(id) {
		return Bundle{}, ErrNotFound
	}
	data, err := os.ReadFile(filepath.Join(s.root, id, bundleFile))
	if errors.Is(err, fs.ErrNotExist) {
		return Bundle{}, ErrNotFound
	}
	if err != nil {
		return Bundle{}, fmt.Errorf("feedback: %w", err)
	}
	var b Bundle
	if err := json.Unmarshal(data, &b); err != nil {
		return Bundle{}, fmt.Errorf("feedback: bundle %s: %w", id, err)
	}
	return b, nil
}

func (s *FileStore) Screenshot(_ context.Context, id string) ([]byte, error) {
	if !validID(id) {
		return nil, ErrNotFound
	}
	data, err := os.ReadFile(filepath.Join(s.root, id, screenshotFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("feedback: %w", err)
	}
	return data, nil
}
