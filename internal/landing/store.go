// Package landing serves the public invitation page independently of the editor.
package landing

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

func database(dir string, readonly bool) (*sql.DB, error) {
	path, err := filepath.Abs(filepath.Join(dir, "waitlist.sqlite"))
	if err != nil {
		return nil, err
	}
	mode := "ro"
	if !readonly {
		mode = "rw"
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=" + mode + "&_pragma=busy_timeout(3000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// Export is only called by the local operator command, never by an HTTP route.
func Export(ctx context.Context, dir string, out io.Writer) error {
	db, err := database(dir, true)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT email, joined_at FROM waitlist ORDER BY rowid`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type entry struct {
		Email  string `json:"email"`
		Joined string `json:"joined_at"`
	}
	list := []entry{}
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.Email, &e.Joined); err != nil {
			return err
		}
		list = append(list, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(list)
}
