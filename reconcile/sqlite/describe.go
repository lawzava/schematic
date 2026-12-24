package sqlite

import (
	"context"
	"fmt"
	"strings"

	"github.com/lawzava/schematic/reconcile"
)

// Describe words a step for a person, for example "Drop table orders (120
// rows)". Never re-count here: the displayed count must match the guard.
func (a *Adapter) Describe(_ context.Context, _ string, s reconcile.Step) string {
	if s.Description != "" {
		return s.Description
	}
	if s.Detail != "" {
		return s.Detail
	}
	return s.Action + " " + s.Key
}

func describeTable(s reconcile.Step, name string, rows int64) string {
	noun := "rows"
	if rows == 1 {
		noun = "row"
	}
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
	return s.Detail
}

// requiredMarker ends a rebuild step's Detail when the rebuild adds NOT NULL
// columns without a default; "column x" or "columns x, y" follows it.
const requiredMarker = "; adds required "
