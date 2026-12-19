package egress

import (
	"context"
	"sync"
)

// DefaultLedgerSize is how many prod calls a Ledger keeps.
const DefaultLedgerSize = 500

// Ledger is a MetaRecorder that keeps the most recent prod calls in memory,
// newest last. It holds metadata only (see Meta) and is lost on restart: prod
// has no capture inbox, and what a call said is never kept.
type Ledger struct {
	mu   sync.Mutex
	max  int
	list []Meta
}

// NewLedger keeps the last max calls (DefaultLedgerSize when max is not
// positive).
func NewLedger(max int) *Ledger {
	if max <= 0 {
		max = DefaultLedgerSize
	}
	return &Ledger{max: max}
}

var _ MetaRecorder = (*Ledger)(nil)

// Record adds one call, dropping the oldest beyond the size.
func (l *Ledger) Record(_ context.Context, m Meta) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, m)
	if len(l.list) > l.max {
		l.list = append([]Meta(nil), l.list[len(l.list)-l.max:]...)
	}
}

// List returns the kept calls, newest first.
func (l *Ledger) List() []Meta {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Meta, len(l.list))
	for i, m := range l.list {
		out[len(l.list)-1-i] = m
	}
	return out
}
