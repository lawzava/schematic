package runtime

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"sync"

	_ "modernc.org/sqlite"
)

// Files opens and caches one read/write handle per environment on the app
// database that reconcile/sqlite maintains. pathFor is that adapter's DBPath
// method (it owns the file layout); Files never creates the file, so a request
// before the first apply gets an error rather than an empty database.
type Files struct {
	pathFor func(env string) (string, error)
	mu      sync.Mutex
	dbs     map[string]*sql.DB
}

func NewFiles(pathFor func(env string) (string, error)) *Files {
	return &Files{pathFor: pathFor, dbs: map[string]*sql.DB{}}
}

// Open is an Opener.
func (f *Files) Open(env string) (*sql.DB, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if db := f.dbs[env]; db != nil {
		return db, nil
	}
	path, err := f.pathFor(env)
	if err != nil {
		return nil, err
	}
	if _, err = os.Stat(path); err != nil {
		return nil, fmt.Errorf("app database for %s: %w", env, err)
	}
	// busy_timeout lets a request wait out an apply's write lock; foreign keys
	// are off by default in SQLite and the Data API must respect references.
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if err = db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	f.dbs[env] = db
	return db, nil
}

// Release closes the cached handle of env, if any; the next Open opens the
// file again. The draft data refresh calls it, with the Data API paused,
// before it replaces the file (M5.4).
func (f *Files) Release(env string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	db := f.dbs[env]
	if db == nil {
		return nil
	}
	delete(f.dbs, env)
	return db.Close()
}

// Close closes every cached handle.
func (f *Files) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var first error
	for env, db := range f.dbs {
		if err := db.Close(); err != nil && first == nil {
			first = err
		}
		delete(f.dbs, env)
	}
	return first
}
