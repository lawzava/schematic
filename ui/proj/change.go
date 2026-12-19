package proj

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
)

// NewSession makes a per-tab session ID from 8 bytes of entropy r.
func NewSession(r io.Reader) (string, error) {
	var b [8]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", fmt.Errorf("session id: %w", err)
	}
	return "tab-" + hex.EncodeToString(b[:]), nil
}

// Keys hands out idempotency keys, unique within a tab session. It is not
// safe for concurrent use.
type Keys struct{ n uint64 }

// Next returns the next key for the session.
func (k *Keys) Next(session string) string {
	k.n++
	return fmt.Sprintf("%s-%d", session, k.n)
}

type wireActor struct {
	Type    string `json:"type"`
	Session string `json:"session"`
}

type wireLayout struct {
	Node string  `json:"node"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	W    float64 `json:"w"`
	H    float64 `json:"h"`
}

type wireOp struct {
	Type string     `json:"type"`
	Args wireLayout `json:"args"`
}

type wireChange struct {
	BaseRevision   int64     `json:"baseRevision"`
	IdempotencyKey string    `json:"idempotencyKey"`
	Actor          wireActor `json:"actor"`
	Ops            []wireOp  `json:"ops"`
}

// LayoutChange builds the body of POST /api/projects/{p}/changes that moves
// one block: a layout.set from the user actor of this tab. Layout is not
// semantic, so baseRevision is only informative.
func LayoutChange(session, key string, baseRevision int64, node string, x, y, w, h float64) ([]byte, error) {
	for _, v := range []float64{x, y, w, h} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("layout for %s is not finite", node)
		}
	}
	return json.Marshal(wireChange{
		BaseRevision:   baseRevision,
		IdempotencyKey: key,
		Actor:          wireActor{Type: "user", Session: session},
		Ops:            []wireOp{{Type: "layout.set", Args: wireLayout{node, x, y, w, h}}},
	})
}
