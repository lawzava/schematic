package proj

import (
	"encoding/json"
	"fmt"
)

// Ink is a stored non-semantic annotation; its opaque encoding is UI-owned.
type Ink struct {
	ID      string          `json:"id"`
	Strokes json.RawMessage `json:"strokes"`
}

// Enqueue adds a presentation operation to the same ordered queue as layout
// drops. Each annotation is sent individually; it is never coalesced.
func (p *Pending) Enqueue(typ string, args json.RawMessage) {
	p.queue = append(p.queue, Send{Type: typ, Args: append(json.RawMessage(nil), args...)})
}

// Change builds a queued presentation write from this tab's user actor.
func (s Send) Change(session, key string, baseRevision int64) ([]byte, error) {
	if s.Type == "" {
		g := s.Geom
		return LayoutChange(session, key, baseRevision, s.ID, g.X, g.Y, g.W, g.H)
	}
	if s.Type != "ink.add" && s.Type != "ink.remove" {
		return nil, fmt.Errorf("unsupported presentation operation %q", s.Type)
	}
	type operation struct {
		Type string          `json:"type"`
		Args json.RawMessage `json:"args"`
	}
	return json.Marshal(struct {
		BaseRevision   int64       `json:"baseRevision"`
		IdempotencyKey string      `json:"idempotencyKey"`
		Actor          wireActor   `json:"actor"`
		Ops            []operation `json:"ops"`
	}{baseRevision, key, wireActor{Type: "user", Session: session}, []operation{{s.Type, s.Args}}})
}
