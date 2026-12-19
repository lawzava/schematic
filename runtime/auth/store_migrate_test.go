package auth

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	_ "modernc.org/sqlite"
)

const schemaV1 = `
CREATE TABLE users (
  id TEXT PRIMARY KEY, email TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL,
  roles TEXT NOT NULL DEFAULT '[]', created_at INTEGER NOT NULL
);
CREATE TABLE sessions (
  token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL, expires_at INTEGER NOT NULL
);
PRAGMA user_version = 1;
`

func writeV1(t *testing.T, path string, extra string) {
	t.Helper()
	// v1 files were created through the same DSN, so they are already WAL.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(schemaV1 + extra); err != nil {
		t.Fatal(err)
	}
}

func userVersion(t *testing.T, s *store) int {
	t.Helper()
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// A crash between adding the column and bumping the version must not leave a
// file that can never be opened again.
func TestMigrationRecoversFromAHalfDoneUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "u.sqlite")
	writeV1(t, path, `ALTER TABLE sessions ADD COLUMN consumer TEXT NOT NULL DEFAULT '';`)
	s, err := openStore(path)
	if err != nil {
		t.Fatalf("open after a half-done upgrade: %v", err)
	}
	defer s.close()
	if v := userVersion(t, s); v != 2 {
		t.Fatalf("user_version = %d, want 2", v)
	}
}

// Two processes (here: two opens) upgrading the same v1 file at once both
// succeed, and the column is added once.
func TestConcurrentMigrationsBothSucceed(t *testing.T) {
	for round := 0; round < 10; round++ {
		path := filepath.Join(t.TempDir(), "u.sqlite")
		writeV1(t, path, "")
		var wg sync.WaitGroup
		errs := make([]error, 4)
		stores := make([]*store, 4)
		for i := range errs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				stores[i], errs[i] = openStore(path)
			}(i)
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d open %d: %v", round, i, err)
			}
			if v := userVersion(t, stores[i]); v != 2 {
				t.Fatalf("user_version = %d, want 2", v)
			}
			stores[i].close()
		}
	}
}
