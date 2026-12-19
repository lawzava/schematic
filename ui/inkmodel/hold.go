package inkmodel

import (
	"maps"
	"slices"
)

// Hold keeps finger output until the finger lifts. A second finger, a pen or
// a tool switch can still revoke a finger stroke, and a revoked stroke must
// leave no ink, no half-saved prefix and no removal behind.
//
// Provisional erasures are tracked apart from sent removals, so a finger
// that crosses a row never stops a pen or mouse from erasing it.
type Hold struct {
	chunks map[int][]Stroke
	erased map[int]map[string]bool // provisional erasures per finger
	sent   map[string]bool         // removals sent and not yet settled or failed
}

func (h *Hold) Chunk(id int, s Stroke) {
	if h.chunks == nil {
		h.chunks = map[int][]Stroke{}
	}
	h.chunks[id] = append(h.chunks[id], s)
}

// Each visits held chunks so the canvas keeps showing the whole stroke.
func (h *Hold) Each(fn func(int, Stroke)) {
	for id, chunks := range h.chunks {
		for _, s := range chunks {
			fn(id, s)
		}
	}
}

// Erase records that contact id's eraser crossed row. It reports whether the
// caller must send the removal now; a provisional erasure waits for Release.
func (h *Hold) Erase(id int, row string, provisional bool) bool {
	if h.sent[row] {
		return false
	}
	if provisional {
		if h.erased == nil {
			h.erased = map[int]map[string]bool{}
		}
		if h.erased[id] == nil {
			h.erased[id] = map[string]bool{}
		}
		h.erased[id][row] = true
		return false
	}
	if h.sent == nil {
		h.sent = map[string]bool{}
	}
	h.sent[row] = true
	return true
}

// Release returns a lifted finger's chunks and the removals to send now,
// skipping rows another eraser already removed.
func (h *Hold) Release(id int) ([]Stroke, []string) {
	chunks := h.chunks[id]
	var rows []string
	for _, row := range slices.Sorted(maps.Keys(h.erased[id])) {
		if h.Erase(id, row, false) {
			rows = append(rows, row)
		}
	}
	h.Drop(id)
	return chunks, rows
}

// Drop forgets a revoked finger's output.
func (h *Hold) Drop(id int) {
	delete(h.chunks, id)
	delete(h.erased, id)
}

// DropAll forgets every finger's output after loss of focus.
func (h *Hold) DropAll() {
	h.chunks, h.erased = nil, nil
}

// Settle forgets removals and provisional erasures of rows that are no
// longer in the snapshot.
func (h *Hold) Settle(present map[string]bool) {
	for row := range h.sent {
		if !present[row] {
			delete(h.sent, row)
		}
	}
	for _, rows := range h.erased {
		for row := range rows {
			if !present[row] {
				delete(rows, row)
			}
		}
	}
}

// Failed lets a failed removal be retried by erasing again.
func (h *Hold) Failed(row string) { delete(h.sent, row) }
