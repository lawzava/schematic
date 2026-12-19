package sqlite

import (
	"context"
	"fmt"
	"strings"

	"github.com/lawzava/schematic/reconcile"
)

// Describe words a step for a person, for example "Drop table orders (120
// rows)". It reads the current table name and row count, so call it while the
// step is still pending. When the step or table cannot be read it returns the
// step's own Detail.
func (a *Adapter) Describe(ctx context.Context, env string, s reconcile.Step) string {
	fallback := s.Detail
	if fallback == "" {
		fallback = s.Action + " " + s.Key
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	db, err := a.open(ctx, env)
	if err != nil {
		return fallback
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fallback
	}
	defer tx.Rollback()
	st, err := observe(ctx, tx)
	if err != nil {
		return fallback
	}
	owned, ok := st.owned[s.Key]
	if !ok || !st.tables[owned.table.Name] {
		return fallback
	}
	var rows int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+quote(owned.table.Name)).Scan(&rows); err != nil {
		return fallback
	}
	noun := "rows"
	if rows == 1 {
		noun = "row"
	}
	name := owned.table.Name
	switch s.Action {
	case "drop_table":
		return fmt.Sprintf("Drop table %s (%d %s)", name, rows, noun)
	case "rebuild_table":
		out := "Rebuild table " + name
		// Column names follow the marker; only the text before it is ours.
		cause, cols, ok := strings.Cut(s.Detail, requiredMarker)
		if ok {
			out += " to add required " + cols
		}
		out += fmt.Sprintf(" (%d %s)", rows, noun)
		switch {
		case strings.Contains(cause, "removed column data is discarded"):
			return out + "; removed column data is discarded"
		case s.Safety == reconcile.Destructive:
			// Without a removed column, only a type change is destructive.
			return out + "; column values are converted to the new type"
		}
		return out
	}
	return fallback
}

// requiredMarker ends a rebuild step's Detail when the rebuild adds NOT NULL
// columns without a default; "column x" or "columns x, y" follows it.
const requiredMarker = "; adds required "
